package app

import (
	"testing"
	"time"
)

// The trend shows recorded months only; it must never invent history.
func TestNetWorthTrendUsesOnlyRecordedMonths(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTransaction("ada", 1000, "salary", "", "income"); err != nil {
		t.Fatal(err)
	}
	trend := func() []NetWorthTrendPoint {
		o, err := db.GetNetWorthOverview("ada")
		if err != nil {
			t.Fatal(err)
		}
		return o.Trend
	}
	if got := trend(); len(got) != 1 || got[0].NetWorth != 1000 {
		t.Fatalf("new user trend = %+v, want only this month at 1000", got)
	}

	now := time.Now()
	old := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -3, 0).Format("2006-01")
	if _, err := db.db.Exec("INSERT INTO net_worth_snapshots (username, date, total_assets, total_liabilities, net_worth, created_at) VALUES ('ada', ?, 1500, 100, 1400, ?)", old+"-10", now); err != nil {
		t.Fatal(err)
	}
	if got := trend(); len(got) != 2 || got[0].Date != old || got[0].NetWorth != 1400 || got[1].NetWorth != 1000 {
		t.Fatalf("trend = %+v, want recorded %s at 1400 then this month at 1000", got, old)
	}
}
