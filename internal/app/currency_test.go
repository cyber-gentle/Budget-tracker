package app

import (
	"net/url"
	"strings"
	"testing"
)

func TestCurrencyAPI(t *testing.T) {
	app := receiptTestApp(t)
	if err := app.DB.Signup("alice", "alice@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	const form = "application/x-www-form-urlencoded"
	for _, tc := range []struct {
		ct, body string
		code     int
		want     string
	}{
		{"application/json", `{"currency":"$"}`, 200, "$"},
		{form, "currency=" + url.QueryEscape("€"), 200, "€"},
		{"application/json", `{"currency":"hello"}`, 400, "€"},
		{form, "", 400, "€"},
	} {
		w := receiptRequest(app, "POST", "/api/currency", "alice", tc.ct, []byte(tc.body))
		if got := app.DB.GetCurrency("alice"); w.Code != tc.code || got != tc.want {
			t.Errorf("%s %q: code %d currency %q, want %d %q", tc.ct, tc.body, w.Code, got, tc.code, tc.want)
		}
	}
	// Saving the profile without a currency must not reset it.
	if err := app.DB.UpdateProfile("alice", "Alice", "alice@example.com", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := app.DB.GetCurrency("alice"); got != "€" {
		t.Errorf("profile save changed currency to %q", got)
	}
	// Every currency the pages offer must be accepted.
	page := receiptRequest(app, "GET", "/debts", "alice", "", nil).Body.String()
	_, sel, _ := strings.Cut(page, `id="profile-currency"`)
	sel, _, _ = strings.Cut(sel, "</select>")
	opts := strings.Split(sel, `<option value="`)[1:]
	if len(opts) < 4 {
		t.Fatalf("found only %d currency options", len(opts))
	}
	for _, o := range opts {
		if v, _, _ := strings.Cut(o, `"`); !validCurrency(v) {
			t.Errorf("page offers %q but the server rejects it", v)
		}
	}
}
