package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Offline mode must never call a remote model, even with a server key set;
// the default must still use it.
func TestOfflineModeNeverCallsRemoteModels(t *testing.T) {
	for _, tc := range []struct {
		name, provider, userKey string
		wantRemote              bool
	}{
		{"offline", "local", "", false},
		{"offline_with_saved_key", "local", "sk-saved-earlier", false},
		{"never_chosen", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hello"}}]}`))
			}))
			defer srv.Close()
			old := groqChatEndpoint
			groqChatEndpoint = srv.URL
			defer func() { groqChatEndpoint = old }()
			t.Setenv("GEMINI_API_KEY", "")
			t.Setenv("GROQ_API_KEY", "server-key")

			app := receiptTestApp(t)
			if tc.provider != "" {
				if err := app.DB.SaveAISettings("alice", tc.provider, tc.userKey, ""); err != nil {
					t.Fatal(err)
				}
			}
			w := receiptRequest(app, "POST", "/api/assistant/chat", "alice", "application/json",
				[]byte(`{"messages":[{"role":"user","content":"how am I doing"}]}`))
			if w.Code != 200 {
				t.Fatalf("code %d: %s", w.Code, w.Body)
			}
			if got := hits.Load() > 0; got != tc.wantRemote {
				t.Fatalf("remote called = %v, want %v", got, tc.wantRemote)
			}
			var out AssistantReply
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if !tc.wantRemote && (out.Source != "local" || !strings.Contains(out.Reply, "offline mode")) {
				t.Fatalf("unexpected offline reply: %+v", out)
			}
		})
	}
}
