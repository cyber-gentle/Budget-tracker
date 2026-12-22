package app

import (
	"math"
	"testing"
	"time"
)

// A debt the user owes must lower the projected balance, and money owed to
// the user must raise it.
func TestForecastDebtDirection(t *testing.T) {
	for _, tc := range []struct {
		debtType, eventType string
		wantEnd             float64
	}{
		{"i_owe", "debt_payment", 600},
		{"owing_me", "debt_collection", 1400},
	} {
		t.Run(tc.debtType, func(t *testing.T) {
			db := testStore(t)
			if err := db.Signup("ada", "ada@example.com", "secret1"); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			// Old enough to stay out of the 30-day spending average.
			if err := db.AddTransaction("ada", 1000, "salary", "", "income", now.AddDate(0, -3, 0)); err != nil {
				t.Fatal(err)
			}
			due := now.AddDate(0, 0, 5)
			if _, err := db.CreateDebt("ada", "Bola", tc.debtType, 400, &due, ""); err != nil {
				t.Fatal(err)
			}
			f, err := db.GenerateCashFlowForecast("ada", WhatIfSimulationParams{TimeframeDays: 30})
			if err != nil {
				t.Fatal(err)
			}
			if len(f.UpcomingEvents) != 1 || f.UpcomingEvents[0].Type != tc.eventType {
				t.Fatalf("events = %+v, want one %s", f.UpcomingEvents, tc.eventType)
			}
			if math.Abs(f.EndingProjectedBalance-tc.wantEnd) > 0.01 {
				t.Fatalf("ending balance = %v, want %v", f.EndingProjectedBalance, tc.wantEnd)
			}
		})
	}
}
