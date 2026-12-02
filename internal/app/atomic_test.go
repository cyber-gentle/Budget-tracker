package app

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
)

func financialSnapshot(t *testing.T, store *DBStore) string {
	t.Helper()
	snapshot := make(map[string][][]any)
	for _, table := range []string{"goals", "goal_contributions", "transactions", "debts", "subscriptions", "splits", "split_participants"} {
		rows, err := store.db.Query("SELECT * FROM " + table + " ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			snapshot[table] = append(snapshot[table], values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Concurrent operations on the same financial record must preserve its
// integrity: no negative goal balances, no overpaid debts, and no
// double-charged subscriptions (regression tests for the check-then-act
// races that used to read a balance, compute in Go, then blind-write it).
func TestConcurrentMoneyMutationsStayAtomic(t *testing.T) {
	t.Run("concurrent_withdrawals_never_go_negative_or_lose_updates", func(t *testing.T) {
		db := testStore(t)
		if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
			t.Fatal(err)
		}
		goal, err := db.CreateGoal("alice", "Trip", 1000, nil, "", "", "savings")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.DepositToGoal(goal.ID, "alice", 100, "seed", false); err != nil {
			t.Fatal(err)
		}

		const workers, each = 10, 30.0
		start := make(chan struct{})
		var wg sync.WaitGroup
		var mu sync.Mutex
		successes := 0
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := db.WithdrawFromGoal(goal.ID, "alice", each, "w", false); err == nil {
					mu.Lock()
					successes++
					mu.Unlock()
				}
			}()
		}
		close(start)
		wg.Wait()

		var saved float64
		if err := db.db.QueryRow("SELECT saved_amount FROM goals WHERE id = ?", goal.ID).Scan(&saved); err != nil {
			t.Fatal(err)
		}
		if saved < 0 {
			t.Fatalf("saved_amount went negative: %v", saved)
		}
		// No lost updates: the balance must equal exactly what the successful
		// withdrawals account for.
		if want := 100 - float64(successes)*each; saved != want {
			t.Fatalf("saved_amount = %v, want %v (%d successes)", saved, want, successes)
		}
		if successes*int(each) > 100 {
			t.Fatalf("%d withdrawals of %v succeeded from a 100 balance", successes, each)
		}
	})

	t.Run("concurrent_debt_payments_never_overpay", func(t *testing.T) {
		db := testStore(t)
		if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
			t.Fatal(err)
		}
		debt, err := db.CreateDebt("alice", "Bob", "owing_me", 100, nil, "loan")
		if err != nil {
			t.Fatal(err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 5; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, _ = db.RecordDebtPayment(debt.ID, "alice", 40, time.Now(), false)
			}()
		}
		close(start)
		wg.Wait()

		var paid float64
		if err := db.db.QueryRow("SELECT amount_paid FROM debts WHERE id = ?", debt.ID).Scan(&paid); err != nil {
			t.Fatal(err)
		}
		if paid > 100 {
			t.Fatalf("amount_paid = %v exceeds the 100 debt", paid)
		}
		// Each payment is capped in-statement, so the total is a multiple of 40
		// capped at the debt amount.
		if paid != 80 && paid != 100 && paid != 40 && paid != 0 {
			t.Fatalf("amount_paid = %v, want a capped multiple of 40", paid)
		}
	})

	t.Run("concurrent_subscription_pays_never_double_charge", func(t *testing.T) {
		db := testStore(t)
		if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
			t.Fatal(err)
		}
		due := time.Now().AddDate(0, 0, 5)
		sub, err := db.AddSubscription("alice", "Netflix", 15, "entertainment", "monthly", due)
		if err != nil {
			t.Fatal(err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, _ = db.PaySubscription(sub.ID, "alice")
			}()
		}
		close(start)
		wg.Wait()

		// Every recorded charge must correspond to one advance of the due
		// date: the old code could insert two charges while advancing the
		// due date only once (both computed from the same base).
		var charges int
		if err := db.db.QueryRow(
			"SELECT COUNT(*) FROM transactions WHERE username = 'alice' AND type = 'expense' AND note = ?",
			"Netflix (monthly bill)",
		).Scan(&charges); err != nil {
			t.Fatal(err)
		}
		var finalDue time.Time
		if err := db.db.QueryRow("SELECT next_due_date FROM subscriptions WHERE id = ?", sub.ID).Scan(&finalDue); err != nil {
			t.Fatal(err)
		}
		if charges < 1 {
			t.Fatalf("no charge recorded")
		}
		if charges > 2 {
			t.Fatalf("impossible charge count: %d", charges)
		}
		months := int(finalDue.Sub(due).Hours() / (30 * 24))
		if charges == 2 && months < 2 {
			t.Fatalf("double charge with single advance: charges=%d, due advanced %d months", charges, months)
		}
	})
}

func TestFinancialWritesRollback(t *testing.T) {
	for _, tc := range []struct{ name, table, event string }{
		{"deposit", "transactions", "INSERT"}, {"contribution", "goal_contributions", "INSERT"},
		{"withdraw", "transactions", "INSERT"}, {"debt", "transactions", "INSERT"},
		{"subscription", "subscriptions", "UPDATE"}, {"split", "split_participants", "INSERT"},
		{"split_debt", "debts", "INSERT"}, {"settlement", "transactions", "INSERT"},
		{"offset", "debts", "UPDATE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testStore(t)
			goal, err := db.CreateGoal("alice", "Savings", 1000, nil, "", "", "savings")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.DepositToGoal(goal.ID, "alice", 100, "seed", false); err != nil {
				t.Fatal(err)
			}
			debt, err := db.CreateDebt("alice", "Bob", "owing_me", 100, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.CreateDebt("alice", "Bob", "i_owe", 50, nil, ""); err != nil {
				t.Fatal(err)
			}
			sub, err := db.AddSubscription("alice", "Internet", 10, "bills", "monthly", time.Now().AddDate(0, 1, 0))
			if err != nil {
				t.Fatal(err)
			}
			before := financialSnapshot(t, db)
			when := ""
			if tc.name == "offset" {
				when = " WHEN OLD.type = 'i_owe'"
			}
			trigger := fmt.Sprintf("CREATE TRIGGER fail_write BEFORE %s ON %s%s BEGIN SELECT RAISE(ABORT, 'injected failure'); END", tc.event, tc.table, when)
			if _, err = db.db.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "deposit", "contribution":
				_, err = db.DepositToGoal(goal.ID, "alice", 20, "test", true)
			case "withdraw":
				_, err = db.WithdrawFromGoal(goal.ID, "alice", 20, "test", true)
			case "debt":
				_, err = db.RecordDebtPayment(debt.ID, "alice", 20, time.Now(), true)
			case "subscription":
				_, err = db.PaySubscription(sub.ID, "alice")
			case "split", "split_debt":
				_, err = db.CreateSplitExpense("alice", "Lunch", "food", "", 100, time.Now(), "You", true, "equal", []SplitParticipantInput{{Name: "You", IsUser: true, ShareAmount: 50}, {Name: "Bob", ShareAmount: 50}}, true, 0)
			case "settlement":
				_, err = db.SettleContactDebts("alice", "Bob", "full", 0, true)
			case "offset":
				_, err = db.SettleContactDebts("alice", "Bob", "offset_only", 0, false)
			}
			if err == nil {
				t.Fatal("expected injected failure to reach caller")
			}
			if after := financialSnapshot(t, db); after != before {
				t.Fatalf("partial financial update persisted\nbefore: %s\nafter: %s", before, after)
			}
		})
	}
}
