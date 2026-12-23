package session_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/db"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// readSessionTrace はセッションディレクトリの trace.jsonl を行ごとに返す。
func readSessionTrace(t *testing.T, dir string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		t.Fatalf("trace.jsonl を読めませんでした: %v", err)
	}
	lines := make([]map[string]any, 0, 4)
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "" {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("trace.jsonl の行が JSON ではありません: %v: %s", err, line)
		}
		lines = append(lines, decoded)
	}
	return lines
}

// recoveryTraceOf は trace から復旧行を取り出す。無ければ nil。
func recoveryTraceOf(t *testing.T, dir string) map[string]any {
	t.Helper()
	for _, line := range readSessionTrace(t, dir) {
		if line["type"] == "recovery" {
			return line
		}
	}
	return nil
}

// reopenManager は同じ保存先を開き直し、再起動後の Manager を返す。
func reopenManager(t *testing.T, f *fixture) (*session.Manager, *repository.Repos) {
	t.Helper()
	reopened, err := db.Open(f.cfg.DB.Path)
	if err != nil {
		t.Fatalf("再起動側の DB オープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	repos := repository.New(reopened)
	manager, err := session.NewManager(f.cfg, repos, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("再起動側の Manager 作成に失敗しました: %v", err)
	}
	return manager, repos
}

// assertTranscriptMatchesProjection は transcript と DB 投影が一致することを確認する。
func assertTranscriptMatchesProjection(t *testing.T, repos *repository.Repos, s *session.Session) {
	t.Helper()
	messages := readMessages(t, s)
	rows, err := repos.Messages.ListBySession(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("messages の取得に失敗しました: %v", err)
	}
	if len(rows) != len(messages) {
		t.Fatalf("transcript と DB 投影の件数が違います: %d / %d", len(messages), len(rows))
	}
	for index, message := range messages {
		if rows[index].Role != message.Role || rows[index].Content != message.Content.Text() {
			t.Fatalf("%d 番目の行が transcript と違います: %+v / %+v", index, rows[index], message)
		}
		if message.ToolCallID != "" && (rows[index].ToolCallID == nil ||
			*rows[index].ToolCallID != message.ToolCallID) {
			t.Fatalf("%d 番目の tool_call_id が違います: %+v", index, rows[index])
		}
	}
}

// TestTranscriptRestoreRecordsRecoveryTrace は破損からの復元を trace.jsonl へ残す（R-TRC-1）。
func TestTranscriptRestoreRecordsRecoveryTrace(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	if _, err := s.Append(ctx, "", userMessage("こんにちは")); err != nil {
		t.Fatalf("Append が失敗しました: %v", err)
	}
	if err := os.WriteFile(s.TranscriptPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatalf("transcript の破損を再現できませんでした: %v", err)
	}

	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	if !result.Recovered || !result.Notified {
		t.Fatalf("SyncResult = %+v, want Recovered+Notified", result)
	}

	entry := recoveryTraceOf(t, s.Dir())
	if entry == nil {
		t.Fatal("復旧内容が trace.jsonl に記録されていません")
	}
	if entry["action"] != "transcript_restored" {
		t.Errorf("action = %v, want transcript_restored", entry["action"])
	}
	if entry["session_id"] != s.ID() {
		t.Errorf("session_id = %v, want %s", entry["session_id"], s.ID())
	}
	if reason, _ := entry["reason"].(string); !strings.Contains(reason, "解析") {
		t.Errorf("reason = %v", entry["reason"])
	}
	if messages, _ := entry["messages"].(float64); int(messages) != len(readMessages(t, s)) {
		t.Errorf("messages = %v, want %d", entry["messages"], len(readMessages(t, s)))
	}
	assertTranscriptMatchesProjection(t, f.repos, s)
}

// TestRecoverRunningRecordsRecoveryTrace は起動時の running ターン確定を残す（R-TRC-1）。
func TestRecoverRunningRecordsRecoveryTrace(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, turn.ID, toolCallMessage("call_1", "sleep 60")); err != nil {
		t.Fatalf("Append が失敗しました: %v", err)
	}

	manager, repos := reopenManager(t, f)
	report, err := manager.RecoverRunning(ctx)
	if err != nil {
		t.Fatalf("RecoverRunning が失敗しました: %v", err)
	}
	if report.Turns != 1 || len(report.Warnings) != 0 {
		t.Fatalf("RecoveryReport = %+v", report)
	}

	entry := recoveryTraceOf(t, s.Dir())
	if entry == nil {
		t.Fatal("復旧内容が trace.jsonl に記録されていません")
	}
	if entry["action"] != "running_turn_interrupted" {
		t.Errorf("action = %v, want running_turn_interrupted", entry["action"])
	}
	if entry["turn_id"] != turn.ID || entry["session_id"] != s.ID() {
		t.Errorf("復旧行のターン・セッション = %v / %v", entry["turn_id"], entry["session_id"])
	}
	if completed, _ := entry["completed_tool_calls"].(float64); int(completed) != 1 {
		t.Errorf("completed_tool_calls = %v, want 1", entry["completed_tool_calls"])
	}

	// DB の running は残らず、transcript と DB 投影が一致する。
	running, err := repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		t.Fatalf("running ターンの取得に失敗しました: %v", err)
	}
	if len(running) != 0 {
		t.Errorf("running ターンが残っています: %+v", running)
	}
	opened, err := manager.Open(ctx, s.ID())
	if err != nil {
		t.Fatalf("再起動後のセッションを開けませんでした: %v", err)
	}
	assertTranscriptMatchesProjection(t, repos, opened)
}
