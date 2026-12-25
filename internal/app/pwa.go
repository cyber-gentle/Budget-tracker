package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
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
	// A changed offline page changes the worker, which makes devices fetch it again.
	sum := sha256.Sum256(offline)
	worker := bytes.Replace(read("js/sw.js"), []byte("__VERSION__"), []byte(hex.EncodeToString(sum[:])[:12]), 1)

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
