package app

import (
	"math"
	"testing"
	"time"
)

func wantMoney(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01 {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func walletTotal(t *testing.T, db *DBStore, user string) (sum float64) {
	t.Helper()
	accs, err := db.GetAccounts(user)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accs {
		sum += a.CurrentBalance
	}
	return sum
}

// Paying a 100 bill split with a friend costs 100 now and 50 after they repay;
// only the user's own 50 is spending, and the repayment is not income.
func TestSplitPaymentAndRepaymentKeepBalanceTrue(t *testing.T) {
	for _, via := range []string{"settle", "debt_payment"} {
		t.Run(via, func(t *testing.T) {
			db := testStore(t)
			if err := db.Signup("ada", "ada@example.com", "secret1"); err != nil {
				t.Fatal(err)
			}
			if err := db.AddTransaction("ada", 1000, "salary", "", "income"); err != nil {
				t.Fatal(err)
			}
			check := func(stage string, balance float64) {
				t.Helper()
				inc, exp, bal, err := db.CalculateTotals("ada")
				if err != nil {
					t.Fatal(err)
				}
				wantMoney(t, stage+" balance", bal, balance)
				wantMoney(t, stage+" wallets", walletTotal(t, db, "ada"), balance)
				wantMoney(t, stage+" income", inc, 1000)
				wantMoney(t, stage+" spending", exp, 50)

				rep, err := db.GetDetailedFinancialReport("ada", "this_month", "", "", 0, "")
				if err != nil {
					t.Fatal(err)
				}
				wantMoney(t, stage+" report income", rep.KPIs.TotalIncome, 1000)
				wantMoney(t, stage+" report spending", rep.KPIs.TotalExpense, 50)
				var line float64
				for _, p := range rep.Timeline {
					line += p.Expense
				}
				wantMoney(t, stage+" report timeline", line, 50)

				smart, err := db.GetSmartBudgetReport("ada")
				if err != nil {
					t.Fatal(err)
				}
				wantMoney(t, stage+" budget income", smart.MonthlyIncome, 1000)
				cats, err := db.CategoryBreakdown("ada", false)
				if err != nil {
					t.Fatal(err)
				}
				if len(cats) != 1 || cats["food"] != 50 {
					t.Errorf("%s categories = %v, want food 50 only", stage, cats)
				}
				trends, err := db.GetMonthlyTrends("ada", 1)
				if err != nil || len(trends) == 0 {
					t.Fatalf("trends: %v %v", trends, err)
				}
				wantMoney(t, stage+" trend spending", trends[len(trends)-1].Expense, 50)
			}

			if _, err := db.CreateSplitExpense("ada", "Dinner", "food", "", 100, time.Now(), "You", true, "equal",
				[]SplitParticipantInput{{Name: "You", ShareAmount: 50, IsUser: true}, {Name: "Tola", ShareAmount: 50}}, true, 0); err != nil {
				t.Fatal(err)
			}
			check("after paying", 900)

			if via == "settle" {
				if _, err := db.SettleContactDebts("ada", "Tola", "full", 0, true); err != nil {
					t.Fatal(err)
				}
			} else {
				debts, _, err := db.GetDebts("ada")
				if err != nil || len(debts) != 1 {
					t.Fatalf("debts: %v %v", debts, err)
				}
				if _, err := db.RecordDebtPayment(debts[0].ID, "ada", 50, time.Now(), true); err != nil {
					t.Fatal(err)
				}
			}
			check("after repayment", 950)
		})
	}
}

func TestSplitAndSettleRejectForeignWallet(t *testing.T) {
	db := testStore(t)
	for _, u := range []string{"ada", "eve"} {
		if err := db.Signup(u, u+"@example.com", "secret1"); err != nil {
			t.Fatal(err)
		}
	}
	accs, err := db.GetAccounts("ada")
	if err != nil {
		t.Fatal(err)
	}
	parts := []SplitParticipantInput{{Name: "You", ShareAmount: 5, IsUser: true}, {Name: "Tola", ShareAmount: 5}}
	if _, err := db.CreateSplitExpense("eve", "x", "food", "", 10, time.Now(), "You", true, "equal", parts, true, accs[0].ID); err == nil {
		t.Error("split accepted another user's wallet")
	}
	if _, err := db.CreateDebt("eve", "Tola", "owing_me", 5, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SettleContactDebts("eve", "Tola", "full", accs[0].ID, true); err == nil {
		t.Error("settlement accepted another user's wallet")
	}
}
