package app

import (
	"testing"
	"time"
)

// "All time" used to run from 2000 to 2100, which flattened the chart and made
// the daily average tiny.
func TestAllTimeReportCoversOnlyRealHistory(t *testing.T) {
	store := testStore(t)
	if err := store.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	first := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.UTC).AddDate(0, -2, 0)
	for _, d := range []time.Time{first, time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.UTC)} {
		if err := store.AddTransaction("ada", 1000, "food", "x", "expense", d); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := store.GetDetailedFinancialReport("ada", "all", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Transactions) != 2 || rep.KPIs.TotalExpense != 2000 {
		t.Fatalf("got %d transactions, %v spent; want 2 and 2000", len(rep.Transactions), rep.KPIs.TotalExpense)
	}
	if len(rep.Timeline) != 3 {
		t.Fatalf("timeline has %d months, want 3", len(rep.Timeline))
	}
	if rep.KPIs.DailyAvgSpend < 2000.0/93 {
		t.Fatalf("daily average %v is spread over too many days", rep.KPIs.DailyAvgSpend)
	}
}
