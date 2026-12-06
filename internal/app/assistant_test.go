package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func assistantTestApp(t *testing.T) (*App, string) {
	t.Helper()
	t.Chdir(t.TempDir())
	db := testStore(t)
	for _, u := range []string{"alice", "bob"} {
		if err := db.Signup(u, u+"@example.com", "secret1"); err != nil {
			t.Fatal(err)
		}
	}
	token, err := db.Login("alice", "secret1")
	if err != nil {
		t.Fatal(err)
	}
	return NewApp(db), token
}

func assistantPost(app *App, token, path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "session", Value: token})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func chat(t *testing.T, app *App, token string, msgs ...assistantMessage) AssistantReply {
	t.Helper()
	rec := assistantPost(app, token, "/api/assistant/chat", map[string]any{"messages": msgs})
	if rec.Code != http.StatusOK {
		t.Fatalf("chat failed: %d %s", rec.Code, rec.Body)
	}
	var out AssistantReply
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func user(text string) assistantMessage { return assistantMessage{Role: "user", Content: text} }

func txCount(t *testing.T, app *App, username string) int {
	txs, err := app.DB.GetTransactions(username)
	if err != nil {
		t.Fatal(err)
	}
	return len(txs)
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestAssistantConfirmActions(t *testing.T) {
	app, token := assistantTestApp(t)
	confirm := func(a AssistantAction) *httptest.ResponseRecorder {
		return assistantPost(app, token, "/api/assistant/confirm", a)
	}

	// add_transaction
	if rec := confirm(AssistantAction{Kind: "add_transaction", Amount: 1500, Type: "expense", Category: "food", Note: "Suya", Date: "2026-01-15"}); rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	txs, _ := app.DB.GetTransactions("alice")
	if len(txs) != 1 || txs[0].Note != "Suya" || txs[0].Date.Format("2006-01-02") != "2026-01-15" {
		t.Fatalf("add result: %+v", txs)
	}
	id := txs[0].ID

	// update_transaction shows before → after and applies only changed fields
	draft, err := app.normalizeAssistantAction("alice", &AssistantAction{Kind: "update_transaction", TransactionID: id, Amount: 1800})
	if err != nil || len(draft.Details) != 1 || !strings.Contains(draft.Details[0], "→") {
		t.Fatalf("update draft: %+v %v", draft, err)
	}
	if rec := confirm(*draft); rec.Code != 200 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	tx, _ := app.findUserTransaction("alice", id)
	if tx.Amount != 1800 || tx.Note != "Suya" || tx.Category != "food" {
		t.Fatalf("update result: %+v", tx)
	}

	// delete_transaction is marked as consequential
	draft, _ = app.normalizeAssistantAction("alice", &AssistantAction{Kind: "delete_transaction", TransactionID: id})
	if draft == nil || !draft.Danger {
		t.Fatalf("delete draft should be marked danger: %+v", draft)
	}
	if rec := confirm(*draft); rec.Code != 200 || txCount(t, app, "alice") != 0 {
		t.Fatalf("delete: %d", rec.Code)
	}

	// set_budget shows current → new
	if err := app.DB.SetBudget("alice", "food", 20000); err != nil {
		t.Fatal(err)
	}
	draft, err = app.normalizeAssistantAction("alice", &AssistantAction{Kind: "set_budget", Category: "food", Amount: 15000})
	if err != nil || !strings.Contains(draft.Details[0], "₦20,000") || !strings.Contains(draft.Details[0], "₦15,000") {
		t.Fatalf("budget draft: %+v %v", draft, err)
	}
	if rec := confirm(*draft); rec.Code != 200 {
		t.Fatalf("budget: %d", rec.Code)
	}
	if b, _ := app.DB.GetBudgets("alice"); b["food"] != 15000 {
		t.Fatalf("budget not updated: %v", b)
	}
	if rec := confirm(AssistantAction{Kind: "set_budget", Category: "made-up", Amount: 100}); rec.Code != 400 {
		t.Fatal("budget for unknown category should be rejected")
	}

	// goals: deposit works, overdrawing is refused
	goal, err := app.DB.CreateGoal("alice", "Laptop", 100000, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := confirm(AssistantAction{Kind: "goal_deposit", GoalID: goal.ID, Amount: 5000}); rec.Code != 200 {
		t.Fatalf("deposit: %d %s", rec.Code, rec.Body)
	}
	if rec := confirm(AssistantAction{Kind: "goal_withdraw", GoalID: goal.ID, Amount: 9000}); rec.Code != 400 {
		t.Fatal("withdrawing more than saved should be rejected")
	}

	// debts: payment above remaining is refused; a valid one applies
	debt, err := app.DB.CreateDebt("alice", "Tunde", "i_owe", 10000, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := confirm(AssistantAction{Kind: "debt_payment", DebtID: debt.ID, Amount: 20000}); rec.Code != 400 {
		t.Fatal("overpayment should be rejected")
	}
	if rec := confirm(AssistantAction{Kind: "debt_payment", DebtID: debt.ID, Amount: 4000}); rec.Code != 200 {
		t.Fatalf("debt payment: %d %s", rec.Code, rec.Body)
	}
	if d, _ := app.DB.GetDebtByID(debt.ID, "alice"); d.Remaining != 6000 {
		t.Fatalf("debt remaining = %v", d.Remaining)
	}

	// unsupported and unauthenticated requests
	if rec := confirm(AssistantAction{Kind: "transfer_money", Amount: 5}); rec.Code != 400 {
		t.Fatal("unsupported action should be rejected")
	}
	if rec := assistantPost(app, "bad-token", "/api/assistant/confirm", AssistantAction{Kind: "set_budget", Category: "food", Amount: 5}); rec.Code != 401 {
		t.Fatal("expected 401 without a session")
	}
}

func TestAssistantLocalFallbackDraftsOnly(t *testing.T) {
	app, token := assistantTestApp(t)
	out := chat(t, app, token, user("spent 3500 on lunch today"))
	if out.Source != "local" || out.Action == nil || out.Action.Amount != 3500 {
		t.Fatalf("expected local draft, got %+v", out)
	}
	if txCount(t, app, "alice") != 0 {
		t.Fatal("fallback must not save without confirmation")
	}
}

func assistantReq(app *App, token, method, path string, body any) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "session", Value: token})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func TestAssistantMemoriesAreUserControlledAndPrivate(t *testing.T) {
	app, alice := assistantTestApp(t)
	bob, err := app.DB.Login("bob", "secret1")
	if err != nil {
		t.Fatal(err)
	}

	rec := assistantReq(app, alice, http.MethodPost, "/api/assistant/memories", map[string]string{"content": "Saving for a car by December 2027", "kind": "goal"})
	if rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	var m AssistantMemory
	json.NewDecoder(rec.Body).Decode(&m)

	// Credentials and card numbers are refused.
	for _, bad := range []string{"My PIN is 4821", "card 4111 1111 1111 1111", "my bank password is hunter2"} {
		if rec := assistantReq(app, alice, http.MethodPost, "/api/assistant/memories", map[string]string{"content": bad}); rec.Code != 400 {
			t.Errorf("sensitive memory %q accepted: %d", bad, rec.Code)
		}
	}

	// Bob can't see, edit or delete Alice's memory.
	rec = assistantReq(app, bob, http.MethodGet, "/api/assistant/memories", nil)
	if strings.Contains(rec.Body.String(), "car") {
		t.Fatal("another user's memory was listed")
	}
	if rec := assistantReq(app, bob, http.MethodPut, "/api/assistant/memories/"+jsonInt(m.ID), map[string]string{"content": "hacked"}); rec.Code != 404 {
		t.Fatalf("bob edited alice's memory: %d", rec.Code)
	}
	if rec := assistantReq(app, bob, http.MethodDelete, "/api/assistant/memories/"+jsonInt(m.ID), nil); rec.Code != 404 {
		t.Fatalf("bob deleted alice's memory: %d", rec.Code)
	}

	// Alice can correct and delete it.
	if rec := assistantReq(app, alice, http.MethodPut, "/api/assistant/memories/"+jsonInt(m.ID), map[string]string{"content": "Saving for a car by March 2028", "kind": "goal"}); rec.Code != 200 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	mems, _ := app.DB.GetAssistantMemories("alice")
	if len(mems) != 1 || mems[0].Content != "Saving for a car by March 2028" {
		t.Fatalf("edit not applied: %+v", mems)
	}
	if rec := assistantReq(app, alice, http.MethodDelete, "/api/assistant/memories/"+jsonInt(m.ID), nil); rec.Code != 200 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if mems, _ := app.DB.GetAssistantMemories("alice"); len(mems) != 0 {
		t.Fatal("memory not deleted")
	}
}

func TestAssistantLanguageSettings(t *testing.T) {
	app, token := assistantTestApp(t)
	if rec := assistantReq(app, token, http.MethodPost, "/api/assistant/settings", map[string]string{"language": "klingon"}); rec.Code != 400 {
		t.Fatalf("unsupported language accepted: %d", rec.Code)
	}
	rec := assistantReq(app, token, http.MethodGet, "/api/assistant/settings", nil)
	if !strings.Contains(rec.Body.String(), `"language":"en"`) || !strings.Contains(rec.Body.String(), "Hausa") {
		t.Fatalf("settings: %s", rec.Body)
	}

	// Offline mode can't reply in the chosen language and says so.
	app.DB.SetAssistantLanguage("alice", "fr")
	out := chat(t, app, token, user("how am I doing?"))
	if out.Source != "local" || !strings.Contains(out.Reply, "only supports English, not French") {
		t.Fatalf("offline language notice missing: %q", out.Reply)
	}
}
