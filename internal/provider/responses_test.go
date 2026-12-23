package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/transcript"
)

// TestResponsesInputConversion は system/user/assistant/tool の変換を確認する（A79・A80）。
func TestResponsesInputConversion(t *testing.T) {
	messages := []transcript.Message{
		{Role: "user", Content: transcript.TextContent("hello")},
		{Role: "assistant", Content: transcript.TextContent("calling"), ToolCalls: []transcript.ToolCall{
			{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"ls"}`}},
			{ID: "call_2", Type: "function", Function: transcript.ToolFunction{Name: "read", Arguments: `{"path":"x"}`}},
		}},
		{Role: "tool", ToolCallID: "call_1", Content: transcript.TextContent("ok")},
		{Role: "user", Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "see image"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: "data:image/png;base64,AAA", Detail: "high"}},
		)},
		{Role: "user", Content: transcript.TextContent("")},
		{Role: "assistant", Content: transcript.TextContent(""), ToolCalls: []transcript.ToolCall{
			{ID: "call_3", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}},
		}},
	}
	input := responsesInput("sys-prompt", messages)

	// system が先頭の developer 1 件になること（A79）。
	if len(input) == 0 {
		t.Fatal("input が空です")
	}
	if input[0]["role"] != "developer" || input[0]["content"] != "sys-prompt" {
		t.Fatalf("先頭 = %v, want developer sys-prompt", input[0])
	}
	// 順序: developer, user, assistant message, 2 x function_call, function_call_output,
	// user(parts), user(empty), function_call（本文空のため message なし）
	if len(input) != 9 {
		t.Fatalf("input 件数 = %d, want 9: %v", len(input), input)
	}
	// user 文字列。
	user := input[1]
	if user["role"] != "user" {
		t.Fatalf("input[1].role = %v, want user", user["role"])
	}
	content, _ := user["content"].([]map[string]any)
	if len(content) != 1 || content[0]["type"] != "input_text" || content[0]["text"] != "hello" {
		t.Fatalf("input[1].content = %v, want input_text hello", content)
	}
	// assistant 本文 message。
	assistant := input[2]
	if assistant["type"] != "message" || assistant["role"] != "assistant" || assistant["status"] != "completed" {
		t.Fatalf("input[2] = %v, want message assistant completed", assistant)
	}
	acontent, _ := assistant["content"].([]map[string]any)
	if len(acontent) != 1 || acontent[0]["type"] != "output_text" || acontent[0]["text"] != "calling" {
		t.Fatalf("input[2].content = %v", acontent)
	}
	// function_call 群。
	for i, wantID := range []string{"call_1", "call_2"} {
		item := input[3+i]
		if item["type"] != "function_call" || item["call_id"] != wantID || item["status"] != "completed" {
			t.Fatalf("input[%d] = %v, want function_call %s", 3+i, item, wantID)
		}
		if item["name"] == nil || item["arguments"] == nil {
			t.Fatalf("input[%d] に name/arguments がありません: %v", 3+i, item)
		}
	}
	// tool 結果。
	tool := input[5]
	if tool["type"] != "function_call_output" || tool["call_id"] != "call_1" || tool["output"] != "ok" {
		t.Fatalf("input[5] = %v, want function_call_output call_1 ok", tool)
	}
	// user part 列（text と image、detail は元値）。
	partsItem := input[6]
	pcontent, _ := partsItem["content"].([]map[string]any)
	if len(pcontent) != 2 {
		t.Fatalf("input[6].content 件数 = %d, want 2: %v", len(pcontent), pcontent)
	}
	if pcontent[0]["type"] != "input_text" || pcontent[0]["text"] != "see image" {
		t.Fatalf("input[6].content[0] = %v", pcontent[0])
	}
	if pcontent[1]["type"] != "input_image" || pcontent[1]["image_url"] != "data:image/png;base64,AAA" || pcontent[1]["detail"] != "high" {
		t.Fatalf("input[6].content[1] = %v", pcontent[1])
	}
	// 空文字 user も 1 item として送る。
	emptyUser := input[7]
	emptyContent, _ := emptyUser["content"].([]map[string]any)
	if emptyUser["role"] != "user" || len(emptyContent) != 1 || emptyContent[0]["type"] != "input_text" || emptyContent[0]["text"] != "" {
		t.Fatalf("input[7] = %v, want 空文字 user", input[7])
	}
	// 末尾: 本文空 assistant の function_call のみ（message は出さない）。
	last := input[8]
	if last["type"] == "function_call" {
		if last["call_id"] != "call_3" {
			t.Fatalf("末尾 call_id = %v, want call_3", last["call_id"])
		}
	} else {
		// 件数が想定とずれる場合は全体を出力して原因を確認できるようにする。
		raw, _ := json.Marshal(input)
		t.Fatalf("末尾 item = %v（全体: %s）", last, raw)
	}
}

// TestResponsesInputWithoutSystem は system が空なら developer を送らないことを確認する。
func TestResponsesInputWithoutSystem(t *testing.T) {
	input := responsesInput("", []transcript.Message{
		{Role: "user", Content: transcript.TextContent("hi")},
	})
	if len(input) != 1 || input[0]["role"] != "user" {
		t.Fatalf("input = %v, want user のみ", input)
	}
}

// TestResponsesTools はツール定義のフラット変換と tool_choice の有無を確認する（A81）。
func TestResponsesTools(t *testing.T) {
	tools := responsesTools([]Tool{{
		Type: "function",
		Function: ToolFunction{
			Name:        "bash",
			Description: "run shell",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`),
		},
	}})
	if len(tools) != 1 {
		t.Fatalf("tools 件数 = %d, want 1", len(tools))
	}
	entry := tools[0]
	if entry["type"] != "function" || entry["name"] != "bash" || entry["description"] != "run shell" {
		t.Fatalf("tool = %v", entry)
	}
	params, ok := entry["parameters"].(json.RawMessage)
	if !ok || string(params) == "" {
		t.Fatalf("parameters = %v", entry["parameters"])
	}
	if _, exists := entry["function"]; exists {
		t.Fatalf("入れ子の function キーが残っています: %v", entry)
	}
	if _, exists := entry["strict"]; exists {
		t.Fatalf("strict は v1 では送らない: %v", entry)
	}
}

// TestResponsesReasoningEffort は Thinking Level の変換を確認する（A82）。
func TestResponsesReasoningEffort(t *testing.T) {
	tests := []struct {
		effort string
		want   string // 空なら送らない
	}{
		{"", ""},
		{"auto", ""},
		{"off", ""},
		{"none", ""},
		{"minimal", "minimal"},
		{"low", "low"},
		{"high", "high"},
		{"xhigh", "xhigh"},
		{"max", "max"},
	}
	for _, tt := range tests {
		payload := map[string]any{}
		applyResponsesReasoningEffort(payload, tt.effort)
		if tt.want == "" {
			if _, exists := payload["reasoning"]; exists {
				t.Errorf("effort=%q: reasoning を送っています: %v", tt.effort, payload)
			}
			continue
		}
		reasoning, _ := payload["reasoning"].(map[string]any)
		if reasoning["effort"] != tt.want {
			t.Errorf("effort=%q: reasoning = %v, want effort=%s", tt.effort, payload["reasoning"], tt.want)
		}
	}
}

// TestResponsesPayloadEndpoint は /responses への送信と stream_options 除外を確認する（A78）。
func TestResponsesPayloadEndpoint(t *testing.T) {
	profile := config.ProviderConfig{
		Protocol:     protocolOpenAIResponses,
		BaseURL:      "https://example.test/v1",
		RequestExtra: map[string]any{"stream_options": map[string]any{"include_usage": true}, "store": true},
	}
	client, err := NewClient("opencode-go-responses", profile, Options{})
	if err != nil {
		t.Fatalf("NewClient に失敗しました: %v", err)
	}
	if got := client.endpointURL(protocolOpenAIResponses); got != "https://example.test/v1/responses" {
		t.Fatalf("endpoint = %q, want https://example.test/v1/responses", got)
	}
	payload, err := client.responsesPayload(Request{
		Model:  "subq-savant-1.4-free",
		System: "sys",
		Messages: []transcript.Message{
			{Role: "user", Content: transcript.TextContent("hi")},
		},
		Tools: []Tool{{
			Type:     "function",
			Function: ToolFunction{Name: "bash", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
		ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("responsesPayload に失敗しました: %v", err)
	}
	if payload["store"] != true {
		t.Errorf("store = %v, want true（request_extra で上書き可）", payload["store"])
	}
	if _, exists := payload["stream_options"]; exists {
		t.Errorf("stream_options が残っています: %v", payload["stream_options"])
	}
	if payload["tool_choice"] != "auto" {
		t.Errorf("tool_choice = %v, want auto", payload["tool_choice"])
	}
	if reasoning, _ := payload["reasoning"].(map[string]any); reasoning["effort"] != "high" {
		t.Errorf("reasoning = %v, want high", payload["reasoning"])
	}
	// ツール無しでは tool_choice を送らない。
	payloadNoTools, err := client.responsesPayload(Request{
		Model:    "subq-savant-1.4-free",
		Messages: []transcript.Message{{Role: "user", Content: transcript.TextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("responsesPayload（ツール無し）に失敗しました: %v", err)
	}
	if _, exists := payloadNoTools["tools"]; exists {
		t.Errorf("ツール無しで tools を送っています")
	}
	if _, exists := payloadNoTools["tool_choice"]; exists {
		t.Errorf("ツール無しで tool_choice を送っています")
	}
}

// TestResponsesInputDropsReasoning は assistant の推論内容が Responses への変換で
// 送られないことを確認する（R-PRV-7: プロバイダ固有フィールドは Responses では送らない）。
func TestResponsesInputDropsReasoning(t *testing.T) {
	input := responsesInput("", []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("hello")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("answer"),
			Reasoning: &transcript.Reasoning{
				Text:     "考えている",
				Field:    "reasoning_content",
				Provider: "opencode-go",
				Model:    "subq-savant-1.4-free",
			}},
		{Role: transcript.RoleUser, Content: transcript.TextContent("next")},
	})
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("input の JSON 変換に失敗しました: %v", err)
	}
	for _, field := range transcript.ReasoningFields {
		if containsJSONKey(string(raw), field) {
			t.Errorf("Responses の input に %q が入っています: %s", field, raw)
		}
	}
}

// containsJSONKey は JSON 文字列に "key" が含まれるかを返す（簡易判定）。
func containsJSONKey(raw, key string) bool {
	return strings.Contains(raw, `"`+key+`"`)
}
