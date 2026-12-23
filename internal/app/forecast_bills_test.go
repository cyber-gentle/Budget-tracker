package app

import (
	"testing"
	"time"
)

// A bill paid this month is projected as a bill, not also as daily spending.
func TestForecastCountsPaidBillsOnce(t *testing.T) {
	db := testStore(t)
	due, _ := parseFormDate(time.Now().Format("2006-01-02"), time.Now())
	sub, err := db.AddSubscription("ada", "Rent", 600, "housing", "monthly", due)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PaySubscription(sub.ID, "ada"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddTransaction("ada", 300, "food", "", "expense"); err != nil {
		t.Fatal(err)
	}
	f, err := db.GenerateCashFlowForecast("ada", WhatIfSimulationParams{TimeframeDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	wantMoney(t, "daily spending", f.DailyDiscretionaryBurn, 10)
}
