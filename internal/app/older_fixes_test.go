package app

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Opening a new account's first page asks for several things at once.
func TestDefaultCategoriesUnderConcurrentFirstLoad(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = db.GetCategories("ada") }()
	}
	wg.Wait()
	cats, err := db.GetCategories("ada")
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != len(defaultCategoryPresets) {
		t.Fatalf("%d categories, want %d", len(cats), len(defaultCategoryPresets))
	}
}

func TestRepaidSplitIsSettledAndOthersAreNot(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	split := func(title, payer string, names ...string) int {
		parts := []SplitParticipantInput{{Name: "You", IsUser: true, ShareAmount: 50}}
		for _, n := range names {
			parts = append(parts, SplitParticipantInput{Name: n, ShareAmount: 50})
		}
		sp, err := db.CreateSplitExpense("ada", title, "food", "", float64(50*len(parts)), time.Now(), payer, payer == "You", "equal", parts, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		return sp.ID
	}
	lunch := split("Lunch", "You", "Ben")
	taxi := split("Taxi", "Chidi", "Chidi", "Ben") // Ben owes Chidi here, not ada
	if sp, _ := db.GetSplitByID(lunch, "ada"); sp.IsSettled || sp.SettledCount != 1 {
		t.Errorf("lunch before: %+v", sp)
	}
	if _, err := db.SettleContactDebts("ada", "Ben", "full", 0, false); err != nil {
		t.Fatal(err)
	}
	if sp, _ := db.GetSplitByID(lunch, "ada"); !sp.IsSettled {
		t.Errorf("lunch was repaid but is not settled: %+v", sp)
	}
	sp, _ := db.GetSplitByID(taxi, "ada")
	for _, p := range sp.Participants {
		if want := map[string]string{"You": "pending", "Chidi": "settled", "Ben": "pending"}[p.Name]; p.Status != want {
			t.Errorf("taxi: %s is %s, want %s", p.Name, p.Status, want)
		}
	}
}

func TestUpdatingSomethingThatIsNotThereFails(t *testing.T) {
	db := testStore(t)
	if _, err := db.UpdateSubscription(99, "ada", "Netflix", 10, "bills", "monthly", time.Now(), "active"); err == nil {
		t.Error("subscription: no error")
	}
	if _, err := db.UpdateGoal(99, "ada", "Trip", 10, nil, "", "", "", ""); err == nil {
		t.Error("goal: no error")
	}
	if err := db.UpdateRecurringIncome(99, "ada", "Pay", "monthly", "", "", 10, time.Now()); err == nil {
		t.Error("income: no error")
	}
}

func TestOneNetWorthRecordADay(t *testing.T) {
	db := testStore(t)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); _ = db.RecordNetWorthSnapshot("ada", 100, 0, 100) }()
	}
	wg.Wait()
	if err := db.RecordNetWorthSnapshot("ada", 250, 50, 200); err != nil {
		t.Fatal(err)
	}
	var n int
	var net float64
	if err := db.db.QueryRow("SELECT COUNT(*), MIN(net_worth) FROM net_worth_snapshots WHERE username = 'ada'").Scan(&n, &net); err != nil || n != 1 || net != 200 {
		t.Fatalf("%d records, net %v, %v", n, net, err)
	}
}

func TestImpossibleAmountsAreRefused(t *testing.T) {
	app := receiptTestApp(t)
	for path, body := range map[string]string{
		"/api/net-worth/items":   `{"name":"House","type":"asset","amount":1e308}`,
		"/api/forecast/settings": `{"safety_buffer":1e308}`,
		"/api/forecast/simulate": `{"planned_expense_amount":1e308}`,
		"/api/forecast/incomes":  `{"name":"Pay","frequency":"monthly","amount":1e308}`,
		"/api/splits":            `{"title":"Lunch","total_amount":1e308,"payer_is_user":true,"participants":[{"name":"You","is_user":true,"share_amount":1e308},{"name":"Ben","share_amount":0}]}`,
	} {
		if w := receiptRequest(app, "POST", path, "alice", "application/json", []byte(body)); w.Code != 400 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestEditingWithAWrongDateFails(t *testing.T) {
	app := receiptTestApp(t)
	if err := app.DB.AddTransaction("alice", 10, "food", "lunch", "expense", time.Now()); err != nil {
		t.Fatal(err)
	}
	txs, err := app.DB.GetTransactions("alice")
	if err != nil || len(txs) == 0 {
		t.Fatal(txs, err)
	}
	for date, want := range map[string]int{"2026-13-45": 400, "2026-12-01": 200} {
		w := receiptRequest(app, "PUT", fmt.Sprintf("/api/transactions/%d", txs[0].ID), "alice", "application/x-www-form-urlencoded", []byte("amount=10&type=expense&category=food&date="+date))
		if w.Code != want {
			t.Errorf("%s: %d, want %d: %s", date, w.Code, want, w.Body)
		}
	}
}

func TestCreatedAnswersAreJSON(t *testing.T) {
	app := receiptTestApp(t)
	w := receiptRequest(app, "POST", "/api/goals", "alice", "application/x-www-form-urlencoded", []byte("name=Trip&target_amount=100"))
	if w.Code != 201 || w.Result().Header.Get("Content-Type") != "application/json" {
		t.Errorf("%d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
}

func TestReceiptScansAreLimited(t *testing.T) {
	app := receiptTestApp(t)
	var last int
	for range 31 {
		last = receiptRequest(app, "POST", "/api/receipts/scan", "alice", "text/plain", nil).Code
	}
	if last != 429 {
		t.Errorf("scan 31: %d, want 429", last)
	}
	if w := receiptRequest(app, "POST", "/api/receipts/scan", "bob", "text/plain", nil); w.Code == 429 {
		t.Error("bob is blocked by alice's scans")
	}
}

func TestPausedBillCannotBePaid(t *testing.T) {
	db := testStore(t)
	due := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	sub, err := db.AddSubscription("ada", "Netflix", 10, "bills", "monthly", due)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateSubscription(sub.ID, "ada", "Netflix", 10, "bills", "monthly", due, "paused"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PaySubscription(sub.ID, "ada"); err == nil {
		t.Error("a paused bill was paid")
	}
}
