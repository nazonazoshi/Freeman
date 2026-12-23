package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/transcript"
)

func TestGeminiPayloadAndContents(t *testing.T) {
	client, err := NewClient("gemini", config.ProviderConfig{
		Protocol: protocolGemini,
		BaseURL:  "https://generativelanguage.googleapis.com/v1beta",
		RequestExtra: map[string]any{
			"stream_options":   map[string]any{"include_usage": true},
			"prompt_cache_key": "should-drop",
		},
	}, Options{})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	req := Request{
		Model:           "gemini-2.5-pro",
		System:          "You are helpful.",
		ReasoningEffort: "medium",
		Tools: []Tool{{
			Type: "function",
			Function: ToolFunction{
				Name:        "read_file",
				Description: "Read a file",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
			},
		}},
		Messages: []transcript.Message{
			{
				Role: transcript.RoleUser,
				Content: transcript.PartsContent(
					transcript.Part{Type: "text", Text: "Look at this"},
					transcript.Part{
						Type:     "image_url",
						ImageURL: &transcript.ImageURL{URL: "data:image/png;base64,iVBORw0KGgo="},
					},
				),
			},
			// Assistant with parallel tool calls, no thoughtSignature (switched from another model).
			{
				Role:    transcript.RoleAssistant,
				Content: transcript.TextContent("Checking both."),
				ToolCalls: []transcript.ToolCall{
					{
						ID:       "call_a",
						Type:     "function",
						Function: transcript.ToolFunction{Name: "read_file", Arguments: `{"path":"a.go"}`},
					},
					{
						ID:       "call_b",
						Type:     "function",
						Function: transcript.ToolFunction{Name: "read_file", Arguments: `{"path":"b.go"}`},
					},
				},
			},
			// Consecutive tool results must merge into a single user turn.
			{
				Role:       transcript.RoleTool,
				ToolCallID: "call_a",
				Content:    transcript.TextContent(`{"content":"package a"}`),
			},
			{
				Role:       transcript.RoleTool,
				ToolCallID: "call_b",
				Content:    transcript.TextContent("plain text result"),
			},
			// Assistant with preserved thoughtSignature (native Gemini round-trip).
			{
				Role: transcript.RoleAssistant,
				ToolCalls: []transcript.ToolCall{
					{
						ID:               "call_c",
						Type:             "function",
						Function:         transcript.ToolFunction{Name: "read_file", Arguments: `{"path":"c.go"}`},
						ThoughtSignature: "sig_real_123",
					},
				},
			},
		},
	}

	payload, err := client.geminiPayload(req)
	if err != nil {
		t.Fatalf("geminiPayload failed: %v", err)
	}
	if _, exists := payload["stream_options"]; exists {
		t.Error("stream_options must be stripped from Gemini payload")
	}
	if _, exists := payload["prompt_cache_key"]; exists {
		t.Error("prompt_cache_key must be stripped from Gemini payload")
	}

	sys, ok := payload["systemInstruction"].(map[string]any)
	if !ok {
		t.Fatalf("systemInstruction missing: %#v", payload["systemInstruction"])
	}
	sysParts := sys["parts"].([]map[string]any)
	if sysParts[0]["text"] != "You are helpful." {
		t.Errorf("systemInstruction text = %v, want %q", sysParts[0]["text"], "You are helpful.")
	}

	genConfig := payload["generationConfig"].(map[string]any)
	thinking := genConfig["thinkingConfig"].(map[string]any)
	if thinking["thinkingLevel"] != "medium" || thinking["includeThoughts"] != true {
		t.Errorf("unexpected thinkingConfig: %#v", thinking)
	}

	contents := payload["contents"].([]map[string]any)
	if len(contents) != 4 {
		t.Fatalf("len(contents) = %d, want 4 (user, model, merged tool user, model)", len(contents))
	}

	// User turn with text + inlineData.
	userParts := contents[0]["parts"].([]map[string]any)
	if len(userParts) != 2 {
		t.Fatalf("len(userParts) = %d, want 2", len(userParts))
	}
	inline := userParts[1]["inlineData"].(map[string]any)
	if inline["mimeType"] != "image/png" || inline["data"] != "iVBORw0KGgo=" {
		t.Errorf("unexpected inlineData: %#v", inline)
	}

	// First model turn: bypass signature on first functionCall only.
	model1Parts := contents[1]["parts"].([]map[string]any)
	if len(model1Parts) != 3 {
		t.Fatalf("len(model1Parts) = %d, want 3 (text + 2 functionCall)", len(model1Parts))
	}
	if got := model1Parts[1]["thoughtSignature"]; got != geminiSkipThoughtSignature {
		t.Errorf("first unsigned functionCall thoughtSignature = %v, want %q", got, geminiSkipThoughtSignature)
	}
	if _, exists := model1Parts[2]["thoughtSignature"]; exists {
		t.Errorf("second unsigned functionCall should not set thoughtSignature: %#v", model1Parts[2])
	}

	// Merged tool response turn.
	toolTurn := contents[2]
	if toolTurn["role"] != "user" {
		t.Errorf("tool turn role = %v, want user", toolTurn["role"])
	}
	toolParts := toolTurn["parts"].([]map[string]any)
	if len(toolParts) != 2 {
		t.Fatalf("len(toolParts) = %d, want 2", len(toolParts))
	}
	fr0 := toolParts[0]["functionResponse"].(map[string]any)
	if fr0["name"] != "read_file" || fr0["id"] != "call_a" {
		t.Errorf("unexpected fr0: %#v", fr0)
	}
	fr0Resp := fr0["response"].(map[string]any)
	if fr0Resp["content"] != "package a" {
		t.Errorf("fr0 response = %#v, want parsed JSON object", fr0Resp)
	}
	fr1 := toolParts[1]["functionResponse"].(map[string]any)
	fr1Resp := fr1["response"].(map[string]any)
	if fr1Resp["output"] != "plain text result" {
		t.Errorf("fr1 response = %#v, want wrapped output", fr1Resp)
	}

	// Second model turn: preserves real thoughtSignature.
	model2Parts := contents[3]["parts"].([]map[string]any)
	if got := model2Parts[0]["thoughtSignature"]; got != "sig_real_123" {
		t.Errorf("signed functionCall thoughtSignature = %v, want %q", got, "sig_real_123")
	}
}

func TestBuildMessageStripsThoughtSignatureForChat(t *testing.T) {
	wire := buildMessage(transcript.Message{
		Role: transcript.RoleAssistant,
		ToolCalls: []transcript.ToolCall{{
			ID:               "call_1",
			Type:             "function",
			Function:         transcript.ToolFunction{Name: "read_file", Arguments: `{}`},
			ThoughtSignature: "sig_secret",
		}},
	}, false, replayTarget{Provider: "openai", Model: "gpt-4o"})

	if len(wire.ToolCalls) != 1 || wire.ToolCalls[0].ThoughtSignature != "" {
		t.Errorf("ThoughtSignature must be stripped for openai-chat: %#v", wire.ToolCalls)
	}
}

func TestGeminiStreamClientEndToEnd(t *testing.T) {
	var gotPath, gotQuery, gotAPIKey, gotAuth string
	var gotBody []byte

	sse := strings.Join([]string{
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Thinking...","thought":true}]}}]}`,
		``,
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Hello "}]}}]}`,
		``,
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"world"},{"functionCall":{"name":"read_file","args":{"path":"go.mod"}},"thoughtSignature":"sig_abc"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":8,"thoughtsTokenCount":5,"cachedContentTokenCount":3,"totalTokenCount":25}}`,
		``,
	}, "\n")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotAPIKey = r.Header.Get("x-goog-api-key")
		gotAuth = r.Header.Get("Authorization")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	defer server.Close()

	client, err := NewClient("gemini", config.ProviderConfig{
		Protocol: protocolGemini,
		BaseURL:  server.URL + "/v1beta",
		APIKey:   "test-gemini-key",
	}, Options{})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	events, err := client.Stream(context.Background(), Request{
		Model:    "gemini-2.5-pro",
		Messages: []transcript.Message{{Role: transcript.RoleUser, Content: transcript.TextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}

	var deltas []string
	var done Event
	for ev := range events {
		switch ev.Kind {
		case EventDelta:
			deltas = append(deltas, ev.Text)
		case EventDone:
			done = ev
		case EventError:
			t.Fatalf("unexpected EventError: %v", ev.Err)
		}
	}

	if gotPath != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" || gotQuery != "alt=sse" {
		t.Errorf("request URL = %s?%s, want /v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", gotPath, gotQuery)
	}
	if gotAPIKey != "test-gemini-key" || gotAuth != "" {
		t.Errorf("auth headers: x-goog-api-key=%q Authorization=%q", gotAPIKey, gotAuth)
	}
	if len(gotBody) == 0 {
		t.Error("expected non-empty request body")
	}
	if strings.Join(deltas, "") != "Hello world" {
		t.Errorf("deltas = %q, want %q", strings.Join(deltas, ""), "Hello world")
	}
	if done.Text != "Hello world" {
		t.Errorf("done.Text = %q, want %q", done.Text, "Hello world")
	}
	if done.Reasoning != "" || done.ReasoningField != "" {
		t.Errorf("done.Reasoning = (%q, %q), want empty (matches Responses / transcript.ReasoningFields)", done.Reasoning, done.ReasoningField)
	}
	if done.FinishReason != "tool_calls" {
		t.Errorf("done.FinishReason = %q, want tool_calls", done.FinishReason)
	}
	if len(done.ToolCalls) != 1 {
		t.Fatalf("len(done.ToolCalls) = %d, want 1", len(done.ToolCalls))
	}
	tc := done.ToolCalls[0]
	if tc.ID != "call_1" || tc.Function.Name != "read_file" || tc.Function.Arguments != `{"path":"go.mod"}` || tc.ThoughtSignature != "sig_abc" {
		t.Errorf("unexpected tool call: %+v", tc)
	}
	if done.Usage == nil || done.Usage.PromptTokens != 12 || done.Usage.CompletionTokens != 13 || done.Usage.ReasoningTokens != 5 || done.Usage.CachedTokens != 3 || done.Usage.TotalTokens != 25 {
		t.Errorf("unexpected usage: %+v", done.Usage)
	}
}

func TestParseModelsGeminiFormat(t *testing.T) {
	body := []byte(`{
		"models": [
			{
				"name": "models/gemini-2.5-pro",
				"displayName": "Gemini 2.5 Pro",
				"inputTokenLimit": 1048576
			}
		]
	}`)
	models, err := parseModels(body)
	if err != nil {
		t.Fatalf("parseModels failed: %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("len(models) = %d, want 1", len(models))
	}
	m := models[0]
	if m.ID != "gemini-2.5-pro" || m.Name != "Gemini 2.5 Pro" || m.ContextLength != 1048576 {
		t.Errorf("unexpected model: %+v", m)
	}
}

func TestGeminiModelsURLIncludesPageSize(t *testing.T) {
	client, err := NewClient("gemini", config.ProviderConfig{
		Protocol: protocolGemini,
		BaseURL:  "https://generativelanguage.googleapis.com/v1beta",
	}, Options{})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	if got := client.modelsURL(); got != "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000" {
		t.Errorf("modelsURL() = %q", got)
	}
}

func TestGeminiStreamParserMaxTokensAndEOFWithoutDone(t *testing.T) {
	retryable, nonRetryable := resolveStreamRetryPatterns(nil, nil)
	parser := newGeminiStreamParser(nil, nil, retryable, nonRetryable)

	chunk := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]},\"finishReason\":\"MAX_TOKENS\"}]}\n\n"
	if _, err := parser.Push(chunk); err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	if parser.IsFinished() {
		t.Error("parser should wait for EOF/[DONE] before marking finished")
	}
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if !parser.IsFinished() {
		t.Error("parser should finish cleanly on EOF without [DONE]")
	}
	if parser.FinishReason() != "length" {
		t.Errorf("FinishReason() = %q, want %q", parser.FinishReason(), "length")
	}
	if parser.Text() != "partial" {
		t.Errorf("Text() = %q, want %q", parser.Text(), "partial")
	}
}

// TestGeminiStreamParserKeepsMaxTokensWithToolCall は MAX_TOKENS とツール呼び出しが
// 同時に返っても終端理由を length のまま保持することを確認する（R-PRV-15）。
func TestGeminiStreamParserKeepsMaxTokensWithToolCall(t *testing.T) {
	retryable, nonRetryable := resolveStreamRetryPatterns(nil, nil)
	parser := newGeminiStreamParser(nil, nil, retryable, nonRetryable)
	chunk := `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"read_file","args":{"path":"go.mod"}}}]},"finishReason":"MAX_TOKENS"}]}` + "\n\n"
	if _, err := parser.Push(chunk); err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if got := parser.FinishReason(); got != "length" {
		t.Errorf("FinishReason() = %q, want length", got)
	}
	if len(parser.ToolCalls()) != 1 {
		t.Errorf("len(ToolCalls()) = %d, want 1", len(parser.ToolCalls()))
	}
}

// TestGeminiStreamParserGeneratedToolCallIDsUnique は自動採番 ID が応答内の
// モデル由来 ID と衝突しないことを確認する（R-PRV-14）。
func TestGeminiStreamParserGeneratedToolCallIDsUnique(t *testing.T) {
	retryable, nonRetryable := resolveStreamRetryPatterns(nil, nil)
	parser := newGeminiStreamParser(nil, nil, retryable, nonRetryable)
	chunk := `data: {"candidates":[{"content":{"role":"model","parts":[` +
		`{"functionCall":{"id":"call_2","name":"first","args":{}}},` +
		`{"functionCall":{"name":"second","args":{}}}]},"finishReason":"STOP"}]}` + "\n\n"
	if _, err := parser.Push(chunk); err != nil {
		t.Fatalf("Push failed: %v", err)
	}
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	calls := parser.ToolCalls()
	if len(calls) != 2 {
		t.Fatalf("len(ToolCalls()) = %d, want 2", len(calls))
	}
	if calls[0].ID != "call_2" || calls[1].ID == "call_2" || calls[1].ID == "" {
		t.Errorf("ToolCall IDs = %q / %q", calls[0].ID, calls[1].ID)
	}
}

func TestGeminiStreamParserErrors(t *testing.T) {
	retryable, nonRetryable := resolveStreamRetryPatterns(nil, nil)

	t.Run("retryable", func(t *testing.T) {
		parser := newGeminiStreamParser(nil, nil, retryable, nonRetryable)
		chunk := "data: {\"error\":{\"code\":503,\"message\":\"The model is overloaded.\",\"status\":\"UNAVAILABLE\"}}\n\n"
		_, err := parser.Push(chunk)
		if !errors.Is(err, ErrStreamRetryable) {
			t.Errorf("err = %v, want ErrStreamRetryable", err)
		}
	})

	t.Run("non-retryable", func(t *testing.T) {
		parser := newGeminiStreamParser(nil, nil, retryable, nonRetryable)
		chunk := "data: {\"error\":{\"code\":400,\"message\":\"API key not valid.\",\"status\":\"INVALID_ARGUMENT\"}}\n\n"
		_, err := parser.Push(chunk)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if errors.Is(err, ErrStreamRetryable) {
			t.Errorf("err = %v, should not be ErrStreamRetryable", err)
		}
	})
}
