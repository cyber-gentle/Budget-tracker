package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxVoiceRecording = 2 << 20
	maxVoiceWAV       = 4 << 20
	maxVoiceText      = 1000
)

// Executables and models are configured by the host operator, never by requests.
// No subprocess is launched through a shell and there is no HTTP fallback.
type localVoice struct {
	ffmpeg, whisper, whisperModel  string
	piper, piperModel, piperConfig string
	jobs                           chan struct{}
}

func loadLocalVoice() localVoice {
	bin := func(name string) string {
		if path := os.Getenv(name); filepath.IsAbs(path) {
			if executable, err := exec.LookPath(path); err == nil {
				return executable
			}
		}
		return ""
	}
	file := func(path string) string {
		if filepath.IsAbs(path) {
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
				return path
			}
		}
		return ""
	}
	voice := localVoice{
		ffmpeg: bin("SPENDLY_FFMPEG_BIN"), whisper: bin("SPENDLY_WHISPER_BIN"), whisperModel: file(os.Getenv("SPENDLY_WHISPER_MODEL")),
		piper: bin("SPENDLY_PIPER_BIN"), piperModel: file(os.Getenv("SPENDLY_PIPER_MODEL")), jobs: make(chan struct{}, 1),
	}
	if voice.piperModel != "" {
		voice.piperConfig = file(voice.piperModel + ".json")
	}
	return voice
}

func (v localVoice) canTranscribe() bool {
	return v.ffmpeg != "" && v.whisper != "" && v.whisperModel != ""
}
func (v localVoice) canSpeak() bool {
	return v.piper != "" && v.piperModel != "" && v.piperConfig != ""
}

func (app *App) voiceRequest(w http.ResponseWriter, r *http.Request, method string) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != method {
		w.Header().Set("Allow", method)
		jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) || (u.Scheme != "https" && u.Scheme != "http") {
			jsonError(w, "voice is available only from this Spendly site", http.StatusForbidden)
			return "", false
		}
	}
	username, ok := app.getSessionUser(r)
	if !ok {
		jsonError(w, "unauthorized", http.StatusUnauthorized)
	}
	return username, ok
}

func (app *App) handleVoiceStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := app.voiceRequest(w, r, http.MethodGet); !ok {
		return
	}
	jsonOK(w, map[string]bool{"transcribe": app.voice.canTranscribe(), "speak": app.voice.canSpeak()})
}

func (app *App) handleTranscribe(w http.ResponseWriter, r *http.Request) {
	username, ok := app.voiceRequest(w, r, http.MethodPost)
	if !ok {
		return
	}
	v := app.voice
	if !v.canTranscribe() {
		jsonError(w, "local transcription is not installed on this host", http.StatusServiceUnavailable)
		return
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	format := map[string]string{"audio/webm": "matroska", "audio/ogg": "ogg", "audio/mp4": "mov"}[contentType]
	if format == "" {
		jsonError(w, "unsupported recording format", http.StatusUnsupportedMediaType)
		return
	}
	// Meter before reading audio or allocating a subprocess slot. A client
	// uploading a slow body can't block other callers from running inference.
	if !app.voiceLimiter.Allow(username) {
		jsonError(w, "too many voice requests; wait a minute", http.StatusTooManyRequests)
		return
	}
	audio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxVoiceRecording))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			jsonError(w, "recording is too large", http.StatusRequestEntityTooLarge)
		} else {
			jsonError(w, "could not read recording", http.StatusBadRequest)
		}
		return
	}
	if len(audio) == 0 {
		jsonError(w, "recording is empty", http.StatusBadRequest)
		return
	}
	if !v.acquire(w) {
		return
	}
	defer func() { <-v.jobs }()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "spendly-voice-")
	if err != nil {
		jsonError(w, "could not prepare local voice processing", http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(dir)

	// Restrict FFmpeg to a known container, stdin/stdout and one audio stream.
	// Cap decoded length and limit how many threads the audio decoder runs.
	cmd := exec.CommandContext(ctx, v.ffmpeg, "-nostdin", "-loglevel", "error", "-threads", "1", "-protocol_whitelist", "pipe", "-f", format, "-i", "pipe:0", "-map", "0:a:0", "-t", "20", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-f", "s16le", "pipe:1")
	cmd.Stdin = bytes.NewReader(audio)
	pcm, err := cmd.Output()
	if err != nil || len(pcm) == 0 || len(pcm) > 20*16000*2 {
		jsonError(w, "could not decode the recording; try again or type your message", http.StatusUnprocessableEntity)
		return
	}
	input, output := filepath.Join(dir, "audio.wav"), filepath.Join(dir, "transcript")
	if err := os.WriteFile(input, voicePCMToWAV(pcm), 0600); err != nil {
		jsonError(w, "could not prepare recording", http.StatusInternalServerError)
		return
	}
	cmd = exec.CommandContext(ctx, v.whisper, "-m", v.whisperModel, "-l", "en", "-t", "2", "-nt", "-otxt", "-of", output, "-f", input)
	if err := cmd.Run(); err != nil {
		jsonError(w, "local transcription failed or timed out", http.StatusServiceUnavailable)
		return
	}
	data, err := readVoiceFile(output+".txt", 16<<10)
	if err != nil || !utf8.Valid(data) {
		jsonError(w, "could not read the local transcript", http.StatusServiceUnavailable)
		return
	}
	text := strings.Join(strings.Fields(string(data)), " ")
	if text == "" || strings.HasPrefix(text, "[") {
		jsonError(w, "no clear speech was found; try again or type your message", http.StatusUnprocessableEntity)
		return
	}
	jsonOK(w, map[string]string{"transcript": truncateRunes(text, maxVoiceText)})
}

func (v localVoice) acquire(w http.ResponseWriter) bool {
	select {
	case v.jobs <- struct{}{}:
		return true
	default:
		jsonError(w, "local voice engine is busy; try again", http.StatusTooManyRequests)
		return false
	}
}

func (app *App) handleSpeak(w http.ResponseWriter, r *http.Request) {
	username, ok := app.voiceRequest(w, r, http.MethodPost)
	if !ok {
		return
	}
	v := app.voice
	if !v.canSpeak() {
		jsonError(w, "local speech playback is not installed on this host", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		jsonError(w, "invalid speech request", http.StatusBadRequest)
		return
	}
	req.Text = strings.Join(strings.Fields(req.Text), " ")
	if req.Text == "" || utf8.RuneCountInString(req.Text) > maxVoiceText || strings.ContainsRune(req.Text, 0) {
		jsonError(w, "speech text must be between 1 and 1000 characters", http.StatusBadRequest)
		return
	}
	if !app.voiceLimiter.Allow(username) {
		jsonError(w, "too many voice requests; wait a minute", http.StatusTooManyRequests)
		return
	}
	if !v.acquire(w) {
		return
	}
	defer func() { <-v.jobs }()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "spendly-voice-")
	if err != nil {
		jsonError(w, "could not prepare local voice processing", http.StatusInternalServerError)
		return
	}
	defer os.RemoveAll(dir)
	output := filepath.Join(dir, "reply.wav")
	cmd := exec.CommandContext(ctx, v.piper, "--model", v.piperModel, "--config", v.piperConfig, "--output_file", output)
	cmd.Stdin = strings.NewReader(req.Text + "\n")
	if err := cmd.Run(); err != nil {
		jsonError(w, "local speech playback failed or timed out", http.StatusServiceUnavailable)
		return
	}
	wav, err := readVoiceFile(output, maxVoiceWAV)
	if err != nil || len(wav) <= 44 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		jsonError(w, "local speech engine returned no usable audio", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	_, _ = w.Write(wav)
}

func readVoiceFile(path string, max int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if int64(len(data)) > max {
		return nil, errors.New("voice output exceeds limit")
	}
	return data, err
}

func voicePCMToWAV(pcm []byte) []byte {
	wav := make([]byte, 44+len(pcm))
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], 16000)
	binary.LittleEndian.PutUint32(wav[28:], 32000)
	binary.LittleEndian.PutUint16(wav[32:], 2)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], uint32(len(pcm)))
	copy(wav[44:], pcm)
	return wav
}
