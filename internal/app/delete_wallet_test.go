package app

import (
	"fmt"
	"strings"
	"testing"
)

// Deleting a wallet must not change the user's total, and everything in it
// goes to the wallet the user picked.
func TestDeleteWalletKeepsMoney(t *testing.T) {
	app := receiptTestApp(t)
	db := app.DB
	newWallet := func(user, name string, start float64) int {
		t.Helper()
		a, err := db.CreateAccount(user, name, "bank", "₦", "", "", start, false)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	old, dest, other := newWallet("alice", "Old", 1000), newWallet("alice", "Dest", 50), newWallet("alice", "Other", 0)
	foreign := newWallet("bob", "Bob", 0)
	for _, tr := range []struct {
		from, to int
		amt      float64
	}{{old, other, 600}, {old, dest, 100}, {other, old, 25}} {
		if _, err := db.CreateAccountTransfer("alice", tr.from, tr.to, tr.amt, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddTransactionFull("alice", 40, "food", "lunch", "expense", "", old); err != nil {
		t.Fatal(err)
	}
	before := walletTotal(t, db, "alice")

	del := func(to int) int {
		return receiptRequest(app, "DELETE", fmt.Sprintf("/api/accounts/%d?reassign_to=%d", old, to), "alice", "", nil).Code
	}
	if c := del(foreign); c != 400 {
		t.Fatalf("moving money to another user's wallet: code %d", c)
	}
	if c := del(dest); c != 200 {
		t.Fatalf("delete: code %d", c)
	}
	wantMoney(t, "total", walletTotal(t, db, "alice"), before)
	accs, err := db.GetAccounts("alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accs {
		switch a.ID {
		case old:
			t.Error("wallet still exists")
		case dest: // 50 + (1000 - 600 + 25 - 40)
			wantMoney(t, "destination", a.CurrentBalance, 435)
		case other:
			wantMoney(t, "other wallet", a.CurrentBalance, 575)
		}
	}
	page := receiptRequest(app, "GET", "/dashboard", "alice", "", nil).Body.String()
	if !strings.Contains(page, "?reassign_to=") || strings.Contains(page, "reassign_id") {
		t.Error("dashboard does not send the destination as reassign_to")
	}
}
