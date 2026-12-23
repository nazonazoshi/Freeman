package chat

import (
	"testing"

	"freeman/internal/repository"
)

// TestCompletedAssistantText は result が完了ターンに属する本文だけを返すことを固定する。
func TestCompletedAssistantText(t *testing.T) {
	turnID := "turn_1"
	otherID := "turn_2"
	completed := &repository.Turn{ID: turnID}
	messages := []repository.Message{
		{Role: "user", Content: "最初の依頼", Seq: 0},
		{Role: "assistant", Content: "完了ターンの本文", Seq: 1, TurnID: &turnID},
		{Role: "assistant", Content: "別ターンの本文", Seq: 2, TurnID: &otherID},
		// turn_id の無い行は所属ターンを特定できないため採用しない。
		{Role: "assistant", Content: "turn_id 無しの本文", Seq: 3},
	}
	if got := completedAssistantText(messages, completed); got != "完了ターンの本文" {
		t.Errorf("completedAssistantText = %q, want 完了ターンの本文", got)
	}

	// 完了ターンの本文が無ければ空（他ターンや turn_id 無し行で代用しない）。
	if got := completedAssistantText(messages[2:], completed); got != "" {
		t.Errorf("完了ターン外のみの場合 = %q, want 空", got)
	}
}
