package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) *DBStore {
	t.Helper()
	db, err := NewDBStore("file:"+filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func receiptTestApp(t *testing.T) *App {
	t.Helper()
	t.Chdir(t.TempDir())
	db := testStore(t)
	for _, user := range []string{"alice", "bob"} {
		if _, err := db.db.Exec("INSERT INTO sessions(token,username,expires_at) VALUES (?,?,?)", user+"-token", user, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	return NewApp(db)
}

func receiptRequest(app *App, method, path, user, contentType string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if user != "" {
		r.AddCookie(&http.Cookie{Name: "session", Value: user + "-token"})
	}
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w
}

func TestReceiptFileOwnership(t *testing.T) {
	app := receiptTestApp(t)
	// A receipt from an older version, stored on disk, must keep working.
	if err := os.MkdirAll("uploads/receipts", 0700); err != nil {
		t.Fatal(err)
	}
	path := "/uploads/receipts/private.jpg"
	if err := os.WriteFile("uploads/receipts/private.jpg", []byte("private receipt"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.CreateReceipt("alice", path, "private.jpg", "Shop", 10, 0, 0, nil, "food", ""); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user, path string
		status     int
	}{
		{"", path, 401}, {"bob", path, 404}, {"alice", path, 200},
		{"", "/uploads/receipts/", 401}, {"alice", "/uploads/receipts/", 404},
		{"alice", "/uploads/", 404}, {"alice", "/uploads/receipts/missing.jpg", 404},
	} {
		w := receiptRequest(app, "GET", tc.path, tc.user, "", nil)
		if w.Code != tc.status {
			t.Fatalf("user=%q path=%s status=%d want=%d", tc.user, tc.path, w.Code, tc.status)
		}
		if w.Code == 200 && (w.Body.String() != "private receipt" || w.Header().Get("Cache-Control") != "private, no-store") {
			t.Fatal("incorrect private response")
		}
	}
}

func TestExtensionCORSAllowlist(t *testing.T) {
	approved := "chrome-extension://approved"
	for _, tc := range []struct {
		name, allowed, origin string
		want                  bool
	}{
		{"no_config", "", "chrome-extension://any", false},
		{"wildcard_origin_blocked", approved, "moz-extension://other", false},
		{"approved_allowed", approved, "chrome-extension://APPROVED", true}, // case-insensitive match
		{"full_origin_required", "chrome-extension://approved", "chrome-extension://approvedfake", false},
		{"extension_must_be_listed", approved, "moz-extension://" + approved, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ALLOWED_EXTENSION_ORIGINS", tc.allowed)
			if got := isAllowedOrigin(tc.origin, "spendly.app"); got != tc.want {
				t.Fatalf("isAllowedOrigin(%q) = %v, want %v", tc.origin, got, tc.want)
			}
		})
	}
}

func TestExtensionCORSHeaders(t *testing.T) {
	app := func() *App {
		t.Helper()
		t.Chdir(t.TempDir())
		db := testStore(t)
		if _, err := db.db.Exec("INSERT INTO sessions(token,username,expires_at) VALUES (?,?,?)", "alice-token", "alice", time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return NewApp(db)
	}()

	t.Run("unlisted_extension_rejected", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/dashboard", nil)
		r.Header.Set("Origin", "chrome-extension://evil")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status=%d want=403", w.Code)
		}
		if w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("Allow-Origin must not be reflected for unlisted extensions")
		}
	})

	t.Run("approved_extension_allowed", func(t *testing.T) {
		t.Setenv("ALLOWED_EXTENSION_ORIGINS", "chrome-extension://approved")
		r := httptest.NewRequest("GET", "/dashboard", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: "alice-token"})
		r.Header.Set("Origin", "chrome-extension://approved")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d want=200", w.Code)
		}
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "chrome-extension://approved" {
			t.Fatalf("Allow-Origin = %q", got)
		}
		want := "frame-ancestors 'self' chrome-extension://approved"
		csp := w.Header().Get("Content-Security-Policy")
		if !strings.HasPrefix(csp, want) {
			t.Fatalf("CSP = %q, want prefix %q", csp, want)
		}
		for _, required := range []string{"default-src 'self'", "object-src 'none'", "base-uri 'self'", "form-action 'self'", "script-src 'self' https://cdn.jsdelivr.net", "'wasm-unsafe-eval'"} {
			if !strings.Contains(csp, required) {
				t.Fatalf("CSP missing %q: %q", required, csp)
			}
		}
		if strings.Contains(csp, "'unsafe-eval'") {
			t.Fatalf("CSP must not allow eval: %q", csp)
		}
	})

	t.Run("no_extension_config_blocks_framing", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/dashboard", nil)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		want := "frame-ancestors 'self'"
		if got := w.Header().Get("Content-Security-Policy"); !strings.HasPrefix(got, want) {
			t.Fatalf("CSP = %q, want prefix %q", got, want)
		}
	})
}

func TestDeleteSplitOwnership(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("alice", "alice@test.com", "pass123", "Alice"); err != nil {
		t.Fatal(err)
	}
	if err := db.Signup("bob", "bob@test.com", "pass123", "Bob"); err != nil {
		t.Fatal(err)
	}
	parts := []SplitParticipantInput{
		{Name: "You", ShareAmount: 3000, IsUser: true},
		{Name: "Alice", ShareAmount: 3000, IsUser: false},
	}
	split, err := db.CreateSplitExpense(
		"alice", "Dinner", "Food", "note", 6000, time.Now(), "You", true, "equal", parts, true, 0,
	)
	if err != nil {
		t.Fatal(err)
	}

	countRows := func(table string) int {
		t.Helper()
		var n int
		if err := db.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countRows("splits") + countRows("split_participants") + countRows("debts")

	// Bob must not be able to delete Alice's split — and must leave no
	// partially-deleted children behind (IDOR regression test).
	deleted, err := db.DeleteSplit(split.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if deleted {
		t.Fatal("bob deleted alice's split")
	}
	if after := countRows("splits") + countRows("split_participants") + countRows("debts"); after != before {
		t.Fatalf("bob's delete removed rows: before=%d after=%d", before, after)
	}

	// The owner's delete removes the split and all of its children.
	deleted, err = db.DeleteSplit(split.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !deleted {
		t.Fatal("owner could not delete their own split")
	}
	if after := countRows("splits") + countRows("split_participants") + countRows("debts"); after != 0 {
		t.Fatalf("children survived the owner delete: splits=%d participants=%d debts=%d",
			countRows("splits"), countRows("split_participants"), countRows("debts"))
	}
}

func TestGlobalRequestBodyLimit(t *testing.T) {
	app := receiptTestApp(t)
	// ~9 MiB decoded / ~12.6 MiB JSON body: over the global 11 MiB request
	// cap, but small enough that the receipt scanner itself would accept it —
	// so 413 here proves the global cap engaged.
	payload := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 9<<20))
	body, err := json.Marshal(map[string]string{"image_base64": payload})
	if err != nil {
		t.Fatal(err)
	}
	w := receiptRequest(app, "POST", "/api/receipts/scan", "alice", "application/json", body)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d want=413", w.Code)
	}
}

func TestLogoutRequiresPost(t *testing.T) {
	app := receiptTestApp(t)

	// GET must not log the user out (CSRF via top-level navigation).
	r := httptest.NewRequest("GET", "/api/logout", nil)
	r.AddCookie(&http.Cookie{Name: "session", Value: "alice-token"})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET logout status=%d want=405", w.Code)
	}
	var alive int
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE token = 'alice-token'").Scan(&alive); err != nil {
		t.Fatal(err)
	}
	if alive != 1 {
		t.Fatal("GET revoked the session")
	}

	// POST revokes the session and clears the cookie.
	r = httptest.NewRequest("POST", "/api/logout", nil)
	r.AddCookie(&http.Cookie{Name: "session", Value: "alice-token"})
	w = httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("POST logout status=%d want=303", w.Code)
	}
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM sessions WHERE token = 'alice-token'").Scan(&alive); err != nil {
		t.Fatal(err)
	}
	if alive != 0 {
		t.Fatal("POST did not revoke the session")
	}
	foundCookie := false
	for _, c := range w.Result().Cookies() {
		if c.Name == "session" && c.MaxAge < 0 {
			foundCookie = true
		}
	}
	if !foundCookie {
		t.Fatal("POST logout did not clear the session cookie")
	}
}

func TestTransactionAccountOwnership(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Signup("bob", "bob@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	accounts, err := db.GetAccounts("bob")
	if err != nil || len(accounts) == 0 {
		t.Fatalf("bob accounts: %v (%d)", err, len(accounts))
	}
	bobAccountID := accounts[0].ID
	aliceAccounts, err := db.GetAccounts("alice")
	if err != nil || len(aliceAccounts) == 0 {
		t.Fatal(err)
	}

	// Attaching a transaction to another user's account must be rejected.
	if err := db.AddTransactionFull("alice", 100, "food", "note", "expense", "", bobAccountID); err == nil {
		t.Fatal("add with bob's account_id succeeded for alice")
	}
	if _, err := db.AddTransactionWithReceipt("alice", 100, "food", "note", "expense", "", bobAccountID, "/uploads/receipts/x.jpg"); err == nil {
		t.Fatal("receipt add with bob's account_id succeeded for alice")
	}
	if _, err := db.UpdateTransactionFull(0, "alice", 100, "food", "note", "expense", "", bobAccountID); err == nil {
		t.Fatal("update with bob's account_id passed validation")
	}

	// Her own account and "no account" still work.
	if err := db.AddTransactionFull("alice", 100, "food", "note", "expense", "", aliceAccounts[0].ID); err != nil {
		t.Fatalf("own account rejected: %v", err)
	}
	if err := db.AddTransactionFull("alice", 100, "food", "note", "expense", "", 0); err != nil {
		t.Fatalf("no-account rejected: %v", err)
	}
}

func TestNonFiniteMoneyRejected(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	goal, err := db.CreateGoal("alice", "Trip", 1000, nil, "", "", "savings")
	if err != nil {
		t.Fatal(err)
	}
	debt, err := db.CreateDebt("alice", "Bob", "owing_me", 100, nil, "loan")
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().AddDate(0, 0, 5)
	if _, err := db.AddSubscription("alice", "Netflix", 15, "entertainment", "monthly", due); err != nil {
		t.Fatal(err)
	}

	bad := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
	for _, v := range bad {
		if err := db.SetBudget("alice", "food", v); err == nil {
			t.Fatalf("SetBudget accepted %v", v)
		}
		if _, err := db.CreateGoal("alice", "G2", v, nil, "", "", "savings"); err == nil {
			t.Fatalf("CreateGoal accepted %v", v)
		}
		if _, err := db.DepositToGoal(goal.ID, "alice", v, "d", false); err == nil {
			t.Fatalf("DepositToGoal accepted %v", v)
		}
		if _, err := db.WithdrawFromGoal(goal.ID, "alice", v, "w", false); err == nil {
			t.Fatalf("WithdrawFromGoal accepted %v", v)
		}
		if _, err := db.RecordDebtPayment(debt.ID, "alice", v, time.Now(), false); err == nil {
			t.Fatalf("RecordDebtPayment accepted %v", v)
		}
		if _, err := db.AddSubscription("alice", "S2", v, "bills", "monthly", due); err == nil {
			t.Fatalf("AddSubscription accepted %v", v)
		}
		if _, err := db.CreateDebt("alice", "C2", "i_owe", v, nil, ""); err == nil {
			t.Fatalf("CreateDebt accepted %v", v)
		}
		if _, err := db.CreateAccount("alice", "W2", "bank", "₦", "", "", v, false); err == nil {
			t.Fatalf("CreateAccount accepted %v", v)
		}
		if _, err := db.CreateAccountTransfer("alice", 1, 2, v, "x"); err == nil {
			t.Fatalf("CreateAccountTransfer accepted %v", v)
		}
		splitParts := []SplitParticipantInput{
			{Name: "You", IsUser: true, ShareAmount: 50},
			{Name: "Bob", ShareAmount: 50},
		}
		if _, err := db.CreateSplitExpense("alice", "NaN split", "food", "", v, time.Now(), "You", true, "equal", splitParts, false, 0); err == nil {
			t.Fatalf("CreateSplitExpense accepted %v", v)
		}
	}

	// The surviving goal row must still hold a clean number.
	var saved float64
	if err := db.db.QueryRow("SELECT saved_amount FROM goals WHERE id = ?", goal.ID).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if math.IsNaN(saved) || math.IsInf(saved, 0) {
		t.Fatalf("goal saved_amount corrupted: %v", saved)
	}
}

func TestCSVFormulaInjectionNeutralized(t *testing.T) {
	app := receiptTestApp(t)
	if err := app.DB.AddTransactionFull("alice", 100, "food", "=HYPERLINK(\"http://evil\",\"click\")", "expense", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.CreateAccount("alice", "-Danger Wallet", "bank", "₦", "", "", 0, false); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.AddTransactionFull("alice", 100, "food", "@SUM(1)", "expense", "", 0); err != nil {
		t.Fatal(err)
	}

	w := receiptRequest(app, "GET", "/api/export", "alice", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("export status=%d", w.Code)
	}
	csvOut := w.Body.String()
	for _, line := range strings.Split(csvOut, "\n") {
		for _, field := range strings.Split(line, ",") {
			if strings.HasPrefix(field, "=") || strings.HasPrefix(field, "+") || strings.HasPrefix(field, "@") {
				t.Fatalf("unsanitized formula cell in export: %q", field)
			}
		}
	}
	if !strings.Contains(csvOut, "'=HYPERLINK") {
		t.Fatalf("expected sanitized note in export, got: %s", csvOut)
	}
}

func TestSignupUsernameCharset(t *testing.T) {
	db := testStore(t)
	for _, name := range []string{"ab", "a_b-c.d", "User123"} {
		if err := db.Signup(name, name+"@example.com", "secret1"); err != nil {
			t.Fatalf("valid username %q rejected: %v", name, err)
		}
	}
	for _, name := range []string{"a", "has space", "quo\"te", "new\r\nline", strings.Repeat("x", 33), "semi;colon"} {
		if err := db.Signup(name, "x@example.com", "secret1"); err == nil {
			t.Fatalf("dangerous username %q accepted", name)
		}
	}
}

func TestExpiredSessionsCleanup(t *testing.T) {
	db := testStore(t)
	if err := db.Signup("alice", "alice@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Signup("bob", "bob@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	// One live session, two expired ones.
	if _, err := db.db.Exec("INSERT INTO sessions(token,username,expires_at) VALUES ('live','alice',?)", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("INSERT INTO sessions(token,username,expires_at) VALUES ('dead1','alice',?)", time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("INSERT INTO sessions(token,username,expires_at) VALUES ('dead2','bob',?)", time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	n, err := db.CleanupExpiredSessions()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("removed %d sessions, want 2", n)
	}
	var count int
	if err := db.db.QueryRow("SELECT COUNT(1) FROM sessions").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("sessions remaining=%d, want 1 (the live one)", count)
	}
}

func TestResolveDatabaseDriverSelection(t *testing.T) {
	t.Run("libsql_url_uses_libsql_driver_without_local_pragmas", func(t *testing.T) {
		// Regression: the pragma pass ran before the remote-URL branch, so a
		// libsql DSN got local pragmas appended and the sqlite driver opened
		// the remote URL as a file (CANTOPEN 14) — every deployment crashed.
		driver, dsn := resolveDatabase("libsql://spendly-db.turso.io", "tok123")
		if driver != "libsql" {
			t.Fatalf("driver = %q, want libsql", driver)
		}
		if strings.Contains(dsn, "_pragma") {
			t.Fatalf("local pragmas leaked into libsql DSN: %s", dsn)
		}
		if !strings.Contains(dsn, "authToken=tok123") {
			t.Fatalf("authToken missing from DSN: %s", dsn)
		}
	})

	t.Run("https_url_uses_libsql_driver", func(t *testing.T) {
		driver, dsn := resolveDatabase("https://spendly-db.turso.io", "")
		if driver != "libsql" {
			t.Fatalf("driver = %q, want libsql", driver)
		}
		if strings.Contains(dsn, "_pragma") {
			t.Fatalf("local pragmas leaked into libsql DSN: %s", dsn)
		}
	})

	t.Run("empty_url_falls_back_to_local_sqlite_with_pragmas", func(t *testing.T) {
		t.Setenv("TURSO_DATABASE_URL", "")
		t.Setenv("TURSO_AUTH_TOKEN", "")
		t.Setenv("VERCEL", "1")
		driver, dsn := resolveDatabase("", "")
		if driver != "sqlite" {
			t.Fatalf("driver = %q, want sqlite", driver)
		}
		want := "file:/tmp/spendly.db?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
		if dsn != want {
			t.Fatalf("dsn = %q, want %q", dsn, want)
		}
	})

	t.Run("empty_url_outside_vercel_uses_cwd", func(t *testing.T) {
		t.Setenv("TURSO_DATABASE_URL", "")
		t.Setenv("TURSO_AUTH_TOKEN", "")
		t.Setenv("VERCEL", "")
		t.Setenv("AWS_LAMBDA_FUNCTION_NAME", "")
		driver, dsn := resolveDatabase("", "")
		if driver != "sqlite" {
			t.Fatalf("driver = %q, want sqlite", driver)
		}
		if !strings.HasPrefix(dsn, "file:spendly.db") {
			t.Fatalf("dsn = %q, want file:spendly.db variant", dsn)
		}
	})

	t.Run("local_file_url_gets_pragmas_and_stays_sqlite", func(t *testing.T) {
		driver, dsn := resolveDatabase("file:/data/spendly.db", "")
		if driver != "sqlite" {
			t.Fatalf("driver = %q, want sqlite", driver)
		}
		if !strings.Contains(dsn, "busy_timeout(5000)") || !strings.Contains(dsn, "journal_mode(WAL)") {
			t.Fatalf("pragmas missing: %s", dsn)
		}
	})

	t.Run("url_with_own_pragmas_is_left_alone", func(t *testing.T) {
		driver, dsn := resolveDatabase("file:/data/spendly.db?_pragma=busy_timeout(9999)", "")
		if driver != "sqlite" {
			t.Fatalf("driver = %q, want sqlite", driver)
		}
		if !strings.Contains(dsn, "busy_timeout(9999)") {
			t.Fatalf("existing pragma overwritten: %s", dsn)
		}
	})
}

func TestDateValidation(t *testing.T) {
	app := receiptTestApp(t)
	form := "application/x-www-form-urlencoded"

	// Invalid date must be rejected, not silently saved with today's date.
	w := receiptRequest(app, "POST", "/api/transactions", "alice", form,
		[]byte("amount=100&type=expense&date=not-a-date"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid date status=%d want=400", w.Code)
	}

	// Empty date falls back to today; a valid date is stored as-is.
	w = receiptRequest(app, "POST", "/api/transactions", "alice", form,
		[]byte("amount=100&type=expense"))
	if w.Code != http.StatusOK {
		t.Fatalf("empty date status=%d want=200", w.Code)
	}
	var stored string
	if err := app.DB.db.QueryRow("SELECT date FROM transactions ORDER BY id DESC LIMIT 1").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format("2006-01-02")
	if !strings.HasPrefix(stored, today) {
		t.Fatalf("empty date stored as %s, want today %s", stored, today)
	}

	w = receiptRequest(app, "POST", "/api/transactions", "alice", form,
		[]byte("amount=100&type=expense&date=2026-03-15"))
	if w.Code != http.StatusOK {
		t.Fatalf("valid date status=%d want=200", w.Code)
	}
	if err := app.DB.db.QueryRow("SELECT date FROM transactions ORDER BY id DESC LIMIT 1").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, "2026-03-15") {
		t.Fatalf("valid date stored as %s, want 2026-03-15", stored)
	}
}

func TestMicrophonePermissionPolicy(t *testing.T) {
	app := receiptTestApp(t)
	w := receiptRequest(app, "GET", "/dashboard", "alice", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d", w.Code)
	}
	want := "camera=(self), microphone=(self), geolocation=(), payment=()"
	if got := w.Header().Get("Permissions-Policy"); got != want {
		t.Fatalf("Permissions-Policy = %q, want %q", got, want)
	}
}

func TestReceiptUploadLimits(t *testing.T) {
	app := receiptTestApp(t)
	for _, tc := range []struct {
		name   string
		size   int
		status int
	}{
		{"small", 32, 201}, {"at_limit", maxReceiptFileBytes, 201},
		{"over_file_limit", maxReceiptFileBytes + 1, 413}, {"over_body_limit", maxReceiptFileBytes + (2 << 20), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, err := writer.CreateFormFile("file", "receipt.jpg")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = part.Write(bytes.Repeat([]byte("x"), tc.size)); err != nil {
				t.Fatal(err)
			}
			writer.Close()
			w := receiptRequest(app, "POST", "/api/receipts/scan", "alice", writer.FormDataContentType(), body.Bytes())
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	for _, tc := range []struct {
		name, data string
		status     int
	}{
		{"valid_base64", base64.StdEncoding.EncodeToString([]byte("image")), 201},
		{"invalid_base64", "!invalid!", 400},
		{"large_base64", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), maxReceiptFileBytes+1)), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]string{"image_base64": tc.data})
			if err != nil {
				t.Fatal(err)
			}
			w := receiptRequest(app, "POST", "/api/receipts/scan", "alice", "application/json", body)
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
	// A valid JSON prefix must not bypass the request cap via trailing data.
	body := []byte(`{}` + strings.Repeat(" ", base64.StdEncoding.EncodedLen(maxReceiptFileBytes)+(2<<20)))
	if w := receiptRequest(app, "POST", "/api/receipts/scan", "alice", "application/json", body); w.Code != 413 {
		t.Fatalf("oversized JSON status=%d", w.Code)
	}
	var files, count int
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM receipt_files").Scan(&files); err != nil {
		t.Fatal(err)
	}
	if files != 3 {
		t.Fatalf("rejected uploads left files: %d", files)
	}
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM receipts").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("rejected uploads created records: %d", count)
	}
}

func TestTrustedProxyClientIP(t *testing.T) {
	for _, tc := range []struct{ name, trusted, peer, xff, real, want string }{
		{"direct", "", "192.0.2.1:1234", "198.51.100.1", "203.0.113.1", "192.0.2.1"},
		{"untrusted_peer", "10.0.0.0/8", "192.0.2.1:1234", "198.51.100.1", "", "192.0.2.1"},
		{"trusted_chain", "10.0.0.0/8", "10.0.0.1:1234", "spoofed, 198.51.100.1, 10.0.0.2", "", "198.51.100.1"},
		{"invalid_header", "10.0.0.0/8", "10.0.0.1:1234", "arbitrary-value", "", "10.0.0.1"},
		{"real_ip", "10.0.0.0/8", "10.0.0.1:1234", "", "198.51.100.1", "198.51.100.1"},
		{"ipv6", "", "[2001:db8::1]:1234", "198.51.100.1", "", "2001:db8::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VERCEL", "")
			t.Setenv("TRUSTED_PROXY_CIDRS", tc.trusted)
			r := httptest.NewRequest("POST", "/api/login", nil)
			r.RemoteAddr = tc.peer
			r.Header.Set("X-Forwarded-For", tc.xff)
			r.Header.Set("X-Real-IP", tc.real)
			if got := GetClientIP(r); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestSpoofedHeadersDoNotBypassLoginLimit(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	app := receiptTestApp(t)
	for i := 0; i < 21; i++ {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(""))
		r.RemoteAddr = "192.0.2.1:1234"
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i))
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if i == 20 && w.Code != 429 {
			t.Fatalf("status=%d want=429", w.Code)
		}
	}
}
