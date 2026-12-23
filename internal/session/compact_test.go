package session_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"freeman/internal/session"
	"freeman/internal/transcript"
)

// TestCompactReplacesOldToolResults は古いツール結果だけを省略し、
// 直近の結果とキャッシュ対象プレフィックスを保つことを固定する（R-AGT-11）。
func TestCompactReplacesOldToolResults(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()

	turn, err := sess.StartTurn(ctx, transcript.TextContent("最初の依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	// 大きいツール結果を 3 つ積む（直近 1 つだけ残す設定にする）。
	for _, id := range []string{"call_1", "call_2", "call_3"} {
		if _, err := sess.Append(ctx, turn.ID, toolCallMessage(id, "cat big.go")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, toolResultMessage(id, strings.Repeat("x", 4000))); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
	}
	before := readTranscript(t, sess)
	prefixBefore := firstUserText(before)

	// 1000 トークン（約 4000 文字）だけ残す。
	replaced, err := sess.Compact(ctx, session.CompactOptions{Enabled: true, KeepRecentTokens: 1000})
	if err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	if replaced == 0 {
		t.Fatal("古いツール結果が省略されませんでした")
	}

	after := readTranscript(t, sess)
	if got := firstUserText(after); got != prefixBefore {
		t.Errorf("初回ユーザーメッセージが変わりました: %q → %q", prefixBefore, got)
	}
	compacted, kept := 0, 0
	for _, message := range after {
		if message.Role != transcript.RoleTool {
			continue
		}
		if session.IsCompacted(message.Content.Text()) {
			compacted++
			continue
		}
		kept++
	}
	if compacted == 0 {
		t.Error("省略されたツール結果がありません")
	}
	if kept == 0 {
		t.Error("直近のツール結果まで省略されています")
	}
	// 省略しても件数と role の並びは変えない（ツール呼び出しとの対応を壊さない）。
	if len(after) != len(before)+1 { // +1 は [harness] 通知
		t.Errorf("メッセージ数 = %d, want %d", len(after), len(before)+1)
	}
	if !transcript.IsNote(after[len(after)-1]) ||
		!strings.Contains(after[len(after)-1].Content.Text(), "省略") {
		t.Errorf("末尾に通知がありません: %+v", after[len(after)-1])
	}
	// DB 投影も更新される（UI は DB を読む）。
	rows, err := f.repos.Messages.ListBySession(ctx, sess.ID())
	if err != nil {
		t.Fatalf("メッセージの取得に失敗しました: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Role == transcript.RoleTool && session.IsCompacted(row.Content) {
			found = true
		}
	}
	if !found {
		t.Error("DB 投影に省略が反映されていません")
	}
}

// TestCompactDisabledKeepsTranscript は無効時に何もしないことを固定する。
func TestCompactDisabledKeepsTranscript(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()
	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolCallMessage("call_1", "ls")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolResultMessage("call_1", strings.Repeat("y", 4000))); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	before, err := os.ReadFile(sess.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	if _, err := sess.Compact(ctx, session.CompactOptions{Enabled: false, KeepRecentTokens: 1}); err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	after, err := os.ReadFile(sess.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	if string(before) != string(after) {
		t.Error("無効時に transcript が変わりました")
	}
}

// TestCompactSuppressNoteSkipsHarnessNote は SuppressNote=true のとき末尾通知を出さないことを固定する。
func TestCompactSuppressNoteSkipsHarnessNote(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()
	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	for _, id := range []string{"call_1", "call_2"} {
		if _, err := sess.Append(ctx, turn.ID, toolCallMessage(id, "cat big.go")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, toolResultMessage(id, strings.Repeat("x", 4000))); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
	}
	before := readTranscript(t, sess)

	replaced, err := sess.Compact(ctx, session.CompactOptions{
		Enabled:          true,
		KeepRecentTokens: 1000,
		SuppressNote:     true,
	})
	if err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	if replaced == 0 {
		t.Fatal("古いツール結果が省略されませんでした")
	}
	after := readTranscript(t, sess)
	if len(after) != len(before) {
		t.Fatalf("SuppressNote=true なのにメッセージ数が増えました: %d -> %d", len(before), len(after))
	}
	for _, message := range after {
		if strings.Contains(message.Content.Text(), session.CompactNote()) {
			t.Errorf("SuppressNote=true なのに通知が追記されています: %+v", message)
		}
	}
}

// TestCompactPlainOutputOmitsInvalidPath は通常出力に架空の outputs/ パスを入れないことを固定する。
func TestCompactPlainOutputOmitsInvalidPath(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()

	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	for _, id := range []string{"call_1", "call_2"} {
		if _, err := sess.Append(ctx, turn.ID, toolCallMessage(id, "echo plain")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, toolResultMessage(id, strings.Repeat("a", 4000))); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
	}

	replaced, err := sess.Compact(ctx, session.CompactOptions{Enabled: true, KeepRecentTokens: 1000})
	if err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	if replaced != 1 {
		t.Fatalf("replaced = %d, want 1", replaced)
	}
	after := readTranscript(t, sess)
	var firstTool string
	for _, msg := range after {
		if msg.Role == transcript.RoleTool {
			firstTool = msg.Content.Text()
			break
		}
	}
	if firstTool != "[以前のツール出力は省略しました]" {
		t.Errorf("省略文 = %q, want [以前のツール出力は省略しました]", firstTool)
	}
	if strings.Contains(firstTool, "outputs/") {
		t.Errorf("通常出力の省略文に outputs/ が含まれています: %q", firstTool)
	}
	if !session.IsCompacted(firstTool) {
		t.Errorf("IsCompacted(%q) = false, want true", firstTool)
	}
}

// TestCompactPreservesTruncatedFullPath は切り詰めマーカーの全文パスだけを保持することを固定する。
func TestCompactPreservesTruncatedFullPath(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()

	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	fullPath := "/tmp/sessions/s1/outputs/0001.txt"
	truncated := strings.Repeat("z", 4000) + "\n…[truncated; full output: " + fullPath + "]"
	if _, err := sess.Append(ctx, turn.ID, toolCallMessage("call_1", "cat huge")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolResultMessage("call_1", truncated)); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolCallMessage("call_2", "echo keep")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolResultMessage("call_2", strings.Repeat("k", 4000))); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}

	replaced, err := sess.Compact(ctx, session.CompactOptions{Enabled: true, KeepRecentTokens: 1000})
	if err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	if replaced != 1 {
		t.Fatalf("replaced = %d, want 1", replaced)
	}
	after := readTranscript(t, sess)
	var firstTool string
	for _, msg := range after {
		if msg.Role == transcript.RoleTool {
			firstTool = msg.Content.Text()
			break
		}
	}
	want := "[以前のツール出力は省略しました。全文: " + fullPath + "]"
	if firstTool != want {
		t.Errorf("省略文 = %q, want %q", firstTool, want)
	}
	if !session.IsCompacted(firstTool) {
		t.Errorf("IsCompacted(%q) = false, want true", firstTool)
	}
	if session.IsCompacted("[以前のツール出力は省略しました。全文: /tmp/no-close") {
		t.Error("末尾 ] 無しを省略済みと誤判定しました")
	}
}

// TestCompactSkipsAlreadyCompactedInTailBudget は省略済みメッセージが直近枠を消費しないことを固定する。
func TestCompactSkipsAlreadyCompactedInTailBudget(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()

	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	// 直近に大きい未省略結果を 1 つ、その後に既に省略済みの結果を多数積む。
	if _, err := sess.Append(ctx, turn.ID, toolCallMessage("call_keep", "cat recent")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolResultMessage("call_keep", strings.Repeat("a", 800))); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	for i := range 10 {
		id := "comp_" + string(rune('a'+i))
		if _, err := sess.Append(ctx, turn.ID, toolCallMessage(id, "old")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, toolResultMessage(id, session.CompactedToolResult())); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
	}

	// 800 ASCII chars = 200 tokens。KeepRecentTokens=250 なので call_keep は残るべき。
	// 旧実装では省略済み 10 件のバイト長が加算されて call_keep まで消えていた。
	replaced, err := sess.Compact(ctx, session.CompactOptions{Enabled: true, KeepRecentTokens: 250})
	if err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	if replaced != 0 {
		t.Fatalf("replaced = %d, want 0（省略済みが tail 枠を圧迫してはいけません）", replaced)
	}
}

// TestCompactJapaneseTokenEstimate は日本語テキストが ASCII より多いトークン数で見積もられることを固定する。
func TestCompactJapaneseTokenEstimate(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()

	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	// 400 文字の日本語（400 tokens 相当）を 2 件積む。KeepRecentTokens=500 なら直近 1 件のみ残る。
	ja := strings.Repeat("あ", 400)
	for _, id := range []string{"call_1", "call_2"} {
		if _, err := sess.Append(ctx, turn.ID, toolCallMessage(id, "echo ja")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, toolResultMessage(id, ja)); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
	}
	replaced, err := sess.Compact(ctx, session.CompactOptions{Enabled: true, KeepRecentTokens: 500})
	if err != nil {
		t.Fatalf("Compact に失敗しました: %v", err)
	}
	if replaced != 1 {
		t.Fatalf("replaced = %d, want 1", replaced)
	}
}

// compactFixture は指定件数のツール出力を持つセッションを用意する。
func compactFixture(t *testing.T, outputs ...string) (*fixture, *session.Session) {
	t.Helper()
	f := newFixture(t)
	sess := f.createSession()
	ctx := t.Context()
	turn, err := sess.StartTurn(ctx, transcript.TextContent("依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	for index, output := range outputs {
		id := fmt.Sprintf("call_%d", index+1)
		if _, err := sess.Append(ctx, turn.ID, toolCallMessage(id, "cat big.go")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, toolResultMessage(id, output)); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
	}
	return f, sess
}

// TestCompactWithResultBelowMinSavedTokensIsNoOp は最小削減量未満のとき、
// 履歴も DB 投影も通知も変更しないことを固定する。
func TestCompactWithResultBelowMinSavedTokensIsNoOp(t *testing.T) {
	f, sess := compactFixture(t,
		strings.Repeat("x", 4000),
		strings.Repeat("y", 4000),
		strings.Repeat("z", 4000),
	)
	ctx := t.Context()
	before, err := os.ReadFile(sess.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}

	result, err := sess.CompactWithResult(ctx, session.CompactOptions{
		Enabled:          true,
		KeepRecentTokens: 1000,
		MinSavedTokens:   5000,
	})
	if err != nil {
		t.Fatalf("CompactWithResult に失敗しました: %v", err)
	}
	if !result.Skipped || result.Reason != "below_min_saved" {
		t.Fatalf("result = %+v, want Skipped=true, Reason=below_min_saved", result)
	}
	if result.Replaced != 0 {
		t.Errorf("Replaced = %d, want 0", result.Replaced)
	}
	if result.SavedTokens <= 0 || result.SavedTokens >= 5000 {
		t.Errorf("SavedTokens = %d, want 0 < n < 5000", result.SavedTokens)
	}
	if result.KeptTokens != 1000 {
		t.Errorf("KeptTokens = %d, want 1000", result.KeptTokens)
	}
	after, err := os.ReadFile(sess.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	if string(before) != string(after) {
		t.Error("最小削減量未満なのに transcript が変更されました")
	}
	rows, err := f.repos.Messages.ListBySession(ctx, sess.ID())
	if err != nil {
		t.Fatalf("メッセージの取得に失敗しました: %v", err)
	}
	for _, row := range rows {
		if row.Role == transcript.RoleTool && session.IsCompacted(row.Content) {
			t.Errorf("最小削減量未満なのに DB 投影が省略済みです: %+v", row)
		}
		if strings.Contains(row.Content, session.CompactNote()) {
			t.Errorf("最小削減量未満なのに通知が保存されました: %s", row.Content)
		}
	}
	for _, message := range readTranscript(t, sess) {
		if strings.Contains(message.Content.Text(), session.CompactNote()) {
			t.Errorf("最小削減量未満なのに通知が追記されました: %s", message.Content.Text())
		}
	}
}

// TestCompactWithResultMinSavedTokensCompactsAndKeepsFullPath は最小削減量以上なら
// 一括で省略し、全文パスマーカーと直近結果を保つことを固定する。
func TestCompactWithResultMinSavedTokensCompactsAndKeepsFullPath(t *testing.T) {
	fullPath := "/tmp/sessions/s1/outputs/0001.txt"
	first := strings.Repeat("p", 4000) + "\n…[truncated; full output: " + fullPath + "]"
	kept := strings.Repeat("r", 4000)
	_, sess := compactFixture(t, first, strings.Repeat("q", 4000), kept)
	ctx := t.Context()
	before := readTranscript(t, sess)

	result, err := sess.CompactWithResult(ctx, session.CompactOptions{
		Enabled:          true,
		KeepRecentTokens: 1000,
		MinSavedTokens:   100,
	})
	if err != nil {
		t.Fatalf("CompactWithResult に失敗しました: %v", err)
	}
	if result.Skipped || result.Reason != "" {
		t.Fatalf("result = %+v, want 非スキップ", result)
	}
	if result.Replaced != 2 {
		t.Errorf("Replaced = %d, want 2", result.Replaced)
	}
	if result.SavedTokens < 100 {
		t.Errorf("SavedTokens = %d, want >= 100", result.SavedTokens)
	}
	if result.KeptTokens != 1000 {
		t.Errorf("KeptTokens = %d, want 1000", result.KeptTokens)
	}

	after := readTranscript(t, sess)
	if len(after) != len(before)+1 {
		t.Fatalf("メッセージ数 = %d, want %d（通知を 1 回追記）", len(after), len(before)+1)
	}
	var tools []string
	for _, message := range after {
		if message.Role == transcript.RoleTool {
			tools = append(tools, message.Content.Text())
		}
	}
	if len(tools) != 3 {
		t.Fatalf("ツール結果数 = %d, want 3", len(tools))
	}
	wantFirst := "[以前のツール出力は省略しました。全文: " + fullPath + "]"
	if tools[0] != wantFirst {
		t.Errorf("tools[0] = %q, want %q", tools[0], wantFirst)
	}
	if !session.IsCompacted(tools[1]) {
		t.Errorf("tools[1] が省略されていません: %q", tools[1])
	}
	if tools[2] != kept {
		t.Error("直近のツール結果が保持されていません")
	}
	if last := after[len(after)-1]; !transcript.IsNote(last) ||
		!strings.Contains(last.Content.Text(), session.CompactNote()) {
		t.Errorf("末尾に通知がありません: %+v", last)
	}
}

// TestCompactWithResultDryRunDoesNotModifyHistory は DryRun が見積もりだけを返し、
// 履歴を変更しないことを固定する（最小閾値の内側でも同じ）。
func TestCompactWithResultDryRunDoesNotModifyHistory(t *testing.T) {
	cases := []struct {
		name     string
		minSaved int
	}{
		{name: "ガード無効", minSaved: 0},
		{name: "最小閾値未満", minSaved: 5000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, sess := compactFixture(t,
				strings.Repeat("x", 4000),
				strings.Repeat("y", 4000),
				strings.Repeat("z", 4000),
			)
			ctx := t.Context()
			before, err := os.ReadFile(sess.TranscriptPath())
			if err != nil {
				t.Fatalf("transcript の読み込みに失敗しました: %v", err)
			}

			result, err := sess.CompactWithResult(ctx, session.CompactOptions{
				Enabled:          true,
				KeepRecentTokens: 1000,
				MinSavedTokens:   tc.minSaved,
				DryRun:           true,
			})
			if err != nil {
				t.Fatalf("CompactWithResult に失敗しました: %v", err)
			}
			if result.Skipped {
				t.Errorf("result = %+v, want 非スキップの見積もり", result)
			}
			if result.Replaced != 2 {
				t.Errorf("Replaced = %d, want 2", result.Replaced)
			}
			if result.SavedTokens <= 0 {
				t.Errorf("SavedTokens = %d, want > 0", result.SavedTokens)
			}
			if result.KeptTokens != 1000 {
				t.Errorf("KeptTokens = %d, want 1000", result.KeptTokens)
			}
			after, err := os.ReadFile(sess.TranscriptPath())
			if err != nil {
				t.Fatalf("transcript の読み込みに失敗しました: %v", err)
			}
			if string(before) != string(after) {
				t.Error("DryRun なのに transcript が変更されました")
			}
			for _, message := range readTranscript(t, sess) {
				if strings.Contains(message.Content.Text(), session.CompactNote()) {
					t.Errorf("DryRun なのに通知が追記されました: %s", message.Content.Text())
				}
			}
		})
	}
}

// TestCompactWithResultZeroMinSavedCompacts は MinSavedTokens=0・DryRun=false が
// 従来どおり実行されることを固定する。
func TestCompactWithResultZeroMinSavedCompacts(t *testing.T) {
	_, sess := compactFixture(t,
		strings.Repeat("x", 4000),
		strings.Repeat("y", 4000),
		strings.Repeat("z", 4000),
	)
	ctx := t.Context()
	result, err := sess.CompactWithResult(ctx, session.CompactOptions{
		Enabled:          true,
		KeepRecentTokens: 1000,
	})
	if err != nil {
		t.Fatalf("CompactWithResult に失敗しました: %v", err)
	}
	if result.Skipped || result.Reason != "" {
		t.Fatalf("result = %+v, want 非スキップ", result)
	}
	if result.Replaced != 2 {
		t.Errorf("Replaced = %d, want 2", result.Replaced)
	}
	compacted, kept := 0, 0
	for _, message := range readTranscript(t, sess) {
		if message.Role != transcript.RoleTool {
			continue
		}
		if session.IsCompacted(message.Content.Text()) {
			compacted++
		} else {
			kept++
		}
	}
	if compacted != 2 || kept != 1 {
		t.Errorf("compacted/kept = %d/%d, want 2/1", compacted, kept)
	}
}

// TestCompactWithResultSkipReasons は無効・保持枠なし・対象なしの理由を固定する。
func TestCompactWithResultSkipReasons(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		result, err := sess.CompactWithResult(t.Context(), session.CompactOptions{
			Enabled: false, KeepRecentTokens: 1000,
		})
		if err != nil {
			t.Fatalf("CompactWithResult に失敗しました: %v", err)
		}
		if !result.Skipped || result.Reason != "disabled" {
			t.Errorf("result = %+v, want Skipped=true, Reason=disabled", result)
		}
	})
	t.Run("no_keep_recent", func(t *testing.T) {
		_, sess := compactFixture(t, strings.Repeat("x", 4000))
		result, err := sess.CompactWithResult(t.Context(), session.CompactOptions{
			Enabled: true, KeepRecentTokens: 0,
		})
		if err != nil {
			t.Fatalf("CompactWithResult に失敗しました: %v", err)
		}
		if !result.Skipped || result.Reason != "no_keep_recent" {
			t.Errorf("result = %+v, want Skipped=true, Reason=no_keep_recent", result)
		}
	})
	t.Run("nothing_to_compact", func(t *testing.T) {
		_, sess := compactFixture(t)
		result, err := sess.CompactWithResult(t.Context(), session.CompactOptions{
			Enabled: true, KeepRecentTokens: 1000,
		})
		if err != nil {
			t.Fatalf("CompactWithResult に失敗しました: %v", err)
		}
		if !result.Skipped || result.Reason != "nothing_to_compact" {
			t.Errorf("result = %+v, want Skipped=true, Reason=nothing_to_compact", result)
		}
	})
}

// readTranscript はディスクの transcript を読む。
func readTranscript(t *testing.T, sess *session.Session) []transcript.Message {
	t.Helper()
	data, err := os.ReadFile(sess.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	messages, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("transcript が破損しています: %v", err)
	}
	return messages
}

// firstUserText は最初の user メッセージ本文を返す。
func firstUserText(messages []transcript.Message) string {
	for _, message := range messages {
		if message.Role == transcript.RoleUser {
			return message.Content.Text()
		}
	}
	return ""
}
