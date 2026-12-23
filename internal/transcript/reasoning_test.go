package transcript_test

import (
	"strings"
	"testing"
	"time"

	"freeman/internal/transcript"
)

// TestReasoningRoundTrip は推論内容付きの transcript を書き出して読み戻せることを確認する。
func TestReasoningRoundTrip(t *testing.T) {
	t.Parallel()
	startedAt := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("調べて")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("read を使う"),
			ToolCalls: []transcript.ToolCall{{
				ID: "call_1", Type: "function",
				Function: transcript.ToolFunction{Name: "read", Arguments: `{"path":"x"}`},
			}},
			Reasoning: &transcript.Reasoning{
				Text:     "まずファイルを確認しよう",
				Field:    "reasoning_content",
				Provider: "commandcode-goat",
				Model:    "reflection/beam-contributor:free",
			}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("ok"), StartedAt: &startedAt},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("見つかった")},
	}
	data, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatalf("Marshal が失敗しました: %v", err)
	}
	// キー名は reasoning_replay。
	if !strings.Contains(string(data), `"reasoning_replay"`) {
		t.Errorf("reasoning_replay が書き出されていません:\n%s", data)
	}
	parsed, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("Parse が失敗しました: %v", err)
	}
	if len(parsed) != len(messages) {
		t.Fatalf("往復後のメッセージ数 = %d, want %d", len(parsed), len(messages))
	}
	got := parsed[1].Reasoning
	if got == nil {
		t.Fatal("往復後に reasoning が消えています")
	}
	if got.Text != "まずファイルを確認しよう" || got.Field != "reasoning_content" ||
		got.Provider != "commandcode-goat" || got.Model != "reflection/beam-contributor:free" {
		t.Errorf("往復後の reasoning = %+v", got)
	}
	// 推論内容の無い assistant は nil のまま。
	if parsed[3].Reasoning != nil {
		t.Errorf("推論内容の無い assistant に reasoning が付いています: %+v", parsed[3].Reasoning)
	}
}

// TestParseWithoutReasoningKey は reasoning_replay の無い既存の transcript.json をそのまま読めることを確認する。
func TestParseWithoutReasoningKey(t *testing.T) {
	t.Parallel()
	data := []byte(`[
  {"role": "assistant", "content": "旧データ"},
  {"role": "user", "content": "続けて"}
]`)
	messages, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("旧形式の Parse が失敗しました: %v", err)
	}
	if len(messages) != 2 || messages[0].Reasoning != nil {
		t.Errorf("旧形式の読み込みが不正です: %+v", messages)
	}
}

// TestValidateReasoningErrors は推論内容の検証エラーを確認する。
func TestValidateReasoningErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		message transcript.Message
		want    string
	}{
		{
			name: "text が空",
			message: transcript.Message{
				Role:      transcript.RoleAssistant,
				Content:   transcript.TextContent("x"),
				Reasoning: &transcript.Reasoning{Field: "reasoning_content", Provider: "p", Model: "m"},
			},
			want: "text が空",
		},
		{
			name: "field が不正",
			message: transcript.Message{
				Role:      transcript.RoleAssistant,
				Content:   transcript.TextContent("x"),
				Reasoning: &transcript.Reasoning{Text: "t", Field: "reasoning_details", Provider: "p", Model: "m"},
			},
			want: "field が不正",
		},
		{
			name: "user メッセージに推論内容",
			message: transcript.Message{
				Role:      transcript.RoleUser,
				Content:   transcript.TextContent("x"),
				Reasoning: &transcript.Reasoning{Text: "t", Field: "reasoning_content"},
			},
			want: "user メッセージに推論内容",
		},
		{
			name: "tool メッセージに推論内容",
			message: transcript.Message{
				Role:       transcript.RoleTool,
				Content:    transcript.TextContent("x"),
				ToolCallID: "call_1",
				Reasoning:  &transcript.Reasoning{Text: "t", Field: "reasoning_content"},
			},
			want: "tool メッセージに推論内容",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// 検証は Parse（読み込み）で行うため、Marshal → Parse で確認する。
			data, err := transcript.Marshal([]transcript.Message{tc.message})
			if err != nil {
				t.Fatalf("Marshal が失敗しました: %v", err)
			}
			_, err = transcript.Parse(data)
			if err == nil {
				t.Fatalf("検証エラーになりませんでした")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("エラー = %q, want %q を含む", err, tc.want)
			}
		})
	}
}

// TestValidReasoningAccepted は有効な推論内容を含む transcript が検証を通ることを確認する。
func TestValidReasoningAccepted(t *testing.T) {
	t.Parallel()
	for _, field := range transcript.ReasoningFields {
		messages := []transcript.Message{{
			Role:      transcript.RoleAssistant,
			Content:   transcript.TextContent("x"),
			Reasoning: &transcript.Reasoning{Text: "考える", Field: field, Provider: "p", Model: "m"},
		}}
		data, err := transcript.Marshal(messages)
		if err != nil {
			t.Fatalf("field=%q で Marshal に失敗しました: %v", field, err)
		}
		if _, err := transcript.Parse(data); err != nil {
			t.Errorf("field=%q で検証エラーになりました: %v", field, err)
		}
	}
}
