package app

import (
	"math"
	"testing"
)

func TestAutoBudgetFitsIncome(t *testing.T) {
	for _, income := range []float64{50, 1500, 40000, 500000} {
		db := testStore(t)
		if err := db.SetBudget("ada", "bills", 180); err != nil {
			t.Fatal(err)
		}
		b, err := db.Apply503020AutoBudget("ada", income)
		if err != nil {
			t.Fatal(err)
		}
		var sum float64
		for _, v := range b {
			sum += v
		}
		if len(b) != 8 || math.Abs(sum-income) > income*0.02 {
			t.Errorf("income %v: %d budgets adding up to %v: %v", income, len(b), sum, b)
		}
	}
	db := testStore(t)
	if err := db.SetBudget("ada", "bills", 180); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Apply503020AutoBudget("ada"); err != errIncomeNeeded {
		t.Errorf("no income: err = %v", err)
	}
	if b, _ := db.GetBudgets("ada"); len(b) != 1 || b["bills"] != 180 {
		t.Errorf("budgets changed without an income: %v", b)
	}
	rep, err := db.GetSmartBudgetReport("ada")
	if err != nil || rep.MonthlyIncome != 0 || rep.IncomeSource != "none" {
		t.Errorf("invented income %v (%s), %v", rep.MonthlyIncome, rep.IncomeSource, err)
	}
}
