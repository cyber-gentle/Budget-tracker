package app

import (
	"testing"
	"time"
)

func checkGoalMoney(t *testing.T, db *DBStore, stage string, balance float64) {
	t.Helper()
	inc, exp, bal, err := db.CalculateTotals("ada")
	if err != nil {
		t.Fatal(err)
	}
	wantMoney(t, stage+" balance", bal, balance)
	wantMoney(t, stage+" wallets", walletTotal(t, db, "ada"), balance)
	wantMoney(t, stage+" income", inc, 100000)
	wantMoney(t, stage+" spending", exp, 0)
}

func goalStore(t *testing.T) (*DBStore, *Goal) {
	t.Helper()
	db := testStore(t)
	if err := db.AddTransaction("ada", 100000, "salary", "", "income"); err != nil {
		t.Fatal(err)
	}
	g, err := db.CreateGoal("ada", "New phone", 50000, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return db, g
}

func mustGoal(t *testing.T) func(*Goal, error) {
	return func(_ *Goal, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func deleteGoal(t *testing.T, db *DBStore, id int, want float64) {
	t.Helper()
	got, ok, err := db.DeleteGoal(id, "ada")
	if err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	wantMoney(t, "returned", got, want)
}

// Saving sets money aside: it leaves the wallet, is never spending or income,
// and comes back when the goal is deleted.
func TestGoalMoneyIsSetAside(t *testing.T) {
	db, g := goalStore(t)
	must := mustGoal(t)
	if err := db.SetBudget("ada", "savings", 30000); err != nil {
		t.Fatal(err)
	}
	must(db.DepositToGoal(g.ID, "ada", 20000, "", true))
	checkGoalMoney(t, db, "after deposit", 80000)
	rep, err := db.GetSmartBudgetReport("ada")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rep.Envelopes {
		if e.Category == "savings" {
			wantMoney(t, "savings budget used", e.Spent, 20000)
		}
	}
	wantMoney(t, "50/30/20 savings", rep.Rule503020[2].ActualSpent, 100000)

	must(db.WithdrawFromGoal(g.ID, "ada", 5000, "", true))
	checkGoalMoney(t, db, "after withdrawal", 85000)
	if _, ok, _ := db.DeleteGoal(g.ID, "bob"); ok {
		t.Fatal("another user deleted the goal")
	}
	deleteGoal(t, db, g.ID, 15000)
	checkGoalMoney(t, db, "after delete", 100000)
	if _, ok, _ := db.DeleteGoal(g.ID, "ada"); ok {
		t.Fatal("goal deleted twice")
	}
	checkGoalMoney(t, db, "after second delete", 100000)
}

func TestDeleteGoalNeverCreatesMoney(t *testing.T) {
	t.Run("savings from outside the app", func(t *testing.T) {
		db, g := goalStore(t)
		must := mustGoal(t)
		must(db.DepositToGoal(g.ID, "ada", 7000, "", false))
		must(db.DepositToGoal(g.ID, "ada", 3000, "", true))
		deleteGoal(t, db, g.ID, 3000)
		checkGoalMoney(t, db, "after delete", 100000)
	})
	t.Run("already taken out", func(t *testing.T) {
		db, g := goalStore(t)
		must := mustGoal(t)
		must(db.DepositToGoal(g.ID, "ada", 9000, "", true))
		must(db.WithdrawFromGoal(g.ID, "ada", 4000, "", false))
		deleteGoal(t, db, g.ID, 5000)
		checkGoalMoney(t, db, "after delete", 96000)
	})
	t.Run("returns to the wallet it left", func(t *testing.T) {
		db, g := goalStore(t)
		walletTotal(t, db, "ada") // creates the default wallets, so Vault isn't the default
		acc, err := db.CreateAccount("ada", "Vault", "savings", "₦", "", "", 0, false)
		if err != nil {
			t.Fatal(err)
		}
		mustGoal(t)(db.DepositToGoal(g.ID, "ada", 6000, "", true))
		if _, err := db.db.Exec("UPDATE transactions SET account_id = ? WHERE goal_id = ?", acc.ID, g.ID); err != nil {
			t.Fatal(err)
		}
		deleteGoal(t, db, g.ID, 6000)
		accs, err := db.GetAccounts("ada")
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range accs {
			if a.ID == acc.ID {
				wantMoney(t, "vault", a.CurrentBalance, 0)
			}
		}
	})
	t.Run("failure changes nothing", func(t *testing.T) {
		db, g := goalStore(t)
		mustGoal(t)(db.DepositToGoal(g.ID, "ada", 6000, "", true))
		before := financialSnapshot(t, db)
		if _, err := db.db.Exec("CREATE TRIGGER f BEFORE DELETE ON goals BEGIN SELECT RAISE(ABORT, 'injected'); END"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.DeleteGoal(g.ID, "ada"); err == nil {
			t.Fatal("expected failure")
		}
		if financialSnapshot(t, db) != before {
			t.Fatal("failed delete left partial changes")
		}
	})
}

// Deposits recorded by earlier versions stop counting as spending and can be
// returned, even if the goal was renamed or the deposit's date was edited.
func TestOldGoalDepositsAreLinked(t *testing.T) {
	db, g := goalStore(t)
	must := mustGoal(t)
	must(db.DepositToGoal(g.ID, "ada", 20000, "", true))
	must(db.WithdrawFromGoal(g.ID, "ada", 1000, "fees", true))
	must(db.DepositToGoal(g.ID, "ada", 500, "", false))
	other, err := db.CreateGoal("ada", "Trip", 50000, nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	must(db.DepositToGoal(other.ID, "ada", 20000, "", true))
	if err := db.AddTransaction("ada", 40, "savings", "Deposit to Goal [Gone]: old", "expense"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"UPDATE transactions SET goal_id = 0, is_transfer = 0",
		"UPDATE goals SET name = 'Better phone' WHERE name = 'New phone'",
	} {
		if _, err := db.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.db.Exec("UPDATE transactions SET date = ? WHERE note LIKE '%[Trip]%'", time.Now().AddDate(0, 0, -3)); err != nil {
		t.Fatal(err)
	}
	for range 2 { // running it again must change nothing
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
	}
	_, exp, bal, err := db.CalculateTotals("ada")
	if err != nil {
		t.Fatal(err)
	}
	wantMoney(t, "spending", exp, 40) // the deleted goal's deposit is left alone
	wantMoney(t, "balance", bal, 60960)
	deleteGoal(t, db, g.ID, 19000)
	deleteGoal(t, db, other.ID, 20000)
	_, _, bal, _ = db.CalculateTotals("ada")
	wantMoney(t, "balance after deletes", bal, 99960)
}
