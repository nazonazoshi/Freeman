package transcript_test

import (
	"slices"
	"testing"

	"freeman/internal/transcript"
)

// TestNormalizeToolOrderMovesNoteAfterResult は、ツール呼び出しと結果の間に
// 挟まった [harness] ノートを結果の後ろへ移すことを確認する。
func TestNormalizeToolOrderMovesNoteAfterResult(t *testing.T) {
	t.Parallel()
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("実行して")},
		{Role: transcript.RoleAssistant, ToolCalls: []transcript.ToolCall{toolCallOf("call_1")}},
		{Role: transcript.RoleUser, Content: transcript.TextContent("[harness] 中断しました。")},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("[interrupted by the user]")},
	}
	normalized, moved := transcript.NormalizeToolOrder(messages)
	if moved != 1 {
		t.Fatalf("移動数 = %d, want 1", moved)
	}
	want := []string{"user", "assistant", "tool", "user"}
	if len(normalized) != len(want) {
		t.Fatalf("件数 = %d, want %d", len(normalized), len(want))
	}
	for i, role := range want {
		if normalized[i].Role != role {
			t.Fatalf("%d 番目の role = %s, want %s", i, normalized[i].Role, role)
		}
	}
	if normalized[3].Content.Text() != "[harness] 中断しました。" {
		t.Errorf("移したノート = %q", normalized[3].Content.Text())
	}
}

// TestNormalizeToolOrderKeepsCompleteConversation は、正しい並びを変えないことを確認する。
func TestNormalizeToolOrderKeepsCompleteConversation(t *testing.T) {
	t.Parallel()
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("実行して")},
		{Role: transcript.RoleAssistant, ToolCalls: []transcript.ToolCall{toolCallOf("call_1"), toolCallOf("call_2")}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("ok")},
		{Role: transcript.RoleTool, ToolCallID: "call_2", Content: transcript.TextContent("ok")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("完了")},
	}
	normalized, moved := transcript.NormalizeToolOrder(messages)
	if moved != 0 {
		t.Fatalf("移動数 = %d, want 0", moved)
	}
	for i := range messages {
		if normalized[i].Role != messages[i].Role {
			t.Fatalf("%d 番目が変わりました: %+v", i, normalized[i])
		}
	}
}

// TestNormalizeToolOrderLeavesUnansweredCalls は、結果が無い呼び出しを動かさないことを確認する。
func TestNormalizeToolOrderLeavesUnansweredCalls(t *testing.T) {
	t.Parallel()
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("実行して")},
		{Role: transcript.RoleAssistant, ToolCalls: []transcript.ToolCall{toolCallOf("call_1")}},
		{Role: transcript.RoleUser, Content: transcript.TextContent("[harness] 準備中")},
	}
	normalized, moved := transcript.NormalizeToolOrder(messages)
	if moved != 0 {
		t.Fatalf("移動数 = %d, want 0", moved)
	}
	if normalized[2].Role != transcript.RoleUser {
		t.Fatalf("並びが変わりました: %+v", normalized)
	}
}

// TestNormalizeToolOrderKeepsMovedOrder は、移したメッセージの順序が元のまま
// 保たれることを確認する。map の走査順に依存すると呼ぶたびに順序が変わる。
func TestNormalizeToolOrderKeepsMovedOrder(t *testing.T) {
	t.Parallel()
	want := []string{"first", "second", "third"}
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("実行して")},
		{Role: transcript.RoleAssistant, ToolCalls: []transcript.ToolCall{toolCallOf("call_1")}},
		{Role: transcript.RoleUser, Content: transcript.TextContent("first")},
		{Role: transcript.RoleUser, Content: transcript.TextContent("second")},
		{Role: transcript.RoleUser, Content: transcript.TextContent("third")},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("ok")},
	}
	// 何度か繰り返して、走査順のばらつきが出ないことを確かめる。
	for attempt := range 100 {
		normalized, moved := transcript.NormalizeToolOrder(messages)
		if moved != len(want) {
			t.Fatalf("移動数 = %d, want %d", moved, len(want))
		}
		got := make([]string, 0, len(want))
		for _, message := range normalized {
			if message.Role == transcript.RoleUser && message.Content.Text() != "実行して" {
				got = append(got, message.Content.Text())
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%d 回目: 移した順序 = %v, want %v", attempt, got, want)
		}
	}
}

// toolCallOf は 1 件のツール呼び出しを返す。
func toolCallOf(id string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:       id,
		Type:     "function",
		Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"ls"}`},
	}
}
