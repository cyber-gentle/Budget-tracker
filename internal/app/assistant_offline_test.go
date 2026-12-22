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

// The settings form sends the masked placeholder back when the key was not edited.
func TestAISettingsKeepSavedKey(t *testing.T) {
	app := receiptTestApp(t)
	save := func(provider, key string) int {
		body, _ := json.Marshal(map[string]string{"provider": provider, "api_key": key})
		return receiptRequest(app, "POST", "/api/ai/settings", "alice", "application/json", body).Code
	}
	stored := func() string {
		s, err := app.DB.GetAISettings("alice")
		if err != nil {
			t.Fatal(err)
		}
		return s.APIKey
	}
	const mask, key = "••••••••••••••••", "AIzaSavedKey123"
	if c := save("gemini", key); c != 200 || stored() != key {
		t.Fatalf("save: code %d key %q", c, stored())
	}
	if c := save("gemini", mask); c != 200 || stored() != key {
		t.Fatalf("masked re-save lost the key: code %d key %q", c, stored())
	}
	if c := save("openai", mask); c != 400 || stored() != key {
		t.Fatalf("a Gemini key was accepted for OpenAI: code %d", c)
	}
	if c := save("gemini", ""); c != 200 || stored() != "" {
		t.Fatalf("clearing the key: code %d key %q", c, stored())
	}
	page := receiptRequest(app, "GET", "/dashboard", "alice", "", nil).Body.String()
	if strings.Contains(page, "has_api_key") || !strings.Contains(page, "currentAISettings.has_key") {
		t.Fatal("dashboard reads a field the settings API does not send")
	}
}
