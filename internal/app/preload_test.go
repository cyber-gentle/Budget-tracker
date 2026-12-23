package app

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPagesCarryTheirOpeningData(t *testing.T) {
	app := receiptTestApp(t)
	if err := app.DB.AddTransaction("alice", 1234, "food", "</script><script>alert(1)</script>", "expense", time.Now()); err != nil {
		t.Fatal(err)
	}
	tag := regexp.MustCompile(`(?s)<script type="application/json" id="page-data">(.*?)</script>`)
	want := map[string]int{"/dashboard": 6, "/transactions": 3, "/debts": 4, "/subscriptions": 1, "/goals": 1, "/reports": 4, "/net-worth": 1}
	for path, n := range want {
		w := receiptRequest(app, "GET", path, "alice", "", nil)
		m := tag.FindStringSubmatch(w.Body.String())
		if m == nil {
			t.Fatalf("%s: %d, no data in the page", path, w.Code)
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal([]byte(m[1]), &data); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(data) != n {
			t.Errorf("%s: %d answers, want %d", path, len(data), n)
		}
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s may be cached: %q", path, w.Header().Get("Cache-Control"))
		}
		if strings.Contains(w.Body.String(), "<script>alert(1)") {
			t.Errorf("%s: a note can end the script tag", path)
		}
	}
	if body := receiptRequest(app, "GET", "/transactions", "bob", "", nil).Body.String(); strings.Contains(body, "1234") {
		t.Error("bob's page carries alice's records")
	}
	if w := receiptRequest(app, "GET", "/transactions", "", "", nil); w.Code != 303 || strings.Contains(w.Body.String(), "page-data") {
		t.Errorf("signed out: %d %s", w.Code, w.Body)
	}
}
