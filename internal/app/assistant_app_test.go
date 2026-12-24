package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fields = map[string]any

// Every change is drafted, confirmed over HTTP the way the browser does it, and
// then looked up in the records.
func TestAssistantWorksAcrossTheApp(t *testing.T) {
	app, token := assistantTestApp(t)
	draft := func(kind string, f fields) *AssistantAction {
		t.Helper()
		d, err := app.normalizeAssistantAction("alice", &AssistantAction{Kind: kind, Fields: f})
		if err != nil {
			t.Fatalf("%s %v: %v", kind, f, err)
		}
		return d
	}
	do := func(kind string, f fields) *AssistantAction {
		t.Helper()
		d := draft(kind, f)
		if rec := assistantPost(app, token, "/api/assistant/confirm", d); rec.Code != 200 {
			t.Fatalf("%s %v: %d %s", kind, f, rec.Code, rec.Body)
		}
		return d
	}
	refuse := func(kind string, f fields) {
		t.Helper()
		if d, err := app.normalizeAssistantAction("alice", &AssistantAction{Kind: kind, Fields: f}); err == nil {
			t.Errorf("%s %v should be refused, got %+v", kind, f, d)
		}
	}
	check := func(ok bool, what string, got any) {
		t.Helper()
		if !ok {
			t.Errorf("%s: %+v", what, got)
		}
	}
	db := app.DB

	// Goals
	do("goal", fields{"action": "create", "name": "Rent", "target_amount": 300000.0, "target_date": "2027-06-01"})
	goals, _, _ := db.GetGoals("alice")
	check(len(goals) == 1 && goals[0].TargetAmount == 300000 && dateText(goals[0].TargetDate) == "2027-06-01", "goal created", goals)
	db.db.Exec("UPDATE goals SET emoji='🏠', color='#112233', category='house'")
	id := goals[0].ID
	d := do("goal", fields{"action": "update", "goal_id": float64(id), "target_amount": 350000.0})
	goals, _, _ = db.GetGoals("alice")
	check(len(d.Details) == 1 && goals[0].TargetAmount == 350000 && goals[0].Name == "Rent" && dateText(goals[0].TargetDate) == "2027-06-01" &&
		goals[0].Color == "#112233" && goals[0].Category == "house", "goal edit keeps the rest", goals)
	do("goal", fields{"action": "update", "goal_id": float64(id), "target_date": "none"})
	goals, _, _ = db.GetGoals("alice")
	check(goals[0].TargetDate == nil, "goal date cleared", goals)
	refuse("goal", fields{"action": "update", "goal_id": float64(id)})
	refuse("goal", fields{"action": "create", "name": "x", "target_amount": -5.0})
	check(do("goal", fields{"action": "delete", "goal_id": float64(id)}).Danger, "deleting is marked", nil)
	goals, _, _ = db.GetGoals("alice")
	check(len(goals) == 0, "goal deleted", goals)

	// Debts
	do("debt", fields{"action": "create", "person": "Tunde", "direction": "i_owe", "amount": 8000.0, "due_date": "2027-01-31", "note": "Fuel"})
	do("debt", fields{"action": "create", "person": "Ada", "direction": "owing_me", "amount": 5000.0})
	debts, _, _ := db.GetDebts("alice")
	byName := func(n string) Debt {
		list, _, _ := db.GetDebts("alice")
		for _, x := range list {
			if x.PersonName == n {
				return x
			}
		}
		return Debt{}
	}
	check(len(debts) == 2 && byName("Tunde").Type == "i_owe", "debts created", debts)
	refuse("debt", fields{"action": "create", "person": "Joe", "amount": 5.0}) // which way?
	do("debt", fields{"action": "update", "debt_id": float64(byName("Tunde").ID), "amount": 9000.0})
	x := byName("Tunde")
	check(x.Amount == 9000 && x.Note == "Fuel" && dateText(x.DueDate) == "2027-01-31" && x.Type == "i_owe", "debt edit keeps the rest", x)
	do("settle_person", fields{"person": "tunde"})
	check(byName("Tunde").Status == "settled", "settled", byName("Tunde"))
	txs, _ := db.GetTransactions("alice")
	check(len(txs) == 1 && txs[0].Amount == 9000 && txs[0].Type == "expense", "settling records the payment", txs)
	do("settle_person", fields{"person": "Ada", "record_transaction": false})
	check(byName("Ada").Status == "settled" && txCount(t, app, "alice") == 1, "settled without a record", nil)
	refuse("settle_person", fields{"person": "Ada"})
	do("debt", fields{"action": "delete", "debt_id": float64(byName("Ada").ID)})
	check(byName("Ada").ID == 0, "debt deleted", nil)

	// Bills
	do("bill", fields{"action": "create", "name": "Netflix", "amount": 4400.0, "cycle": "yearly", "next_due_date": "2027-01-05", "category": "entertainment"})
	bill := func() Subscription {
		subs, _ := db.GetSubscriptions("alice")
		if len(subs) == 0 {
			return Subscription{}
		}
		return subs[0]
	}
	bid := float64(bill().ID)
	do("bill", fields{"action": "update", "bill_id": bid, "amount": 5000.0})
	b := bill()
	check(b.Amount == 5000 && b.BillingCycle == "yearly" && b.Category == "entertainment" && b.NextDueDate.Format("2006-01-02") == "2027-01-05", "bill edit keeps the rest", b)
	do("bill", fields{"action": "pause", "bill_id": bid})
	check(bill().Status == "paused", "paused", bill())
	refuse("bill", fields{"action": "pay", "bill_id": bid})
	do("bill", fields{"action": "resume", "bill_id": bid})
	do("bill", fields{"action": "pay", "bill_id": bid})
	check(bill().NextDueDate.Format("2006-01-02") == "2028-01-05" && txCount(t, app, "alice") == 2, "paid", bill())
	do("bill", fields{"action": "cancel", "bill_id": bid})
	check(bill().ID == 0, "cancelled bills leave the list", bill())
	do("bill", fields{"action": "create", "name": "Water", "amount": 900.0})
	do("bill", fields{"action": "delete", "bill_id": float64(bill().ID)})
	check(bill().ID == 0, "bill deleted", bill())

	// Splits
	do("split", fields{"action": "create", "title": "Dinner", "total": 10000.0, "people": []any{fields{"name": "Ada"}, fields{"name": "Joe"}}})
	splits, _ := db.GetSplits("alice")
	sum := 0.0
	for _, p := range splits[0].Participants {
		sum += p.ShareAmount
	}
	check(len(splits) == 1 && len(splits[0].Participants) == 3 && sum > 9999.99 && sum < 10000.01 && byName("Joe").Amount == 3333.33, "equal split", splits)
	check(txCount(t, app, "alice") == 4, "the payment leaves the wallet", nil)
	do("split", fields{"action": "delete", "split_id": float64(splits[0].ID)})
	check(byName("Joe").ID == 0, "split debts deleted", nil)
	do("split", fields{"action": "create", "title": "Taxi", "total": 3000.0, "paid_by": "joe", "people": []any{fields{"name": "Joe", "share": 1000.0}}})
	check(byName("Joe").Type == "i_owe" && byName("Joe").Amount == 2000 && txCount(t, app, "alice") == 4, "someone else paid", byName("Joe"))
	refuse("split", fields{"action": "create", "title": "x", "total": 100.0, "people": []any{fields{"name": "Joe", "share": 200.0}}})
	refuse("split", fields{"action": "create", "title": "x", "total": 100.0, "people": []any{fields{"name": "Joe", "share": 20.0}, fields{"name": "Ada"}}})
	refuse("split", fields{"action": "create", "title": "x", "total": 100.0, "paid_by": "Sam", "people": []any{fields{"name": "Joe"}}})
	refuse("split", fields{"action": "create", "title": "x", "total": 100.0, "people": "Joe"})

	// Categories
	do("category", fields{"action": "create", "name": "Pet care"})
	if err := db.AddTransactionFull("alice", 700, "pet_care", "Dog food", "expense", "", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	do("category", fields{"action": "rename", "category": "pet_care", "name": "Dogs"})
	do("category", fields{"action": "delete", "category": "Dogs", "move_to": "shopping"})
	txs, _ = db.GetTransactions("alice")
	moved := false
	for _, tx := range txs {
		moved = moved || tx.Note == "Dog food" && tx.Category == "shopping"
	}
	check(moved, "transactions moved to the chosen category", txs)
	refuse("category", fields{"action": "delete", "category": "other"})
	refuse("category", fields{"action": "delete"})
	refuse("category", fields{"action": "delete", "category": "food", "move_to": "salary"})

	// Wallets and transfers
	do("wallet", fields{"action": "create", "name": "Main", "type": "bank", "starting_balance": 1000.0})
	do("wallet", fields{"action": "create", "name": "Cash box", "type": "cash", "starting_balance": 50000.0})
	wallet := func(n string) Account {
		list, _ := db.GetAccounts("alice")
		for _, a := range list {
			if a.Name == n {
				return a
			}
		}
		return Account{}
	}
	db.db.Exec("UPDATE accounts SET icon='💵', color='#445566' WHERE name='Cash box'")
	cash := float64(wallet("Cash box").ID)
	do("wallet", fields{"action": "update", "wallet_id": cash, "name": "Cash"})
	w := wallet("Cash")
	check(w.InitialBalance == 50000 && w.Type == "cash" && w.Color == "#445566" && !w.IsDefault, "wallet edit keeps the rest", w)
	do("transfer", fields{"from_wallet_id": cash, "to_wallet_id": float64(wallet("Main").ID), "amount": 20000.0})
	check(wallet("Cash").CurrentBalance == 30000, "transfer", wallet("Cash"))
	refuse("transfer", fields{"from_wallet_id": cash, "to_wallet_id": cash, "amount": 1.0})
	refuse("transfer", fields{"from_wallet_id": cash, "amount": 1.0})
	do("wallet", fields{"action": "make_default", "wallet_id": cash})
	check(wallet("Cash").IsDefault && !wallet("Main").IsDefault, "default", wallet("Cash"))
	do("wallet", fields{"action": "delete", "wallet_id": cash, "move_to_wallet_id": float64(wallet("Main").ID)})
	check(wallet("Cash").ID == 0 && wallet("Main").IsDefault, "wallet deleted", wallet("Main"))
	refuse("wallet", fields{"action": "delete"})

	// Forecast
	do("recurring_income", fields{"action": "create", "name": "Salary", "amount": 200000.0, "frequency": "monthly", "next_pay_date": "2027-01-28"})
	incomes, _ := db.GetRecurringIncomes("alice")
	iid := float64(incomes[0].ID)
	do("recurring_income", fields{"action": "pause", "income_id": iid})
	do("recurring_income", fields{"action": "update", "income_id": iid, "amount": 250000.0})
	incomes, _ = db.GetRecurringIncomes("alice")
	check(incomes[0].Amount == 250000 && incomes[0].Status == "paused" && incomes[0].NextPayDate.Format("2006-01-02") == "2027-01-28", "income edit keeps the rest", incomes)
	do("recurring_income", fields{"action": "resume", "income_id": iid})
	do("recurring_income", fields{"action": "delete", "income_id": iid})
	do("forecast_settings", fields{"safety_buffer": 7000.0})
	set, _ := db.GetCashFlowSettings("alice")
	check(set.SafetyBuffer == 7000, "forecast settings", set)

	// Net worth
	do("net_worth_item", fields{"action": "create", "name": "Car", "type": "asset", "category": "vehicle", "amount": 900000.0, "notes": "Toyota"})
	items, _ := db.GetCustomAssetLiabilities("alice")
	nid := float64(items[0].ID)
	do("net_worth_item", fields{"action": "update", "item_id": nid, "amount": 800000.0})
	items, _ = db.GetCustomAssetLiabilities("alice")
	check(items[0].Amount == 800000 && items[0].Notes == "Toyota" && items[0].Category == "vehicle", "item edit keeps the rest", items)
	do("net_worth_item", fields{"action": "delete", "item_id": nid})

	// Receipts
	when := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	rc, err := db.CreateReceipt("alice", "", "r.jpg", "Shoprite", 6500, 0, 0, &when, "food", "")
	if err != nil {
		t.Fatal(err)
	}
	do("receipt", fields{"action": "save_as_expense", "receipt_id": float64(rc.ID)})
	refuse("receipt", fields{"action": "save_as_expense", "receipt_id": float64(rc.ID)})
	txs, _ = db.GetTransactions("alice")
	saved := false
	for _, tx := range txs {
		saved = saved || tx.Note == "Shoprite" && tx.Amount == 6500 && tx.Date.Format("2006-01-02") == "2026-12-01"
	}
	check(saved, "receipt saved", txs)
	do("receipt", fields{"action": "delete", "receipt_id": float64(rc.ID)})

	// Budgets and profile
	do("auto_budget", fields{"monthly_income": 100000.0})
	limits, _ := db.GetBudgets("alice")
	check(limits["food"] == 20000, "auto budget", limits)
	do("remove_budget", fields{"category": "food"})
	limits, _ = db.GetBudgets("alice")
	check(limits["food"] == 0 && limits["bills"] > 0, "budget removed", limits)
	do("profile", fields{"full_name": "Alice A", "currency": "$"})
	p, _ := db.GetProfile("alice")
	check(p.FullName == "Alice A" && p.Email == "alice@example.com" && db.GetCurrency("alice") == "$", "profile keeps the email", p)
	refuse("profile", fields{"email": "x@y.z"})
	refuse("profile", fields{"currency": "XYZ"})
}

func TestAssistantChangesStayWithTheirOwner(t *testing.T) {
	app, token := assistantTestApp(t)
	g, _ := app.DB.CreateGoal("bob", "Secret", 1000, nil, "", "", "")
	d, _ := app.DB.CreateDebt("bob", "Sam", "i_owe", 1000, nil, "")
	s, _ := app.DB.AddSubscription("bob", "Gym", 1000, "", "", time.Now())
	n, _ := app.DB.AddCustomAssetLiability("bob", CustomAssetLiability{Name: "Land", Amount: 5})
	in, _ := app.DB.CreateRecurringIncome("bob", "Pay", "", "", 1000, time.Now())
	w, _ := app.DB.CreateAccount("bob", "Vault", "bank", "", "", "", 5, false)
	for kind, f := range map[string]fields{
		"goal": {"goal_id": g.ID}, "debt": {"debt_id": d.ID}, "bill": {"bill_id": s.ID}, "net_worth_item": {"item_id": n.ID},
		"recurring_income": {"income_id": in.ID}, "wallet": {"wallet_id": w.ID},
	} {
		f["action"] = "delete"
		if rec := assistantPost(app, token, "/api/assistant/confirm", AssistantAction{Kind: kind, Fields: f, Summary: "x"}); rec.Code != 400 {
			t.Errorf("%s: %d %s", kind, rec.Code, rec.Body)
		}
	}
	if _, _, err := app.DB.GetGoalByID(g.ID, "bob"); err != nil {
		t.Error("bob's goal was touched")
	}
}

// What is saved is what the card said, even if records moved on in between.
func TestAssistantRefusesAnOutdatedDraft(t *testing.T) {
	app, token := assistantTestApp(t)
	debt, _ := app.DB.CreateDebt("alice", "Ada", "owing_me", 1000, nil, "")
	d, err := app.normalizeAssistantAction("alice", &AssistantAction{Kind: "settle_person", Fields: fields{"person": "Ada"}})
	if err != nil {
		t.Fatal(err)
	}
	app.DB.CreateDebt("alice", "Ada", "owing_me", 500, nil, "")
	rec := assistantPost(app, token, "/api/assistant/confirm", d)
	if got, _ := app.DB.GetDebtByID(debt.ID, "alice"); rec.Code != 400 || !strings.Contains(rec.Body.String(), "ask me again") || got.Status == "settled" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestAssistantDraftsSeveralChangesAtOnce(t *testing.T) {
	app, token := assistantTestApp(t)
	call := func(name, args string) string { return `{"functionCall":{"name":"` + name + `","args":` + args + `}}` }
	f := &fakeModel{responses: []string{
		geminiTurn(strings.Join([]string{
			call("propose_add_transaction", `{"amount":500,"type":"expense","category":"transport","note":"Bus"}`),
			call("propose_add_transaction", `{"amount":500,"type":"expense","category":"transport","note":"Bus"}`),
			call("propose_goal", `{"action":"create","name":"Phone","target_amount":90000}`),
			call("propose_set_budget", `{"category":"food","monthly_limit":10000}`),
			call("propose_set_budget", `{"category":"food","monthly_limit":20000}`),
			call("propose_goal", `{"action":"delete","goal_id":99}`),
			call("get_forecast", `{"days":60}`), call("get_net_worth", `{}`), call("get_shared_expenses", `{}`),
			call("get_categories", `{}`), call("get_receipts", `{}`), call("get_transfers", `{}`),
		}, ",")),
		geminiTurn(`{"text":"The goal was created."}`),
	}}
	useFakeGemini(t, f)
	out := chat(t, app, token, user("add bus, a phone goal and a food budget"))
	got := []string{}
	for _, a := range out.Actions {
		got = append(got, a.Summary)
	}
	if len(got) != 3 || out.Action == nil || out.Action.Summary != got[0] || !strings.Contains(got[2], "20,000") {
		t.Fatalf("drafts: %v", got)
	}
	if !strings.Contains(out.Reply, "nothing has been saved yet") || txCount(t, app, "alice") != 0 {
		t.Errorf("reply: %s", out.Reply)
	}
	if !strings.Contains(f.requests[1], "identical draft") || !strings.Contains(f.requests[1], "goal not found") || strings.Contains(f.requests[1], "unknown tool") {
		t.Error("the model was not told why drafts failed")
	}
	for _, a := range out.Actions {
		if rec := assistantPost(app, token, "/api/assistant/confirm", a); rec.Code != 200 {
			t.Errorf("%s: %d %s", a.Summary, rec.Code, rec.Body)
		}
	}
}

// The tools must be valid JSON Schema: Gemini rejects the whole request if one
// is not, and that would take the assistant offline.
func TestAssistantToolSchemas(t *testing.T) {
	names := map[string]bool{}
	var walk func(path string, s map[string]any)
	walk = func(path string, s map[string]any) {
		if s["type"] == nil {
			t.Errorf("%s has no type", path)
		}
		if s["type"] == "array" {
			walk(path+"[]", s["items"].(map[string]any))
		}
		props, _ := s["properties"].(map[string]any)
		for k, v := range props {
			walk(path+"."+k, v.(map[string]any))
		}
		if req, ok := s["required"].([]string); ok {
			for _, k := range req {
				if props[k] == nil {
					t.Errorf("%s requires unknown %s", path, k)
				}
			}
		}
	}
	for _, tool := range assistantTools {
		if names[tool.Name] || tool.Description == "" {
			t.Errorf("tool %q is repeated or has no description", tool.Name)
		}
		names[tool.Name] = true
		walk(tool.Name, tool.Params)
	}
	b, _ := json.Marshal(assistantTools)
	t.Log(fmt.Sprintf("%d tools, %d bytes", len(assistantTools), len(b)))
	for _, secret := range []string{"password", "api_key", "email"} {
		if strings.Contains(strings.ToLower(string(b)), `"`+secret) {
			t.Errorf("a tool takes %s", secret)
		}
	}
}

func TestAssistantSaysWhyGeminiIsNotAnswering(t *testing.T) {
	app, token := assistantTestApp(t)
	old := geminiRetryDelay
	geminiRetryDelay = 0
	t.Cleanup(func() { geminiRetryDelay = old })
	both := func(want string) {
		t.Helper()
		rec := assistantPost(app, token, "/api/assistant/chat", map[string]any{"messages": []assistantMessage{user("hi")}})
		if rec.Code < 500 || !strings.Contains(rec.Body.String(), want) || strings.Contains(rec.Body.String(), "status ") {
			t.Errorf("chat: %d %s, want %q", rec.Code, rec.Body, want)
		}
		rec = assistantPost(app, token, "/api/ai/test-key", map[string]string{"provider": "hybrid"})
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) || !strings.Contains(rec.Body.String(), `"success":false`) {
			t.Errorf("test: %d %s, want %q", rec.Code, rec.Body, want)
		}
	}
	both("no Gemini key")
	for status, want := range map[int]string{429: "usage limit", 401: "refused", 403: "refused", 404: "model", 400: "accept", 503: "too busy", 500: "on its side"} {
		useFakeGemini(t, &fakeModel{status: status})
		both(want)
	}
	if got := failureReason(fmt.Errorf(`status 400: {"message":"API key not valid."}`)); !strings.Contains(got, "refused") {
		t.Errorf("bad key: %s", got)
	}
}

// A person's own key is used only when they chose it, and the site's otherwise.
func TestAssistantPicksOneKey(t *testing.T) {
	app, token := assistantTestApp(t)
	f := &fakeModel{}
	useFakeGemini(t, f)
	for _, tc := range []struct{ provider, key, want string }{
		{"hybrid", "", "test-gemini-key"}, {"gemini", "my-key", "my-key"}, {"hybrid", "my-key", "test-gemini-key"}, {"openai", "sk-old", "test-gemini-key"}, {"gemini", "sk-old", "test-gemini-key"},
	} {
		if err := app.DB.SaveAISettings("alice", tc.provider, tc.key, "gpt-4o"); err != nil {
			t.Fatal(err)
		}
		f.responses = []string{geminiTurn(`{"text":"Hi"}`)}
		chat(t, app, token, user("hello"))
		n := len(f.headers) - 1
		if got := f.headers[n].Get("x-goog-api-key"); got != tc.want || !strings.Contains(f.paths[n], defaultGeminiModel) {
			t.Errorf("%+v used %q on %s", tc, got, f.paths[n])
		}
	}
	f.responses = []string{geminiTurn(`{"text":"OK"}`)}
	if rec := assistantPost(app, token, "/api/ai/test-key", map[string]string{"provider": "gemini", "api_key": "typed-key"}); !strings.Contains(rec.Body.String(), `"success":true`) || !strings.Contains(rec.Body.String(), `"model":"Gemini Helium","seconds":"0.0"`) ||
		f.headers[len(f.headers)-1].Get("x-goog-api-key") != "typed-key" {
		t.Errorf("typed key: %s", rec.Body)
	}
	app.DB.SaveAISettings("alice", "openai", "sk-old", "")
	for _, path := range []string{"/api/ai/test-key", "/api/ai/settings"} {
		if rec := assistantPost(app, token, path, map[string]string{"provider": "gemini", "api_key": "••••"}); rec.Code != 400 {
			t.Errorf("%s took another company's key: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// One Gemini model takes over from another, on the same key, without losing the
// lookups already made; the one that failed then waits at the back.
func TestGeminiModelsTakeOver(t *testing.T) {
	app, token := assistantTestApp(t)
	useFakeGemini(t, &fakeModel{})
	busy := map[string]int{}
	var asked []string
	var last string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, model, _ := strings.Cut(r.URL.Path, "/models/")
		model, _, _ = strings.Cut(model, ":")
		asked, last = append(asked, model), string(body)
		if r.Header.Get("x-goog-api-key") != "test-gemini-key" {
			t.Error("key changed")
		}
		if code := busy[model]; code != 0 {
			w.WriteHeader(code)
			return
		}
		if !strings.Contains(last, "functionResponse") {
			busy[model] = 503 // answers once, then gets busy half way through
			_, _ = w.Write([]byte(geminiTurn(`{"functionCall":{"name":"get_spending","args":{}},"thoughtSignature":"sig-1"}`)))
			return
		}
		_, _ = w.Write([]byte(geminiTurn(`{"text":"All done"}`)))
	}))
	defer srv.Close()
	geminiBaseURL = srv.URL
	expect := func(want ...string) {
		t.Helper()
		if strings.Join(asked, " ") != strings.Join(want, " ") {
			t.Errorf("asked %v, want %v", asked, want)
		}
		asked = nil
	}
	const helium, lite, hydrogen = "gemini-helium", "gemini-3.5-flash-lite", "gemini-4-hydrogen"

	out := chat(t, app, token, user("How much have I spent?"))
	if out.Reply != "All done" || out.Source != "gemini:"+lite || !strings.Contains(last, "sig-1") {
		t.Errorf("%+v", out)
	}
	expect(helium, helium, lite)

	busy = map[string]int{lite: 429}
	out = chat(t, app, token, user("And now?"))
	if out.Source != "gemini:"+helium {
		t.Errorf("%+v", out)
	}
	expect(lite, hydrogen, hydrogen, helium)

	geminiResting.Clear()
	busy = map[string]int{helium: 401}
	if rec := assistantPost(app, token, "/api/ai/test-key", map[string]string{"provider": "hybrid"}); !strings.Contains(rec.Body.String(), "refused") {
		t.Errorf("%s", rec.Body)
	}
	expect(helium) // a refused key is refused for every model
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(200 * time.Millisecond) }))
	defer slow.Close()
	if _, err := postJSON(slow.URL, nil, "x", 20*time.Millisecond); err == nil || !geminiUnwell(err) || !strings.Contains(failureReason(err), "too long") {
		t.Errorf("a real timeout: %v", err)
	}
	for text, want := range map[string]string{"context deadline exceeded": "too long", `gemini returned no text: finish reason "MAX_TOKENS"`: "without an answer"} {
		if got := failureReason(errors.New(text)); !strings.Contains(got, want) {
			t.Errorf("%s: %s", text, got)
		}
	}
}
