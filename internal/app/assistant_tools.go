package app

import (
	"fmt"
	"strings"
	"time"
)

func dayOrDefault(s string, def time.Time) time.Time {
	if d, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(s), time.Local); err == nil {
		return d
	}
	return def
}

func (app *App) findUserTransaction(username string, id int) (*Transaction, bool) {
	txs, _ := app.DB.GetTransactions(username)
	for i := range txs {
		if txs[i].ID == id {
			return &txs[i], true
		}
	}
	return nil, false
}

func (app *App) validCategory(username, category string) (string, bool) {
	category = strings.ToLower(strings.TrimSpace(category))
	cats, _ := app.DB.GetCategories(username)
	for _, c := range cats {
		if c.Slug == category {
			return category, true
		}
	}
	return "other", false
}

// normalizeAssistantAction validates a proposed action against the user's own
// records and builds the summary shown on the confirmation card. It runs both
// when drafting and again at confirmation, since the client could
// send anything back.
func (app *App) normalizeAssistantAction(username string, a *AssistantAction) (*AssistantAction, error) {
	if a == nil {
		return nil, fmt.Errorf("missing action")
	}
	curr := app.DB.GetCurrency(username)
	money := func(v float64) string { return formatMoney(v, curr) }
	out := AssistantAction{Kind: strings.TrimSpace(a.Kind)}
	needAmount := func() error {
		if !validMoney(a.Amount) || a.Amount <= 0 {
			return fmt.Errorf("amount must be a positive number")
		}
		out.Amount = a.Amount
		return nil
	}

	switch out.Kind {
	case "add_transaction":
		if err := needAmount(); err != nil {
			return nil, err
		}
		out.Type = strings.ToLower(strings.TrimSpace(a.Type))
		if out.Type != "income" {
			out.Type = "expense"
		}
		out.Category, _ = app.validCategory(username, a.Category)
		out.Note = truncateRunes(strings.TrimSpace(a.Note), 120)
		if out.Note == "" {
			out.Note = "Assistant entry"
		}
		out.Date = dayOrDefault(a.Date, time.Now()).Format("2006-01-02")
		accounts, _ := app.DB.GetAccounts(username)
		accountName := ""
		for _, acc := range accounts {
			if acc.IsDefault && out.AccountID == 0 {
				out.AccountID, accountName = acc.ID, acc.Name
			}
		}
		for _, acc := range accounts {
			if a.AccountID != 0 && acc.ID == a.AccountID {
				out.AccountID, accountName = acc.ID, acc.Name
			}
		}
		out.Summary = fmt.Sprintf("Add %s of %s", out.Type, money(out.Amount))
		out.Details = []string{"Category: " + out.Category, "Note: " + out.Note, "Date: " + out.Date}
		if accountName != "" {
			out.Details = append(out.Details, "Account: "+accountName)
		}

	case "update_transaction":
		t, ok := app.findUserTransaction(username, a.TransactionID)
		if !ok {
			return nil, fmt.Errorf("transaction %d not found", a.TransactionID)
		}
		out.TransactionID, out.AccountID = t.ID, t.AccountID
		out.Amount, out.Type, out.Category, out.Note, out.Date = t.Amount, t.Type, t.Category, t.Note, t.Date.Format("2006-01-02")
		var changes []string
		if a.Amount != 0 {
			if err := needAmount(); err != nil {
				return nil, err
			}
			if out.Amount != t.Amount {
				changes = append(changes, fmt.Sprintf("Amount: %s → %s", money(t.Amount), money(out.Amount)))
			}
		}
		if typ := strings.ToLower(strings.TrimSpace(a.Type)); (typ == "income" || typ == "expense") && typ != t.Type {
			out.Type = typ
			changes = append(changes, fmt.Sprintf("Type: %s → %s", t.Type, typ))
		}
		if strings.TrimSpace(a.Category) != "" {
			if cat, known := app.validCategory(username, a.Category); known && cat != t.Category {
				out.Category = cat
				changes = append(changes, fmt.Sprintf("Category: %s → %s", t.Category, cat))
			}
		}
		if note := truncateRunes(strings.TrimSpace(a.Note), 120); note != "" && note != t.Note {
			out.Note = note
			changes = append(changes, fmt.Sprintf("Note: %q → %q", t.Note, note))
		}
		if d := dayOrDefault(a.Date, time.Time{}); !d.IsZero() && d.Format("2006-01-02") != out.Date {
			changes = append(changes, fmt.Sprintf("Date: %s → %s", out.Date, d.Format("2006-01-02")))
			out.Date = d.Format("2006-01-02")
		}
		if len(changes) == 0 {
			return nil, fmt.Errorf("no changes to transaction %d", t.ID)
		}
		out.Summary = fmt.Sprintf("Edit %s of %s (%s, %s)", t.Type, money(t.Amount), t.Note, t.Date.Format("2006-01-02"))
		out.Details = changes

	case "delete_transaction":
		t, ok := app.findUserTransaction(username, a.TransactionID)
		if !ok {
			return nil, fmt.Errorf("transaction %d not found", a.TransactionID)
		}
		out.TransactionID, out.Danger = t.ID, true
		out.Summary = fmt.Sprintf("Delete %s of %s", t.Type, money(t.Amount))
		out.Details = []string{"Note: " + t.Note, "Category: " + t.Category, "Date: " + t.Date.Format("2006-01-02"), "This can't be undone."}

	case "set_budget":
		if err := needAmount(); err != nil {
			return nil, err
		}
		cat, known := app.validCategory(username, a.Category)
		if !known {
			return nil, fmt.Errorf("unknown category %q", a.Category)
		}
		out.Category = cat
		limits, _ := app.DB.GetBudgets(username)
		current := "none"
		if v, ok := limits[cat]; ok {
			current = money(v)
		}
		out.Summary = fmt.Sprintf("Set %s budget to %s per month", cat, money(out.Amount))
		out.Details = []string{fmt.Sprintf("Current limit: %s → New limit: %s", current, money(out.Amount))}

	case "goal_deposit", "goal_withdraw":
		if err := needAmount(); err != nil {
			return nil, err
		}
		g, _, err := app.DB.GetGoalByID(a.GoalID, username)
		if err != nil || g == nil {
			return nil, fmt.Errorf("goal %d not found", a.GoalID)
		}
		out.GoalID = g.ID
		after := g.SavedAmount + out.Amount
		verb := "Deposit"
		if out.Kind == "goal_withdraw" {
			if out.Amount > g.SavedAmount {
				return nil, fmt.Errorf("can't withdraw %s; only %s is saved in %s", money(out.Amount), money(g.SavedAmount), g.Name)
			}
			after, verb, out.Danger = g.SavedAmount-out.Amount, "Withdraw", true
		}
		out.Summary = fmt.Sprintf("%s %s %s goal \"%s\"", verb, money(out.Amount), map[bool]string{true: "from", false: "to"}[out.Kind == "goal_withdraw"], g.Name)
		out.Details = []string{fmt.Sprintf("Saved: %s → %s of %s", money(g.SavedAmount), money(after), money(g.TargetAmount))}

	case "debt_payment":
		if err := needAmount(); err != nil {
			return nil, err
		}
		d, err := app.DB.GetDebtByID(a.DebtID, username)
		if err != nil || d == nil || d.Status == "settled" {
			return nil, fmt.Errorf("open debt %d not found", a.DebtID)
		}
		if out.Amount > d.Remaining+0.005 {
			return nil, fmt.Errorf("payment %s is more than the remaining %s", money(out.Amount), money(d.Remaining))
		}
		out.DebtID = d.ID
		dir := "to"
		if d.Type == "owing_me" {
			dir = "from"
		}
		out.Summary = fmt.Sprintf("Record %s payment %s %s", money(out.Amount), dir, d.PersonName)
		out.Details = []string{fmt.Sprintf("Remaining: %s → %s", money(d.Remaining), money(d.Remaining-out.Amount)), "Also records a matching transaction."}

	case "save_memory":
		content, kind, err := cleanMemory(a.Note, a.Category)
		if err != nil {
			return nil, err
		}
		out.Note, out.Category = content, kind
		out.Summary = "Remember: " + content
		out.Details = []string{"Type: " + kind, "You can view, edit or delete memories anytime from the Manage button in the assistant panel."}

	case "delete_memory":
		mems, _ := app.DB.GetAssistantMemories(username)
		for _, m := range mems {
			if m.ID == a.MemoryID {
				out.MemoryID, out.Danger = m.ID, true
				out.Summary = "Forget: " + m.Content
				out.Details = []string{"This memory will be deleted."}
			}
		}
		if out.MemoryID == 0 {
			return nil, fmt.Errorf("memory %d not found", a.MemoryID)
		}

	default:
		return nil, fmt.Errorf("unsupported action %q", a.Kind)
	}
	return &out, nil
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// executeAssistantAction performs an already-normalized action.
func (app *App) executeAssistantAction(username string, a *AssistantAction) error {
	now := time.Now()
	atNow := func(day string) time.Time {
		d := dayOrDefault(day, now)
		return time.Date(d.Year(), d.Month(), d.Day(), now.Hour(), now.Minute(), now.Second(), 0, time.Local)
	}
	switch a.Kind {
	case "add_transaction":
		return app.DB.AddTransactionFull(username, a.Amount, a.Category, a.Note, a.Type, "assistant", a.AccountID, atNow(a.Date))
	case "update_transaction":
		t, ok := app.findUserTransaction(username, a.TransactionID)
		if !ok {
			return fmt.Errorf("transaction not found")
		}
		updated, err := app.DB.UpdateTransactionFull(t.ID, username, a.Amount, a.Category, a.Note, a.Type, t.Tags, a.AccountID, atNow(a.Date))
		if err == nil && !updated {
			err = fmt.Errorf("transaction not found")
		}
		return err
	case "delete_transaction":
		deleted, err := app.DB.DeleteTransaction(a.TransactionID, username)
		if err == nil && !deleted {
			err = fmt.Errorf("transaction not found")
		}
		return err
	case "set_budget":
		return app.DB.SetBudget(username, a.Category, a.Amount)
	case "goal_deposit":
		_, err := app.DB.DepositToGoal(a.GoalID, username, a.Amount, "Via Spendly Assistant", false)
		return err
	case "goal_withdraw":
		_, err := app.DB.WithdrawFromGoal(a.GoalID, username, a.Amount, "Via Spendly Assistant", false)
		return err
	case "debt_payment":
		_, err := app.DB.RecordDebtPayment(a.DebtID, username, a.Amount, now, true)
		return err
	case "save_memory":
		_, err := app.DB.AddAssistantMemory(username, a.Note, a.Category)
		return err
	case "delete_memory":
		return app.DB.DeleteAssistantMemory(username, a.MemoryID)
	}
	return fmt.Errorf("unsupported action")
}
