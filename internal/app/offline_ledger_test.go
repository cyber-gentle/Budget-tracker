package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOfflineLedgerUsesPublicShellAndPrivateSnapshot(t *testing.T) {
	app := offlineTestApp(t)
	profile := enableTestOffline(t, app, "alice")
	w := receiptRequest(app, "GET", "/api/offline/ledger", "", "", nil)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous snapshot: %d", w.Code)
	}
	entry := offlineEntry{Profile: profile.Profile, ID: "7af3bbe0-54b6-4ccb-815a-58cc6b59d957", Wallet: profile.Wallets[0].ID, Currency: "NGN", AmountMinor: 100025, Type: "expense", Date: "2026-12-06", Note: "Test private ledger entry", Category: "food", Tags: "market"}
	if w := offlineTestSync(app, "alice", entry); w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = receiptRequest(app, "GET", "/api/offline/ledger", "alice", "", nil)
	var snap struct {
		Profile string
		Data    map[string]json.RawMessage
	}
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &snap) != nil || snap.Profile != profile.Profile {
		t.Fatalf("snapshot failed: %d %s", w.Code, w.Body)
	}
	var rows []struct {
		Transaction
		Revision string `json:"offline_revision"`
	}
	if err := json.Unmarshal(snap.Data["/api/transactions"], &rows); err != nil || len(rows) != 1 || rows[0].Category != "food" || rows[0].Tags != "market" || !offlineProfileID.MatchString(rows[0].Revision) {
		t.Fatalf("ledger rows: %v %v", rows, err)
	}
	for _, path := range []string{"/offline-shell/dashboard", "/offline-shell/transactions"} {
		w := httptest.NewRecorder()
		app.Mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `name="spendly-offline-shell"`) || strings.Contains(w.Body.String(), entry.Note) || strings.Contains(w.Body.String(), profile.Profile) || strings.Contains(w.Body.String(), `id="page-data"`) {
			t.Fatalf("bad shell at %s: %d", path, w.Code)
		}
	}
}

func TestOfflineLedgerReconcilesWritesAndTransfers(t *testing.T) {
	app := offlineTestApp(t)
	profile := enableTestOffline(t, app, "alice")
	other := enableTestOffline(t, app, "bob")
	get := func() []Transaction {
		rows, err := app.DB.GetTransactions("alice")
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	entry := offlineEntry{Profile: profile.Profile, ID: "8af3bbe0-54b6-4ccb-815a-58cc6b59d957", Wallet: profile.Wallets[0].ID, Currency: "NGN", AmountMinor: 100000, Type: "expense", Date: "2026-12-06", Note: "Original"}
	post := func(entry offlineEntry, want int) {
		if w := offlineTestSync(app, "alice", entry); w.Code != want {
			t.Fatalf("sync %q: want %d, got %d %s", entry.Operation, want, w.Code, w.Body)
		}
	}
	post(entry, 200)
	original := get()[0]
	edit := entry
	edit.Operation, edit.Target, edit.Revision, edit.ID, edit.Note = "update", original.ID, offlineRevision(original), "9af3bbe0-54b6-4ccb-815a-58cc6b59d957", "Edited on phone"
	if w := offlineTestSync(app, "bob", edit); w.Code != 403 {
		t.Fatalf("foreign account: %d %s", w.Code, w.Body)
	}
	post(edit, 200)
	post(edit, 200)
	if rows := get(); len(rows) != 1 || rows[0].Note != edit.Note {
		t.Fatalf("updated rows: %v", rows)
	}
	remove := offlineEntry{Profile: entry.Profile, ID: "0af3bbe0-54b6-4ccb-815a-58cc6b59d957", Operation: "delete", Target: original.ID, Revision: offlineRevision(original)}
	post(remove, 409) // Old snapshot cannot overwrite the change from another device.
	if len(get()) != 1 {
		t.Fatal("stale deletion changed ledger")
	}
	remove.Revision = offlineRevision(get()[0])
	post(remove, 200)
	post(remove, 200)
	if len(get()) != 0 {
		t.Fatal("transaction was not deleted")
	}
	move := offlineEntry{Profile: entry.Profile, ID: "1af3bbe0-54b6-4ccb-815a-58cc6b59d957", Operation: "transfer", Wallet: profile.Wallets[0].ID, ToWallet: other.Wallets[0].ID, Currency: "NGN", AmountMinor: 350099, Date: entry.Date}
	post(move, 409)
	move.ToWallet = profile.Wallets[1].ID
	post(move, 200)
	post(move, 200)
	transfers, err := app.DB.GetAccountTransfers("alice", 10)
	if err != nil || len(transfers) != 1 || transfers[0].Amount != 3500.99 || transfers[0].ToAccountID != move.ToWallet {
		t.Fatalf("transfer not atomic or idempotent: %v %v", transfers, err)
	}
	accounts, err := app.DB.GetAccounts("alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range accounts {
		if (a.ID == move.Wallet && a.CurrentBalance != -3500.99) || (a.ID == move.ToWallet && a.CurrentBalance != 3500.99) {
			t.Fatalf("wallet balance: %v", a)
		}
	}
}

func TestOfflineLedgerWalletLifecycleAndDependentEntries(t *testing.T) {
	app := offlineTestApp(t)
	profile := enableTestOffline(t, app, "alice")
	post := func(entry offlineEntry, want int) {
		if w := offlineTestSync(app, "alice", entry); w.Code != want {
			t.Fatalf("sync %q: want %d, got %d %s", entry.Operation, want, w.Code, w.Body)
		}
	}
	create := offlineEntry{Profile: profile.Profile, ID: "2af3bbe0-54b6-4ccb-815a-58cc6b59d957", Operation: "wallet-create", WalletData: &offlineWalletDetails{Name: "Phone wallet", Type: "cash", Currency: "NGN"}}
	post(create, 200)
	post(create, 200)
	wallets, err := app.DB.GetAccounts("alice")
	if err != nil || len(wallets) != 4 {
		t.Fatalf("wallet creation duplicated or missing: %v %v", wallets, err)
	}
	var wallet Account
	for _, a := range wallets {
		if a.Name == "Phone wallet" {
			wallet = a
		}
	}
	if wallet.ID == 0 {
		t.Fatal("created wallet missing")
	}
	update := offlineEntry{Profile: profile.Profile, ID: "3af3bbe0-54b6-4ccb-815a-58cc6b59d957", Operation: "wallet-update", WalletData: &offlineWalletDetails{Name: "Renamed wallet", Type: "cash", Currency: "NGN"}, Target: wallet.ID, Revision: walletRevision(wallet)}
	post(update, 200)
	remove := offlineEntry{Profile: profile.Profile, ID: "4af3bbe0-54b6-4ccb-815a-58cc6b59d957", Operation: "wallet-delete", Target: wallet.ID, Revision: walletRevision(wallet)}
	post(remove, 409)
	current, err := app.DB.GetAccountByID(wallet.ID, "alice")
	if err != nil || current.Name != "Renamed wallet" {
		t.Fatalf("updated wallet: %v %v", current, err)
	}
	remove.Revision = walletRevision(*current)
	dependent := offlineEntry{Profile: profile.Profile, ID: "5af3bbe0-54b6-4ccb-815a-58cc6b59d957", WalletRef: create.ID, Currency: "NGN", AmountMinor: 1899, Type: "expense", Date: "2026-12-06"}
	post(dependent, 200)
	post(dependent, 200)
	rows, err := app.DB.GetTransactions("alice")
	if err != nil || len(rows) != 1 || rows[0].AccountID != wallet.ID {
		t.Fatalf("wallet dependency: %v %v", rows, err)
	}
	post(remove, 409) // Never move activity from a stale phone snapshot.
	if ok, err := app.DB.DeleteTransaction(rows[0].ID, "alice"); err != nil || !ok {
		t.Fatalf("test setup: %v %v", ok, err)
	}
	post(remove, 200)
	post(remove, 200)
	if _, err := app.DB.GetAccountByID(wallet.ID, "alice"); err == nil {
		t.Fatal("empty wallet still exists")
	}
}
