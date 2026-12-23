package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthCheckReadsTheDatabase(t *testing.T) {
	app := receiptTestApp(t)
	for _, method := range []string{"GET", "HEAD"} {
		if w := receiptRequest(app, method, "/healthz", "", "", nil); w.Code != 200 {
			t.Errorf("%s: %d %s", method, w.Code, w.Body)
		}
	}
	app = NewApp(app.DB) // forget the reused result
	app.DB.Close()
	w := receiptRequest(app, "GET", "/healthz", "", "", nil)
	if w.Code != 503 || strings.Contains(w.Body.String(), "sql") {
		t.Errorf("without a database: %d %s", w.Code, w.Body)
	}
}

func TestPageFaultDoesNotStopTheServer(t *testing.T) {
	app := receiptTestApp(t)
	app.Mux.HandleFunc("/api/broken", func(http.ResponseWriter, *http.Request) { panic("api") })
	open := func(page http.HandlerFunc) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/x", nil)
		r.AddCookie(&http.Cookie{Name: "session", Value: "alice-token"})
		w := httptest.NewRecorder()
		app.withData(page, "/api/broken", "/api/goals")(w, r)
		return w
	}
	w := open(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<head></head>")) })
	if w.Code != 200 || strings.Contains(w.Body.String(), "/api/broken") || !strings.Contains(w.Body.String(), "/api/goals") {
		t.Errorf("broken data: %d %s", w.Code, w.Body)
	}
	if w := open(func(http.ResponseWriter, *http.Request) { panic("page") }); w.Code != 500 {
		t.Errorf("broken page: %d", w.Code)
	}
}
