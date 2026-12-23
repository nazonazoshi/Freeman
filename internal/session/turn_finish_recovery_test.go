package session_test

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// invalidToolCallMessage は function.arguments が JSON でないツール呼び出しを持つ assistant メッセージを返す。
func invalidToolCallMessage(callID string) transcript.Message {
	return transcript.Message{
		Role: transcript.RoleAssistant,
		ToolCalls: []transcript.ToolCall{{
			ID:       callID,
			Type:     "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":`},
		}},
	}
}

// replaceTranscriptWithDirectory は transcript.json をディレクトリへ置き換え、読み書きできない状態にする。
func replaceTranscriptWithDirectory(t *testing.T, s *session.Session) {
	t.Helper()
	if err := os.Remove(s.TranscriptPath()); err != nil {
		t.Fatalf("transcript の削除に失敗しました: %v", err)
	}
	if err := os.Mkdir(s.TranscriptPath(), 0o700); err != nil {
		t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
	}
}

// newSessionWithLogs はログをバッファへ出す Manager でセッションを作る。
func newSessionWithLogs(t *testing.T, f *fixture) (*session.Session, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	manager, err := session.NewManager(f.cfg, f.repos, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	created, err := manager.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return created, &logs
}

// TestFinishTurnDiscardsInvalidPendingAndEndsError は不正な未保存末尾項目を捨てて error で確定することを確認する。
func TestFinishTurnDiscardsInvalidPendingAndEndsError(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID,
		invalidToolCallMessage("call_bad"),
		toolResultMessage("call_bad", "結果"),
		userMessage("[harness] 後続のノート"),
	)
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{Status: repository.TurnError, Error: "失敗"}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}

	turns := f.turns(t, s.ID())
	if len(turns) != 1 {
		t.Fatalf("ターン数 = %d, want 1", len(turns))
	}
	if turns[0].Status != repository.TurnError || turns[0].EndedAt == nil {
		t.Errorf("確定後のターン = %+v, want error + ended_at", turns[0])
	}
	messages := readMessages(t, s)
	if len(messages) != 1 || messages[0].Role != transcript.RoleUser {
		t.Errorf("transcript = %+v, want 最初の user メッセージだけ", messages)
	}
	rows := f.messages(t, s.ID())
	if len(rows) != len(messages) {
		t.Errorf("messages 投影の件数 = %d, want %d", len(rows), len(messages))
	}

	// 同一セッションで次のターンを開始できる。
	next, err := s.StartTurn(ctx, transcript.TextContent("次の依頼"))
	if err != nil {
		t.Fatalf("次の StartTurn が失敗しました: %v", err)
	}
	if err := s.FinishTurn(ctx, next.ID, session.TurnResult{Status: repository.TurnReplied}); err != nil {
		t.Fatalf("次の FinishTurn が失敗しました: %v", err)
	}
	readMessages(t, s)
}

// TestFinishTurnRepliedDowngradesOnInvalidPending は replied が error へ格下げされることを確認する。
func TestFinishTurnRepliedDowngradesOnInvalidPending(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, invalidToolCallMessage("call_bad"))
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{Status: repository.TurnReplied}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}

	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.EndedAt == nil {
		t.Errorf("確定後のターン = %+v, want error + ended_at", stored)
	}
	if stored.Error == nil || !strings.Contains(*stored.Error, "transcript 検証失敗のため未保存の応答を破棄しました") {
		t.Errorf("エラー文 = %v, want 破棄した旨", stored.Error)
	}
	readMessages(t, s)
}

// TestAppendInvalidAssistantKeepsPendingUntilFinish は途中の Append が pending を保持したまま失敗することを確認する。
func TestAppendInvalidAssistantKeepsPendingUntilFinish(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	_, err = s.Append(ctx, turn.ID, invalidToolCallMessage("call_bad"))
	if !errors.Is(err, transcript.ErrCorrupt) {
		t.Fatalf("Append のエラー = %v, want ErrCorrupt", err)
	}
	// 実行中は pending を落とさない。もう一度 Sync しても同じ検証失敗になる。
	if _, err := s.Sync(ctx); !errors.Is(err, transcript.ErrCorrupt) {
		t.Fatalf("再 Sync のエラー = %v, want ErrCorrupt（pending 保持）", err)
	}
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{
		Status: repository.TurnError, Error: err.Error(),
	}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}
	readMessages(t, s)
}

// TestInterruptDiscardsInvalidPending は中断経路でも検証失敗から回復して確定することを確認する。
func TestInterruptDiscardsInvalidPending(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, invalidToolCallMessage("call_bad"))
	if err := s.Interrupt(ctx, turn.ID, "利用者が停止"); err != nil {
		t.Fatalf("Interrupt が失敗しました: %v", err)
	}
	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.EndedAt == nil {
		t.Errorf("中断後のターン = %+v, want error + ended_at", stored)
	}
	readMessages(t, s)
}

// TestFinishTurnFallsBackToDBWhenSyncFails は同期不能時に DB のみで終端し、pending を
// 破棄して次ターンを開始できることを確認する。
func TestFinishTurnFallsBackToDBWhenSyncFails(t *testing.T) {
	f := newFixture(t)
	s, logs := newSessionWithLogs(t, f)
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, assistantMessage("未保存の応答"))
	replaceTranscriptWithDirectory(t, s)

	// 未保存項目を破棄するため replied は error へ格下げされる。
	result, err := s.FinishTurnResult(ctx, turn.ID, session.TurnResult{
		Status: repository.TurnReplied, Error: "途中", Usage: session.Usage{PromptTokens: 7},
	})
	if err != nil {
		t.Fatalf("FinishTurnResult が失敗しました: %v", err)
	}
	if result.Status != repository.TurnError ||
		!strings.Contains(result.Error, "transcript 検証失敗のため未保存の応答を破棄しました") ||
		!strings.Contains(result.Error, "transcript を同期できませんでした") {
		t.Errorf("FinishTurnResult = %+v, want 格下げ・破棄通知・同期エラー", result)
	}
	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.EndedAt == nil {
		t.Errorf("確定後のターン = %+v, want error + ended_at", stored)
	}
	if stored.PromptTokens != 7 {
		t.Errorf("PromptTokens = %d, want 7", stored.PromptTokens)
	}
	if stored.Error == nil || !strings.Contains(*stored.Error, "途中") ||
		!strings.Contains(*stored.Error, "transcript を同期できませんでした") ||
		!strings.Contains(*stored.Error, "transcript 検証失敗のため未保存の応答を破棄しました") {
		t.Errorf("エラー文 = %v, want 元の結果・破棄通知・同期エラー", stored.Error)
	}
	logText := logs.String()
	if !strings.Contains(logText, "transcript を同期できないため DB のみでターンを確定しました") ||
		!strings.Contains(logText, "session_id="+s.ID()) || !strings.Contains(logText, "dropped=1") {
		t.Errorf("フォールバックの Warn ログがありません: %s", logText)
	}

	// pending は破棄済み。transcript を復旧させると次のターンを開始できる。
	if err := os.Remove(s.TranscriptPath()); err != nil {
		t.Fatalf("ディレクトリの削除に失敗しました: %v", err)
	}
	next, err := s.StartTurn(ctx, transcript.TextContent("次の依頼"))
	if err != nil {
		t.Fatalf("次の StartTurn が失敗しました: %v", err)
	}
	if err := s.FinishTurn(ctx, next.ID, session.TurnResult{Status: repository.TurnReplied}); err != nil {
		t.Fatalf("次の FinishTurn が失敗しました: %v", err)
	}
	for _, message := range readMessages(t, s) {
		if strings.Contains(message.Content.Text(), "未保存の応答") {
			t.Errorf("破棄したはずの pending が transcript に残っています: %+v", message)
		}
	}
}

// TestFinishTurnFallbackDoesNotOverwriteFinishedTurn はフォールバックの二重確定が上書きしないことを確認する。
func TestFinishTurnFallbackDoesNotOverwriteFinishedTurn(t *testing.T) {
	f := newFixture(t)
	s, logs := newSessionWithLogs(t, f)
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, assistantMessage("未保存の応答"))
	replaceTranscriptWithDirectory(t, s)

	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{
		Status: repository.TurnError, Error: "失敗", Usage: session.Usage{PromptTokens: 3},
	}); err != nil {
		t.Fatalf("1 回目の FinishTurn が失敗しました: %v", err)
	}
	first, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	firstError := ""
	if first.Error != nil {
		firstError = *first.Error
	}
	if first.Status != repository.TurnError || first.PromptTokens != 3 || firstError == "" {
		t.Fatalf("1 回目の確定 = %+v", first)
	}

	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{
		Status: repository.TurnReplied, Error: "二回目", Usage: session.Usage{PromptTokens: 99},
	}); err != nil {
		t.Fatalf("2 回目の FinishTurn が失敗しました: %v", err)
	}
	second, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("2 回目後のターン取得に失敗しました: %v", err)
	}
	secondError := ""
	if second.Error != nil {
		secondError = *second.Error
	}
	if second.Status != first.Status || second.PromptTokens != first.PromptTokens || secondError != firstError {
		t.Errorf("二重確定で上書きされました: before=%+v after=%+v", first, second)
	}
	if logText := logs.String(); !strings.Contains(logText, "既に確定済みのため上書きしませんでした") {
		t.Errorf("既確定時の Warn ログがありません: %s", logText)
	}
}

// TestFinishTurnResultReportsDowngrade は FinishTurnResult が格下げ後の結果を返すことを確認する。
func TestFinishTurnResultReportsDowngrade(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, invalidToolCallMessage("call_bad"))
	result, err := s.FinishTurnResult(ctx, turn.ID, session.TurnResult{Status: repository.TurnReplied})
	if err != nil {
		t.Fatalf("FinishTurnResult が失敗しました: %v", err)
	}
	if result.Status != repository.TurnError ||
		!strings.Contains(result.Error, "transcript 検証失敗のため未保存の応答を破棄しました") {
		t.Errorf("FinishTurnResult = %+v, want 格下げ結果", result)
	}
	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != result.Status || stored.Error == nil || *stored.Error != result.Error {
		t.Errorf("DB の確定内容 = %+v, want %+v", stored, result)
	}
}

// TestFinishTurnValidPendingStaysReplied は妥当な pending を保存して replied のまま確定する回帰を確認する。
func TestFinishTurnValidPendingStaysReplied(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, assistantMessage("保存される応答"))
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{Status: repository.TurnReplied}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}
	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnReplied || stored.Error != nil || stored.EndedAt == nil {
		t.Errorf("確定後のターン = %+v, want replied + error なし", stored)
	}
	messages := readMessages(t, s)
	if len(messages) != 2 || messages[1].Content.Text() != "保存される応答" {
		t.Errorf("transcript = %+v, want 応答が保存されている", messages)
	}
}

// TestFinishTurnNonRepliedStatusNotDowngraded は replied 以外のステータスを格下げしないことを確認する。
func TestFinishTurnNonRepliedStatusNotDowngraded(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, invalidToolCallMessage("call_bad"))
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{
		Status: repository.TurnStoppedMaxDuration, Error: "時間上限",
	}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}
	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnStoppedMaxDuration || stored.Error == nil || *stored.Error != "時間上限" {
		t.Errorf("確定後のターン = %+v, want 元のステータスとエラー", stored)
	}
	readMessages(t, s)
}

// TestFinishTurnDiscardsUnansweredToolCallTail は不正位置より前に残る未回答ツール呼び出しも
// 一緒に破棄し、transcript に未回答の function_call を残さないことを確認する。
func TestFinishTurnDiscardsUnansweredToolCallTail(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	call := transcript.ToolCall{
		ID: "call_open", Type: "function",
		Function: transcript.ToolFunction{Name: "bash", Arguments: `{}`},
	}
	s.Queue(turn.ID,
		transcript.Message{Role: transcript.RoleAssistant, ToolCalls: []transcript.ToolCall{call}},
		transcript.Message{
			Role: transcript.RoleTool, ToolCallID: "other",
			Content: transcript.TextContent("未定義の呼び出しへの結果"),
		},
	)
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{Status: repository.TurnError, Error: "失敗"}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}
	messages := readMessages(t, s)
	if len(messages) != 1 || messages[0].Role != transcript.RoleUser {
		t.Errorf("transcript = %+v, want 未回答ツール呼び出しも含めて破棄", messages)
	}
}

// TestFinishTurnDiscardsSavedPartialOfInvalidResponse は破棄した応答の部分保存行が
// DB 投影に残らないことを確認する。
func TestFinishTurnDiscardsSavedPartialOfInvalidResponse(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if err := s.SaveAssistantPartial(ctx, turn.ID, "破棄されるべき部分応答"); err != nil {
		t.Fatalf("SaveAssistantPartial が失敗しました: %v", err)
	}
	s.Queue(turn.ID, invalidToolCallMessage("call_bad"))
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{Status: repository.TurnError, Error: "失敗"}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}
	rows := f.messages(t, s.ID())
	if len(rows) != 1 || rows[0].Role != transcript.RoleUser {
		t.Errorf("messages 投影 = %+v, want 部分保存行が残らない", rows)
	}
}

// TestFinishTurnFallbackJoinsNotFoundError はフォールバック対象の行が無いとき、
// 元の同期エラーと ErrNotFound の両方を辿れることを確認する。
func TestFinishTurnFallbackJoinsNotFoundError(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	if _, err := s.StartTurn(ctx, transcript.TextContent("実行して")); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	replaceTranscriptWithDirectory(t, s)
	_, err := s.FinishTurnResult(ctx, "turn-missing", session.TurnResult{Status: repository.TurnError})
	if err == nil {
		t.Fatal("存在しないターンの FinishTurnResult が成功しました")
	}
	if !errors.Is(err, session.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
	if !strings.Contains(err.Error(), "transcript.json の読み込みに失敗しました") ||
		!strings.Contains(err.Error(), "turn-missing") {
		t.Errorf("err = %v, want 元の同期エラーとターン ID を含む", err)
	}
}

// TestFinishTurnFallbackJoinsDBFailure はフォールバック確定自体も失敗したとき、
// 元の同期エラーと確定エラーが両方残ることを確認する。
func TestFinishTurnFallbackJoinsDBFailure(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, assistantMessage("未保存の応答"))
	replaceTranscriptWithDirectory(t, s)
	if err := f.database.Close(); err != nil {
		t.Fatalf("DB のクローズに失敗しました: %v", err)
	}

	_, err = s.FinishTurnResult(ctx, turn.ID, session.TurnResult{Status: repository.TurnError, Error: "失敗"})
	if err == nil {
		t.Fatal("DB を閉じた状態で FinishTurnResult が成功しました")
	}
	if !strings.Contains(err.Error(), "transcript.json の読み込みに失敗しました") {
		t.Errorf("err = %v, want 元の同期エラーを含む", err)
	}
	if !strings.Contains(err.Error(), "データベースは閉じられています") &&
		!strings.Contains(err.Error(), "database is closed") &&
		!strings.Contains(err.Error(), "トランザクションの開始に失敗しました") {
		t.Errorf("err = %v, want フォールバック確定エラーを含む", err)
	}
}

// TestInterruptReturnsNonCorruptSyncError は検証以外の同期エラーでは中断が従来どおり失敗することを確認する。
func TestInterruptReturnsNonCorruptSyncError(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	replaceTranscriptWithDirectory(t, s)
	if err := s.Interrupt(ctx, turn.ID, "利用者が停止"); err == nil {
		t.Fatal("transcript を読めない状態で Interrupt が成功しました")
	}
	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnRunning {
		t.Errorf("中断失敗後のターン = %+v, want running のまま", stored)
	}
}
