package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAppCanBeInstalled(t *testing.T) {
	app := receiptTestApp(t)
	var m struct {
		StartURL string `json:"start_url"`
		Icons    []struct{ Src, Type string }
	}
	w := receiptRequest(app, "GET", "/manifest.webmanifest", "", "", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("manifest: %d %s %v", w.Code, w.Header(), err)
	}
	if m.StartURL != "/dashboard" || len(m.Icons) < 3 {
		t.Errorf("manifest: %+v", m)
	}
	for _, i := range m.Icons {
		if w := receiptRequest(app, "GET", i.Src, "", "", nil); w.Code != 200 || w.Header().Get("Content-Type") != i.Type {
			t.Errorf("%s: %d %s", i.Src, w.Code, w.Header().Get("Content-Type"))
		}
	}
	w = receiptRequest(app, "GET", "/sw.js", "", "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "__VERSION__") || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("service worker: %d %s", w.Code, w.Header())
	}
	if w := receiptRequest(app, "GET", "/offline", "", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "No internet") {
		t.Errorf("offline page: %d", w.Code)
	}
	if body := receiptRequest(app, "GET", "/login", "", "", nil).Body.String(); !strings.Contains(body, `rel="manifest"`) {
		t.Error("pages do not link the manifest")
	}
}
