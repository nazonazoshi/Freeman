package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"freeman/internal/session"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// fakeRunner は run モードの切り離し実行を記録する。
type fakeRunner struct {
	tasks []string
	err   error
}

func (r *fakeRunner) StartDetachedTurn(_ context.Context, sess *session.Session, task string) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	r.tasks = append(r.tasks, task)
	return "turn-test-1", nil
}

// newSessionFixture は historyFixture と同じ構成のセッションと session_new ツールを用意する。
func newSessionFixture(t *testing.T) (*fixture, *session.Session, *session.SessionNewTool, *fakeRunner) {
	t.Helper()
	f, sess, _ := historyFixture(t)
	runner := &fakeRunner{}
	tool := session.NewSessionNewTool(f.manager, sess, runner)
	return f, sess, tool, runner
}

func executeSessionNew(t *testing.T, tool *session.SessionNewTool, sess *session.Session, args map[string]any) tool.Outcome {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("引数の変換に失敗しました: %v", err)
	}
	outcome, err := tool.Execute(t.Context(), raw, toolExecContext(sess))
	if err != nil {
		t.Fatalf("Execute がエラーを返しました: %v", err)
	}
	return outcome
}

func TestSessionNewCreate(t *testing.T) {
	_, sess, toolNew, _ := newSessionFixture(t)
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{"mode": "create"})
	if outcome.Failed {
		t.Fatalf("create が失敗しました: %s", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "[session_created]") {
		t.Errorf("機械可読行がありません: %s", outcome.Text)
	}
}

func TestSessionNewForkSummary(t *testing.T) {
	f, sess, toolNew, _ := newSessionFixture(t)
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{
		"mode": "fork", "inherit": "summary", "handoff_summary": "要点はこれです",
	})
	if outcome.Failed {
		t.Fatalf("fork summary が失敗しました: %s", outcome.Text)
	}
	id := parseCreatedID(t, outcome.Text)
	created, err := f.manager.Open(t.Context(), id)
	if err != nil {
		t.Fatalf("作ったセッションを開けません: %v", err)
	}
	messages := created.Messages()
	if len(messages) != 1 {
		t.Fatalf("要約 1 件だけのはずが %d 件です", len(messages))
	}
	if !transcript.IsHandoffSummary(messages[0]) {
		t.Errorf("先頭は引き継ぎ要約ノートのはず: %s", messages[0].Content.Text())
	}
	if !strings.Contains(messages[0].Content.Text(), "要点はこれです") {
		t.Errorf("要約本文がありません: %s", messages[0].Content.Text())
	}
	if strings.Contains(messages[0].Content.Text(), "最初の依頼") {
		t.Errorf("親の生履歴がコピーされています: %s", messages[0].Content.Text())
	}
}

func TestSessionNewForkRange(t *testing.T) {
	f, sess, toolNew, _ := newSessionFixture(t)
	// 範囲は先頭の実ユーザーから。開始側の丸めは実ユーザーの位置に一致する。
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{
		"mode": "fork", "inherit": "range", "from_index": 0, "to_index": 3,
	})
	if outcome.Failed {
		t.Fatalf("fork range が失敗しました: %s", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "引き継ぎ範囲:") {
		t.Errorf("採用範囲が返っていません: %s", outcome.Text)
	}
	id := parseCreatedID(t, outcome.Text)
	created, err := f.manager.Open(t.Context(), id)
	if err != nil {
		t.Fatalf("作ったセッションを開けません: %v", err)
	}
	messages := created.Messages()
	if len(messages) == 0 {
		t.Fatal("引き継ぎ履歴が空です")
	}
	// 先頭は実ユーザー発言であること（<context> は新セッション用に付け直される）。
	if messages[0].Role != transcript.RoleUser || transcript.IsNote(messages[0]) {
		t.Errorf("先頭は実ユーザーのはず: %+v", messages[0])
	}
	first := messages[0].Content.Text()
	if !strings.Contains(first, created.ID()) {
		t.Errorf("先頭に新しいセッション ID の <context> がありません: %s", first)
	}
	if !strings.Contains(first, "parent_session: "+sess.ID()) {
		t.Errorf("parent_session 行に旧 ID がありません: %s", first)
	}
	if strings.Contains(first, sess.TranscriptPath()) {
		t.Errorf("旧 transcript パスが残っています: %s", first)
	}
	if err := transcript.Validate(messages); err != nil {
		t.Errorf("引き継ぎ履歴が不正です: %v", err)
	}
	// 未回答の tool_calls（call_2）を含まないこと。
	for _, message := range messages {
		for _, call := range message.ToolCalls {
			if call.ID == "call_2" {
				t.Errorf("未回答の呼び出しが引き継がれました: %+v", message)
			}
		}
	}
}

func TestSessionNewRun(t *testing.T) {
	_, sess, toolNew, runner := newSessionFixture(t)
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{
		"mode": "run", "inherit": "none", "task": "新しいセッションで調べておいて",
	})
	if outcome.Failed {
		t.Fatalf("run が失敗しました: %s", outcome.Text)
	}
	if len(runner.tasks) != 1 || runner.tasks[0] != "新しいセッションで調べておいて" {
		t.Errorf("runner に渡されたタスク = %v", runner.tasks)
	}
	if !strings.Contains(outcome.Text, "切り離して実行中") {
		t.Errorf("切り離し実行の文言がありません: %s", outcome.Text)
	}
}

func TestSessionNewValidation(t *testing.T) {
	_, sess, toolNew, _ := newSessionFixture(t)
	cases := []map[string]any{
		{"mode": "bogus"},
		{"mode": "fork", "inherit": "full"}, // 廃止した値も不正値として拒否する
		{"mode": "create", "inherit": "summary"},
		{"mode": "fork", "inherit": "summary"},
		{"mode": "fork", "inherit": "range", "from_index": 0},
		{"mode": "fork", "task": "task は run 専用"},
		{"mode": "run"},
	}
	for _, tc := range cases {
		outcome := executeSessionNew(t, toolNew, sess, tc)
		if !outcome.Failed {
			t.Errorf("引数 %v は失敗するはずですが成功しました: %s", tc, outcome.Text)
		}
	}
}

// parseCreatedID はツール結果から [session_created] session_id=... を取り出す。
func parseCreatedID(t *testing.T, text string) string {
	t.Helper()
	const marker = "session_id="
	_, after, ok := strings.Cut(text, marker)
	if !ok {
		t.Fatalf("session_id がありません: %s", text)
	}
	rest := after
	end := strings.IndexAny(rest, " \t\r\n")
	if end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// TestSessionNewDeleteCurrent は delete_current=true で現在セッションの削除予約の
// マーカーが出力に載ることを固定する。デフォルトでは載らない。
func TestSessionNewDeleteCurrent(t *testing.T) {
	_, sess, toolNew, _ := newSessionFixture(t)
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{
		"mode": "create", "delete_current": true,
	})
	if outcome.Failed {
		t.Fatalf("delete_current 付き create が失敗しました: %s", outcome.Text)
	}
	if got := parseDeleteID(t, outcome.Text); got != sess.ID() {
		t.Errorf("削除予約のセッション ID = %q, want %q", got, sess.ID())
	}

	plain := executeSessionNew(t, toolNew, sess, map[string]any{"mode": "create"})
	if plain.Failed {
		t.Fatalf("create が失敗しました: %s", plain.Text)
	}
	if strings.Contains(plain.Text, session.SessionDeleteMarker) {
		t.Errorf("デフォルトで削除予約のマーカーが付きました: %s", plain.Text)
	}

	// 明示的な false でも付かない。
	explicitFalse := executeSessionNew(t, toolNew, sess, map[string]any{"mode": "create", "delete_current": false})
	if explicitFalse.Failed {
		t.Fatalf("delete_current=false の create が失敗しました: %s", explicitFalse.Text)
	}
	if strings.Contains(explicitFalse.Text, session.SessionDeleteMarker) {
		t.Errorf("delete_current=false でマーカーが付きました: %s", explicitFalse.Text)
	}
}

// TestSessionNewDeleteCurrentFork は fork でも delete_current が効くことを固定する。
func TestSessionNewDeleteCurrentFork(t *testing.T) {
	_, sess, toolNew, _ := newSessionFixture(t)
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{
		"mode": "fork", "inherit": "summary", "handoff_summary": "要点", "delete_current": true,
	})
	if outcome.Failed {
		t.Fatalf("delete_current 付き fork が失敗しました: %s", outcome.Text)
	}
	if got := parseDeleteID(t, outcome.Text); got != sess.ID() {
		t.Errorf("削除予約のセッション ID = %q, want %q", got, sess.ID())
	}
}

// TestSessionNewDeleteCurrentRunFailure は run のタスク開始に失敗しても、
// 作成通知と削除予約のマーカーが両方出力に残ることを固定する。
func TestSessionNewDeleteCurrentRunFailure(t *testing.T) {
	f, sess, _, runner := newSessionFixture(t)
	runner.err = errors.New("起動に失敗")
	toolNew := session.NewSessionNewTool(f.manager, sess, runner)
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{
		"mode": "run", "inherit": "none", "task": "作業", "delete_current": true,
	})
	if !outcome.Failed {
		t.Fatal("run 開始失敗なのに Failed になっていません")
	}
	if !strings.Contains(outcome.Text, "[session_created]") {
		t.Errorf("作成マーカーがありません: %s", outcome.Text)
	}
	if got := parseDeleteID(t, outcome.Text); got != sess.ID() {
		t.Errorf("削除予約のセッション ID = %q, want %q", got, sess.ID())
	}
}

// TestSessionNewCreateSweepsOldest は session_new の create 経路でも
// 上限超過分の最古がゴミ箱へ送られることを確認する（第2期）。
func TestSessionNewCreateSweepsOldest(t *testing.T) {
	f, sess, toolNew, _ := newSessionFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(sess.CWD())
	middle := f.createSessionAt(sess.CWD())
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	// 現在セッションを含め保持中 3 件。session_new create で上限 4 件目を作ると最古が送られる。
	f.cfg.SessionRetention.MaxSessionsPerCWD = 3
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{"mode": "create"})
	if outcome.Failed {
		t.Fatalf("create が失敗しました: %s", outcome.Text)
	}
	createdID := parseCreatedID(t, outcome.Text)
	if record := f.record(t, oldest.ID()); record.DeletedAt == nil {
		t.Error("session_new create で最古セッションがゴミ箱へ送られていません")
	}
	for _, id := range []string{middle.ID(), sess.ID(), createdID} {
		if record := f.record(t, id); record.DeletedAt != nil {
			t.Errorf("セッション %s がゴミ箱へ送られています: %v", id, record.DeletedAt)
		}
	}
}

// TestSessionNewForkSweepsOldest は session_new の fork 経路（Manager.Create への
// ForkedFromID 渡し）でも上限超過分の最古がゴミ箱へ送られることを確認する（第2期）。
func TestSessionNewForkSweepsOldest(t *testing.T) {
	f, sess, toolNew, _ := newSessionFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(sess.CWD())
	middle := f.createSessionAt(sess.CWD())
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	// 現在セッションを含め保持中 3 件。fork で上限 4 件目を作ると最古が送られる。
	f.cfg.SessionRetention.MaxSessionsPerCWD = 3
	outcome := executeSessionNew(t, toolNew, sess, map[string]any{"mode": "fork", "inherit": "summary", "handoff_summary": "要点"})
	if outcome.Failed {
		t.Fatalf("fork が失敗しました: %s", outcome.Text)
	}
	createdID := parseCreatedID(t, outcome.Text)
	if record := f.record(t, oldest.ID()); record.DeletedAt == nil {
		t.Error("session_new fork で最古セッションがゴミ箱へ送られていません")
	}
	for _, id := range []string{middle.ID(), sess.ID(), createdID} {
		if record := f.record(t, id); record.DeletedAt != nil {
			t.Errorf("セッション %s がゴミ箱へ送られています: %v", id, record.DeletedAt)
		}
	}
	// フォーク自体は live で開けること（掃除で巻き込まれていない）。
	if _, err := f.manager.Open(ctx, createdID); err != nil {
		t.Errorf("フォークしたセッションを開けません: %v", err)
	}
}

// parseDeleteID はツール結果から削除予約マーカー直後のセッション ID を取り出す。
func parseDeleteID(t *testing.T, text string) string {
	t.Helper()
	marker := session.SessionDeleteMarker + " session_id="
	_, after, ok := strings.Cut(text, marker)
	if !ok {
		t.Fatalf("削除予約のマーカーがありません: %s", text)
	}
	rest := after
	end := strings.IndexAny(rest, " \t\r\n")
	if end >= 0 {
		rest = rest[:end]
	}
	if strings.TrimSpace(rest) == "" {
		t.Fatalf("削除予約のセッション ID が空です: %s", text)
	}
	return strings.TrimSpace(rest)
}
