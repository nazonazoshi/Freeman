package session_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"freeman/internal/session"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// executeCompactContext は compact_context ツールを引数付きで実行する。
func executeCompactContext(t *testing.T, compactTool *session.CompactContextTool, sess *session.Session, args map[string]any) tool.Outcome {
	t.Helper()
	raw := json.RawMessage(`{}`)
	if args != nil {
		encoded, err := json.Marshal(args)
		if err != nil {
			t.Fatalf("引数の変換に失敗しました: %v", err)
		}
		raw = encoded
	}
	outcome, err := compactTool.Execute(t.Context(), raw, toolExecContext(sess))
	if err != nil {
		t.Fatalf("Execute がエラーを返しました: %v", err)
	}
	return outcome
}

// toolResultCounts はディスク上の transcript の省略済み・非省略のツール結果数を返す。
func toolResultCounts(t *testing.T, sess *session.Session) (int, int) {
	t.Helper()
	compacted, kept := 0, 0
	for _, message := range readTranscript(t, sess) {
		if message.Role != transcript.RoleTool {
			continue
		}
		if session.IsCompacted(message.Content.Text()) {
			compacted++
			continue
		}
		kept++
	}
	return compacted, kept
}

// readTranscriptBytes はトランスクリプトの生バイト列を読む。
func readTranscriptBytes(t *testing.T, sess *session.Session) string {
	t.Helper()
	data, err := os.ReadFile(sess.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	return string(data)
}

// TestCompactContextToolDefaultsFromConfigAndDefaultMinSaved は引数省略時に
// 設定値の keep_recent_tokens と既定の min_saved_tokens（20,000）が使われることを固定する。
func TestCompactContextToolDefaultsFromConfigAndDefaultMinSaved(t *testing.T) {
	_, sess := compactFixture(t,
		strings.Repeat("x", 4000),
		strings.Repeat("y", 4000),
		strings.Repeat("z", 4000),
	)
	compactTool := session.NewCompactContextTool(sess, true, 1000)
	before := readTranscriptBytes(t, sess)

	outcome := executeCompactContext(t, compactTool, sess, nil)
	if outcome.Failed {
		t.Fatalf("既定引数で失敗しました: %s", outcome.Text)
	}
	for _, want := range []string{"スキップしました（プロンプトキャッシュ保護）", "最小閾値 20,000 トークン未満", "履歴は変更していません"} {
		if !strings.Contains(outcome.Text, want) {
			t.Errorf("結果に %q がありません: %s", want, outcome.Text)
		}
	}
	if after := readTranscriptBytes(t, sess); before != after {
		t.Error("最小閾値未満なのに transcript が変更されました")
	}
}

// TestCompactContextToolMinSavedZeroCompacts は min_saved_tokens=0 でガードを外し、
// 明示した keep_recent_tokens で圧縮できること、通知を追記しないことを固定する。
func TestCompactContextToolMinSavedZeroCompacts(t *testing.T) {
	_, sess := compactFixture(t,
		strings.Repeat("x", 4000),
		strings.Repeat("y", 4000),
		strings.Repeat("z", 4000),
	)
	// 設定値は 5000 だが、明示指定の 1000 を優先する。
	compactTool := session.NewCompactContextTool(sess, true, 5000)
	before := readTranscript(t, sess)

	outcome := executeCompactContext(t, compactTool, sess, map[string]any{
		"keep_recent_tokens": 1000,
		"min_saved_tokens":   0,
	})
	if outcome.Failed {
		t.Fatalf("圧縮に失敗しました: %s", outcome.Text)
	}
	for _, want := range []string{"古いツール出力を省略しました: 2 件", "トークン削減", "トークン保持"} {
		if !strings.Contains(outcome.Text, want) {
			t.Errorf("結果に %q がありません: %s", want, outcome.Text)
		}
	}
	compacted, kept := toolResultCounts(t, sess)
	if compacted != 2 || kept != 1 {
		t.Errorf("compacted/kept = %d/%d, want 2/1", compacted, kept)
	}
	after := readTranscript(t, sess)
	if len(after) != len(before) {
		t.Errorf("ツール経由なのにメッセージ数が変わりました: %d -> %d", len(before), len(after))
	}
	for _, message := range after {
		if strings.Contains(message.Content.Text(), session.CompactNote()) {
			t.Errorf("ツール経由なのに通知が追記されました: %s", message.Content.Text())
		}
	}
}

// TestCompactContextToolDryRun は dry_run=true が見積もりだけを返し、
// 履歴を変更しないことを固定する。
func TestCompactContextToolDryRun(t *testing.T) {
	_, sess := compactFixture(t,
		strings.Repeat("x", 4000),
		strings.Repeat("y", 4000),
		strings.Repeat("z", 4000),
	)
	compactTool := session.NewCompactContextTool(sess, true, 1000)
	before := readTranscriptBytes(t, sess)

	outcome := executeCompactContext(t, compactTool, sess, map[string]any{"dry_run": true})
	if outcome.Failed {
		t.Fatalf("dry_run が失敗しました: %s", outcome.Text)
	}
	for _, want := range []string{"圧縮見積もり（未実行）: 2 件", "トークン削減可能", "最小閾値 20,000 トークン", "最小閾値未満のため実行時はスキップされます"} {
		if !strings.Contains(outcome.Text, want) {
			t.Errorf("結果に %q がありません: %s", want, outcome.Text)
		}
	}
	if after := readTranscriptBytes(t, sess); before != after {
		t.Error("dry_run なのに transcript が変更されました")
	}
}

// TestCompactContextToolValidationAndSkips は無効時・不正引数・フォールバックの挙動を固定する。
func TestCompactContextToolValidationAndSkips(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		compactTool := session.NewCompactContextTool(sess, false, 1000)
		before := readTranscriptBytes(t, sess)
		outcome := executeCompactContext(t, compactTool, sess, nil)
		if outcome.Failed {
			t.Fatalf("無効時は失敗にしません: %s", outcome.Text)
		}
		if !strings.Contains(outcome.Text, "compaction.enabled が false のため実行されません") {
			t.Errorf("結果 = %q, want compaction.enabled の案内", outcome.Text)
		}
		if after := readTranscriptBytes(t, sess); before != after {
			t.Error("無効時なのに transcript が変更されました")
		}
	})

	t.Run("keep_recent_zero", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		compactTool := session.NewCompactContextTool(sess, true, 1000)
		outcome := executeCompactContext(t, compactTool, sess, map[string]any{"keep_recent_tokens": 0})
		if !outcome.Failed || !strings.Contains(outcome.Text, "keep_recent_tokens") {
			t.Errorf("outcome = %+v, want keep_recent_tokens の失敗", outcome)
		}
	})

	t.Run("keep_recent_negative", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		compactTool := session.NewCompactContextTool(sess, true, 1000)
		outcome := executeCompactContext(t, compactTool, sess, map[string]any{"keep_recent_tokens": -1})
		if !outcome.Failed || !strings.Contains(outcome.Text, "keep_recent_tokens") {
			t.Errorf("outcome = %+v, want keep_recent_tokens の失敗", outcome)
		}
	})

	t.Run("min_saved_negative", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		compactTool := session.NewCompactContextTool(sess, true, 1000)
		outcome := executeCompactContext(t, compactTool, sess, map[string]any{"min_saved_tokens": -1})
		if !outcome.Failed || !strings.Contains(outcome.Text, "min_saved_tokens") {
			t.Errorf("outcome = %+v, want min_saved_tokens の失敗", outcome)
		}
	})

	t.Run("unknown_field", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		compactTool := session.NewCompactContextTool(sess, true, 1000)
		outcome := executeCompactContext(t, compactTool, sess, map[string]any{"unknown_field": true})
		if !outcome.Failed || !strings.Contains(outcome.Text, "引数が不正") {
			t.Errorf("outcome = %+v, want 引数不正の失敗", outcome)
		}
	})

	t.Run("keep_recent_fallback", func(t *testing.T) {
		// 設定値が 0 以下のときは既定 20,000 にフォールバックするため、
		// 合計 3,000 トークン程度の出力はすべて保持枠に入り対象なしになる。
		_, sess := compactFixture(t,
			strings.Repeat("x", 4000),
			strings.Repeat("y", 4000),
			strings.Repeat("z", 4000),
		)
		compactTool := session.NewCompactContextTool(sess, true, 0)
		before := readTranscriptBytes(t, sess)
		outcome := executeCompactContext(t, compactTool, sess, map[string]any{"min_saved_tokens": 0})
		if outcome.Failed {
			t.Fatalf("フォールバック時に失敗しました: %s", outcome.Text)
		}
		if !strings.Contains(outcome.Text, "直近保持枠より前の省略可能なツール出力がありません") {
			t.Errorf("結果 = %q, want nothing_to_compact の案内", outcome.Text)
		}
		if after := readTranscriptBytes(t, sess); before != after {
			t.Error("対象なしなのに transcript が変更されました")
		}
	})
}
