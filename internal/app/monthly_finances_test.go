package app

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestProfileMonthReadsStoredDatesAtBothBoundaries(t *testing.T) {
	app, _ := assistantTestApp(t)
	loc := time.FixedZone("WAT", 3600)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	until := from.AddDate(0, 1, 0)
	for _, entry := range []struct {
		date   time.Time
		amount float64
	}{
		{from.Add(-time.Second), 400}, {from, 10}, {from.Add(12 * time.Hour), 20},
		{until.Add(-time.Second), 30}, {until, 500},
	} {
		if err := app.DB.AddTransactionFull("alice", entry.amount, "food", "boundary fixture", "expense", "", 0, entry.date); err != nil {
			t.Fatal(err)
		}
	}
	month, err := app.DB.profileMonth("alice", "₦", from.AddDate(0, 0, 14))
	if err != nil || month.Expense != 60 || month.Spending["food"] != 60 {
		t.Fatalf("December from stored dates = %+v, %v; want exact 60 in the profile currency", month, err)
	}
}

func TestDashboardWalletsAndBudgetReconcileWithoutMixingCurrencies(t *testing.T) {
	app, token := assistantTestApp(t)
	s := app.DB
	create := func(name, currency string, balance float64, primary bool) *Account {
		t.Helper()
		account, err := s.CreateAccount("alice", name, "bank", currency, "", "", balance, primary)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	ngn := create("Naira Bank", "NGN", 10000, true)
	cash := create("Naira Cash", "₦", 400, false)
	usd := create("Dollar Bank", "$", 250, false)
	now := time.Now()
	from := monthStart(now)
	for _, txn := range []struct {
		wallet int
		kind   string
		amount float64
		date   time.Time
	}{
		{ngn.ID, "income", 2000, from}, {ngn.ID, "expense", 1000, from.Add(time.Hour)}, {0, "expense", 500, from},
		{usd.ID, "expense", 10, from}, {usd.ID, "income", 50, from}, {ngn.ID, "expense", 700, from.Add(-time.Second)},
	} {
		if err := s.AddTransactionFull("alice", txn.amount, "food", "sample", txn.kind, "", txn.wallet, txn.date); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateAccountTransfer("alice", ngn.ID, cash.ID, 200, "internal transfer", from); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBudget("alice", "food", 3000); err != nil {
		t.Fatal(err)
	}
	get := func(path string, out any) string {
		t.Helper()
		r := assistantReq(app, token, http.MethodGet, path, nil)
		if r.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, r.Code, r.Body)
		}
		if out != nil {
			if err := json.Unmarshal(r.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
		return r.Body.String()
	}
	var analytics struct {
		Summary struct {
			WalletTotals []walletCurrencyTotal `json:"wallet_totals"`
			MonthIncome  float64               `json:"this_month_income"`
			MonthExpense float64               `json:"this_month_expense"`
			NetFlow      float64               `json:"this_month_savings"`
			UsedPct      int                   `json:"budget_used_pct"`
		} `json:"summary"`
		CategoryBreakdown map[string]float64 `json:"category_breakdown"`
		TrendSummary      map[string]float64 `json:"trend_summary"`
	}
	monthDate := from.Format("2006-01-02")
	get("/api/analytics?timeframe=custom&start="+monthDate+"&end="+monthDate, &analytics)
	wantTotals := []walletCurrencyTotal{{Currency: "NGN", Balance: 10200}, {Currency: "USD", Balance: 290}}
	if !reflect.DeepEqual(analytics.Summary.WalletTotals, wantTotals) || analytics.Summary.MonthIncome != 2000 || analytics.Summary.MonthExpense != 1500 || analytics.Summary.NetFlow != 500 || analytics.Summary.UsedPct != 50 || analytics.CategoryBreakdown["food"] != 1500 || analytics.TrendSummary["net"] != 500 {
		t.Fatalf("wrong financial dashboard: %+v", analytics)
	}
	var budgets struct {
		Spending    map[string]float64
		SmartReport SmartBudgetReport `json:"smart_report"`
	}
	get("/api/budgets", &budgets)
	if budgets.Spending["food"] != 1500 || budgets.SmartReport.TotalExpense != 1500 || budgets.SmartReport.MonthlyIncome != 2000 {
		t.Fatalf("budgets don't reconcile with the dashboard: %+v", budgets)
	}
	if reply := chat(t, app, token, user("How much did I spend this month?")); !strings.Contains(reply.Reply, "₦1,500") {
		t.Fatalf("assistant disagrees: %s", reply.Reply)
	}
	page := get("/dashboard", nil)
	for _, text := range []string{"Wallet balances", "Net cash flow this month", "NGN 10,200 · USD 290", `data-net-flow="₦500"`} {
		if !strings.Contains(page, text) {
			t.Errorf("initial dashboard missing %q", text)
		}
	}
}
