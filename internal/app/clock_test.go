package app

import (
	"math"
	"testing"
	"time"
)

func TestDailyAverageCountsOnlyDaysSoFar(t *testing.T) {
	store := testStore(t)
	if err := store.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	add := func(amount float64, d time.Time) {
		t.Helper()
		if err := store.AddTransaction("ada", amount, "food", "x", "expense", d); err != nil {
			t.Fatal(err)
		}
	}
	add(3000, now)
	// Dated ahead: part of the period's total, not of the average so far.
	yearEnd := time.Date(now.Year(), 12, 31, 12, 0, 0, 0, time.Local)
	total := 3000.0
	if now.YearDay() < yearEnd.YearDay() {
		add(9000, yearEnd)
		total += 9000
	}
	rep, err := store.GetDetailedFinancialReport("ada", "this_year", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := 3000 / float64(now.YearDay()); math.Abs(rep.KPIs.DailyAvgSpend-want) > 0.001 {
		t.Fatalf("this year: average %v, want %v", rep.KPIs.DailyAvgSpend, want)
	}
	if rep.KPIs.TotalExpense != total {
		t.Fatalf("total %v, want %v", rep.KPIs.TotalExpense, total)
	}

	// A finished period still uses all its days.
	add(3100, time.Date(2025, 1, 10, 12, 0, 0, 0, time.Local))
	rep, err = store.GetDetailedFinancialReport("ada", "custom", "2025-01-01", "2025-01-31", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.KPIs.DailyAvgSpend-100) > 0.001 {
		t.Fatalf("January: average %v, want 100", rep.KPIs.DailyAvgSpend)
	}
}
