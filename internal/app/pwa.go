package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
)

// pwaRoutes serves what a browser needs to install Spendly as an app: the
// manifest, the service worker and the page shown without internet. The worker
// must live at the root, because it can only control pages below its own path.
func (app *App) pwaRoutes() {
	read := func(name string) []byte {
		data, err := embeddedFS.ReadFile("templates/" + name)
		if err != nil {
			panic(err) // embedded at build time
		}
		return data
	}
	capture := read("js/offline-capture.js")
	offline := bytes.Replace(read("assets/offline.html"), []byte("/*__OFFLINE_CAPTURE_SCRIPT__*/"), capture, 1)
	// Render the same templates as the online routes, with no session details.
	// Only the public shells and their versioned assets go into CacheStorage.
	shells := make(map[string][]byte)
	precache := []string{"/offline"}
	seen := make(map[string]bool)
	refs := regexp.MustCompile(`(?:src|href)="(/static/[^" ]+\?v=[a-f0-9]+)"`)
	var all bytes.Buffer
	all.Write(offline)
	for _, name := range []string{"dashboard", "transactions"} {
		var raw bytes.Buffer
		neutral := map[string]any{"Username": "", "FirstName": "", "FullName": "", "Email": "", "Currency": "", "Greeting": "Hello", "Today": "", "BalanceFmt": "—", "IncomeFmt": "—", "ExpensesFmt": "—", "SavingsRate": 0}
		if err := app.Tmpl.ExecuteTemplate(&raw, name+".html", neutral); err != nil {
			panic(err)
		}
		body := bytes.Replace(raw.Bytes(), []byte("<head>"), []byte(`<head><meta name="spendly-offline-shell" content="1"><style>body{visibility:hidden}html.ledger-ready body{visibility:visible}</style>`), 1)
		path := "/offline-shell/" + name
		shells[path] = body
		precache = append(precache, path)
		all.Write(body)
		for _, m := range refs.FindAllSubmatch(body, -1) {
			url := string(m[1])
			if !seen[url] {
				seen[url] = true
				precache = append(precache, url)
			}
		}
	}
	urls, _ := json.Marshal(precache)
	sum := sha256.Sum256(all.Bytes())
	worker := bytes.Replace(read("js/sw.js"), []byte("__VERSION__"), []byte(hex.EncodeToString(sum[:])[:12]), 1)
	worker = bytes.Replace(worker, []byte("__PRECACHE__"), urls, 1)
	for path, body := range shells {
		app.Mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(body)
		})
	}
	for path, file := range map[string]struct {
		contentType string
		data        []byte
	}{
		"/manifest.webmanifest": {"application/manifest+json", read("assets/manifest.webmanifest")},
		"/sw.js":                {"text/javascript; charset=utf-8", worker},
		"/offline":              {"text/html; charset=utf-8", offline},
	} {
		app.Mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", file.contentType)
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(file.data)
		})
	}
}
