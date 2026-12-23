package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ─── Assistant changes to the rest of the app ───────────────────────────────
//
// Each operation turns the model's arguments into a request to the same API the
// app's own buttons call, plus the text of the confirmation card. The request is
// only sent from HandleAssistantConfirm, so the assistant follows exactly the
// same rules as the pages. Passwords, email, sign-in and account deletion are
// left out on purpose.

// appChange is a checked change, ready to send once the user confirms it.
type appChange struct {
	method, path string
	form         url.Values     // sent as a form when set
	json         map[string]any // sent as JSON when set
	summary      string
	details      []string
	danger       bool
}

type appOp struct {
	toolDef
	build func(*changeBuilder) (*appChange, error)
}

// changeBuilder reads the arguments of one operation against the user's records.
type changeBuilder struct {
	app      *App
	username string
	args     map[string]any
}

func (b *changeBuilder) str(k string) string { return truncateRunes(argStr(b.args, k), 120) }
func (b *changeBuilder) has(k string) bool   { return argStr(b.args, k) != "" }
func (b *changeBuilder) action() string      { return strings.ToLower(b.str("action")) }
func (b *changeBuilder) money(v float64) string {
	return formatMoney(v, b.app.DB.GetCurrency(b.username))
}

// num reads a required positive amount, or returns def when it was not given.
func (b *changeBuilder) num(k string, def float64) (float64, error) {
	if !b.has(k) && def > 0 {
		return def, nil
	}
	if v := argNum(b.args, k); validPositiveMoney(v) {
		return v, nil
	}
	return 0, fmt.Errorf("%s must be a positive number", k)
}

// oneOf reads a choice, or returns def when it was not given.
func (b *changeBuilder) oneOf(k, def string, choices ...string) (string, error) {
	v := strings.ToLower(b.str(k))
	if v == "" && def != "" {
		return def, nil
	}
	for _, c := range choices {
		if v == c {
			return c, nil
		}
	}
	return "", fmt.Errorf("%s must be one of: %s", k, strings.Join(choices, ", "))
}

func (b *changeBuilder) yes(k string, def bool) bool {
	if !b.has(k) {
		return def
	}
	return strings.EqualFold(b.str(k), "true")
}

// day reads a date, or returns def when it was not given. The result is written
// back, so a draft made today still means today when it is confirmed later.
func (b *changeBuilder) day(k, def string) (string, error) {
	v := b.str(k)
	if v == "" {
		v = def
	}
	if v == "" {
		return "", nil
	}
	if _, err := time.Parse("2006-01-02", v); err != nil {
		return "", fmt.Errorf("%s must be a date as YYYY-MM-DD", k)
	}
	b.args[k] = v
	return v, nil
}

func (b *changeBuilder) today() string { return b.app.DB.now(b.username).Format("2006-01-02") }

func (b *changeBuilder) category(k, def, typ string) (string, error) {
	if !b.has(k) {
		return def, nil
	}
	cats, _ := b.app.DB.GetCategories(b.username)
	for _, c := range cats {
		if strings.EqualFold(c.Slug, b.str(k)) || strings.EqualFold(c.Name, b.str(k)) {
			if typ != "" && c.Type != typ {
				return "", fmt.Errorf("%s is an %s category, an %s category is needed", c.Name, c.Type, typ)
			}
			return c.Slug, nil
		}
	}
	return "", fmt.Errorf("unknown category %q", b.str(k))
}

func (b *changeBuilder) wallet(k string) (*Account, error) {
	accounts, _ := b.app.DB.GetAccounts(b.username)
	for i := range accounts {
		if accounts[i].ID == argInt(b.args, k) || (!b.has(k) && accounts[i].IsDefault) {
			return &accounts[i], nil
		}
	}
	return nil, fmt.Errorf("wallet %s not found", b.str(k))
}

// changes lists the fields that differ, for an edit's confirmation card.
type changes []string

func (c *changes) add(label, from, to string) {
	if from != to {
		if from == "" {
			from = "none"
		}
		if to == "" {
			to = "none"
		}
		*c = append(*c, fmt.Sprintf("%s: %s → %s", label, from, to))
	}
}

var errNothingToChange = errors.New("nothing would change")

func dateText(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

func amountText(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func formOf(pairs ...string) url.Values {
	f := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		f.Set(pairs[i], pairs[i+1])
	}
	return f
}

// described is prop without an empty description, to keep requests small.
func described(typ, desc string) map[string]any {
	if desc == "" {
		return map[string]any{"type": typ}
	}
	return prop(typ, desc)
}

func pChoice(desc string, choices ...string) map[string]any {
	p := described("string", desc)
	p["enum"] = choices
	return p
}

func pStr(desc string) map[string]any { return described("string", desc) }
func pNum(desc string) map[string]any { return described("number", desc) }
func pID(desc string) map[string]any  { return described("integer", desc) }

// appOps is keyed by action kind; the tool the model sees is "propose_" + kind.
var appOps = map[string]appOp{}

// assistantCoreTools leaves out the appOps tools. The small backup model gets
// these: its free allowance per minute is too low for the full list.
var assistantCoreTools []toolDef

const assistantCoreNote = "\n\nBACKUP MODE: right now you can only draft changes to transactions, budget limits, goal deposits and withdrawals, debt payments and memories. For any other change, say it isn't available at the moment and name the page where the user can do it."

func init() {
	assistantCoreTools = assistantTools[:len(assistantTools):len(assistantTools)]
	for _, op := range []appOp{
		{toolDef{"goal", "Draft creating, editing or deleting a savings goal. For an edit, send only what changes. Use propose_goal_contribution to move money.",
			obj(map[string]any{"action": pChoice("", "create", "update", "delete"), "goal_id": pID("For update/delete"), "name": pStr(""),
				"target_amount": pNum(""), "target_date": pStr("YYYY-MM-DD, or none to clear it")}, "action")}, buildGoal},
		{toolDef{"debt", "Draft adding, editing or deleting a debt. Use propose_debt_payment for payments.",
			obj(map[string]any{"action": pChoice("", "create", "update", "delete"), "debt_id": pID("For update/delete"), "person": pStr(""),
				"direction": pChoice("i_owe = the user owes; owing_me = the person owes the user", "i_owe", "owing_me"), "amount": pNum("Original amount"),
				"due_date": pStr("YYYY-MM-DD, or none to clear it"), "note": pStr("")}, "action")}, buildDebt},
		{toolDef{"settle_person", "Draft settling all open debts with one person, in both directions.",
			obj(map[string]any{"person": pStr("Name as in get_shared_expenses"), "mode": pChoice("full = everything is paid; offset_only = only cancel out what both owe each other", "full", "offset_only"),
				"record_transaction": prop("boolean", "Also record the money received or paid (default true)"), "wallet_id": pID("Default wallet if omitted")}, "person")}, buildSettle},
		{toolDef{"bill", "Draft adding, editing, paying, pausing, resuming, cancelling or deleting a bill or subscription.",
			obj(map[string]any{"action": pChoice("", "create", "update", "pay", "pause", "resume", "cancel", "delete"), "bill_id": pID("Except for create"), "name": pStr(""),
				"amount": pNum(""), "cycle": pChoice("", "weekly", "monthly", "yearly"), "next_due_date": pDate, "category": pCategory}, "action")}, buildBill},
		{toolDef{"split", "Draft splitting an expense with other people, or deleting a split. Splits equally between the user and the people unless every person has a share; the user then pays the rest.",
			obj(map[string]any{"action": pChoice("", "create", "delete"), "split_id": pID("For delete"), "title": pStr(""), "total": pNum(""),
				"people": map[string]any{"type": "array", "description": "Everyone except the user",
					"items": obj(map[string]any{"name": pStr(""), "share": pNum("Leave out to split equally")}, "name")},
				"paid_by": pStr("Name of who paid; leave out if the user paid"), "category": pCategory, "date": pDate, "note": pStr(""),
				"record_transaction": prop("boolean", "If the user paid, also record it from their wallet (default true)"), "wallet_id": pID("Default wallet if omitted")}, "action")}, buildSplit},
		{toolDef{"category", "Draft creating, renaming or deleting a category.",
			obj(map[string]any{"action": pChoice("", "create", "rename", "delete"), "category": pStr("Existing category, for rename/delete"), "name": pStr("New name"),
				"type": pChoice("For create", "expense", "income"), "move_to": pStr("For delete: category that takes its transactions (default other)")}, "action")}, buildCategory},
		{toolDef{"wallet", "Draft adding, editing or deleting a wallet/account, or making it the default.",
			obj(map[string]any{"action": pChoice("", "create", "update", "make_default", "delete"), "wallet_id": pID("Except for create"), "name": pStr(""),
				"type": pChoice("", walletTypes...), "starting_balance": pNum("Balance before any recorded transaction; can be negative"),
				"move_to_wallet_id": pID("For delete: wallet that takes its records")}, "action")}, buildWallet},
		{toolDef{"transfer", "Draft recording a move of money between two of the user's own wallets.",
			obj(map[string]any{"from_wallet_id": pID(""), "to_wallet_id": pID(""), "amount": pNum(""), "note": pStr(""), "date": pDate}, "from_wallet_id", "to_wallet_id", "amount")}, buildTransfer},
		{toolDef{"recurring_income", "Draft adding, editing, pausing, resuming or deleting a regular income (such as salary) used by the forecast.",
			obj(map[string]any{"action": pChoice("", "create", "update", "pause", "resume", "delete"), "income_id": pID("Except for create"), "name": pStr(""), "amount": pNum(""),
				"frequency": pChoice("", "weekly", "biweekly", "semi_monthly", "monthly"), "next_pay_date": pDate}, "action")}, buildIncome},
		{toolDef{"net_worth_item", "Draft adding, editing or deleting something the user owns (asset) or owes (liability) on the net worth page.",
			obj(map[string]any{"action": pChoice("", "create", "update", "delete"), "item_id": pID("For update/delete"), "name": pStr(""), "type": pChoice("", "asset", "liability"),
				"category": pStr("asset: investment, property, vehicle, crypto, cash_savings, other; liability: loan, mortgage, credit_card, other"),
				"amount":   pNum("Current value"), "institution": pStr(""), "notes": pStr("")}, "action")}, buildNetWorthItem},
		{toolDef{"receipt", "Draft saving a scanned receipt as an expense, or deleting it.",
			obj(map[string]any{"action": pChoice("", "save_as_expense", "delete"), "receipt_id": pID(""), "amount": pNum("Defaults to the receipt total"),
				"category": pCategory, "note": pStr(""), "date": pDate, "wallet_id": pID("Default wallet if omitted")}, "action", "receipt_id")}, buildReceipt},
		{toolDef{"forecast_settings", "Draft changing the forecast's low-balance warning level or daily spending estimate.",
			obj(map[string]any{"safety_buffer": pNum("Warn below this balance"), "daily_spending": pNum("0 = work it out from records")})}, buildForecastSettings},
		{toolDef{"auto_budget", "Draft setting budgets for the main categories with the 50/30/20 rule.",
			obj(map[string]any{"monthly_income": pNum("Leave out to use the recorded income")})}, buildAutoBudget},
		{toolDef{"remove_budget", "Draft removing a category's monthly budget limit.",
			obj(map[string]any{"category": pCategory}, "category")}, buildRemoveBudget},
		{toolDef{"profile", "Draft changing the user's display name or currency symbol. Amounts are not converted.",
			obj(map[string]any{"full_name": pStr(""), "currency": pChoice("", "₦", "$", "€", "£", "¥", "₹", "C$", "A$", "₵", "KSh", "R")})}, buildProfile},
	} {
		appOps[op.Name] = op
		op.toolDef.Name = "propose_" + op.Name
		assistantTools = append(assistantTools, op.toolDef)
	}
}

var walletTypes = []string{"bank", "mobile_money", "cash", "savings", "credit", "other"}

func errAction(b *changeBuilder) error { return fmt.Errorf("unsupported action %q", b.action()) }

func buildGoal(b *changeBuilder) (*appChange, error) {
	if b.action() == "create" {
		name := b.str("name")
		if name == "" {
			return nil, errors.New("the goal needs a name")
		}
		target, err := b.num("target_amount", 0)
		if err != nil {
			return nil, err
		}
		date := ""
		if !strings.EqualFold(b.str("target_date"), "none") {
			if date, err = b.day("target_date", ""); err != nil {
				return nil, err
			}
		}
		c := &appChange{method: "POST", path: "/api/goals", form: formOf("name", name, "target_amount", amountText(target), "target_date", date),
			summary: fmt.Sprintf("Create savings goal %q", name), details: []string{"Target: " + b.money(target)}}
		if date != "" {
			c.details = append(c.details, "Target date: "+date)
		}
		return c, nil
	}
	g, _, err := b.app.DB.GetGoalByID(argInt(b.args, "goal_id"), b.username)
	if err != nil || g == nil {
		return nil, errors.New("goal not found")
	}
	path := fmt.Sprintf("/api/goals/%d", g.ID)
	switch b.action() {
	case "delete":
		c := &appChange{method: "DELETE", path: path, danger: true, summary: fmt.Sprintf("Delete savings goal %q", g.Name)}
		if g.SavedAmount > 0 {
			c.details = append(c.details, "Saved so far: "+b.money(g.SavedAmount)+". Money that came from your wallets goes back to them.")
		}
		c.details = append(c.details, "This can't be undone.")
		return c, nil
	case "update":
		var ch changes
		name := g.Name
		if b.has("name") {
			name = b.str("name")
		}
		target, err := b.num("target_amount", g.TargetAmount)
		if err != nil {
			return nil, err
		}
		date := ""
		if !strings.EqualFold(b.str("target_date"), "none") {
			if date, err = b.day("target_date", dateText(g.TargetDate)); err != nil {
				return nil, err
			}
		}
		ch.add("Name", g.Name, name)
		ch.add("Target", b.money(g.TargetAmount), b.money(target))
		ch.add("Target date", dateText(g.TargetDate), date)
		if len(ch) == 0 {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Edit savings goal %q", g.Name), details: ch,
			form: formOf("name", name, "target_amount", amountText(target), "target_date", date, "emoji", g.Emoji, "color", g.Color, "category", g.Category, "status", g.Status)}, nil
	}
	return nil, errAction(b)
}

func directionText(direction, person string) string {
	if direction == "i_owe" {
		return "You owe " + person
	}
	return person + " owes you"
}

func buildDebt(b *changeBuilder) (*appChange, error) {
	if b.action() == "create" {
		person := b.str("person")
		if person == "" {
			return nil, errors.New("the person's name is needed")
		}
		direction, err := b.oneOf("direction", "", "i_owe", "owing_me")
		if err != nil {
			return nil, err
		}
		amount, err := b.num("amount", 0)
		if err != nil {
			return nil, err
		}
		due := ""
		if !strings.EqualFold(b.str("due_date"), "none") {
			if due, err = b.day("due_date", ""); err != nil {
				return nil, err
			}
		}
		c := &appChange{method: "POST", path: "/api/debts", summary: fmt.Sprintf("Add debt: %s %s", directionText(direction, person), b.money(amount)),
			form: formOf("person_name", person, "type", direction, "amount", amountText(amount), "due_date", due, "note", b.str("note"))}
		if due != "" {
			c.details = append(c.details, "Due: "+due)
		}
		if b.has("note") {
			c.details = append(c.details, "Note: "+b.str("note"))
		}
		c.details = append(c.details, "Your wallet balance doesn't change.")
		return c, nil
	}
	d, err := b.app.DB.GetDebtByID(argInt(b.args, "debt_id"), b.username)
	if err != nil || d == nil {
		return nil, errors.New("debt not found")
	}
	path, label := fmt.Sprintf("/api/debts/%d", d.ID), fmt.Sprintf("%s %s", directionText(d.Type, d.PersonName), b.money(d.Amount))
	switch b.action() {
	case "delete":
		return &appChange{method: "DELETE", path: path, danger: true, summary: "Delete debt: " + label,
			details: []string{"Remaining: " + b.money(d.Remaining), "This can't be undone."}}, nil
	case "update":
		person, note := d.PersonName, d.Note
		if b.has("person") {
			person = b.str("person")
		}
		if b.has("note") {
			note = b.str("note")
		}
		direction, err := b.oneOf("direction", d.Type, "i_owe", "owing_me")
		if err != nil {
			return nil, err
		}
		amount, err := b.num("amount", d.Amount)
		if err != nil {
			return nil, err
		}
		if amount < d.AmountPaid-0.005 {
			return nil, fmt.Errorf("%s has already been paid, so the amount can't be less", b.money(d.AmountPaid))
		}
		due := ""
		if !strings.EqualFold(b.str("due_date"), "none") {
			if due, err = b.day("due_date", dateText(d.DueDate)); err != nil {
				return nil, err
			}
		}
		var ch changes
		ch.add("Person", d.PersonName, person)
		ch.add("Direction", directionText(d.Type, d.PersonName), directionText(direction, d.PersonName))
		ch.add("Amount", b.money(d.Amount), b.money(amount))
		ch.add("Due", dateText(d.DueDate), due)
		ch.add("Note", d.Note, note)
		if len(ch) == 0 {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: "Edit debt: " + label, details: ch,
			form: formOf("person_name", person, "type", direction, "amount", amountText(amount), "due_date", due, "note", note)}, nil
	}
	return nil, errAction(b)
}

func buildSettle(b *changeBuilder) (*appChange, error) {
	overview, err := b.app.DB.GetSettlementOverview(b.username)
	if err != nil {
		return nil, err
	}
	mode, err := b.oneOf("mode", "full", "full", "offset_only")
	if err != nil {
		return nil, err
	}
	for _, p := range overview.Contacts {
		if !strings.EqualFold(strings.TrimSpace(p.ContactName), b.str("person")) {
			continue
		}
		c := &appChange{method: "POST", path: "/api/settlements/settle", danger: true,
			details: []string{fmt.Sprintf("%s owes you: %s", p.ContactName, b.money(p.TheyOweYou)), fmt.Sprintf("You owe %s: %s", p.ContactName, b.money(p.YouOweThem))}}
		body := map[string]any{"contact_name": p.ContactName, "mode": mode, "log_transaction": false}
		if mode == "offset_only" {
			offset := math.Min(p.TheyOweYou, p.YouOweThem)
			if offset <= 0.005 {
				return nil, fmt.Errorf("debts with %s only go one way, so there is nothing to cancel out", p.ContactName)
			}
			c.summary = fmt.Sprintf("Cancel out %s that you and %s owe each other", b.money(offset), p.ContactName)
		} else {
			if p.TheyOweYou <= 0.005 && p.YouOweThem <= 0.005 {
				return nil, fmt.Errorf("there are no open debts with %s", p.ContactName)
			}
			c.summary = "Settle everything with " + p.ContactName
			if math.Abs(p.NetAmount) > 0.005 && b.yes("record_transaction", true) {
				w, err := b.wallet("wallet_id")
				if err != nil {
					return nil, err
				}
				verb := "received into"
				if p.NetAmount < 0 {
					verb = "paid from"
				}
				body["log_transaction"], body["account_id"] = true, w.ID
				c.details = append(c.details, fmt.Sprintf("Records %s %s %s", b.money(math.Abs(p.NetAmount)), verb, w.Name))
			} else {
				c.details = append(c.details, "Your wallet balance doesn't change.")
			}
		}
		c.json = body
		return c, nil
	}
	return nil, fmt.Errorf("no open debts with %q", b.str("person"))
}

func buildBill(b *changeBuilder) (*appChange, error) {
	if b.action() == "create" {
		name := b.str("name")
		if name == "" {
			return nil, errors.New("the bill needs a name")
		}
		amount, err := b.num("amount", 0)
		if err != nil {
			return nil, err
		}
		cycle, err := b.oneOf("cycle", "monthly", "weekly", "monthly", "yearly")
		if err != nil {
			return nil, err
		}
		due, err := b.day("next_due_date", b.today())
		if err != nil {
			return nil, err
		}
		cat, err := b.category("category", "bills", "expense")
		if err != nil {
			return nil, err
		}
		return &appChange{method: "POST", path: "/api/subscriptions", summary: fmt.Sprintf("Add %s bill %q of %s", cycle, name, b.money(amount)),
			details: []string{"Next due: " + due, "Category: " + cat},
			form:    formOf("name", name, "amount", amountText(amount), "billing_cycle", cycle, "next_due_date", due, "category", cat)}, nil
	}
	subs, _ := b.app.DB.GetSubscriptions(b.username)
	var sub *Subscription
	for i := range subs {
		if subs[i].ID == argInt(b.args, "bill_id") {
			sub = &subs[i]
		}
	}
	if sub == nil {
		return nil, errors.New("bill not found")
	}
	path, due := fmt.Sprintf("/api/subscriptions/%d", sub.ID), sub.NextDueDate.Format("2006-01-02")
	update := func(name string, amount float64, cycle, due, cat, status string) url.Values {
		return formOf("name", name, "amount", amountText(amount), "billing_cycle", cycle, "next_due_date", due, "category", cat, "status", status)
	}
	setStatus := func(verb, status string) (*appChange, error) {
		if sub.Status == status {
			return nil, fmt.Errorf("%s is already %s", sub.Name, status)
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("%s bill %q", verb, sub.Name), danger: status == "cancelled",
			details: []string{fmt.Sprintf("%s, %s", b.money(sub.Amount), sub.BillingCycle), fmt.Sprintf("Status: %s → %s", sub.Status, status)},
			form:    update(sub.Name, sub.Amount, sub.BillingCycle, due, sub.Category, status)}, nil
	}
	switch b.action() {
	case "pause":
		return setStatus("Pause", "paused")
	case "resume":
		return setStatus("Resume", "active")
	case "cancel":
		c, err := setStatus("Cancel", "cancelled")
		if c != nil {
			c.details = append(c.details, "It leaves your bills list. Past payments stay in your transactions.", "This only changes Spendly. Cancel with the company too.")
		}
		return c, err
	case "pay":
		if sub.Status != "active" {
			return nil, fmt.Errorf("%s is %s and can't be paid", sub.Name, sub.Status)
		}
		return &appChange{method: "POST", path: path + "/pay", summary: fmt.Sprintf("Mark %q as paid: %s", sub.Name, b.money(sub.Amount)),
			details: []string{"Due: " + due, "Records the expense and moves the due date on. No real money is sent."}}, nil
	case "delete":
		return &appChange{method: "DELETE", path: path, danger: true, summary: fmt.Sprintf("Delete bill %q", sub.Name),
			details: []string{fmt.Sprintf("%s, %s", b.money(sub.Amount), sub.BillingCycle), "Past payments stay in your transactions.", "This can't be undone."}}, nil
	case "update":
		name := sub.Name
		if b.has("name") {
			name = b.str("name")
		}
		amount, err := b.num("amount", sub.Amount)
		if err != nil {
			return nil, err
		}
		cycle, err := b.oneOf("cycle", sub.BillingCycle, "weekly", "monthly", "yearly")
		if err != nil {
			return nil, err
		}
		next, err := b.day("next_due_date", due)
		if err != nil {
			return nil, err
		}
		cat, err := b.category("category", sub.Category, "expense")
		if err != nil {
			return nil, err
		}
		var ch changes
		ch.add("Name", sub.Name, name)
		ch.add("Amount", b.money(sub.Amount), b.money(amount))
		ch.add("Repeats", sub.BillingCycle, cycle)
		ch.add("Next due", due, next)
		ch.add("Category", sub.Category, cat)
		if len(ch) == 0 {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Edit bill %q", sub.Name), details: ch,
			form: update(name, amount, cycle, next, cat, sub.Status)}, nil
	}
	return nil, errAction(b)
}

func buildSplit(b *changeBuilder) (*appChange, error) {
	if b.action() == "delete" {
		s, err := b.app.DB.GetSplitByID(argInt(b.args, "split_id"), b.username)
		if err != nil || s == nil {
			return nil, errors.New("split not found")
		}
		return &appChange{method: "DELETE", path: fmt.Sprintf("/api/splits/%d", s.ID), danger: true,
			summary: fmt.Sprintf("Delete split %q of %s", s.Title, b.money(s.TotalAmount)),
			details: []string{"The debts it created are deleted too.", "Transactions already recorded stay.", "This can't be undone."}}, nil
	}
	if b.action() != "create" {
		return nil, errAction(b)
	}
	title := b.str("title")
	if title == "" {
		return nil, errors.New("the split needs a title")
	}
	total, err := b.num("total", 0)
	if err != nil {
		return nil, err
	}
	people, _ := b.args["people"].([]any)
	if len(people) == 0 || len(people) > 30 {
		return nil, errors.New("name between 1 and 30 other people")
	}
	names, shares, seen, given := []string{}, []float64{}, map[string]bool{"you": true}, 0
	for _, p := range people {
		m, _ := p.(map[string]any)
		name := truncateRunes(argStr(m, "name"), 60)
		if name == "" || seen[strings.ToLower(name)] || strings.EqualFold(name, b.username) {
			return nil, errors.New("each other person needs a different name; leave the user out")
		}
		seen[strings.ToLower(name)] = true
		share := argNum(m, "share")
		if argStr(m, "share") != "" {
			if !validPositiveMoney(share) {
				return nil, fmt.Errorf("%s's share must be a positive number", name)
			}
			given++
		}
		names, shares = append(names, name), append(shares, share)
	}
	splitType, mine := "exact", total
	switch given {
	case 0:
		// Work in whole cents so the shares always add up to the total.
		splitType = "equal"
		cents, heads := int64(math.Round(total*100)), int64(len(names)+1)
		for i := range shares {
			shares[i] = float64(cents/heads) / 100
		}
		mine = float64(cents-cents/heads*int64(len(names))) / 100
	case len(names):
		for _, s := range shares {
			mine -= s
		}
		mine = math.Round(mine*100) / 100
		if mine < 0 {
			return nil, errors.New("the shares add up to more than the total")
		}
	default:
		return nil, errors.New("give every person a share, or nobody for an equal split")
	}
	payer := "You"
	if b.has("paid_by") && !strings.EqualFold(b.str("paid_by"), "you") && !strings.EqualFold(b.str("paid_by"), b.username) {
		payer = ""
		for _, n := range names {
			if strings.EqualFold(n, b.str("paid_by")) {
				payer = n
			}
		}
		if payer == "" {
			return nil, errors.New("whoever paid must be one of the people")
		}
		if mine <= 0 {
			return nil, errors.New("someone else paid and the user has no share, so there is nothing to record")
		}
	}
	cat, err := b.category("category", "food", "expense")
	if err != nil {
		return nil, err
	}
	date, err := b.day("date", b.today())
	if err != nil {
		return nil, err
	}
	c := &appChange{method: "POST", path: "/api/splits", summary: fmt.Sprintf("Split %q of %s", title, b.money(total)),
		details: []string{"Paid by: " + payer, "Your share: " + b.money(mine)}}
	parts := []map[string]any{{"name": "You", "share_amount": mine, "is_user": true}}
	for i, n := range names {
		parts = append(parts, map[string]any{"name": n, "share_amount": shares[i], "is_user": false})
		c.details = append(c.details, fmt.Sprintf("%s's share: %s", n, b.money(shares[i])))
	}
	c.details = append(c.details, "Category: "+cat, "Date: "+date)
	c.json = map[string]any{"title": title, "total_amount": total, "payer_name": payer, "payer_is_user": payer == "You", "category": cat,
		"date": date, "split_type": splitType, "note": b.str("note"), "participants": parts, "log_transaction": false}
	if payer == "You" && b.yes("record_transaction", true) {
		w, err := b.wallet("wallet_id")
		if err != nil {
			return nil, err
		}
		c.json["log_transaction"], c.json["account_id"] = true, w.ID
		c.details = append(c.details, fmt.Sprintf("Records %s leaving %s", b.money(total), w.Name))
	} else {
		c.details = append(c.details, "Your wallet balance doesn't change.")
	}
	return c, nil
}

func buildCategory(b *changeBuilder) (*appChange, error) {
	if b.action() == "create" {
		name := truncateRunes(b.str("name"), 40)
		if name == "" {
			return nil, errors.New("the category needs a name")
		}
		typ, err := b.oneOf("type", "expense", "expense", "income")
		if err != nil {
			return nil, err
		}
		return &appChange{method: "POST", path: "/api/categories", summary: fmt.Sprintf("Create %s category %q", typ, name), form: formOf("name", name, "type", typ)}, nil
	}
	if !b.has("category") {
		return nil, errors.New("say which category")
	}
	slug, err := b.category("category", "", "")
	if err != nil {
		return nil, err
	}
	var cat Category
	cats, _ := b.app.DB.GetCategories(b.username)
	for _, c := range cats {
		if c.Slug == slug {
			cat = c
		}
	}
	path := fmt.Sprintf("/api/categories/%d", cat.ID)
	switch b.action() {
	case "rename":
		name := truncateRunes(b.str("name"), 40)
		if name == "" || name == cat.Name {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Rename category %q to %q", cat.Name, name),
			form: formOf("name", name, "emoji", cat.Emoji, "color", cat.Color)}, nil
	case "delete":
		if slug == "other" {
			return nil, errors.New("the Other category is needed and can't be deleted")
		}
		to, err := b.category("move_to", "other", cat.Type)
		if err != nil {
			return nil, err
		}
		if to == slug {
			return nil, errors.New("its transactions must move to a different category")
		}
		return &appChange{method: "DELETE", path: path + "?reassign_to=" + url.QueryEscape(to), danger: true, summary: fmt.Sprintf("Delete category %q", cat.Name),
			details: []string{"Its transactions move to: " + to, "This can't be undone."}}, nil
	}
	return nil, errAction(b)
}

func buildWallet(b *changeBuilder) (*appChange, error) {
	start := argNum(b.args, "starting_balance")
	if !validMoney(start) {
		return nil, errors.New("invalid starting balance")
	}
	if b.action() == "create" {
		name := truncateRunes(b.str("name"), 60)
		if name == "" {
			return nil, errors.New("the wallet needs a name")
		}
		typ, err := b.oneOf("type", "bank", walletTypes...)
		if err != nil {
			return nil, err
		}
		return &appChange{method: "POST", path: "/api/accounts", summary: fmt.Sprintf("Add wallet %q", name),
			details: []string{"Type: " + typ, "Starting balance: " + b.money(start)},
			form:    formOf("name", name, "type", typ, "initial_balance", amountText(start), "currency", b.app.DB.GetCurrency(b.username))}, nil
	}
	if !b.has("wallet_id") {
		return nil, errors.New("say which wallet")
	}
	w, err := b.wallet("wallet_id")
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/accounts/%d", w.ID)
	update := func(name, typ string, start float64, isDefault bool) url.Values {
		return formOf("name", name, "type", typ, "initial_balance", amountText(start), "currency", w.Currency, "color", w.Color, "icon", w.Icon,
			"is_default", strconv.FormatBool(isDefault))
	}
	switch b.action() {
	case "make_default":
		if w.IsDefault {
			return nil, fmt.Errorf("%s is already the default wallet", w.Name)
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Make %q the default wallet", w.Name), form: update(w.Name, w.Type, w.InitialBalance, true)}, nil
	case "update":
		name := w.Name
		if b.has("name") {
			name = truncateRunes(b.str("name"), 60)
		}
		typ := w.Type
		if b.has("type") {
			if typ, err = b.oneOf("type", "", walletTypes...); err != nil {
				return nil, err
			}
		}
		if !b.has("starting_balance") {
			start = w.InitialBalance
		}
		var ch changes
		ch.add("Name", w.Name, name)
		ch.add("Type", w.Type, typ)
		ch.add("Starting balance", b.money(w.InitialBalance), b.money(start))
		if start != w.InitialBalance {
			ch.add("Balance now", b.money(w.CurrentBalance), b.money(w.CurrentBalance-w.InitialBalance+start))
		}
		if len(ch) == 0 {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Edit wallet %q", w.Name), details: ch, form: update(name, typ, start, w.IsDefault)}, nil
	case "delete":
		accounts, _ := b.app.DB.GetAccounts(b.username)
		var to *Account
		for i := range accounts {
			a := &accounts[i]
			if a.ID == w.ID {
				continue
			}
			if b.has("move_to_wallet_id") {
				if a.ID == argInt(b.args, "move_to_wallet_id") {
					to = a
				}
			} else if to == nil || a.IsDefault {
				to = a
			}
		}
		if to == nil {
			return nil, errors.New("another wallet is needed to take this one's records")
		}
		return &appChange{method: "DELETE", path: fmt.Sprintf("%s?reassign_to=%d", path, to.ID), danger: true, summary: fmt.Sprintf("Delete wallet %q", w.Name),
			details: []string{fmt.Sprintf("Its balance (%s) and transactions move to %s", b.money(w.CurrentBalance), to.Name), "This can't be undone."}}, nil
	}
	return nil, errAction(b)
}

func buildTransfer(b *changeBuilder) (*appChange, error) {
	if !b.has("from_wallet_id") || !b.has("to_wallet_id") {
		return nil, errors.New("both wallets are needed")
	}
	from, err := b.wallet("from_wallet_id")
	if err != nil {
		return nil, err
	}
	to, err := b.wallet("to_wallet_id")
	if err != nil {
		return nil, err
	}
	if from.ID == to.ID {
		return nil, errors.New("the two wallets must be different")
	}
	amount, err := b.num("amount", 0)
	if err != nil {
		return nil, err
	}
	date, err := b.day("date", b.today())
	if err != nil {
		return nil, err
	}
	return &appChange{method: "POST", path: "/api/accounts/transfer", summary: fmt.Sprintf("Record %s moved from %s to %s", b.money(amount), from.Name, to.Name),
		details: []string{"Date: " + date, "Updates your Spendly records only. No real money is sent."},
		form: formOf("from_account_id", strconv.Itoa(from.ID), "to_account_id", strconv.Itoa(to.ID), "amount", amountText(amount),
			"note", b.str("note"), "date", date)}, nil
}

func buildIncome(b *changeBuilder) (*appChange, error) {
	freqs := []string{"weekly", "biweekly", "semi_monthly", "monthly"}
	body := func(name string, amount float64, freq, next, cat, status string) map[string]any {
		return map[string]any{"name": name, "amount": amount, "frequency": freq, "next_pay_date": next, "category": cat, "status": status}
	}
	if b.action() == "create" {
		name := b.str("name")
		if name == "" {
			return nil, errors.New("the income needs a name")
		}
		amount, err := b.num("amount", 0)
		if err != nil {
			return nil, err
		}
		freq, err := b.oneOf("frequency", "monthly", freqs...)
		if err != nil {
			return nil, err
		}
		next, err := b.day("next_pay_date", b.today())
		if err != nil {
			return nil, err
		}
		return &appChange{method: "POST", path: "/api/forecast/incomes", summary: fmt.Sprintf("Add regular income %q of %s", name, b.money(amount)),
			details: []string{"How often: " + freq, "Next pay date: " + next, "Used for the forecast only. It isn't added to your balance."},
			json:    body(name, amount, freq, next, "salary", "active")}, nil
	}
	incomes, _ := b.app.DB.GetRecurringIncomes(b.username)
	var in *RecurringIncome
	for i := range incomes {
		if incomes[i].ID == argInt(b.args, "income_id") {
			in = &incomes[i]
		}
	}
	if in == nil {
		return nil, errors.New("regular income not found")
	}
	path, next := fmt.Sprintf("/api/forecast/incomes/%d", in.ID), in.NextPayDate.Format("2006-01-02")
	switch b.action() {
	case "pause", "resume":
		status, verb := "paused", "Pause"
		if b.action() == "resume" {
			status, verb = "active", "Resume"
		}
		if in.Status == status {
			return nil, fmt.Errorf("%s is already %s", in.Name, status)
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("%s regular income %q", verb, in.Name),
			json: body(in.Name, in.Amount, in.Frequency, next, in.Category, status)}, nil
	case "delete":
		return &appChange{method: "DELETE", path: path, danger: true, summary: fmt.Sprintf("Delete regular income %q", in.Name),
			details: []string{fmt.Sprintf("%s, %s", b.money(in.Amount), in.Frequency), "This can't be undone."}}, nil
	case "update":
		name := in.Name
		if b.has("name") {
			name = b.str("name")
		}
		amount, err := b.num("amount", in.Amount)
		if err != nil {
			return nil, err
		}
		freq, err := b.oneOf("frequency", in.Frequency, freqs...)
		if err != nil {
			return nil, err
		}
		pay, err := b.day("next_pay_date", next)
		if err != nil {
			return nil, err
		}
		var ch changes
		ch.add("Name", in.Name, name)
		ch.add("Amount", b.money(in.Amount), b.money(amount))
		ch.add("How often", in.Frequency, freq)
		ch.add("Next pay date", next, pay)
		if len(ch) == 0 {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Edit regular income %q", in.Name), details: ch,
			json: body(name, amount, freq, pay, in.Category, in.Status)}, nil
	}
	return nil, errAction(b)
}

func buildNetWorthItem(b *changeBuilder) (*appChange, error) {
	categories := func(typ string) []string {
		if typ == "liability" {
			return []string{"loan", "mortgage", "credit_card", "other"}
		}
		return []string{"investment", "property", "vehicle", "crypto", "cash_savings", "other"}
	}
	if b.action() == "create" {
		name := b.str("name")
		if name == "" {
			return nil, errors.New("the item needs a name")
		}
		typ, err := b.oneOf("type", "", "asset", "liability")
		if err != nil {
			return nil, err
		}
		cat, err := b.oneOf("category", "other", categories(typ)...)
		if err != nil {
			return nil, err
		}
		amount, err := b.num("amount", 0)
		if err != nil {
			return nil, err
		}
		return &appChange{method: "POST", path: "/api/net-worth/items", summary: fmt.Sprintf("Add %s %q worth %s", typ, name, b.money(amount)), details: []string{"Category: " + cat},
			json: map[string]any{"name": name, "type": typ, "category": cat, "amount": amount, "institution": b.str("institution"), "notes": b.str("notes")}}, nil
	}
	items, _ := b.app.DB.GetCustomAssetLiabilities(b.username)
	var it *CustomAssetLiability
	for i := range items {
		if items[i].ID == argInt(b.args, "item_id") {
			it = &items[i]
		}
	}
	if it == nil {
		return nil, errors.New("net worth item not found; wallets, goals, debts and bills are edited on their own")
	}
	path := fmt.Sprintf("/api/net-worth/items/%d", it.ID)
	switch b.action() {
	case "delete":
		return &appChange{method: "DELETE", path: path, danger: true, summary: fmt.Sprintf("Delete %s %q", it.Type, it.Name),
			details: []string{"Value: " + b.money(it.Amount), "This can't be undone."}}, nil
	case "update":
		text := func(k, now string) string {
			if b.has(k) {
				return b.str(k)
			}
			return now
		}
		typ, err := b.oneOf("type", it.Type, "asset", "liability")
		if err != nil {
			return nil, err
		}
		cat := it.Category
		if b.has("category") {
			if cat, err = b.oneOf("category", "", categories(typ)...); err != nil {
				return nil, err
			}
		} else if typ != it.Type {
			cat = "other"
		}
		amount, err := b.num("amount", it.Amount)
		if err != nil {
			return nil, err
		}
		name, inst, notes := text("name", it.Name), text("institution", it.Institution), text("notes", it.Notes)
		var ch changes
		ch.add("Name", it.Name, name)
		ch.add("Type", it.Type, typ)
		ch.add("Category", it.Category, cat)
		ch.add("Value", b.money(it.Amount), b.money(amount))
		ch.add("Institution", it.Institution, inst)
		ch.add("Notes", it.Notes, notes)
		if len(ch) == 0 {
			return nil, errNothingToChange
		}
		return &appChange{method: "PUT", path: path, summary: fmt.Sprintf("Edit %s %q", it.Type, it.Name), details: ch,
			json: map[string]any{"name": name, "type": typ, "category": cat, "amount": amount, "institution": inst, "notes": notes}}, nil
	}
	return nil, errAction(b)
}

func buildReceipt(b *changeBuilder) (*appChange, error) {
	r, err := b.app.DB.GetReceiptByID(argInt(b.args, "receipt_id"), b.username)
	if err != nil || r == nil {
		return nil, errors.New("receipt not found")
	}
	shop := r.Merchant
	if shop == "" {
		shop = "Receipt"
	}
	path := fmt.Sprintf("/api/receipts/%d", r.ID)
	switch b.action() {
	case "delete":
		c := &appChange{method: "DELETE", path: path, danger: true, summary: fmt.Sprintf("Delete receipt from %s (%s)", shop, b.money(r.TotalAmount)), details: []string{"This can't be undone."}}
		if r.TransactionID != 0 {
			c.details = append([]string{"The expense saved from it stays."}, c.details...)
		}
		return c, nil
	case "save_as_expense":
		if r.TransactionID != 0 {
			return nil, errors.New("this receipt is already saved as an expense")
		}
		amount, err := b.num("amount", r.TotalAmount)
		if err != nil {
			return nil, err
		}
		def, known := b.app.validCategory(b.username, r.SuggestedCategory)
		if !known {
			def = "other"
		}
		cat, err := b.category("category", def, "expense")
		if err != nil {
			return nil, err
		}
		day := b.today()
		if d := dateText(r.ReceiptDate); d != "" {
			day = d
		}
		if day, err = b.day("date", day); err != nil {
			return nil, err
		}
		w, err := b.wallet("wallet_id")
		if err != nil {
			return nil, err
		}
		note := shop
		if b.has("note") {
			note = b.str("note")
		}
		return &appChange{method: "POST", path: path + "/convert", summary: fmt.Sprintf("Save receipt from %s as an expense of %s", shop, b.money(amount)),
			details: []string{"Category: " + cat, "Note: " + note, "Date: " + day, "Wallet: " + w.Name},
			json:    map[string]any{"amount": amount, "category": cat, "note": note, "txn_type": "expense", "account_id": w.ID, "date": day}}, nil
	}
	return nil, errAction(b)
}

func buildForecastSettings(b *changeBuilder) (*appChange, error) {
	now, err := b.app.DB.GetCashFlowSettings(b.username)
	if err != nil {
		return nil, err
	}
	buffer, err := b.num("safety_buffer", now.SafetyBuffer)
	if err != nil {
		return nil, err
	}
	daily := now.DiscretionaryDailyBurn
	if b.has("daily_spending") {
		if daily = argNum(b.args, "daily_spending"); !validMoney(daily) || daily < 0 {
			return nil, errors.New("daily_spending can't be negative")
		}
	}
	text := func(v float64) string {
		if v == 0 {
			return "worked out from your records"
		}
		return b.money(v)
	}
	var ch changes
	ch.add("Warn me below", b.money(now.SafetyBuffer), b.money(buffer))
	ch.add("Daily spending", text(now.DiscretionaryDailyBurn), text(daily))
	if len(ch) == 0 {
		return nil, errNothingToChange
	}
	return &appChange{method: "POST", path: "/api/forecast/settings", summary: "Change forecast settings", details: ch,
		json: map[string]any{"safety_buffer": buffer, "discretionary_daily_burn": daily}}, nil
}

func buildAutoBudget(b *changeBuilder) (*appChange, error) {
	income, from := 0.0, "your recorded income"
	if b.has("monthly_income") {
		v, err := b.num("monthly_income", 0)
		if err != nil {
			return nil, err
		}
		income, from = v, "the income you gave"
	} else if rep, err := b.app.DB.GetSmartBudgetReport(b.username); err == nil {
		income = rep.MonthlyIncome
	}
	if !validPositiveMoney(income) {
		return nil, errors.New("no income is recorded this month; ask the user for their monthly income")
	}
	return &appChange{method: "POST", path: "/api/budgets/auto-503020", danger: true, summary: "Set budgets with the 50/30/20 rule",
		details: []string{fmt.Sprintf("Monthly income: %s (%s)", b.money(income), from), "50% needs, 30% wants, 20% savings",
			"Replaces your limits for food, housing, transport, bills, shopping, entertainment, personal and savings."},
		form: formOf("base_income", amountText(income))}, nil
}

func buildRemoveBudget(b *changeBuilder) (*appChange, error) {
	limits, err := b.app.DB.GetBudgets(b.username)
	if err != nil {
		return nil, err
	}
	for cat, limit := range limits {
		if strings.EqualFold(cat, b.str("category")) {
			return &appChange{method: "POST", path: "/api/budgets", danger: true, summary: fmt.Sprintf("Remove the %s budget", cat),
				details: []string{"Current limit: " + b.money(limit)}, form: formOf("category", cat, "limit", "0")}, nil
		}
	}
	return nil, fmt.Errorf("there is no budget for %q", b.str("category"))
}

func buildProfile(b *changeBuilder) (*appChange, error) {
	p, err := b.app.DB.GetProfile(b.username)
	if err != nil || p == nil {
		return nil, errors.New("profile not found")
	}
	name, curr := p.FullName, b.app.DB.GetCurrency(b.username)
	was := curr
	if b.has("full_name") {
		name = truncateRunes(b.str("full_name"), 60)
	}
	if b.has("currency") {
		if curr = b.str("currency"); !validCurrency(curr) {
			return nil, errUnknownCurrency
		}
	}
	var ch changes
	ch.add("Name", p.FullName, name)
	ch.add("Currency", was, curr)
	if len(ch) == 0 {
		return nil, errNothingToChange
	}
	if curr != was {
		ch = append(ch, "Only the symbol changes. Amounts are not converted.")
	}
	// The API replaces the whole profile, so the email is sent back unchanged.
	return &appChange{method: "POST", path: "/api/profile", summary: "Update your profile", details: ch,
		form: formOf("full_name", name, "email", p.Email, "currency", curr)}, nil
}

// buildAppChange checks one of the appOps against the user's records and fills
// in the confirmation card. known is false for any other kind of action.
func (app *App) buildAppChange(username string, a *AssistantAction) (out *AssistantAction, c *appChange, known bool, err error) {
	op, known := appOps[a.Kind]
	if !known {
		return nil, nil, false, nil
	}
	args := map[string]any{}
	for k := range op.Params["properties"].(map[string]any) {
		if v, ok := a.Fields[k]; ok && v != nil {
			args[k] = v
		}
	}
	c, err = op.build(&changeBuilder{app: app, username: username, args: args})
	if err != nil {
		return nil, nil, true, err
	}
	return &AssistantAction{Kind: a.Kind, Fields: args, Summary: c.summary, Details: c.details, Danger: c.danger}, c, true, nil
}

var errDraftOutdated = errors.New("your records changed after this was drafted, please ask me again")

// sameDraft reports whether the card the user approved still describes what
// would happen now.
func sameDraft(shown, now *AssistantAction) bool {
	return shown.Summary == now.Summary && (len(shown.Details) == 0 && len(now.Details) == 0 || reflect.DeepEqual(shown.Details, now.Details))
}

// sendAppChange performs a confirmed change through the app's own API, as the
// signed-in user who confirmed it.
func (app *App) sendAppChange(r *http.Request, c *appChange) (status int, message string) {
	var body io.Reader = http.NoBody
	contentType := ""
	if c.json != nil {
		b, err := json.Marshal(c.json)
		if err != nil {
			return http.StatusInternalServerError, "the change could not be completed"
		}
		body, contentType = strings.NewReader(string(b)), "application/json"
	} else if c.form != nil {
		body, contentType = strings.NewReader(c.form.Encode()), "application/x-www-form-urlencoded"
	}
	req, err := http.NewRequestWithContext(r.Context(), c.method, c.path, body)
	if err != nil {
		return http.StatusInternalServerError, "the change could not be completed"
	}
	req.Header = r.Header.Clone() // the session travels in these
	req.Header.Del("Content-Length")
	req.Header.Set("Content-Type", contentType)
	req.RemoteAddr, req.Host = r.RemoteAddr, r.Host

	res := newCaptured()
	res.serve(app.Mux.ServeHTTP, req)
	if res.status < 400 {
		return http.StatusOK, ""
	}
	log.Printf("[Assistant] %s %s answered %d", c.method, strings.SplitN(c.path, "?", 2)[0], res.status)
	var answer struct {
		Error string `json:"error"`
	}
	if res.status >= 500 || json.Unmarshal(res.body.Bytes(), &answer) != nil || answer.Error == "" {
		return res.status, "the change could not be completed"
	}
	return res.status, answer.Error
}

// ─── Reading the rest of the app ────────────────────────────────────────────

func (s *assistantSession) categories() any {
	cats, _ := s.app.DB.GetCategories(s.username)
	out := make([]map[string]any, 0, len(cats))
	for _, c := range cats {
		out = append(out, map[string]any{"slug": c.Slug, "name": c.Name, "type": c.Type, "transactions": c.TxCount})
	}
	return map[string]any{"categories": out}
}

func (s *assistantSession) sharedExpenses() any {
	overview, err := s.app.DB.GetSettlementOverview(s.username)
	if err != nil {
		return map[string]any{"error": "could not read shared expenses"}
	}
	people := []map[string]any{}
	for _, c := range overview.Contacts {
		people = append(people, map[string]any{"person": c.ContactName, "owes_user": s.money(c.TheyOweYou), "user_owes": s.money(c.YouOweThem), "net": s.money(c.NetAmount)})
	}
	splits, _ := s.app.DB.GetSplits(s.username)
	recent := []map[string]any{}
	for i, sp := range splits {
		if i == 20 {
			break
		}
		parts := []map[string]any{}
		for _, p := range sp.Participants {
			parts = append(parts, map[string]any{"name": p.Name, "share": s.money(p.ShareAmount), "status": p.Status})
		}
		recent = append(recent, map[string]any{"id": sp.ID, "title": sp.Title, "total": s.money(sp.TotalAmount), "paid_by": sp.PayerName,
			"date": sp.Date.Format("2006-01-02"), "people": parts, "settled": sp.IsSettled})
	}
	return map[string]any{"open_balances": people, "splits": recent, "total_splits": len(splits)}
}

func (s *assistantSession) netWorth() any {
	o, err := s.app.DB.GetNetWorthOverview(s.username)
	if err != nil {
		return map[string]any{"error": "could not read net worth"}
	}
	items := []map[string]any{}
	for _, it := range o.CustomItems {
		items = append(items, map[string]any{"id": it.ID, "name": it.Name, "type": it.Type, "category": it.Category, "value": s.money(it.Amount), "institution": it.Institution})
	}
	return map[string]any{"net_worth": s.money(o.NetWorth), "total_assets": s.money(o.TotalAssets), "total_liabilities": s.money(o.TotalLiabilities),
		"wallets": s.money(o.LiquidAssets), "savings_goals": s.money(o.SavingsGoalsAssets), "owed_to_user": s.money(o.ReceivablesAssets),
		"user_owes": s.money(o.BorrowedLiabilities), "health_rating": o.HealthRating, "items_added_by_user": items}
}

func (s *assistantSession) forecast(days int) any {
	if days != 60 && days != 90 {
		days = 30
	}
	f, err := s.app.DB.GenerateCashFlowForecast(s.username, WhatIfSimulationParams{TimeframeDays: days})
	if err != nil {
		return map[string]any{"error": "could not make a forecast"}
	}
	incomes := []map[string]any{}
	list, _ := s.app.DB.GetRecurringIncomes(s.username)
	for _, in := range list {
		incomes = append(incomes, map[string]any{"id": in.ID, "name": in.Name, "amount": s.money(in.Amount), "frequency": in.Frequency,
			"next_pay_date": in.NextPayDate.Format("2006-01-02"), "status": in.Status})
	}
	events := []map[string]any{}
	for i, e := range f.UpcomingEvents {
		if i == 20 {
			break
		}
		events = append(events, map[string]any{"date": e.Date, "title": e.Title, "type": e.Type, "amount": s.money(e.Amount)})
	}
	return map[string]any{"days": days, "money_now": s.money(f.CurrentLiquidCash), "ending_balance": s.money(f.EndingProjectedBalance),
		"lowest_balance": s.money(f.LowestProjectedBalance), "lowest_balance_date": f.LowestBalanceDate, "warning_level": s.money(f.SafetyBuffer),
		"days_until_below_warning_level": f.DaysUntilSafetyBreach, "expected_in": s.money(f.TotalProjectedInflows), "expected_out": s.money(f.TotalProjectedOutflows),
		"daily_spending_used": s.money(f.DailyDiscretionaryBurn), "regular_incomes": incomes, "upcoming": events, "note": "An estimate from recorded data; -1 days means it stays above the level."}
}

func (s *assistantSession) receipts() any {
	list, _, _ := s.app.DB.GetReceipts(s.username)
	out := []map[string]any{}
	for i, r := range list {
		if i == 20 {
			break
		}
		out = append(out, map[string]any{"id": r.ID, "shop": r.Merchant, "total": s.money(r.TotalAmount), "date": dateText(r.ReceiptDate),
			"suggested_category": r.SuggestedCategory, "saved_as_expense": r.TransactionID != 0})
	}
	return map[string]any{"receipts": out, "count": len(list)}
}

func (s *assistantSession) transfers() any {
	list, _ := s.app.DB.GetAccountTransfers(s.username, 20)
	out := []map[string]any{}
	for _, t := range list {
		out = append(out, map[string]any{"date": t.Date.Format("2006-01-02"), "from": t.FromAccountName, "to": t.ToAccountName, "amount": s.money(t.Amount), "note": t.Note})
	}
	return map[string]any{"transfers": out}
}

// ─── Several drafts in one reply ────────────────────────────────────────────

const assistantMaxDrafts = 10

// target names the record a draft changes, or "" when it adds a new one.
func (a *AssistantAction) target() string {
	ids := []string{}
	for k, v := range a.Fields {
		if (strings.HasSuffix(k, "_id") && !strings.Contains(k, "wallet")) || k == "wallet_id" && a.Kind == "wallet" || k == "person" && a.Kind == "settle_person" ||
			k == "category" && (a.Kind == "category" || a.Kind == "remove_budget") {
			ids = append(ids, fmt.Sprint(k, "=", v))
		}
	}
	sort.Strings(ids)
	switch {
	case len(ids) > 0:
		return a.Kind + strings.Join(ids, ",")
	case a.Kind == "set_budget":
		return "budget " + a.Category
	case a.Kind == "forecast_settings", a.Kind == "auto_budget", a.Kind == "profile":
		return a.Kind
	case a.TransactionID != 0:
		return fmt.Sprint("transaction ", a.TransactionID)
	case a.MemoryID != 0:
		return fmt.Sprint("memory ", a.MemoryID)
	}
	return ""
}

// addDraft keeps a draft for the reply. A second draft for the same record
// corrects the first one instead of joining it.
func (s *assistantSession) addDraft(d *AssistantAction) error {
	for i, old := range s.drafts {
		if t := d.target(); t != "" && t == old.target() {
			s.drafts[i] = d
			return nil
		}
		if old.Kind == d.Kind && sameDraft(old, d) {
			return errors.New("an identical draft is already shown; if the user really wants two, give them different notes or names")
		}
	}
	if len(s.drafts) >= assistantMaxDrafts {
		return fmt.Errorf("only %d drafts fit in one reply; tell the user to confirm these first", assistantMaxDrafts)
	}
	s.drafts = append(s.drafts, d)
	return nil
}
