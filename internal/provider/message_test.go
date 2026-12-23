package provider

import (
	"strings"
	"testing"

	"freeman/internal/transcript"
)

// TestApplyReasoningSameTarget は同じプロバイダ・モデルが返した推論内容が、
// 受信時と同じフィールド名で assistant メッセージに付くことを確認する。
func TestApplyReasoningSameTarget(t *testing.T) {
	target := replayTarget{Provider: "commandcode-goat", Model: "reflection/beam-contributor:free"}
	fields := []struct {
		field string
		get   func(wireMessage) string
	}{
		{"reasoning_content", func(w wireMessage) string { return w.ReasoningContent }},
		{"reasoning", func(w wireMessage) string { return w.Reasoning }},
		{"reasoning_text", func(w wireMessage) string { return w.ReasoningText }},
	}
	for _, tc := range fields {
		t.Run(tc.field, func(t *testing.T) {
			messages := []transcript.Message{{
				Role:    transcript.RoleAssistant,
				Content: transcript.TextContent("answer"),
				Reasoning: &transcript.Reasoning{
					Text:     "thinking hard",
					Field:    tc.field,
					Provider: target.Provider,
					Model:    target.Model,
				},
			}}
			built := buildMessages("", messages, false, target)
			if got := tc.get(built[0]); got != "thinking hard" {
				t.Errorf("%s = %q, want thinking hard", tc.field, got)
			}
			// 他の推論系フィールドは付かない。
			for _, other := range fields {
				if other.field == tc.field {
					continue
				}
				if got := other.get(built[0]); got != "" {
					t.Errorf("%s にも %q が付いています", other.field, got)
				}
			}
		})
	}
}

// TestApplyReasoningOtherTarget はプロバイダまたはモデルが違えば推論内容を付けないことを確認する。
func TestApplyReasoningOtherTarget(t *testing.T) {
	reasoning := &transcript.Reasoning{
		Text:     "thinking hard",
		Field:    "reasoning_content",
		Provider: "commandcode-goat",
		Model:    "reflection/beam-contributor:free",
	}
	messages := []transcript.Message{{
		Role:      transcript.RoleAssistant,
		Content:   transcript.TextContent("answer"),
		Reasoning: reasoning,
	}}
	for _, target := range []replayTarget{
		{Provider: "opencode-go", Model: "reflection/beam-contributor:free"},
		{Provider: "commandcode-goat", Model: "other-model"},
	} {
		built := buildMessages("", messages, false, target)
		if built[0].ReasoningContent != "" || built[0].Reasoning != "" || built[0].ReasoningText != "" {
			t.Errorf("別の送信先 %+v に推論内容が付いています: %+v", target, built[0])
		}
	}
}

// TestBuildMessagesReasoningNilUnchanged は推論内容が無ければ既存の payload と変わらないことを確認する。
func TestBuildMessagesReasoningNilUnchanged(t *testing.T) {
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("hello")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("hi")},
	}
	built := buildMessages("sys", messages, false, replayTarget{Provider: "p", Model: "m"})
	encoded, err := encodeJSON(built)
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}
	for _, field := range append([]string{"reasoning_replay"}, transcript.ReasoningFields...) {
		if strings.Contains(string(encoded), `"`+field+`"`) {
			t.Errorf("推論内容が無いのに %q が出力されています: %s", field, encoded)
		}
	}
}

// TestApplyReasoningNotOnUserOrTool は user / tool メッセージに推論内容が付かないことを確認する。
func TestApplyReasoningNotOnUserOrTool(t *testing.T) {
	target := replayTarget{Provider: "p", Model: "m"}
	reasoning := &transcript.Reasoning{Text: "thinking", Field: "reasoning_content", Provider: "p", Model: "m"}
	for _, role := range []string{transcript.RoleUser, transcript.RoleTool} {
		message := transcript.Message{Role: role, Content: transcript.TextContent("x"), Reasoning: reasoning}
		if role == transcript.RoleTool {
			message.ToolCallID = "call_1"
		}
		built := buildMessage(message, false, target)
		if built.ReasoningContent != "" || built.Reasoning != "" || built.ReasoningText != "" {
			t.Errorf("%s メッセージに推論内容が付いています: %+v", role, built)
		}
	}
}
