package app

import (
	"testing"
	"time"
)

func TestCurrentMonthSpendingEdges(t *testing.T) {
	db := testStore(t)
	now := time.Now()
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	for _, tx := range []struct {
		at  time.Time
		amt float64
	}{
		{first.Add(-time.Second), 1000}, {first, 5}, {first.Add(14 * time.Hour), 70},
		{first.AddDate(0, 1, 0).Add(-time.Second), 200}, {first.AddDate(0, 1, 0), 9000},
	} {
		if err := db.AddTransaction("ada", tx.amt, "food", "", "expense", tx.at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.GetCurrentMonthSpending("ada")
	if err != nil {
		t.Fatal(err)
	}
	wantMoney(t, "this month", got["food"], 275)
}
