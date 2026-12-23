package session_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/session"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// toolExecContext はツール実行用の最小の ExecContext を返す。
func toolExecContext(sess *session.Session) tool.ExecContext {
	return tool.ExecContext{CWD: sess.CWD(), SessionDir: sess.Dir()}
}

// historyFixture は履歴編集テスト用のセッションを用意する。
//
// 構成: [0] 実ユーザー, [1] assistant(tool_calls), [2] tool 結果,
// [3] assistant 文書, [4] assistant(tool_calls・未回答), [5] [turn 2] 注記
func historyFixture(t *testing.T) (*fixture, *session.Session, string) {
	t.Helper()
	f := newFixture(t)
	sess := f.createSession()
	ctx := f.t.Context()

	turn, err := sess.StartTurn(ctx, transcript.TextContent("最初の依頼"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID,
		toolCallMessage("call_1", "ls"),
		toolResultMessage("call_1", strings.Repeat("x", 5000)),
		assistantMessage("文書です"),
	); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	if _, err := sess.Append(ctx, turn.ID, toolCallMessage("call_2", "sleep 60")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	// 注記（ターン境界に数えない）
	if _, err := sess.Append(ctx, turn.ID, userMessage("[turn 2] context 1 tokens | total in 1 out 1 | $0.00 | 0s")); err != nil {
		t.Fatalf("Append に失敗しました: %v", err)
	}
	return f, sess, turn.ID
}

func TestInspectHistory(t *testing.T) {
	_, sess, _ := historyFixture(t)
	ctx := t.Context()

	check, err := sess.InspectHistory(ctx, nil, nil, "")
	if err != nil {
		t.Fatalf("InspectHistory に失敗しました: %v", err)
	}
	if !check.Valid {
		t.Errorf("valid = false, want true（%s）", check.ValidationError)
	}
	if check.Total != 6 {
		t.Errorf("total = %d, want 6", check.Total)
	}
	if len(check.Unanswered) != 1 || check.Unanswered[0] != "call_2" {
		t.Errorf("unanswered = %v, want [call_2]", check.Unanswered)
	}
	if len(check.Messages) != 6 {
		t.Errorf("messages = %d, want 6", len(check.Messages))
	}
	// 初回メッセージは <context> 無しのため protected ではない（削除できる）
	if check.Messages[0].Protected || check.Messages[0].Role != "user" {
		t.Errorf("先頭は削除可能なユーザー発言のはず: %+v", check.Messages[0])
	}
	// 範囲指定とロール絞り込み
	only, err := sess.InspectHistory(ctx, new(1), new(2), "tool")
	if err != nil {
		t.Fatalf("InspectHistory(範囲) に失敗しました: %v", err)
	}
	if len(only.Messages) != 1 || only.Messages[0].Index != 2 {
		t.Errorf("範囲+ロール = %+v, want index 2 の tool 1 件", only.Messages)
	}
}

// TestEditHistoryDeleteAndTruncate は削除と切り詰めが投影まで反映されることを確認する。
func TestEditHistoryDeleteAndTruncate(t *testing.T) {
	f, sess, _ := historyFixture(t)
	ctx := t.Context()

	result, err := sess.EditHistory(ctx, []session.HistoryEditOp{
		{Op: "truncate", Index: new(2), MaxChars: new(100)},
		{Op: "delete", Indexes: []int{3}},
	})
	if err != nil {
		t.Fatalf("EditHistory に失敗しました: %v", err)
	}
	if result.Truncated != 1 || result.Deleted != 1 {
		t.Errorf("result = %+v, want truncated=1 deleted=1", result)
	}
	if result.SavedChars <= 0 {
		t.Errorf("saved_chars = %d, want 正", result.SavedChars)
	}

	after := readTranscript(t, sess)
	if err := transcript.Validate(after); err != nil {
		t.Fatalf("編集後の transcript が不正です: %v", err)
	}
	// 履歴へは注記を残さない（ツール結果が記録）。末尾は [turn 2] のまま。
	if len(after) != 5 {
		t.Errorf("編集後の件数 = %d, want 5（注記なし）", len(after))
	}
	for _, message := range after {
		if strings.Contains(message.Content.Text(), "history_edit: 履歴を編集しました") {
			t.Error("履歴に監査注記が残っています")
		}
	}
	// 投影にも反映される（UI は DB を読む）
	rows, err := f.repos.Messages.ListBySession(ctx, sess.ID())
	if err != nil {
		t.Fatalf("投影の取得に失敗しました: %v", err)
	}
	// 投影は再構築済みで、件数は編集後の transcript と一致する
	// seq は transcript の位置と一致する（実行中ターンの部分保存が seq >= len(after) に
	// 1 行残るものがありうるため、件数ではなく seq の一致で見る）。
	if len(rows) < len(after) {
		t.Fatalf("投影が不足しています: rows=%d after=%d", len(rows), len(after))
	}
	for i, row := range rows[:len(after)] {
		if row.Seq != i {
			t.Errorf("投影 seq[%d] = %d, want %d", i, row.Seq, i)
		}
	}
	for _, row := range rows[:len(after)] {
		if strings.Contains(row.Content, "文書です") {
			t.Error("削除したはずの文書が投影に残っています")
		}
	}
}

// TestEditHistoryWhileRunningKeepsProjection は実行中ターンの履歴編集で
// 部分保存が幽霊行として残らないことを確認する（画面の「実行中で終わる」バグ）。
//
// 実行中ターンの tool 呼び出しは transcript に確定済みで、部分保存は
// その末尾位置にある。履歴を先に差し込むと編集後の transcript は短くなり、
// 旧位置のまま戻した部分保存が確定済み行を上書きしたり、
// 「実行中」のまま残ったりする。
func TestEditHistoryWhileRunningKeepsProjection(t *testing.T) {
	f, sess, turnID := historyFixture(t)
	ctx := t.Context()

	// 実行中の部分保存（transcript には無い）
	if err := sess.SaveAssistantPartial(ctx, turnID, "実行中の本文"); err != nil {
		t.Fatalf("SaveAssistantPartial に失敗しました: %v", err)
	}
	// 履歴を編集する（末尾の注記を消す＝件数が減る）
	if _, err := sess.EditHistory(ctx, []session.HistoryEditOp{{Op: "delete", Indexes: []int{5}}}); err != nil {
		t.Fatalf("EditHistory に失敗しました: %v", err)
	}
	after := readTranscript(t, sess)
	if len(after) != 5 {
		t.Fatalf("編集後の件数 = %d, want 5", len(after))
	}
	rows, err := f.repos.Messages.ListBySession(ctx, sess.ID())
	if err != nil {
		t.Fatalf("投影の取得に失敗しました: %v", err)
	}
	// 投影の先頭 len(after) 件は transcript と一致し、seq が連続する
	if len(rows) < len(after) {
		t.Fatalf("投影が不足しています: rows=%d after=%d", len(rows), len(after))
	}
	for i, row := range rows[:len(after)] {
		if row.Seq != i {
			t.Errorf("投影 seq[%d] = %d, want %d", i, row.Seq, i)
		}
		if row.Content != after[i].Content.Text() {
			t.Errorf("投影[%d] = %q, want transcript %q", i, row.Content, after[i].Content.Text())
		}
	}
	// 部分保存が投影の末尾に 1 行だけ残っている（幽霊の重複が無い）
	extra := rows[len(after):]
	if len(extra) != 1 {
		t.Fatalf("部分保存の残り = %d 件, want 1: %+v", len(extra), extra)
	}
	if extra[0].Content != "実行中の本文" {
		t.Errorf("残った部分保存 = %q, want 実行中の本文", extra[0].Content)
	}
	if extra[0].Seq != len(after) {
		t.Errorf("部分保存の seq = %d, want %d", extra[0].Seq, len(after))
	}
}

// TestEditHistoryRejectsProtectedAndOrphan は保護対象と孤立を拒否し、履歴が変わらないことを確認する。
// 実ユーザーの本文置換・切り詰めも拒否する（削除は可）。
func TestEditHistoryRejectsProtectedAndOrphan(t *testing.T) {
	_, sess, _ := historyFixture(t)
	ctx := t.Context()
	before := readTranscript(t, sess)

	cases := []struct {
		name string
		ops  []session.HistoryEditOp
	}{
		{"実ユーザーの本文置換", []session.HistoryEditOp{{Op: "replace_text", Index: new(0), Text: "差し替え"}}},
		{"実ユーザーの切り詰め", []session.HistoryEditOp{{Op: "truncate", Index: new(0), MaxChars: new(3)}}},
		{"未回答呼び出しの削除", []session.HistoryEditOp{{Op: "delete", Indexes: []int{4}}}},
		{"結果だけの削除で孤立", []session.HistoryEditOp{{Op: "delete", Indexes: []int{2}}}},
		{"呼び出しだけの削除で孤立", []session.HistoryEditOp{{Op: "delete", Indexes: []int{1}}}},
		{"tool への replace_text", []session.HistoryEditOp{{Op: "replace_text", Index: new(2), Text: "差し替え"}}},
		{"注記の本文置換", []session.HistoryEditOp{{Op: "replace_text", Index: new(5), Text: "偽の発言"}}},
		{"注記の切り詰め", []session.HistoryEditOp{{Op: "truncate", Index: new(5), MaxChars: new(3)}}},
		{"重複指定", []session.HistoryEditOp{{Op: "delete", Indexes: []int{3}}, {Op: "delete", Indexes: []int{3}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sess.EditHistory(ctx, tc.ops); err == nil {
				t.Fatal("拒否されるはずの編集が通りました")
			}
			after := readTranscript(t, sess)
			if len(after) != len(before) {
				t.Fatalf("拒否されたのに件数が変わりました: %d → %d", len(before), len(after))
			}
			for i := range before {
				if after[i].Content.Text() != before[i].Content.Text() || after[i].Role != before[i].Role {
					t.Fatalf("拒否されたのに中身が変わりました（index %d）", i)
				}
			}
		})
	}
}

// TestEditHistoryDeleteUserRange は実ユーザーの削除と、実ユーザーを含む範囲置換（削除扱い）を確認する。
func TestEditHistoryDeleteUserRange(t *testing.T) {
	t.Run("実ユーザーの削除", func(t *testing.T) {
		_, sess, _ := historyFixture(t)
		ctx := t.Context()
		result, err := sess.EditHistory(ctx, []session.HistoryEditOp{{Op: "delete", Indexes: []int{0}}})
		if err != nil {
			t.Fatalf("実ユーザーの削除に失敗しました: %v", err)
		}
		if result.Deleted != 1 {
			t.Errorf("result = %+v, want deleted=1", result)
		}
		after := readTranscript(t, sess)
		if err := transcript.Validate(after); err != nil {
			t.Fatalf("編集後の transcript が不正です: %v", err)
		}
		for _, message := range after {
			if strings.Contains(message.Content.Text(), "最初の依頼") {
				t.Error("削除したはずの実ユーザー発言が残っています")
			}
		}
	})
	t.Run("実ユーザーを含む範囲置換", func(t *testing.T) {
		_, sess, _ := historyFixture(t)
		ctx := t.Context()
		result, err := sess.EditHistory(ctx, []session.HistoryEditOp{
			{Op: "replace_range", From: new(0), To: new(2), Text: "要約です"},
		})
		if err != nil {
			t.Fatalf("実ユーザーを含む範囲置換に失敗しました: %v", err)
		}
		if result.Replaced != 1 {
			t.Errorf("result = %+v, want replaced=1", result)
		}
		after := readTranscript(t, sess)
		if err := transcript.Validate(after); err != nil {
			t.Fatalf("編集後の transcript が不正です: %v", err)
		}
		for _, message := range after {
			if strings.Contains(message.Content.Text(), "最初の依頼") {
				t.Error("範囲置換したはずの実ユーザー発言が残っています")
			}
		}
	})
}

// TestEditHistoryReplaceRange は範囲の要約置換を確認する。
func TestEditHistoryReplaceRange(t *testing.T) {
	_, sess, _ := historyFixture(t)
	ctx := t.Context()

	result, err := sess.EditHistory(ctx, []session.HistoryEditOp{
		{Op: "replace_range", From: new(1), To: new(3), Text: "ツール実行の要約です"},
	})
	if err != nil {
		t.Fatalf("EditHistory に失敗しました: %v", err)
	}
	if result.Replaced != 1 {
		t.Errorf("replaced = %d, want 1", result.Replaced)
	}
	after := readTranscript(t, sess)
	if err := transcript.Validate(after); err != nil {
		t.Fatalf("編集後の transcript が不正です: %v", err)
	}
	found := false
	for _, message := range after {
		if strings.Contains(message.Content.Text(), "ツール実行の要約です") {
			found = true
		}
	}
	if !found {
		t.Error("要約が履歴にありません")
	}
	// 実ユーザーはそのまま
	if !strings.Contains(after[0].Content.Text(), "最初の依頼") {
		t.Errorf("先頭が変わりました: %+v", after[0])
	}
}

// TestHistoryToolsExecute はツールラッパーの実行を確認する。
func TestHistoryToolsExecute(t *testing.T) {
	_, sess, _ := historyFixture(t)
	ctx := t.Context()

	checkTool := session.NewHistoryInspectTool(sess)
	outcome, err := checkTool.Execute(ctx, []byte(`{}`), toolExecContext(sess))
	if err != nil {
		t.Fatalf("history_inspect の実行に失敗しました: %v", err)
	}
	if outcome.Failed || !strings.Contains(outcome.Text, `"total"`) {
		t.Errorf("history_inspect の結果が不正です: %v", outcome)
	}

	editTool := session.NewHistoryEditTool(sess)
	outcome, err = editTool.Execute(ctx, []byte(`{"operations":[{"op":"truncate","index":2,"max_chars":10}]}`), toolExecContext(sess))
	if err != nil {
		t.Fatalf("history_edit の実行に失敗しました: %v", err)
	}
	if outcome.Failed {
		t.Errorf("history_edit が失敗しました: %v", outcome.Text)
	}

	outcome, err = editTool.Execute(ctx, []byte(`{"operations":[{"op":"delete","indexes":[4]}]}`), toolExecContext(sess))
	if err != nil {
		t.Fatalf("history_edit（拒否）の実行に失敗しました: %v", err)
	}
	if !outcome.Failed {
		t.Errorf("未回答呼び出しの削除が成功扱いです: %v", outcome.Text)
	}
}

// TestEditHistoryAllowsNoteDelete は注記の削除（ステータス行の整理）を許可することを確認する。
func TestEditHistoryAllowsNoteDelete(t *testing.T) {
	_, sess, _ := historyFixture(t)
	if _, err := sess.EditHistory(t.Context(), []session.HistoryEditOp{{Op: "delete", Indexes: []int{5}}}); err != nil {
		t.Fatalf("注記の削除に失敗しました: %v", err)
	}
	after := readTranscript(t, sess)
	for _, message := range after {
		if strings.HasPrefix(message.Content.Text(), "[turn 2]") {
			t.Error("削除したはずの注記が残っています")
		}
	}
}

// TestEditHistoryProtectsFirstContext は先頭の <context> つき初回メッセージが
// 削除・範囲置換・本文置換・切り詰めのいずれでも拒否されることを確認する。
// <context> を持たない先頭（通常の最初の依頼）は削除できる。
func TestEditHistoryProtectsFirstContext(t *testing.T) {
	fixtureWithFirst := func(t *testing.T, first string) (*session.Session, []transcript.Message) {
		t.Helper()
		f := newFixture(t)
		sess := f.createSession()
		ctx := f.t.Context()
		turn, err := sess.StartTurn(ctx, transcript.TextContent(first))
		if err != nil {
			t.Fatalf("StartTurn に失敗しました: %v", err)
		}
		if _, err := sess.Append(ctx, turn.ID, assistantMessage("了解")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		return sess, readTranscript(t, sess)
	}

	t.Run("context付き先頭は保護される", func(t *testing.T) {
		sess, before := fixtureWithFirst(t, "<context>\n環境情報\n</context>\n\n最初の依頼")
		check, err := sess.InspectHistory(t.Context(), new(0), new(0), "")
		if err != nil {
			t.Fatalf("InspectHistory に失敗しました: %v", err)
		}
		if len(check.Messages) != 1 || !check.Messages[0].Protected {
			t.Fatalf("先頭は protected のはず: %+v", check.Messages)
		}
		cases := []struct {
			name string
			ops  []session.HistoryEditOp
		}{
			{"削除", []session.HistoryEditOp{{Op: "delete", Indexes: []int{0}}}},
			{"範囲置換", []session.HistoryEditOp{{Op: "replace_range", From: new(0), To: new(1), Text: "要約"}}},
			{"本文置換", []session.HistoryEditOp{{Op: "replace_text", Index: new(0), Text: "差し替え"}}},
			{"切り詰め", []session.HistoryEditOp{{Op: "truncate", Index: new(0), MaxChars: new(3)}}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := sess.EditHistory(t.Context(), tc.ops); err == nil {
					t.Fatal("拒否されるはずの編集が通りました")
				}
				after := readTranscript(t, sess)
				if len(after) != len(before) {
					t.Fatalf("拒否されたのに件数が変わりました: %d → %d", len(before), len(after))
				}
			})
		}
	})
	t.Run("context無しの先頭は削除できる", func(t *testing.T) {
		sess, _ := fixtureWithFirst(t, "最初の依頼")
		if _, err := sess.EditHistory(t.Context(), []session.HistoryEditOp{{Op: "delete", Indexes: []int{0}}}); err != nil {
			t.Fatalf("context 無しの先頭の削除に失敗しました: %v", err)
		}
	})
	t.Run("2件目以降のcontext本文は保護されない", func(t *testing.T) {
		sess, _ := fixtureWithFirst(t, "最初の依頼")
		ctx := t.Context()
		if _, err := sess.Append(ctx, "", userMessage("<context>\n引用\n</context>\n\n本文")); err != nil {
			t.Fatalf("Append に失敗しました: %v", err)
		}
		check, err := sess.InspectHistory(ctx, new(2), new(2), "")
		if err != nil {
			t.Fatalf("InspectHistory に失敗しました: %v", err)
		}
		if len(check.Messages) != 1 || check.Messages[0].Protected {
			t.Fatalf("2件目以降は protected ではないはず: %+v", check.Messages)
		}
		if _, err := sess.EditHistory(ctx, []session.HistoryEditOp{{Op: "delete", Indexes: []int{2}}}); err != nil {
			t.Fatalf("2件目以降の <context> 本文の削除に失敗しました: %v", err)
		}
	})
}

// TestInspectHistoryRangeValidation は範囲指定の検証を確認する。
func TestInspectHistoryRangeValidation(t *testing.T) {
	_, sess, _ := historyFixture(t)
	ctx := t.Context()
	if _, err := sess.InspectHistory(ctx, new(5), new(2), ""); err == nil {
		t.Error("from > to がエラーになりません")
	}
	if _, err := sess.InspectHistory(ctx, new(100), new(101), ""); err == nil {
		t.Error("範囲外がエラーになりません")
	}
	if _, err := sess.InspectHistory(ctx, new(0), new(999), ""); err == nil {
		t.Error("広すぎる範囲がエラーになりません")
	}
}

// TestAttachImage は画像取り込み（既定の直近 assistant と指定 index）を確認する。
func TestAttachImage(t *testing.T) {
	_, sess, _ := historyFixture(t)
	ctx := t.Context()
	png := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="

	target, _, err := sess.AttachImage(ctx, nil, png, "")
	if err != nil {
		t.Fatalf("AttachImage に失敗しました: %v", err)
	}
	// 直近の assistant は index 4
	if target != 4 {
		t.Errorf("target = %d, want 4", target)
	}
	after := readTranscript(t, sess)
	if !strings.Contains(after[4].Content.Text(), "") {
		t.Error("unreachable")
	}
	var found bool
	for _, part := range after[4].Content.Parts() {
		if part.Type == "image_url" && strings.HasPrefix(part.ImageURL.URL, "attachment://") {
			found = true
		}
	}
	if !found {
		t.Errorf("attachment part がありません: %+v", after[4].Content.Parts())
	}
	if err := transcript.Validate(after); err != nil {
		t.Fatalf("編集後の transcript が不正です: %v", err)
	}
	// 不正な data URL は履歴を変えずに失敗する
	before := len(after)
	if _, _, err := sess.AttachImage(ctx, nil, "data:image/png;base64,これは画像ではない", ""); err == nil {
		t.Error("不正な画像が成功扱いです")
	}
	if got := readTranscript(t, sess); len(got) != before {
		t.Error("失敗したのに履歴が変わりました")
	}
	// tool メッセージへの指定は拒否
	if _, _, err := sess.AttachImage(ctx, new(2), png, ""); err == nil {
		t.Error("tool メッセージへの画像追加が成功扱いです")
	}
}

func TestHistoryInspectExternalSession(t *testing.T) {
	f, selfSess, _ := historyFixture(t)
	ctx := t.Context()

	targetID := "ses_20261220-120000-abcdef01"
	targetDir := filepath.Join(f.cfg.Home, "sessions", targetID)
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	messages := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("Hello Target Keyword")},
		{Role: transcript.RoleAssistant, Content: transcript.TextContent("Response body " + strings.Repeat("x", 9000))},
		{Role: transcript.RoleUser, Content: transcript.TextContent("Another message without key")},
	}
	raw, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(targetDir, "transcript.json")
	if err := os.WriteFile(targetPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	inspectTool := session.NewHistoryInspectTool(selfSess).
		WithHome(f.cfg.Home).
		WithRunningChecker(func(_ context.Context, id string) (bool, error) {
			return id == targetID, nil
		})

	t.Run("他セッションを full_text で読み取り専用参照できる", func(t *testing.T) {
		args := fmt.Sprintf(`{"session_id":%q,"full_text":true}`, targetID)
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatalf("実行失敗: %v", err)
		}
		if outcome.Failed {
			t.Fatalf("失敗扱いです: %s", outcome.Text)
		}
		var got session.HistoryInspect
		if err := json.Unmarshal([]byte(outcome.Text), &got); err != nil {
			t.Fatalf("JSON デコード失敗: %v", err)
		}
		if got.SessionID != targetID || !got.ReadOnly || !got.Running || !got.Truncated {
			t.Fatalf("予期しないメタ情報: %+v", got)
		}
		if len(got.Messages) != 3 {
			t.Fatalf("件数 = %d, want 3", len(got.Messages))
		}
		if got.Messages[0].Content != "Hello Target Keyword" {
			t.Errorf("messages[0].content = %q", got.Messages[0].Content)
		}
		if !strings.Contains(got.Messages[1].Content, "切り詰め") {
			t.Errorf("長文メッセージが切り詰められていません: len=%d", len([]rune(got.Messages[1].Content)))
		}
		afterRaw, err := os.ReadFile(targetPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(afterRaw) != string(raw) {
			t.Error("読み取り専用参照の後に transcript.json が変化しました")
		}
	})

	t.Run("query で大文字小文字を区別せず検索できる", func(t *testing.T) {
		args := fmt.Sprintf(`{"session_id":%q,"query":"target keyword"}`, targetID)
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Failed {
			t.Fatalf("失敗扱いです: %s", outcome.Text)
		}
		var got session.HistoryInspect
		if err := json.Unmarshal([]byte(outcome.Text), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Messages) != 1 || got.Messages[0].Index != 0 {
			t.Fatalf("検索結果が不正です: %+v", got.Messages)
		}
	})

	t.Run("ゴミ箱移動済みは明確にエラーにする", func(t *testing.T) {
		trashID := "ses_20261220-120100-deadbeef"
		if err := os.MkdirAll(filepath.Join(f.cfg.Home, "trash", trashID), 0o700); err != nil {
			t.Fatal(err)
		}
		args := fmt.Sprintf(`{"session_id":%q}`, trashID)
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatal(err)
		}
		if !outcome.Failed || !strings.Contains(outcome.Text, "ゴミ箱") {
			t.Fatalf("ゴミ箱エラーが期待と異なります: %+v", outcome)
		}
	})

	t.Run("存在しないIDはエラーにする", func(t *testing.T) {
		args := `{"session_id":"ses_20261220-120200-00000000"}`
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatal(err)
		}
		if !outcome.Failed || !strings.Contains(outcome.Text, "見つかりません") {
			t.Fatalf("未存在エラーが期待と異なります: %+v", outcome)
		}
	})

	t.Run("不正形式IDはパストラバーサル含め拒否する", func(t *testing.T) {
		args := `{"session_id":"../other"}`
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatal(err)
		}
		if !outcome.Failed || !strings.Contains(outcome.Text, "形式が不正") {
			t.Fatalf("不正形式エラーが期待と異なります: %+v", outcome)
		}
	})

	t.Run("破損JSONはエラーにする", func(t *testing.T) {
		corruptID := "ses_20261220-120300-badc0ffe"
		corruptDir := filepath.Join(f.cfg.Home, "sessions", corruptID)
		if err := os.MkdirAll(corruptDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(corruptDir, "transcript.json"), []byte("{broken"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := fmt.Sprintf(`{"session_id":%q}`, corruptID)
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatal(err)
		}
		if !outcome.Failed || !strings.Contains(outcome.Text, "破損") {
			t.Fatalf("破損エラーが期待と異なります: %+v", outcome)
		}
	})

	t.Run("シンボリックリンクの transcript.json は拒否する", func(t *testing.T) {
		symID := "ses_20261220-120400-12345678"
		symDir := filepath.Join(f.cfg.Home, "sessions", symID)
		if err := os.MkdirAll(symDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(targetPath, filepath.Join(symDir, "transcript.json")); err != nil {
			t.Skipf("シンボリックリンクを作成できません: %v", err)
		}
		args := fmt.Sprintf(`{"session_id":%q}`, symID)
		outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
		if err != nil {
			t.Fatal(err)
		}
		if !outcome.Failed {
			t.Fatalf("シンボリックリンクが拒否されませんでした: %+v", outcome)
		}
	})
}

func TestHistoryInspectFullTextTotalCap(t *testing.T) {
	f, selfSess, _ := historyFixture(t)
	ctx := t.Context()

	targetID := "ses_20261220-130000-aaaaaaaa"
	targetDir := filepath.Join(f.cfg.Home, "sessions", targetID)
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var messages []transcript.Message
	for i := range 8 {
		messages = append(messages, transcript.Message{
			Role:    transcript.RoleAssistant,
			Content: transcript.TextContent(fmt.Sprintf("msg-%d-", i) + strings.Repeat("a", 7000)),
		})
	}
	raw, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "transcript.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	inspectTool := session.NewHistoryInspectTool(selfSess).WithHome(f.cfg.Home)
	args := fmt.Sprintf(`{"session_id":%q,"full_text":true}`, targetID)
	outcome, err := inspectTool.Execute(ctx, []byte(args), toolExecContext(selfSess))
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Failed {
		t.Fatalf("失敗扱いです: %s", outcome.Text)
	}
	var got session.HistoryInspect
	if err := json.Unmarshal([]byte(outcome.Text), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Truncated {
		t.Fatal("合計文字数上限で truncated=true になるべきです")
	}
	if !strings.Contains(got.Messages[len(got.Messages)-1].Content, "合計文字数の上限") {
		t.Errorf("末尾メッセージが省略されていません: %q", got.Messages[len(got.Messages)-1].Content)
	}
}
