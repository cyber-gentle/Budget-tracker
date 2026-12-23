package app

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestWallClockKeepsTheUsersDay(t *testing.T) {
	lagos, err := time.LoadLocation("Africa/Lagos")
	if err != nil {
		t.Fatal(err)
	}
	got := wallClock(time.Date(2026, 12, 23, 23, 30, 0, 0, time.UTC), lagos)
	if want := time.Date(2026, 12, 24, 0, 30, 0, 0, time.Local); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The two zones are 26 hours apart, so whatever time this runs, they are on
// different days and at least one differs from the server.
func TestNewRecordsUseTheUsersDay(t *testing.T) {
	app := receiptTestApp(t)
	for user, zone := range map[string]string{"alice": "Pacific/Kiritimati", "bob": "Etc/GMT+12"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		send := func(method, path string, form url.Values) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.AddCookie(&http.Cookie{Name: "session", Value: user + "-token"})
			r.AddCookie(&http.Cookie{Name: zoneCookie, Value: url.QueryEscape(zone)})
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
			}
			return w
		}
		before := time.Now().In(loc).Format("2006-01-02")
		send("POST", "/api/transactions", url.Values{"amount": {"500"}, "category": {"food"}, "type": {"expense"}})
		var rep FinancialReport
		if err := json.Unmarshal(send("GET", "/api/reports?timeframe=30d", nil).Body.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		after := time.Now().In(loc).Format("2006-01-02")
		if len(rep.Transactions) != 1 {
			t.Fatalf("%s: report has %d transactions, want 1", zone, len(rep.Transactions))
		}
		if day := rep.Transactions[0].Date.Format("2006-01-02"); day != before && day != after {
			t.Fatalf("%s: saved on %s, but it is %s there", zone, day, after)
		}
	}
}

func TestBadZoneIsIgnored(t *testing.T) {
	store := testStore(t)
	for _, bad := range []string{"", "Local", "../../etc/passwd", "Nowhere/Land", "%zz", strings.Repeat("a", 100)} {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: zoneCookie, Value: bad})
		store.rememberZone("ada", r)
		if _, ok := store.zones.Load("ada"); ok {
			t.Fatalf("accepted zone %q", bad)
		}
	}
}

func TestDailyAverageCountsOnlyDaysSoFar(t *testing.T) {
	store := testStore(t)
	if err := store.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	add := func(amount float64, d time.Time) {
		t.Helper()
		if err := store.AddTransaction("ada", amount, "food", "x", "expense", d); err != nil {
			t.Fatal(err)
		}
	}
	add(3000, now)
	// Dated ahead: part of the period's total, not of the average so far.
	yearEnd := time.Date(now.Year(), 12, 31, 12, 0, 0, 0, time.Local)
	total := 3000.0
	if now.YearDay() < yearEnd.YearDay() {
		add(9000, yearEnd)
		total += 9000
	}
	rep, err := store.GetDetailedFinancialReport("ada", "this_year", "", "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := 3000 / float64(now.YearDay()); math.Abs(rep.KPIs.DailyAvgSpend-want) > 0.001 {
		t.Fatalf("this year: average %v, want %v", rep.KPIs.DailyAvgSpend, want)
	}
	if rep.KPIs.TotalExpense != total {
		t.Fatalf("total %v, want %v", rep.KPIs.TotalExpense, total)
	}

	// A finished period still uses all its days.
	add(3100, time.Date(2025, 1, 10, 12, 0, 0, 0, time.Local))
	rep, err = store.GetDetailedFinancialReport("ada", "custom", "2025-01-01", "2025-01-31", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(rep.KPIs.DailyAvgSpend-100) > 0.001 {
		t.Fatalf("January: average %v, want 100", rep.KPIs.DailyAvgSpend)
	}
}

// The homepage used to open with all-time totals under "This month" until its
// script corrected them.
func TestDashboardOpensWithThisMonth(t *testing.T) {
	app := receiptTestApp(t)
	now := time.Now()
	for _, x := range []struct {
		amount float64
		kind   string
		date   time.Time
	}{{5000, "income", now}, {1000, "expense", now}, {77000, "income", now.AddDate(0, 0, -40)}, {66000, "expense", now.AddDate(0, 0, -40)}} {
		if err := app.DB.AddTransaction("alice", x.amount, "other", "x", x.kind, x.date); err != nil {
			t.Fatal(err)
		}
	}
	page := receiptRequest(app, "GET", "/dashboard", "alice", "", nil).Body.String()
	curr := app.DB.GetCurrency("alice")
	for _, want := range []string{`data-raw-income="` + formatMoney(5000, curr) + `"`, `data-raw-expense="` + formatMoney(1000, curr) + `"`, ">80%</p>", `value="` + now.Format("2006-01-02") + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard is missing %s", want)
		}
	}
	if strings.Contains(page, ">Hello, ") {
		t.Error("dashboard still opens with a placeholder greeting")
	}
}
