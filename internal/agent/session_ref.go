package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// sessionRefPattern はセッション ID の形式（B0: ses_YYYYMMDD-HHMMSS-<hex8>）。
// RE2 は隣接する ID の区切り文字を消費してしまうため、前後境界は isWordByte で判定する。
var sessionRefPattern = regexp.MustCompile(`ses_\d{8}-\d{6}-[0-9a-f]{8}`)

// sessionRef は実在確認済みの参照セッション。
type sessionRef struct {
	ID string
}

// appendSessionRefs はこのターンの生ユーザー入力に含まれる参照セッション ID を検出し、
// tool_search → history_inspect の案内を [harness] ノートとして追記する。
//
// UI の会話本文にも SSE status にも出さないため、appendNote ではなく session.Append を直接呼ぶ。
func (a *Agent) appendSessionRefs(ctx context.Context, turn *repository.Turn, usage turnUsage) (loopResult, bool) {
	refs := detectSessionRefs(a.cfg.Home, a.session.ID(), turn.UserText)
	if len(refs) == 0 {
		return loopResult{}, true
	}
	messages := make([]transcript.Message, 0, len(refs))
	for _, ref := range refs {
		messages = append(messages, noteMessage(harnessText(formatSessionRefNote(ref))))
	}
	if _, err := a.session.Append(ctx, turn.ID, messages...); err != nil {
		if ctx.Err() != nil {
			return a.interrupt(ctx, turn.ID, usage), false
		}
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: usage}, false
	}
	return loopResult{}, true
}

// detectSessionRefs はユーザー入力テキスト（<context> 以降）から実在するセッション参照を抽出する。
// 出現順を保って重複を除き、自分自身・存在しないパス・シンボリックリンクは除外する。
func detectSessionRefs(home, selfID, userText string) []sessionRef {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	raw := stripContextBlock(userText)
	indices := sessionRefPattern.FindAllStringIndex(raw, -1)
	if len(indices) == 0 {
		return nil
	}
	sessionsRoot := filepath.Join(home, "sessions")
	seen := make(map[string]struct{}, len(indices))
	var refs []sessionRef
	for _, span := range indices {
		start, end := span[0], span[1]
		if (start > 0 && isWordByte(raw[start-1])) || (end < len(raw) && isWordByte(raw[end])) {
			continue
		}
		id := raw[start:end]
		if id == selfID {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}

		dir := filepath.Join(sessionsRoot, id)
		dirInfo, err := os.Lstat(dir)
		if err != nil || !dirInfo.IsDir() {
			continue
		}
		path := filepath.Join(dir, "transcript.json")
		fileInfo, err := os.Lstat(path)
		if err != nil || !fileInfo.Mode().IsRegular() {
			continue
		}
		refs = append(refs, sessionRef{ID: id})
	}
	return refs
}

// stripContextBlock は初回ユーザーメッセージに前置された <context>...</context> を除く。
// internal/session の titleFromUserText と同じ境界で剥がす。
func stripContextBlock(text string) string {
	if _, after, ok := strings.CutLast(text, "</context>"); ok {
		return after
	}
	return text
}

// isWordByte は ASCII の英数字・アンダースコアかを返す。
func isWordByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

// formatSessionRefNote は [harness] 接頭辞を除いた参照ノート本文を組み立てる。
func formatSessionRefNote(ref sessionRef) string {
	return fmt.Sprintf("Referenced session: %s\nUse tool_search to find %q, then invoke it with session_id=%q.", ref.ID, session.HistoryInspectName, ref.ID)
}
