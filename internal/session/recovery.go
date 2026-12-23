package session

import (
	"path/filepath"
	"time"

	"freeman/internal/trace"
)

// 復旧の種類（trace.jsonl の action）。
const (
	// recoveryRunningTurn は起動時に running ターンを中断確定したことを表す。
	recoveryRunningTurn = "running_turn_interrupted"
	// recoveryTranscriptRestore は transcript を last-good から復元したことを表す。
	recoveryTranscriptRestore = "transcript_restored"
)

// recoveryEntry は復旧内容を記録する trace.jsonl の 1 行（R-TRC-1）。
type recoveryEntry struct {
	Type      string `json:"type"`
	At        string `json:"at"`
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id,omitempty"`
	TurnSeq   int    `json:"turn_seq,omitempty"`
	// Action は復旧の種類（recoveryRunningTurn / recoveryTranscriptRestore）。
	Action string `json:"action"`
	// Reason は復旧の理由（中断理由・破損理由）。
	Reason string `json:"reason,omitempty"`
	// CompletedToolCalls は補完した未完了ツール結果の件数。
	CompletedToolCalls int `json:"completed_tool_calls,omitempty"`
	// Messages は復旧後の transcript の項目数。
	Messages int `json:"messages,omitempty"`
}

// tracePath はセッションディレクトリの trace.jsonl を返す。
func tracePath(dir string) string { return filepath.Join(dir, trace.FileName) }

// recordRecovery は復旧内容を trace.jsonl へ追記する。失敗は警告に留める。
//
// transcript と DB の整合が取れた後にだけ呼び、復旧の事実を残す（R-TRC-1）。
func (s *Session) recordRecovery(entry recoveryEntry) {
	entry.Type = trace.TypeRecovery
	entry.SessionID = s.id
	if entry.At == "" {
		entry.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := trace.Append(tracePath(s.dir), entry); err != nil {
		s.logger.Warn("復旧内容のトレースに失敗しました", "session_id", s.id, "error", err)
	}
}
