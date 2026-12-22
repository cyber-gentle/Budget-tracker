package app

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func tryLogin(app *App, ip, password string) int {
	form := url.Values{"identifier": {"ada"}, "password": {password}}
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-Forwarded-For", ip)
	r.RemoteAddr = "10.0.0.1:1234" // Vercel's proxy, the same for everyone
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	return w.Code
}

func TestLoginLimitOnVercel(t *testing.T) {
	t.Setenv("VERCEL", "1")
	app := receiptTestApp(t)
	if err := app.DB.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	other := NewApp(app.DB) // a second server instance on the same database
	for i := range 20 {
		if code := tryLogin([]*App{app, other}[i%2], "198.51.100.1", "wrong"); code != 401 {
			t.Fatalf("attempt %d: %d", i+1, code)
		}
	}
	for _, a := range []*App{app, other} {
		if code := tryLogin(a, "198.51.100.1", "secret1"); code != 429 {
			t.Errorf("over the limit: %d, want 429", code)
		}
	}
	// Someone else is unaffected, and successful logins never use up the limit.
	for i := range 25 {
		if code := tryLogin(app, "198.51.100.2", "secret1"); code != 200 {
			t.Fatalf("other visitor, login %d: %d", i+1, code)
		}
	}
	var readable int
	if err := app.DB.db.QueryRow("SELECT COUNT(*) FROM rate_limits WHERE key LIKE '%198.51%'").Scan(&readable); err != nil || readable != 0 {
		t.Errorf("addresses stored readably: %d %v", readable, err)
	}
}

func TestSharedRateLimiter(t *testing.T) {
	db := testStore(t)
	rl := NewSharedRateLimiter(db, "a", 5, 300*time.Millisecond)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if rl.Allow("x") {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != 5 {
		t.Errorf("allowed %d at once, want 5", allowed.Load())
	}
	if !NewSharedRateLimiter(db, "b", 5, time.Minute).Allow("x") {
		t.Error("limiters share counts")
	}
	time.Sleep(350 * time.Millisecond)
	if !rl.Allow("x") {
		t.Error("still blocked after the window ended")
	}

	// Without the database it still limits, using its own memory.
	db.db.Close()
	for i := range 6 {
		if got := rl.Allow("y"); got != (i < 5) {
			t.Errorf("fallback attempt %d allowed = %v", i+1, got)
		}
	}
}
