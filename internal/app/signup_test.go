package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSignupRequiresName(t *testing.T) {
	app := receiptTestApp(t)
	for _, tc := range []struct {
		name, alias, accept string
		want                int
	}{
		{"", "", "application/json", http.StatusBadRequest},
		{"  \t", " ", "text/html", http.StatusSeeOther},
		{"", "Ada Obi", "application/json", http.StatusOK},
	} {
		form := url.Values{"name": {tc.name}, "full_name": {tc.alias}, "username": {"signupuser"}, "email": {"signup@example.test"}, "password": {"a-unique-test-password"}}
		r := httptest.NewRequest("POST", "/api/signup", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", tc.accept)
		w := httptest.NewRecorder()
		app.Mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("signup status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
		}
		switch tc.want {
		case http.StatusBadRequest:
			var result struct{ Error string }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Error != "Enter your name." {
				t.Fatalf("invalid name error: %v %s", err, w.Body.String())
			}
		case http.StatusSeeOther:
			where, err := url.Parse(w.Header().Get("Location"))
			if err != nil || where.Path != "/sign-up" || where.Query().Get("error") != "Enter your name." {
				t.Fatalf("invalid name redirect: %q", w.Header().Get("Location"))
			}
		case http.StatusOK:
			profile, err := app.DB.GetProfile("signupuser")
			if err != nil || profile.FullName != "Ada Obi" {
				t.Fatalf("created profile: %v %v", profile, err)
			}
		}
	}
}

func TestSignupLinksToPublicPrivacyPolicy(t *testing.T) {
	app := receiptTestApp(t)
	for _, tc := range []struct{ path, text string }{{"/sign-up", `href="/privacy"`}, {"/privacy", "Privacy Policy"}} {
		w := httptest.NewRecorder()
		app.Mux.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.text) {
			t.Fatalf("%s did not render expected text (%d)", tc.path, w.Code)
		}
	}
}

func TestSignupRequiresAtLeastEightPasswordCharacters(t *testing.T) {
	app := receiptTestApp(t)
	for _, tc := range []struct {
		password string
		want     int
	}{{"1234567", http.StatusBadRequest}, {"ééééééé", http.StatusBadRequest}, {"test5678", http.StatusOK}} {
		form := url.Values{"name": {"Ada Obi"}, "username": {"signupuser"}, "email": {"signup@example.test"}, "password": {tc.password}}
		r := httptest.NewRequest(http.MethodPost, "/api/signup", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		app.Mux.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("signup status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
		}
		if tc.want == http.StatusBadRequest && !strings.Contains(w.Body.String(), "Password must be at least 8 characters.") {
			t.Fatalf("unexpected validation response: %s", w.Body.String())
		}
	}
}
