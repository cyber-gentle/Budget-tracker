package app

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func noticeFor(t *testing.T, store *DBStore, title string) *Notice {
	t.Helper()
	list, err := store.GetNotices("ada")
	if err != nil {
		t.Fatal(err)
	}
	for i := range list {
		if list[i].Title == title {
			return &list[i]
		}
	}
	return nil
}

func TestNotices(t *testing.T) {
	store := testStore(t)
	if err := store.Signup("ada", "ada@example.com", "secret1"); err != nil {
		t.Fatal(err)
	}
	list, err := store.GetNotices("ada")
	if err != nil || len(list) != 0 {
		t.Fatalf("new account: %v, %v; want nothing to announce", list, err)
	}

	now := time.Now()
	day := func(n int) time.Time { return time.Date(now.Year(), now.Month(), now.Day()+n, 0, 0, 0, 0, time.Local) }
	for name, n := range map[string]int{"Late": -2, "Today": 0, "Tomorrow": 1, "Week": 7, "Far": 8} {
		if _, err := store.AddSubscription("ada", name, 500, "bills", "monthly", day(n)); err != nil {
			t.Fatal(err)
		}
	}
	paused, err := store.AddSubscription("ada", "Paused", 500, "bills", "monthly", day(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE subscriptions SET status = 'paused' WHERE id = ?", paused.ID); err != nil {
		t.Fatal(err)
	}
	for title, want := range map[string]string{
		"Late": "urgent Bill was due 2 days ago", "Today": "urgent Bill due today", "Tomorrow": "soon Bill due tomorrow",
		"Week": "soon Bill due " + day(7).Format("Monday, 2 Jan"), "Far": "", "Paused": "",
	} {
		got := ""
		if n := noticeFor(t, store, title); n != nil {
			got = n.Level + " " + n.Detail
		}
		if got != want {
			t.Errorf("bill %s: %q, want %q", title, got, want)
		}
	}

	due := day(-1)
	for name, kind := range map[string]string{"Chioma": "i_owe", "Tunde": "owing_me"} {
		if _, err := store.CreateDebt("ada", name, kind, 900, &due, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, title := range []string{"You owe Chioma", "Tunde owes you"} {
		if n := noticeFor(t, store, title); n == nil || n.Detail != "Was due yesterday" || n.Level != "urgent" {
			t.Errorf("%s: %+v", title, n)
		}
	}

	// A budget is announced from 80% and again once it is passed.
	if err := store.SetBudget("ada", "food", 1000); err != nil {
		t.Fatal(err)
	}
	spend := func(amount float64) {
		t.Helper()
		if err := store.AddTransaction("ada", amount, "food", "x", "expense", now); err != nil {
			t.Fatal(err)
		}
	}
	spend(790)
	if n := noticeFor(t, store, "Food & Dining budget"); n != nil {
		t.Errorf("announced at 79%%: %+v", n)
	}
	spend(20)
	near := noticeFor(t, store, "Food & Dining budget")
	if near == nil || near.Level != "soon" || !strings.Contains(near.Amount, "190") {
		t.Fatalf("at 81%%: %+v", near)
	}
	spend(300)
	over := noticeFor(t, store, "Food & Dining budget")
	if over == nil || over.Level != "urgent" || !strings.Contains(over.Amount, "110") || over.ID == near.ID {
		t.Fatalf("over the limit: %+v", over)
	}

	if n := noticeFor(t, store, "Your money is low"); n == nil {
		t.Error("spent more than came in, but no low balance notice")
	}
	if err := store.AddTransaction("ada", 9000000, "salary", "x", "income", now); err != nil {
		t.Fatal(err)
	}
	if n := noticeFor(t, store, "Your money is low"); n != nil {
		t.Errorf("plenty of money, still %+v", n)
	}

	list, _ = store.GetNotices("ada")
	for i := 1; i < len(list); i++ {
		if list[i].Level == "urgent" && list[i-1].Level != "urgent" {
			t.Fatal("urgent notices must come first")
		}
	}
}

func TestNotificationsAPIIsPrivate(t *testing.T) {
	app := receiptTestApp(t)
	if _, err := app.DB.AddSubscription("alice", "Secret bill", 5, "bills", "monthly", time.Now()); err != nil {
		t.Fatal(err)
	}
	if w := receiptRequest(app, "GET", "/api/notifications", "", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", w.Code)
	}
	if w := receiptRequest(app, "GET", "/api/notifications", "bob", "", nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Secret") {
		t.Fatalf("bob: %d %s", w.Code, w.Body)
	}
	if w := receiptRequest(app, "GET", "/api/notifications", "alice", "", nil); !strings.Contains(w.Body.String(), "Secret bill") {
		t.Fatalf("alice: %s", w.Body)
	}
}
