package session

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"freeman/internal/transcript"
)

func internalTestInvalidAssistant() transcript.Message {
	return transcript.Message{
		Role: transcript.RoleAssistant,
		ToolCalls: []transcript.ToolCall{{
			ID:       "call_bad",
			Type:     "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":`},
		}},
	}
}

func internalTestSession() (*Session, *bytes.Buffer) {
	var logs bytes.Buffer
	return &Session{
		id:     "ses_test",
		logger: slog.New(slog.NewTextHandler(&logs, nil)),
		items: []transcript.Message{
			{Role: transcript.RoleUser, Content: transcript.TextContent("実行して")},
			internalTestInvalidAssistant(),
		},
		pending: []pendingMessage{{
			message: transcript.Message{Role: transcript.RoleAssistant, Content: transcript.TextContent("未保存")},
			turnID:  "turn-1",
		}},
	}, &logs
}

// TestDiscardInvalidPendingKeepsSyncedItems は同期済み items が不正な場合に pending を破棄しないことを確認する。
func TestDiscardInvalidPendingKeepsSyncedItems(t *testing.T) {
	s, logs := internalTestSession()
	dropped := s.discardInvalidPending()
	if dropped != 0 {
		t.Fatalf("dropped = %d, want 0", dropped)
	}
	if len(s.pending) != 1 || len(s.items) != 2 {
		t.Fatalf("items=%d pending=%d, want 2/1 のまま", len(s.items), len(s.pending))
	}
	if !strings.Contains(logs.String(), "同期済みの transcript が不正なため未保存末尾項目は破棄しません") {
		t.Errorf("拒否の Warn ログがありません: %s", logs.String())
	}
}

// TestPrepareInvalidItemsRecoveryInvalidatesHash は同期済み内容が不正なときに
// pending を破棄し、ディスク再同期のためハッシュを無効化することを確認する。
func TestPrepareInvalidItemsRecoveryInvalidatesHash(t *testing.T) {
	s, logs := internalTestSession()
	s.hash = "old-hash"

	dropped, repaired := s.prepareInvalidItemsRecovery()
	if !repaired || dropped != 1 {
		t.Fatalf("repaired=%v dropped=%d, want true/1", repaired, dropped)
	}
	if len(s.pending) != 0 || s.hash != "" || !s.projectionDirty {
		t.Errorf("状態 = pending:%d hash:%q projectionDirty:%v, want 0/空/true",
			len(s.pending), s.hash, s.projectionDirty)
	}
	if !strings.Contains(logs.String(), "同期済みの transcript が不正なためディスクから再同期します") {
		t.Errorf("復旧開始の Warn ログがありません: %s", logs.String())
	}
}

// TestPrepareInvalidItemsRecoverySkipsValidItems は items が妥当なら復旧を始めないことを確認する。
func TestPrepareInvalidItemsRecoverySkipsValidItems(t *testing.T) {
	s, _ := internalTestSession()
	s.items = []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("実行して")},
	}
	s.hash = "valid-hash"

	dropped, repaired := s.prepareInvalidItemsRecovery()
	if repaired || dropped != 0 {
		t.Fatalf("repaired=%v dropped=%d, want false/0", repaired, dropped)
	}
	if len(s.pending) != 1 || s.hash != "valid-hash" {
		t.Errorf("状態が変わっています: pending=%d hash=%q", len(s.pending), s.hash)
	}
}
