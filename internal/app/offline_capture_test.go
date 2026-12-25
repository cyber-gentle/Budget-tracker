package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type offlineTestProfile struct {
	Profile string
	Wallets []struct {
		ID             int
		Name, Currency string
	}
}

func offlineTestApp(t *testing.T) *App {
	t.Helper()
	app := receiptTestApp(t)
	for _, username := range []string{"alice", "bob"} {
		if err := app.DB.Signup(username, username+"@example.test", "secret123"); err != nil {
			t.Fatal(err)
		}
	}
	return app
}

func enableTestOffline(t *testing.T, app *App, user string) offlineTestProfile {
	t.Helper()
	w := receiptRequest(app, "POST", "/api/offline/profile", user, "application/json", []byte(`{}`))
	var profile offlineTestProfile
	if err := json.Unmarshal(w.Body.Bytes(), &profile); err != nil || w.Code != 200 || !offlineProfileID.MatchString(profile.Profile) || len(profile.Wallets) != 3 {
		t.Fatalf("setup: %d %s %v", w.Code, w.Body, err)
	}
	if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "balance") {
		t.Fatalf("setup sent unexpected data: %s", w.Body)
	}
	return profile
}

func offlineTestSync(app *App, user string, entry offlineEntry) *httptest.ResponseRecorder {
	body, _ := json.Marshal(entry)
	return receiptRequest(app, "POST", "/api/offline/sync", user, "application/json", body)
}

func TestOfflineCaptureSyncIsAccountBoundAndIdempotent(t *testing.T) {
	app := offlineTestApp(t)
	if w := receiptRequest(app, "GET", "/api/offline/profile", "alice", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"profile":null`) {
		t.Fatalf("before setup: %d %s", w.Code, w.Body)
	}
	alice := enableTestOffline(t, app, "alice")
	bob := enableTestOffline(t, app, "bob")
	if again := enableTestOffline(t, app, "alice"); again.Profile != alice.Profile {
		t.Fatal("setup changed the existing ID")
	}
	entry := offlineEntry{Profile: alice.Profile, ID: "4af3bbe0-54b6-4ccb-815a-58cc6b59d957", Wallet: alice.Wallets[0].ID, Currency: "NGN", AmountMinor: 350099, Type: "expense", Date: "2026-12-06", Note: "  Bus fare "}
	for _, tc := range []struct {
		user string
		code int
	}{{"", 401}, {"bob", 403}} {
		if w := offlineTestSync(app, tc.user, entry); w.Code != tc.code {
			t.Fatalf("%q: %d %s", tc.user, w.Code, w.Body)
		}
	}
	invalid := entry
	invalid.Wallet = bob.Wallets[0].ID
	if w := offlineTestSync(app, "alice", invalid); w.Code != 409 {
		t.Fatalf("foreign wallet: %d %s", w.Code, w.Body)
	}
	invalid = entry
	invalid.Currency = "USD"
	if w := offlineTestSync(app, "alice", invalid); w.Code != 409 {
		t.Fatalf("wrong wallet currency: %d %s", w.Code, w.Body)
	}
	invalid = entry
	invalid.Date = "2026-02-30"
	if w := offlineTestSync(app, "alice", invalid); w.Code != 400 {
		t.Fatalf("invalid date: %d %s", w.Code, w.Body)
	}

	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		wg.Go(func() { results <- offlineTestSync(app, "alice", entry) })
	}
	wg.Wait()
	close(results)
	for w := range results {
		if w.Code != 200 || !strings.Contains(w.Body.String(), entry.ID) {
			t.Fatalf("sync: %d %s", w.Code, w.Body)
		}
	}
	txs, err := app.DB.GetTransactions("alice")
	if err != nil || len(txs) != 1 || txs[0].Amount != 3500.99 || txs[0].Category != "other" || txs[0].Note != "Bus fare" || txs[0].AccountID != entry.Wallet || txs[0].Date.Format("2006-01-02") != entry.Date {
		t.Fatalf("saved transactions: %+v %v", txs, err)
	}
	if txs, err := app.DB.GetTransactions("bob"); err != nil || len(txs) != 0 {
		t.Fatalf("wrong account got an entry: %+v %v", txs, err)
	}
	invalid = entry
	invalid.AmountMinor++
	if w := offlineTestSync(app, "alice", invalid); w.Code != 409 {
		t.Fatalf("changed replay: %d %s", w.Code, w.Body)
	}
	if ok, err := app.DB.DeleteTransaction(txs[0].ID, "alice"); err != nil || !ok {
		t.Fatalf("delete: %v %v", ok, err)
	}
	if w := offlineTestSync(app, "alice", entry); w.Code != 200 {
		t.Fatalf("retry after delete: %d %s", w.Code, w.Body)
	}
	if txs, err := app.DB.GetTransactions("alice"); err != nil || len(txs) != 0 {
		t.Fatalf("retry resurrected a deleted transaction: %+v %v", txs, err)
	}
}

func TestOfflineCaptureServerValidationAndAccountDeletion(t *testing.T) {
	app := offlineTestApp(t)
	alice := enableTestOffline(t, app, "alice")
	t.Setenv("ALLOWED_ORIGINS", "https://allowed.example")
	r := httptest.NewRequest(http.MethodPost, "/api/offline/profile", strings.NewReader(`{}`))
	r.Header.Set("Origin", "https://allowed.example")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: "session", Value: "alice-token"})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("allowed origin still cannot enable offline: %d %s", w.Code, w.Body)
	}
	entry := offlineEntry{Profile: alice.Profile, ID: "4af3bbe0-54b6-4ccb-815a-58cc6b59d957", Wallet: alice.Wallets[0].ID, Currency: "NGN", AmountMinor: 125, Type: "income", Date: "2026-12-06"}
	if w := offlineTestSync(app, "alice", entry); w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body)
	}
	if err := app.DB.DeleteUser("alice", "secret123"); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"SELECT COUNT(*) FROM offline_capture_profiles WHERE username = 'alice'", "SELECT COUNT(*) FROM offline_capture_posts WHERE username = 'alice'"} {
		var count int
		if err := app.DB.db.QueryRow(query).Scan(&count); err != nil || count != 0 {
			t.Fatalf("account deletion left offline data: %d %v", count, err)
		}
	}
}
