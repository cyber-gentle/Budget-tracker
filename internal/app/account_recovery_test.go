package app

import (
	"bufio"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http/httptest"
	"net/mail"
	"os"
	"strings"
	"testing"
	"time"
)

func recoveryTestApp(t *testing.T) (*App, func(path, user string, body map[string]string) *httptest.ResponseRecorder) {
	t.Helper()
	app := receiptTestApp(t)
	for _, u := range []string{"alice", "bob"} {
		if err := app.DB.Signup(u, u+"@example.com", "oldpass1"); err != nil {
			t.Fatal(err)
		}
	}
	return app, func(path, user string, body map[string]string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		return receiptRequest(app, "POST", path, user, "application/json", b)
	}
}

func TestPasswordResetFlow(t *testing.T) {
	app, post := recoveryTestApp(t)
	t.Setenv("APP_BASE_URL", "https://money.example.com")
	var to, body, html string
	sent := 0
	app.sendMail = func(rcpt, _, b, h string) error { to, body, html, sent = rcpt, b, h, sent+1; return nil }

	known := post("/api/password/forgot", "", map[string]string{"email": "Alice@Example.com"})
	if known.Code != 200 || sent != 1 || to != "alice@example.com" {
		t.Fatalf("code %d, sent %d to %q", known.Code, sent, to)
	}
	unknown := post("/api/password/forgot", "", map[string]string{"email": "nobody@example.com"})
	if unknown.Code != 200 || sent != 1 || unknown.Body.String() != known.Body.String() {
		t.Fatal("the reply reveals whether an account exists")
	}
	_, after, ok := strings.Cut(body, "https://money.example.com/reset-password#token=")
	if !ok {
		t.Fatalf("no reset link in %q", body)
	}
	token, _, _ := strings.Cut(after, "\n")
	if strings.Count(html, `href="https://money.example.com/reset-password#token=`+token+`"`) != 1 || strings.Contains(html, ">https://") {
		t.Errorf("designed email should hold one link, with the address hidden: %s", html)
	}
	for _, s := range []string{body, html, known.Body.String()} {
		if !strings.Contains(s, "10 minutes") {
			t.Errorf("no expiry in %q", s)
		}
	}
	var expires int64
	app.DB.db.QueryRow("SELECT expires_at FROM password_resets").Scan(&expires)
	if left := time.Until(time.Unix(expires, 0)); left > 10*time.Minute || left < 9*time.Minute {
		t.Errorf("link lasts %v", left)
	}
	var stored int
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM password_resets WHERE token_hash = ?", token).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("token stored in the clear (%d, %v)", stored, err)
	}

	if w := post("/api/password/reset", "", map[string]string{"token": token, "password": "short"}); w.Code != 400 {
		t.Fatalf("short password: %d", w.Code)
	}
	if w := post("/api/password/reset", "", map[string]string{"token": token, "password": "newpass1"}); w.Code != 200 {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if _, err := app.DB.Login("alice", "oldpass1"); err == nil {
		t.Error("old password still works")
	}
	if _, err := app.DB.Login("alice", "newpass1"); err != nil {
		t.Errorf("new password rejected: %v", err)
	}
	if _, ok := app.DB.ValidateSession("alice-token"); ok {
		t.Error("existing session survived the reset")
	}
	if _, ok := app.DB.ValidateSession("bob-token"); !ok {
		t.Error("another user was signed out")
	}
	if w := post("/api/password/reset", "", map[string]string{"token": token, "password": "again123"}); w.Code != 400 {
		t.Errorf("token worked twice: %d", w.Code)
	}
}

func TestPasswordResetExpiryAndSetup(t *testing.T) {
	app, post := recoveryTestApp(t)
	token, err := app.DB.CreatePasswordReset("alice@example.com")
	if err != nil || token == "" {
		t.Fatal(token, err)
	}
	if _, err := app.DB.db.Exec("UPDATE password_resets SET expires_at = ?", time.Now().Add(-time.Second).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.ResetPassword(token, "newpass1"); err != errResetInvalid {
		t.Errorf("expired token: %v", err)
	}

	app.sendMail = nil
	if w := post("/api/password/forgot", "", map[string]string{"email": "alice@example.com"}); w.Code != 503 {
		t.Errorf("without mail settings: %d", w.Code)
	}
	if page := receiptRequest(app, "GET", "/forgot-password", "", "", nil).Body.String(); !strings.Contains(page, "available yet") || strings.Contains(page, "forgot-form") {
		t.Error("page offers a reset that can't work")
	}
	app.sendMail = func(string, string, string, string) error { return nil }
	for env, want := range map[string]bool{"https://a.example": true, "http://localhost:8080": true, "http://a.example": false, "a.example": false, "": false} {
		t.Setenv("APP_BASE_URL", env)
		if got := app.passwordResetEnabled(); got != want {
			t.Errorf("APP_BASE_URL=%q enabled=%v, want %v", env, got, want)
		}
	}
	t.Setenv("APP_BASE_URL", "https://a.example")
	for i := 0; i < 6; i++ {
		w := post("/api/password/forgot", "", map[string]string{"email": "bob@example.com"})
		if want := map[bool]int{true: 200, false: 429}[i < 5]; w.Code != want {
			t.Errorf("request %d: %d, want %d", i+1, w.Code, want)
		}
	}
}

// Talks to a minimal local SMTP server to check what is really sent.
func TestSendMail(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 test")
		var all strings.Builder
		inData := false
		for sc := bufio.NewScanner(c); sc.Scan(); {
			line := sc.Text()
			all.WriteString(line + "\n")
			switch {
			case inData && line == ".":
				inData = false
				say("250 ok")
			case inData:
			case line == "DATA":
				inData = true
				say("354 go")
			case line == "QUIT":
				say("221 bye")
				got <- all.String()
				return
			default:
				say("250 ok")
			}
		}
	}()
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	if err := sendMail(host, port, "", "", "Spendly <no-reply@example.com>", "ada@example.com", "Hi", "line one\nline two", "<p>"+strings.Repeat("₦ long ", 300)+"</p>"); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-got:
		for _, want := range []string{"MAIL FROM:<no-reply@example.com>", "RCPT TO:<ada@example.com>", "Subject: Hi", "line one\nline two"} {
			if !strings.Contains(s, want) {
				t.Errorf("missing %q in %q", want, s)
			}
		}
		// Read it back the way an email app does.
		_, raw, _ := strings.Cut(s, "DATA\n")
		raw, _, _ = strings.Cut(raw, "\n.\n")
		m, err := mail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		kind, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
		parts := multipart.NewReader(m.Body, params["boundary"])
		for _, want := range []string{"line two", strings.Repeat("₦ long ", 300) + "</p>"} {
			p, err := parts.NextPart()
			if err != nil {
				t.Fatal(kind, err)
			}
			if b, _ := io.ReadAll(p); !strings.Contains(string(b), want) {
				t.Errorf("%s part damaged: %q", p.Header.Get("Content-Type"), b)
			}
		}
		for _, line := range strings.Split(raw, "\n") {
			if len(line) > 200 {
				t.Errorf("line of %d characters", len(line))
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no mail received")
	}
	if err := sendMail(host, port, "", "", "a@example.com", "x@example.com\r\nBcc: y@example.com", "Hi", "", ""); err == nil || !strings.Contains(err.Error(), "recipient") {
		t.Errorf("recipient with a line break: %v", err)
	}
}

func TestDeleteUserRemovesEverything(t *testing.T) {
	app, post := recoveryTestApp(t)
	db := app.DB

	// Every table with a username column must be covered.
	rows, err := db.db.Query("SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c ON c.name = 'username' WHERE m.type = 'table'")
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, name := range userTables {
		covered[name] = true
	}
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		n++
		if !covered[name] {
			t.Errorf("table %s would keep deleted users' data", name)
		}
	}
	if err := rows.Err(); err != nil || n != len(userTables) {
		t.Fatalf("found %d tables, listed %d (%v)", n, len(userTables), err)
	}

	file := "uploads/receipts/a.jpg"
	if err := os.MkdirAll("uploads/receipts", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"alice", "bob"} {
		if err := db.AddTransaction(u, 10, "food", "", "expense"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.CreateReceipt("alice", "/"+file, "a.jpg", "Shop", 10, 0, 0, nil, "food", ""); err != nil {
		t.Fatal(err)
	}

	if w := post("/api/user/delete", "", map[string]string{"password": "oldpass1"}); w.Code != 401 {
		t.Fatalf("signed out: %d", w.Code)
	}
	if w := post("/api/user/delete", "alice", map[string]string{"password": "wrong"}); w.Code != 403 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if w := post("/api/user/delete", "alice", map[string]string{"password": "oldpass1"}); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	for _, table := range userTables {
		var c int
		if err := db.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE username = 'alice'").Scan(&c); err != nil || c != 0 {
			t.Errorf("%s keeps %d rows (%v)", table, c, err)
		}
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("receipt file was kept")
	}
	if txs, _ := db.GetTransactions("bob"); len(txs) != 1 {
		t.Error("another user's data was deleted")
	}
	if _, err := db.Login("bob", "oldpass1"); err != nil {
		t.Errorf("another user can't sign in: %v", err)
	}
}
