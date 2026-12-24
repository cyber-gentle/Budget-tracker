package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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

type geminiProvider struct {
	apiKey string
	model  string
	label  string
	probe  bool // one short try, for the connection test
}

func (p geminiProvider) Name() string { return p.label }

func (p geminiProvider) Run(system string, history []assistantMessage, tools []toolDef, exec toolExecutor) (string, error) {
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
	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", geminiBaseURL, p.model)
	headers := map[string]string{"x-goog-api-key": p.apiKey}
	timeout, retries := 30*time.Second, 2
	if p.probe {
		timeout, retries = 20*time.Second, 0
	}

	// Thinking counts towards the output limit. Left alone, Helium thinks at its
	// "high" level, and one question can take several requests. Only Helium and
	// Flash-Lite accept "minimal"; Gemini 2 models reject the setting altogether.
	config := map[string]any{"maxOutputTokens": 16384}
	switch {
	case p.model == "gemini-helium", p.model == "gemini-3.5-flash-lite":
		config["thinkingConfig"] = map[string]any{"thinkingLevel": "MINIMAL"}
	case !strings.HasPrefix(p.model, "gemini-2"):
		config["thinkingConfig"] = map[string]any{"thinkingLevel": "LOW"}
	}

	for round := 0; round < assistantMaxToolRounds; round++ {
		payload := map[string]any{
			"systemInstruction": map[string]any{"parts": []map[string]string{{"text": system}}},
			"contents":          contents,
			"generationConfig":  config,
		}
		if len(decls) > 0 {
			payload["tools"] = []map[string]any{{"functionDeclarations": decls}}
		}
		data, err := postJSON(endpoint, headers, payload, timeout)
		// Busy for a moment: wait a little longer each time. There is no backup model.
		for try := 1; try <= retries && err != nil && strings.HasPrefix(err.Error(), "status 5"); try++ {
			time.Sleep(time.Duration(try) * geminiRetryDelay)
			data, err = postJSON(endpoint, headers, payload, timeout)
		}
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
