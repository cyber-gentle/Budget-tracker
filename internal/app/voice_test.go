package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func voiceTestRequest(app *App, token, method, path, mediaType string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/api/assistant/voice/"+path, bytes.NewReader(body))
	request.Header.Set("Content-Type", mediaType)
	if token != "" {
		request.AddCookie(&http.Cookie{Name: "session", Value: token})
	}
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	return response
}

func TestVoiceRequiresAuthenticationAndReportsMissingEngines(t *testing.T) {
	app, token := assistantTestApp(t)
	app.voice = localVoice{jobs: make(chan struct{}, 1)}
	for path, method := range map[string]string{"status": "GET", "transcribe": "POST", "speak": "POST"} {
		res := voiceTestRequest(app, "", method, path, "", nil)
		if res.Code != http.StatusUnauthorized || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status %d, cache %s", path, res.Code, res.Header().Get("Cache-Control"))
		}
		res = voiceTestRequest(app, token, method, path, "", nil)
		if path != "status" && res.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: unavailable engine returned %d", path, res.Code)
		}
		if path == "status" && (res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"transcribe":false`) || !strings.Contains(res.Body.String(), `"speak":false`)) {
			t.Fatalf("bad capabilities: %d %s", res.Code, res.Body)
		}
	}

	t.Setenv("ALLOWED_ORIGINS", "https://allowed.example")
	request := httptest.NewRequest("GET", "/api/assistant/voice/status", nil)
	request.Header.Set("Origin", "https://allowed.example")
	request.AddCookie(&http.Cookie{Name: "session", Value: token})
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("voice must reject cross-origin requests even when CORS allows other endpoints: %d", response.Code)
	}
}

func TestVoiceWorkflowsWithLocalProcessFixtures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixtures require a POSIX shell")
	}
	app, token := assistantTestApp(t)
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	wav := voicePCMToWAV([]byte{0, 1, 0, 1})
	t.Setenv("FIXTURE_VOICE_WAV", write("speech.wav", string(wav), 0600))
	t.Setenv("TMPDIR", dir)
	app.voice = localVoice{
		ffmpeg: write("decoder", "#!/bin/sh\ncat >/dev/null\nprintf '\\000\\001\\000\\001'\n", 0700),
		whisper: write("transcriber", `#!/bin/sh
while [ "$1" != "-of" ]; do shift; done
[ -s "$4" ] || exit 1
printf ' I spent 3500 on lunch today.\n' > "$2.txt"
`, 0700), whisperModel: "/fixture",
		piper: write("speaker", `#!/bin/sh
while [ "$1" != "--output_file" ]; do shift; done
IFS= read -r text
[ "$text" = 'Hello Spendly' ] || exit 1
cp "$FIXTURE_VOICE_WAV" "$2"
`, 0700), piperModel: "/fixture.onnx", piperConfig: "/fixture.onnx.json",
		jobs: make(chan struct{}, 1),
	}
	for _, tc := range []struct {
		path, mime string
		body       []byte
		status     int
	}{
		{"transcribe", "text/plain", []byte("invalid"), http.StatusUnsupportedMediaType},
		{"transcribe", "audio/webm", nil, http.StatusBadRequest},
		{"transcribe", "audio/webm", make([]byte, maxVoiceRecording+1), http.StatusRequestEntityTooLarge},
		{"speak", "application/json", []byte(`{"text":""}`), http.StatusBadRequest},
		{"speak", "application/json", []byte(`{"text":"` + strings.Repeat("a", 1001) + `"}`), http.StatusBadRequest},
	} {
		res := voiceTestRequest(app, token, "POST", tc.path, tc.mime, tc.body)
		if res.Code != tc.status {
			t.Fatalf("%s: got %d, want %d", tc.path, res.Code, tc.status)
		}
	}
	app.voice.jobs <- struct{}{}
	res := voiceTestRequest(app, token, "POST", "transcribe", "audio/webm", []byte{1})
	<-app.voice.jobs
	if res.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrency limit: %d", res.Code)
	}

	res = voiceTestRequest(app, token, "POST", "transcribe", "audio/webm; codecs=opus", []byte{1})
	var transcript struct{ Transcript string }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &transcript) != nil || transcript.Transcript != "I spent 3500 on lunch today." {
		t.Fatalf("transcription: %d %s", res.Code, res.Body)
	}
	if txCount(t, app, "alice") != 0 {
		t.Fatal("transcription must not save transactions")
	}
	out := chat(t, app, token, user(transcript.Transcript))
	if out.Action == nil || out.Action.Amount != 3500 || txCount(t, app, "alice") != 0 {
		t.Fatalf("expected an unsaved draft: %+v", out)
	}

	res = voiceTestRequest(app, token, "POST", "speak", "application/json", []byte(`{"text":" Hello   Spendly "}`))
	if res.Code != http.StatusOK || res.Header().Get("Content-Type") != "audio/wav" || !bytes.Equal(res.Body.Bytes(), wav) {
		t.Fatalf("synthesis: %d %s", res.Code, res.Body)
	}
	files, err := filepath.Glob(filepath.Join(dir, "spendly-voice-*"))
	if err != nil || len(files) != 0 {
		t.Fatalf("voice temp data not removed: %v, %v", files, err)
	}
}
