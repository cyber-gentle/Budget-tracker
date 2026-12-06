package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ─── Spendly Assistant ──────────────────────────────────────────────────────
//
// Local rules interpret supported messages. Drafts require a separate
// confirmation request, and the server re-validates every change.

const (
	assistantMaxMsgChars  = 1500
	assistantMaxBodyBytes = 64 << 10
)

type assistantMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// AssistantAction is a drafted change. Summary and Details are always built
// server-side from validated fields, never taken from the model.
type AssistantAction struct {
	Kind          string   `json:"kind"`
	TransactionID int      `json:"transaction_id,omitempty"`
	GoalID        int      `json:"goal_id,omitempty"`
	DebtID        int      `json:"debt_id,omitempty"`
	MemoryID      int      `json:"memory_id,omitempty"`
	Amount        float64  `json:"amount,omitempty"`
	Type          string   `json:"type,omitempty"`
	Category      string   `json:"category,omitempty"`
	Note          string   `json:"note,omitempty"`
	Date          string   `json:"date,omitempty"`
	AccountID     int      `json:"account_id,omitempty"`
	Summary       string   `json:"summary"`
	Details       []string `json:"details,omitempty"`
	Danger        bool     `json:"danger,omitempty"`
}

type AssistantReply struct {
	Reply  string           `json:"reply"`
	Action *AssistantAction `json:"action,omitempty"`
	Source string           `json:"source"`
}

// HandleAssistantChat answers a chat message about the signed-in user's finances.
func (app *App) HandleAssistantChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Bound local assistant processing per account.
	if !app.assistantLimiter.Allow(username) {
		jsonError(w, "you're sending messages too quickly, please wait a few minutes", http.StatusTooManyRequests)
		return
	}

	var req struct {
		Messages []assistantMessage `json:"messages"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	var latest string
	for _, message := range req.Messages {
		if message.Role == "user" || message.Role == "assistant" {
			if content := strings.TrimSpace(message.Content); content != "" {
				latest = ""
				if message.Role == "user" {
					latest = truncateRunes(content, assistantMaxMsgChars)
				}
			}
		}
	}
	if latest == "" {
		jsonError(w, "message is required", http.StatusBadRequest)
		return
	}
	lang := app.DB.GetAssistantLanguage(username)
	reply := app.localAssistantReply(username, latest)
	if lang != "en" {
		// The offline fallback only speaks English; say so rather than silently switching.
		reply.Reply = fmt.Sprintf("(Offline mode only supports English, not %s.) %s", assistantLanguages[lang], reply.Reply)
	}
	jsonOK(w, reply)
}

// localAssistantReply supports explicit transaction statements and a monthly
// spending query. A number by itself is never sufficient to create a draft.
func (app *App) localAssistantReply(username, text string) AssistantReply {
	answer := func(text string) AssistantReply { return AssistantReply{Reply: text, Source: "local"} }
	lower := strings.ToLower(strings.TrimSpace(text))
	if strings.Contains(lower, "this month") && (strings.Contains(lower, "how much") || strings.Contains(lower, "show")) && containsAny(lower, "spent", "spend", "expenses") {
		return answer(app.localMonthlySpending(username))
	}
	statement := strings.TrimPrefix(lower, "i ")
	recordIntent := false
	for _, prefix := range []string{"spent ", "paid ", "bought ", "received ", "earned ", "got paid ", "salary of "} {
		if strings.HasPrefix(statement, prefix) {
			recordIntent = true
			break
		}
	}
	if !strings.Contains(lower, "?") && (recordIntent || isBankSMS(lower)) {
		accounts, err := app.DB.GetAccounts(username)
		if err != nil {
			return answer("I couldn't load your wallets. Please try again or use Add transaction.")
		}
		parsed := parseWithLocalNLP(text, accounts)
		if parsed.Amount > 0 {
			if !localDraftMatchesCurrency(app.DB.GetCurrency(username), text, parsed.AccountID, accounts) {
				return answer("Please use Add transaction for a wallet or amount outside your profile currency. Nothing was saved.")
			}
			action, err := app.normalizeAssistantAction(username, &AssistantAction{
				Kind: "add_transaction", Amount: parsed.Amount, Type: parsed.Type,
				Category: parsed.Category, Note: parsed.Note, Date: parsed.Date, AccountID: parsed.AccountID,
			})
			if err == nil {
				return AssistantReply{Reply: "I drafted the transaction. Check the amount, wallet and date. Nothing is saved until you confirm.", Action: action, Source: "local"}
			}
		}
	}
	return answer("Try ‘I spent 3500 on lunch today’ or ‘How much did I spend this month?’ I haven't changed anything in your records.")
}

// HandleAssistantConfirm executes a draft the user confirmed, after validating it
// again against the user's own records.
func (app *App) HandleAssistantConfirm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req AssistantAction
	r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	action, err := app.normalizeAssistantAction(username, &req)
	if err != nil {
		jsonError(w, "Not saved: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := app.executeAssistantAction(username, action); err != nil {
		log.Printf("[Assistant] confirm %s failed: %v", action.Kind, err)
		jsonError(w, "Not saved: the change could not be completed", http.StatusInternalServerError)
		return
	}
	jsonOK(w, map[string]any{"status": "ok", "summary": action.Summary})
}

// ─── Memory & settings endpoints (user-controlled, spec §2) ─────────────────

// HandleAssistantMemories: GET lists, POST adds, DELETE clears all memories.
func (app *App) HandleAssistantMemories(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		mems, err := app.DB.GetAssistantMemories(username)
		if err != nil {
			jsonError(w, "failed to load memories", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]any{"memories": mems, "limit": maxAssistantMemories})
	case http.MethodPost:
		var req struct {
			Content string `json:"content"`
			Kind    string `json:"kind"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		m, err := app.DB.AddAssistantMemory(username, req.Content, req.Kind)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonOK(w, m)
	case http.MethodDelete:
		if err := app.DB.DeleteAllAssistantMemories(username); err != nil {
			jsonError(w, "failed to delete memories", http.StatusInternalServerError)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleAssistantMemoryByID: PUT edits, DELETE removes one memory.
func (app *App) HandleAssistantMemoryByID(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/assistant/memories/"))
	if err != nil || id <= 0 {
		jsonError(w, "invalid memory id", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodPut:
		var req struct {
			Content string `json:"content"`
			Kind    string `json:"kind"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if err := app.DB.UpdateAssistantMemory(username, id, req.Content, req.Kind); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				jsonError(w, "memory not found", http.StatusNotFound)
			} else {
				jsonError(w, err.Error(), http.StatusBadRequest)
			}
			return
		}
		jsonOK(w, map[string]string{"status": "updated"})
	case http.MethodDelete:
		if err := app.DB.DeleteAssistantMemory(username, id); err != nil {
			jsonError(w, "memory not found", http.StatusNotFound)
			return
		}
		jsonOK(w, map[string]string{"status": "deleted"})
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// HandleAssistantSettings: GET returns, POST sets the assistant's reply language.
func (app *App) HandleAssistantSettings(w http.ResponseWriter, r *http.Request) {
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		jsonOK(w, map[string]any{"language": app.DB.GetAssistantLanguage(username), "languages": assistantLanguages})
	case http.MethodPost:
		var req struct {
			Language string `json:"language"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, assistantMaxBodyBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			jsonError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		if err := app.DB.SetAssistantLanguage(username, req.Language); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		jsonOK(w, map[string]string{"status": "ok", "language": req.Language})
	default:
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func localDraftMatchesCurrency(symbol, text string, accountID int, accounts []Account) bool {
	lower := strings.ToLower(text)
	words := strings.FieldsFunc(lower, func(r rune) bool { return r < 'a' || r > 'z' })
	for label, tokens := range map[string][]string{
		"₦": {"ngn", "naira"}, "$": {"usd", "dollar", "dollars"}, "€": {"eur", "euro", "euros"}, "£": {"gbp", "pound", "pounds"},
	} {
		if label == symbol {
			continue
		}
		if strings.Contains(text, label) {
			return false
		}
		for _, word := range words {
			for _, token := range tokens {
				if word == token {
					return false
				}
			}
		}
	}
	for _, account := range accounts {
		if account.ID == accountID || (accountID == 0 && account.IsDefault) {
			return walletCurrencyKey(account.Currency) == walletCurrencyKey(symbol)
		}
	}
	return accountID == 0
}

func (app *App) localMonthlySpending(username string) string {
	now := time.Now()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	currency := app.DB.GetCurrency(username)
	accounts, err := app.DB.GetAccounts(username)
	if err != nil {
		return "I couldn't load your wallets. Please try again."
	}
	matches := map[int]bool{0: len(accounts) == 0 || walletCurrencyKey(accounts[0].Currency) == walletCurrencyKey(currency)}
	for _, account := range accounts {
		matches[account.ID] = walletCurrencyKey(account.Currency) == walletCurrencyKey(currency)
	}
	txs, err := app.DB.GetTransactions(username)
	if err != nil {
		return "I couldn't load this month's spending. Please try again."
	}
	var total float64
	to := from.AddDate(0, 1, 0)
	for _, tx := range txs {
		if tx.Type == "expense" && matches[tx.AccountID] && !tx.Date.Before(from) && tx.Date.Before(to) {
			total += tx.Amount
		}
	}
	return "You've spent " + formatMoney(total, currency) + " this month in your profile currency. Other currencies are excluded."
}
