package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ─── Assistant model providers ──────────────────────────────────────────────
//
// The assistant runs on Gemini's native API. The tool-calling loop hands every
// tool call to exec, which is where the app does the real work.

const assistantMaxToolRounds = 6

// toolDef describes a tool to the model; Params is a JSON Schema object.
type toolDef struct {
	Name        string
	Description string
	Params      map[string]any
}

type toolCall struct {
	Name string
	Args map[string]any
}

type toolExecutor func(toolCall) any

var errTooManyToolRounds = errors.New("model kept calling tools without answering")

func postJSON(endpoint string, headers map[string]string, payload any, timeout time.Duration) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(data)
		if len(snippet) > 300 {
			// Truncate on a rune boundary: a bare byte slice can split a
			// multi-byte character, producing invalid UTF-8 in the error
			// text that is logged and echoed to the client.
			snippet = strings.ToValidUTF8(snippet[:300], "\uFFFD")
		}
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, snippet)
	}
	return data, nil
}

// ─── Gemini (native generateContent API) ────────────────────────────────────

// geminiBaseURL is a var so tests can point it at a fake server.
var geminiBaseURL = "https://generativelanguage.googleapis.com"

var geminiRetryDelay = time.Second

const (
	geminiTryTimeout = 12 * time.Second // then the next model gets the question
	geminiMaxWait    = 50 * time.Second // for one whole reply
	geminiRestTime   = 5 * time.Minute  // a model that just failed is tried last for this long
)

// geminiModels take over from one another, in this order, when Google is slow,
// busy or out of free use for one of them. All are Gemini, on the same key.
var geminiModels = []struct{ id, name string }{
	{defaultGeminiModel, "Gemini Helium"},
	{"gemini-3.5-flash-lite", "Gemini 3.5 Flash-Lite"},
	{"gemini-4-hydrogen", "Gemini 4 Hydrogen"},
}

type geminiRestKey struct{ apiKey, model string }

// geminiResting maps a geminiRestKey to when the model may go first again.
var geminiResting sync.Map

type geminiProvider struct {
	apiKey string
	model  string // the preferred model; after Run, the one that answered last
	label  string
}

func (p *geminiProvider) Name() string { return p.label + ":" + p.model }

// modelName is the model's name as people know it.
func (p *geminiProvider) modelName() string {
	for _, m := range geminiModels {
		if m.id == p.model {
			return m.name
		}
	}
	return p.model
}

// order lists the models to try: the preferred one, then the others, with any
// that failed in the last few minutes moved to the end.
func (p *geminiProvider) order() []string {
	all := []string{p.model}
	for _, m := range geminiModels {
		if m.id != p.model {
			all = append(all, m.id)
		}
	}
	var ready, resting []string
	for _, m := range all {
		if until, ok := geminiResting.Load(geminiRestKey{p.apiKey, m}); ok && time.Now().Before(until.(time.Time)) {
			resting = append(resting, m)
		} else {
			ready = append(ready, m)
		}
	}
	return append(ready, resting...)
}

// ask sends one request, moving to the next model when one can't answer. If none
// can, it goes round once more and then returns the first model's error.
func (p *geminiProvider) ask(payload map[string]any, deadline time.Time) ([]byte, error) {
	var first error
	models := p.order()
	for pass := 0; pass < 2; pass++ {
		if pass > 0 {
			time.Sleep(geminiRetryDelay)
		}
		again := false
		for _, model := range models {
			left := time.Until(deadline)
			if left < time.Second {
				if first == nil {
					first = context.DeadlineExceeded
				}
				return nil, first
			}
			payload["generationConfig"] = geminiConfig(model)
			endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", geminiBaseURL, model)
			data, err := postJSON(endpoint, map[string]string{"x-goog-api-key": p.apiKey}, payload, min(geminiTryTimeout, left))
			key := geminiRestKey{p.apiKey, model}
			if err == nil {
				geminiResting.Delete(key)
				p.model = model
				return data, nil
			}
			if first == nil {
				first = err
			}
			if !geminiTryNext(err) {
				return nil, err
			}
			log.Printf("[Assistant] %s can't answer, trying the next model: %v", model, err)
			geminiResting.Store(key, time.Now().Add(geminiRestTime))
			again = again || geminiUnwell(err)
		}
		if !again {
			break // limits used up or models missing: asking again won't help
		}
	}
	return nil, first
}

// geminiConfig keeps answers quick. Thinking counts towards the output limit, and
// the newer models think at a slow "high" level unless told otherwise. Only
// Helium and Flash-Lite accept "minimal"; Gemini 2 models reject the setting.
func geminiConfig(model string) map[string]any {
	config := map[string]any{"maxOutputTokens": 16384}
	switch {
	case model == "gemini-helium", model == "gemini-3.5-flash-lite":
		config["thinkingConfig"] = map[string]any{"thinkingLevel": "MINIMAL"}
	case !strings.HasPrefix(model, "gemini-2"):
		config["thinkingConfig"] = map[string]any{"thinkingLevel": "LOW"}
	}
	return config
}

func (p *geminiProvider) Run(system string, history []assistantMessage, tools []toolDef, exec toolExecutor) (string, error) {
	// contents holds raw JSON so the model's own turns are echoed back exactly as
	// received; Gemini 3 needs their thought signatures to continue a tool loop.
	var contents []json.RawMessage
	for _, m := range history {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		turn, _ := json.Marshal(map[string]any{"role": role, "parts": []map[string]string{{"text": m.Content}}})
		contents = append(contents, turn)
	}

	decls := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		decls = append(decls, map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Params})
	}
	deadline := time.Now().Add(geminiMaxWait)

	for round := 0; round < assistantMaxToolRounds; round++ {
		payload := map[string]any{
			"systemInstruction": map[string]any{"parts": []map[string]string{{"text": system}}},
			"contents":          contents,
		}
		if len(decls) > 0 {
			payload["tools"] = []map[string]any{{"functionDeclarations": decls}}
		}
		data, err := p.ask(payload, deadline)
		if err != nil {
			return "", err
		}

		var resp struct {
			Candidates []struct {
				Content      json.RawMessage `json:"content"`
				FinishReason string          `json:"finishReason"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return "", err
		}
		if len(resp.Candidates) == 0 || len(resp.Candidates[0].Content) == 0 {
			return "", fmt.Errorf("gemini returned no text: %.300s", data)
		}
		modelTurn := resp.Candidates[0].Content

		var parsed struct {
			Parts []struct {
				Text         string `json:"text"`
				Thought      bool   `json:"thought"`
				FunctionCall *struct {
					ID   string         `json:"id"`
					Name string         `json:"name"`
					Args map[string]any `json:"args"`
				} `json:"functionCall"`
			} `json:"parts"`
		}
		if err := json.Unmarshal(modelTurn, &parsed); err != nil {
			return "", err
		}

		var text strings.Builder
		var responses []map[string]any
		for _, part := range parsed.Parts {
			if part.FunctionCall != nil {
				result := exec(toolCall{Name: part.FunctionCall.Name, Args: part.FunctionCall.Args})
				fr := map[string]any{"name": part.FunctionCall.Name, "response": map[string]any{"result": result}}
				if part.FunctionCall.ID != "" {
					fr["id"] = part.FunctionCall.ID
				}
				responses = append(responses, map[string]any{"functionResponse": fr})
			} else if !part.Thought {
				text.WriteString(part.Text)
			}
		}
		if len(responses) == 0 {
			if strings.TrimSpace(text.String()) == "" {
				return "", fmt.Errorf("gemini returned no text: finish reason %q", resp.Candidates[0].FinishReason)
			}
			return strings.TrimSpace(text.String()), nil
		}
		turn, _ := json.Marshal(map[string]any{"role": "user", "parts": responses})
		contents = append(contents, modelTurn, turn)
	}
	return "", errTooManyToolRounds
}
