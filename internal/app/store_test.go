package app_test

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/app"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// discardLogger はテストで出力を捨てるロガー。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestOpenStoreMigratesAndRecoversRunningTurns(t *testing.T) {
	cfg := newTestConfig(t)
	ctx := t.Context()

	store, err := app.OpenStore(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("OpenStore が失敗しました: %v", err)
	}

	var table string
	if err := store.DB.QueryRowContext(ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'sessions'").Scan(&table); err != nil {
		_ = store.Close()
		t.Fatalf("sessions テーブルがありません: %v", err)
	}

	s, err := store.Sessions.Create(ctx, session.CreateInput{CWD: t.TempDir()})
	if err != nil {
		_ = store.Close()
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		_ = store.Close()
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, turn.ID, transcript.Message{
		Role:    transcript.RoleAssistant,
		Content: transcript.TextContent(""),
		ToolCalls: []transcript.ToolCall{{
			ID: "call_1", Type: "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"sleep 60"}`},
		}},
	}); err != nil {
		_ = store.Close()
		t.Fatalf("Append が失敗しました: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close が失敗しました: %v", err)
	}

	// サーバ再起動を模して開き直す。起動時に running ターンが中断確定される。
	restarted, err := app.OpenStore(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("再起動側の OpenStore が失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })

	running, err := restarted.Repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		t.Fatalf("running ターンの取得に失敗しました: %v", err)
	}
	if len(running) != 0 {
		t.Errorf("running ターンが残っています: %+v", running)
	}
	stored, err := restarted.Repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.EndedAt == nil {
		t.Errorf("再起動後のターン = %+v", stored)
	}

	data, err := os.ReadFile(s.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	messages, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("再起動後の transcript が不正です: %v", err)
	}
	last := messages[len(messages)-1]
	if last.Role != transcript.RoleTool || last.ToolCallID != "call_1" {
		t.Errorf("未完了ツール呼び出しが補完されていません: %+v", last)
	}

	// Close は複数回呼んでもエラーにならない。
	if err := restarted.Close(); err != nil {
		t.Fatalf("2 回目の Close が失敗しました: %v", err)
	}
	if err := restarted.Close(); err != nil {
		t.Fatalf("3 回目の Close が失敗しました: %v", err)
	}
}

func TestServerAcceptsStore(t *testing.T) {
	cfg := newTestConfig(t)
	opts := newTestOptions(t, cfg, discardLogger())
	server, err := app.New(cfg, discardLogger(), opts)
	if err != nil {
		t.Fatalf("サーバの構築に失敗しました: %v", err)
	}
	if server.Store() != opts.Store {
		t.Error("サーバが Store を保持していません")
	}
}

// TestRestartRecoveryLeavesTranscriptAndDBInSync は A21 を確認する。
//
// ツール実行中に kill された状態を作り、DB を開き直すと running が残らず、
// transcript・last-good・DB 投影が一致し、復旧内容が trace.jsonl に残る。
func TestRestartRecoveryLeavesTranscriptAndDBInSync(t *testing.T) {
	cfg := newTestConfig(t)
	ctx := t.Context()

	store, err := app.OpenStore(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("OpenStore が失敗しました: %v", err)
	}
	s, err := store.Sessions.Create(ctx, session.CreateInput{CWD: t.TempDir()})
	if err != nil {
		_ = store.Close()
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	turn, err := s.StartTurn(ctx, transcript.TextContent("テストを実行して"))
	if err != nil {
		_ = store.Close()
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	// ツール 2 件を要求し、1 件だけ結果が書かれた状態で kill されたとする。
	if _, err := s.Append(ctx, turn.ID, transcript.Message{
		Role:    transcript.RoleAssistant,
		Content: transcript.TextContent("2 件実行します"),
		ToolCalls: []transcript.ToolCall{
			{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"echo one"}`}},
			{ID: "call_2", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"sleep 60"}`}},
		},
	}); err != nil {
		_ = store.Close()
		t.Fatalf("Append が失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, turn.ID, transcript.Message{
		Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("one\nexit code: 0"),
	}); err != nil {
		_ = store.Close()
		t.Fatalf("Append が失敗しました: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close が失敗しました: %v", err)
	}

	restarted, err := app.OpenStore(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("再起動側の OpenStore が失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })

	running, err := restarted.Repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		t.Fatalf("running ターンの取得に失敗しました: %v", err)
	}
	if len(running) != 0 {
		t.Fatalf("running ターンが残っています: %+v", running)
	}
	stored, err := restarted.Repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.Error == nil ||
		!strings.Contains(*stored.Error, "再起動") {
		t.Errorf("再起動後のターン = %+v", stored)
	}

	data, err := os.ReadFile(s.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	messages, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("再起動後の transcript が不正です: %v", err)
	}
	last := messages[len(messages)-1]
	if last.Role != transcript.RoleTool || last.ToolCallID != "call_2" ||
		!strings.Contains(last.Content.Text(), "interrupted") {
		t.Errorf("未完了ツール呼び出しの補完 = %+v", last)
	}

	// transcript・last-good・DB 投影が一致する。
	lastGood, err := os.ReadFile(s.LastGoodPath())
	if err != nil {
		t.Fatalf("last-good の読み込みに失敗しました: %v", err)
	}
	if string(lastGood) != string(data) {
		t.Error("transcript と last-good が一致していません")
	}
	rows, err := restarted.Repos.Messages.ListBySession(ctx, s.ID())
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
	}

	// 復旧内容が trace.jsonl に残る（R-TRC-1）。
	traceData, err := os.ReadFile(filepath.Join(s.Dir(), "trace.jsonl"))
	if err != nil {
		t.Fatalf("trace.jsonl の読み込みに失敗しました: %v", err)
	}
	traceText := string(traceData)
	if !strings.Contains(traceText, `"type":"recovery"`) ||
		!strings.Contains(traceText, `"action":"running_turn_interrupted"`) {
		t.Errorf("復旧内容が trace.jsonl にありません: %s", traceText)
	}
	if !strings.Contains(traceText, `"completed_tool_calls":1`) {
		t.Errorf("補完したツール件数が trace.jsonl にありません: %s", traceText)
	}
}

// TestOpenStoreInterruptsRunningSubagentRuns は起動時に running の run を確定する（§4.3.5）。
func TestOpenStoreInterruptsRunningSubagentRuns(t *testing.T) {
	cfg := newTestConfig(t)
	ctx := t.Context()

	store, err := app.OpenStore(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("OpenStore が失敗しました: %v", err)
	}
	parent, err := store.Sessions.Create(ctx, session.CreateInput{CWD: t.TempDir()})
	if err != nil {
		_ = store.Close()
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	child, err := store.Sessions.Create(ctx, session.CreateInput{
		CWD:      t.TempDir(),
		Kind:     repository.KindSubagent,
		ParentID: parent.ID(),
	})
	if err != nil {
		_ = store.Close()
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	running := repository.Run{
		ID:              "sub_0000a001",
		ParentSessionID: parent.ID(),
		ChildSessionID:  child.ID(),
		Task:            "起動時に中断される実行",
		Provider:        parent.Provider(),
		Model:           parent.Model(),
		Status:          repository.RunRunning,
		StartedAt:       time.Now(),
	}
	ended := time.Now()
	finished := repository.Run{
		ID:              "sub_0000a002",
		ParentSessionID: parent.ID(),
		ChildSessionID:  child.ID(),
		Task:            "完了済みの実行",
		Provider:        parent.Provider(),
		Model:           parent.Model(),
		Status:          repository.RunCompleted,
		StartedAt:       time.Now(),
		EndedAt:         &ended,
	}
	for _, run := range []repository.Run{running, finished} {
		if err := store.Repos.SubagentRuns.Create(ctx, run); err != nil {
			_ = store.Close()
			t.Fatalf("subagent_runs の作成に失敗しました: %v", err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close が失敗しました: %v", err)
	}

	restarted, err := app.OpenStore(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("再起動側の OpenStore が失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })

	got, err := restarted.Repos.SubagentRuns.Get(ctx, running.ID)
	if err != nil {
		t.Fatalf("run の取得に失敗しました: %v", err)
	}
	if got.Status != repository.RunInterrupted {
		t.Fatalf("running の run = %q, want interrupted", got.Status)
	}
	if got.EndedAt == nil || got.NotifiedAt == nil {
		t.Fatalf("ended_at / notified_at が空です: %+v", got)
	}
	if !got.NotifiedAt.Equal(*got.EndedAt) {
		t.Fatalf("notified_at = %v, ended_at = %v", got.NotifiedAt, got.EndedAt)
	}
	if got.Error == nil || !strings.Contains(*got.Error, "再起動") {
		t.Fatalf("run の理由が再起動ではありません: %+v", got.Error)
	}
	done, err := restarted.Repos.SubagentRuns.Get(ctx, finished.ID)
	if err != nil {
		t.Fatalf("完了済み run の取得に失敗しました: %v", err)
	}
	if done.Status != repository.RunCompleted {
		t.Fatalf("完了済み run = %q, want completed（触らない）", done.Status)
	}
}
