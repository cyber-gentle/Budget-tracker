package app

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"runtime/debug"
	"sync"
)

// captured is an http.ResponseWriter that keeps the response in memory.
type captured struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newCaptured() *captured { return &captured{header: http.Header{}, status: http.StatusOK} }

func (c *captured) Header() http.Header         { return c.header }
func (c *captured) WriteHeader(status int)      { c.status = status }
func (c *captured) Write(b []byte) (int, error) { return c.body.Write(b) }

// serve runs a handler and turns a panic into a 500. The server only does this for
// its own goroutines; in any other one a panic would stop the whole program.
func (c *captured) serve(h http.HandlerFunc, r *http.Request) {
	defer func() {
		if err := recover(); err != nil {
			log.Printf("panic serving %s: %v\n%s", r.URL.Path, err, debug.Stack())
			*c = *newCaptured()
			http.Error(c, "internal server error", http.StatusInternalServerError)
		}
	}()
	h(c, r)
}

// withData serves a page together with the answers to the API calls it makes on
// opening, so the real figures are there from the start instead of zeros that
// change a moment later. js/preload.js hands them to the page's own fetch calls.
func (app *App) withData(page http.HandlerFunc, paths ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		username, ok := app.getSessionUser(r)
		if !ok || r.Method != http.MethodGet {
			page(w, r)
			return
		}
		var wg sync.WaitGroup
		html, answers := newCaptured(), make([]*captured, len(paths))
		wg.Add(1)
		go func() { defer wg.Done(); html.serve(page, r) }()
		for i, path := range paths {
			answers[i] = newCaptured()
			req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, path, nil)
			if err != nil {
				answers[i].status = http.StatusInternalServerError
				continue
			}
			req.Header = r.Header.Clone()
			req.RemoteAddr, req.Host = r.RemoteAddr, r.Host
			wg.Add(1)
			go func() { defer wg.Done(); answers[i].serve(app.Mux.ServeHTTP, req) }()
		}
		wg.Wait()

		for k, v := range html.header {
			w.Header()[k] = v
		}
		body := html.body.Bytes()
		if html.status == http.StatusOK {
			if r.URL.Path == "/dashboard" || r.URL.Path == "/transactions" {
				var id string
				if err := app.DB.db.QueryRowContext(r.Context(), `SELECT profile_id FROM offline_capture_profiles WHERE username=?`, username).Scan(&id); err == nil && offlineProfileID.MatchString(id) {
					body = bytes.Replace(body, []byte("<head>"), []byte(`<head><meta name="spendly-ledger-account" content="`+id+`">`), 1)
				}
			}
			// Anything that failed is left out; the page then asks for it itself.
			data := map[string]json.RawMessage{}
			for i, a := range answers {
				if a.status == http.StatusOK && json.Valid(a.body.Bytes()) {
					data[paths[i]] = a.body.Bytes()
				}
			}
			// Marshal escapes <, > and &, so user text cannot end the script tag.
			if raw, err := json.Marshal(data); err == nil {
				tag := append([]byte(`<script type="application/json" id="page-data">`), raw...)
				body = bytes.Replace(body, []byte("</head>"), append(tag, "</script>\n<script>document.documentElement.classList.add('page-filling')</script>\n</head>"...), 1)
			}
			// The page now holds personal figures and must be fresh every time.
			w.Header().Set("Cache-Control", "private, no-store")
		}
		w.WriteHeader(html.status)
		_, _ = w.Write(body)
	}
}
