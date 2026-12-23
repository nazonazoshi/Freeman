package chat_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/testutil"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
)

func waitActionFinished(t *testing.T, f *fixture, parentID, runID string) *repository.ActionRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		run, err := f.service.GetActionRun(ctx, parentID, runID)
		if err != nil {
			t.Fatalf("GetActionRun が失敗しました: %v", err)
		}
		if run.Status != repository.ActionRunRunning {
			return run
		}
		select {
		case <-ctx.Done():
			t.Fatal("アクションの終了を待てませんでした")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func waitActionTrashed(t *testing.T, f *fixture, sessionID string) *repository.Session {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		record, err := f.repos.Sessions.Get(ctx, sessionID)
		if err != nil {
			t.Fatalf("一時セッションの取得に失敗しました: %v", err)
		}
		if record.DeletedAt != nil {
			return record
		}
		select {
		case <-ctx.Done():
			t.Fatal("一時セッションのゴミ箱移動を待てませんでした")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestActionRunFinishesAndTrashesEphemeralSession(t *testing.T) {
	f := newFixture(t, 2)
	repo := initActionRepo(t)
	provider := sseServer(t, []string{"状態を", "確認しました"}, nil, nil)
	f.useProvider(provider.URL, "", "")
	parent := f.createSession("model-a")
	if _, err := f.service.Start(t.Context(), parent.ID(), "親の履歴"); err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	// 親の生成完了を待ってから、親とは独立したアクションを開始する。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.runs.Wait(ctx); err != nil {
		t.Fatalf("親ターンの終了に失敗しました: %v", err)
	}

	started, err := f.service.StartActionRun(t.Context(), parent.ID(), actionRequest(chat.ActionGitStatus, map[string]string{"cwd": repo}))
	if err != nil {
		t.Fatalf("StartActionRun が失敗しました: %v", err)
	}
	created, err := f.repos.Sessions.Get(t.Context(), started.SessionID)
	if err != nil || !created.Ephemeral || created.Kind != repository.KindRoot || created.ParentID != nil {
		t.Fatalf("一時セッションの属性 = %+v, %v", created, err)
	}
	if created.CWD != repo || created.Provider != parent.Provider() || created.Model != parent.Model() {
		t.Errorf("親設定の引き継ぎ = %+v", created)
	}
	sub, err := f.service.Subscribe(started.TurnID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	waitTerminal(t, sub)
	finished := waitActionFinished(t, f, parent.ID(), started.Run.ID)
	if finished.Status != repository.ActionRunCompleted || !strings.Contains(finished.ResultText, "状態を確認しました") {
		t.Errorf("アクション結果 = %+v", finished)
	}
	if finished.PromptTokens != 3 || finished.CompletionTokens != 2 {
		t.Errorf("利用量 = %+v", finished)
	}
	waitActionTrashed(t, f, started.SessionID)
	messages, err := f.repos.Messages.ListBySession(t.Context(), started.SessionID)
	if err != nil {
		t.Fatalf("一時セッションのメッセージ取得に失敗しました: %v", err)
	}
	for _, message := range messages {
		if strings.Contains(message.Content, "親の履歴") {
			t.Fatal("親の会話履歴が一時セッションへ引き継がれました")
		}
	}
	if _, err := f.service.OpenSession(t.Context(), started.SessionID); err == nil {
		t.Fatal("ゴミ箱移動前でも一時セッションを通常画面で開けました")
	}
	rows, err := f.service.ListSessions(t.Context())
	if err != nil {
		t.Fatalf("ListSessions が失敗しました: %v", err)
	}
	for _, row := range rows {
		if row.ID == started.SessionID {
			t.Fatal("一時セッションがセッション一覧に含まれています")
		}
	}
	if _, err := f.service.Start(t.Context(), started.SessionID, "直接送信"); err == nil {
		t.Fatal("一時セッションへの通常送信が受け付けられました")
	}
}

func TestTopActionRunVisibilityFollowsEphemeralSession(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:1", "", "")
	ephemeral, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	const runID = "act_top_visibility"
	if err := f.repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: runID, EphemeralSessionID: ephemeral.ID(), Action: chat.ActionGitStatus,
		Title: "状態確認", Status: repository.ActionRunCompleted, ResultText: "完了しました",
		CostKnown: true, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	got, err := f.service.GetTopActionRun(t.Context(), runID)
	if err != nil || got.ResultText != "完了しました" {
		t.Fatalf("実行直後の結果 = %+v, %v", got, err)
	}

	// 一時セッションがゴミ箱へ移っても、action_runs 行が残る間は結果を読める。
	if _, err := f.sessions.Trash(t.Context(), ephemeral.ID()); err != nil {
		t.Fatalf("一時セッションのゴミ箱移動に失敗しました: %v", err)
	}
	if _, err := f.service.GetTopActionRun(t.Context(), runID); err != nil {
		t.Fatalf("ゴミ箱移動中の結果取得に失敗しました: %v", err)
	}

	// 物理削除されると action_runs も CASCADE で消えるため 404 になる。
	if err := f.repos.Sessions.Delete(t.Context(), ephemeral.ID()); err != nil {
		t.Fatalf("一時セッションの物理削除に失敗しました: %v", err)
	}
	_, err = f.service.GetTopActionRun(t.Context(), runID)
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindNotFound {
		t.Fatalf("物理削除後のエラー = %v, want NotFound", err)
	}
}

func TestActionRunCanStartWhileParentIsRunning(t *testing.T) {
	f := newFixture(t, 3)
	gate := make(chan struct{})
	provider := sseServer(t, []string{"親", "実行中"}, gate, nil)
	f.useProvider(provider.URL, "", "")
	parent := f.createSession("model-a")
	parentTurn, err := f.service.Start(t.Context(), parent.ID(), "親を実行")
	if err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	defer func() {
		f.runs.Stop(parentTurn.Turn.ID)
		close(gate)
	}()
	// 指示なしのセッション作成なら、親の model 呼び出しを待たずに開始できることを確認する。
	started, err := f.service.StartActionRun(t.Context(), parent.ID(), actionRequest(chat.ActionSessionCreate, map[string]string{}))
	if err != nil {
		t.Fatalf("親実行中のアクション開始に失敗しました: %v", err)
	}
	if started.SessionID == parent.ID() || started.TurnID != "" {
		t.Errorf("空のセッション作成応答 = %+v", started)
	}
	created, err := f.repos.Sessions.Get(t.Context(), started.SessionID)
	if err != nil || created.Ephemeral || created.DeletedAt != nil {
		t.Errorf("永続セッションの属性 = %+v, %v", created, err)
	}
	finished := waitActionFinished(t, f, parent.ID(), started.Run.ID)
	if finished.Status != repository.ActionRunCompleted {
		t.Errorf("セッション作成の結果 = %+v", finished)
	}
}

func TestCreatedSessionKeepsNormalFollowupQueue(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	provider := sseServer(t, []string{"最初の応答"}, gate, nil)
	f.useProvider(provider.URL, "", "")
	parent := f.createSession("model-a")
	started, err := f.service.StartActionRun(t.Context(), parent.ID(), actionRequest(chat.ActionSessionCreate, map[string]string{
		"instruction": "新しいセッションで実行",
	}))
	if err != nil {
		t.Fatalf("session.create が失敗しました: %v", err)
	}
	// 実行中の transcript を別ハンドルで開くと SQLite の書き込み競合になるため、
	// 追記 API だけを使って通常セッションのキューを確認する。
	queued, err := f.service.Followup(t.Context(), started.SessionID, "通常の追記", nil)
	if err != nil {
		t.Fatalf("作成セッションへの追記に失敗しました: %v", err)
	}
	if queued == nil || queued.FollowupID == "" {
		t.Fatalf("実行中の追記がキューへ積まれませんでした: %+v", queued)
	}
	if run, err := f.service.GetActionRun(t.Context(), parent.ID(), started.Run.ID); err != nil || run.Status != repository.ActionRunRunning {
		t.Fatalf("実行中の作成レコード = %+v, %v", run, err)
	}
	close(gate)
	waitTurnFinished(t, f, started.TurnID)
	// RunManager の終了通知は別 goroutine なので、ターン終端と結果確定は分けて待つ。
	waitActionFinished(t, f, parent.ID(), started.Run.ID)
	finished := testutil.Eventually(func() bool {
		turns, err := f.service.Turns(t.Context(), started.SessionID)
		if err != nil {
			t.Fatalf("ターンの取得に失敗しました: %v", err)
		}
		return len(turns) == 2 && turns[1].Status != repository.TurnRunning && turns[1].UserText == "通常の追記"
	})
	if !finished {
		t.Fatal("作成した通常セッションで追記キューが実行されませんでした")
	}
	record, err := f.repos.Sessions.Get(t.Context(), started.SessionID)
	if err != nil || record.DeletedAt != nil || record.Ephemeral {
		t.Errorf("通常セッションが削除・一時化されています: %+v, %v", record, err)
	}
}

func TestSweepActionRunsTrashesResidualSessions(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	ephemeral, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Title: "残留", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	turnID := "turn-residual"
	reason := "サーバ再起動により中断されました"
	ended := now.Add(time.Second)
	if err := f.repos.Turns.Create(t.Context(), repository.Turn{
		ID: turnID, SessionID: ephemeral.ID(), Seq: 1, Status: repository.TurnError,
		Error: &reason, PromptTokens: 7, CompletionTokens: 3, CostKnown: true,
		StartedAt: now, EndedAt: &ended,
	}); err != nil {
		t.Fatalf("残留ターンの作成に失敗しました: %v", err)
	}
	messageTurnID := turnID
	if _, err := f.repos.Messages.Create(t.Context(), repository.Message{
		SessionID: ephemeral.ID(), TurnID: &messageTurnID, Seq: 1, Role: "assistant",
		Content: "中断前の結果", CreatedAt: now,
	}); err != nil {
		t.Fatalf("残留結果の作成に失敗しました: %v", err)
	}
	if err := f.repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act_residual", ParentSessionID: parent.ID(), EphemeralSessionID: ephemeral.ID(),
		TurnID: turnID, Action: chat.ActionGitStatus, Title: "残留", Status: repository.ActionRunRunning,
		CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	swept, err := f.service.SweepActionRuns(t.Context())
	if err != nil || swept != 1 {
		t.Fatalf("SweepActionRuns = %d, %v", swept, err)
	}
	record, err := f.repos.Sessions.Get(t.Context(), ephemeral.ID())
	if err != nil || record.DeletedAt == nil {
		t.Errorf("回収後のセッション = %+v, %v", record, err)
	}
	run, err := f.repos.ActionRuns.Get(t.Context(), "act_residual")
	if err != nil || run.Status != repository.ActionRunFailed || !strings.Contains(run.ErrorText, "再起動") ||
		run.ResultText != "中断前の結果" || run.PromptTokens != 7 || run.CompletionTokens != 3 {
		t.Errorf("回収後の実行レコード = %+v, %v", run, err)
	}
	if _, err := os.Stat(filepath.Join(f.home, "trash", ephemeral.ID())); err != nil {
		t.Errorf("ゴミ箱ディレクトリがありません: %v", err)
	}
}

func TestSweepActionRunsFinalizesPersistentSessionCreate(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	created, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Title: "作成中だったセッション",
	})
	if err != nil {
		t.Fatalf("永続セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	reason := "サーバ再起動により中断されました"
	ended := now.Add(time.Second)
	if err := f.repos.Turns.Create(t.Context(), repository.Turn{
		ID: "turn-persistent-action", SessionID: created.ID(), Seq: 1,
		Status: repository.TurnError, Error: &reason, CostKnown: true, StartedAt: now, EndedAt: &ended,
	}); err != nil {
		t.Fatalf("中断ターンの作成に失敗しました: %v", err)
	}
	if err := f.repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act_persistent", ParentSessionID: parent.ID(), EphemeralSessionID: created.ID(),
		TurnID: "turn-persistent-action", Action: chat.ActionSessionCreate, Title: "セッション作成",
		Status: repository.ActionRunRunning, CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	swept, err := f.service.SweepActionRuns(t.Context())
	if err != nil || swept != 0 {
		t.Fatalf("SweepActionRuns = %d, %v", swept, err)
	}
	run, err := f.repos.ActionRuns.Get(t.Context(), "act_persistent")
	if err != nil || run.Status != repository.ActionRunFailed || run.ErrorText != reason {
		t.Errorf("永続セッションの実行結果 = %+v, %v", run, err)
	}
	record, err := f.repos.Sessions.Get(t.Context(), created.ID())
	if err != nil || record.DeletedAt != nil || record.Ephemeral {
		t.Errorf("永続セッションが削除・一時化されています: %+v, %v", record, err)
	}
}

func TestSweepActionRunsSkipsSessionWithRunningTurn(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	ephemeral, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Title: "実行中", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	if err := f.repos.Turns.Create(t.Context(), repository.Turn{
		ID: "turn-still-running", SessionID: ephemeral.ID(), Seq: 1,
		Status: repository.TurnRunning, CostKnown: true, StartedAt: now,
	}); err != nil {
		t.Fatalf("実行中ターンの作成に失敗しました: %v", err)
	}
	if err := f.repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act_still_running", ParentSessionID: parent.ID(), EphemeralSessionID: ephemeral.ID(),
		TurnID: "turn-still-running", Action: chat.ActionGitStatus, Title: "実行中",
		Status: repository.ActionRunRunning, CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	swept, err := f.service.SweepActionRuns(t.Context())
	if err != nil || swept != 0 {
		t.Fatalf("SweepActionRuns = %d, %v", swept, err)
	}
	record, err := f.repos.Sessions.Get(t.Context(), ephemeral.ID())
	if err != nil || record.DeletedAt != nil {
		t.Errorf("実行中セッションが回収されています: %+v, %v", record, err)
	}
	run, err := f.repos.ActionRuns.Get(t.Context(), "act_still_running")
	if err != nil || run.Status != repository.ActionRunRunning {
		t.Errorf("実行中レコードが確定されています: %+v, %v", run, err)
	}
}

func TestSweepActionRunsFinalizesAlreadyTrashedRecord(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	ephemeral, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Title: "ゴミ箱済み", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	if err := f.repos.ActionRuns.Create(t.Context(), repository.ActionRun{
		ID: "act_already_trashed", ParentSessionID: parent.ID(), EphemeralSessionID: ephemeral.ID(),
		Action: chat.ActionGitStatus, Title: "ゴミ箱済み", Status: repository.ActionRunRunning,
		CostKnown: true, CreatedAt: now,
	}); err != nil {
		t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	if _, err := f.sessions.Trash(t.Context(), ephemeral.ID()); err != nil {
		t.Fatalf("一時セッションのゴミ箱移動に失敗しました: %v", err)
	}
	swept, err := f.service.SweepActionRuns(t.Context())
	if err != nil || swept != 0 {
		t.Fatalf("SweepActionRuns = %d, %v", swept, err)
	}
	run, err := f.repos.ActionRuns.Get(t.Context(), "act_already_trashed")
	if err != nil || run.Status != repository.ActionRunFailed || run.EndedAt == nil {
		t.Errorf("ゴミ箱済み実行レコード = %+v, %v", run, err)
	}
}

func TestActionRunRejectsSubagentParent(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a", Kind: repository.KindSubagent, ParentID: parent.ID(),
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	if _, err := f.service.StartActionRun(t.Context(), child.ID(), actionRequest(chat.ActionSessionCreate, map[string]string{})); err == nil {
		t.Fatal("サブエージェント画面からのアクション開始が受け付けられました")
	} else {
		var appErr interface{ StatusCode() int }
		if !errors.As(err, &appErr) || appErr.StatusCode() != 404 {
			t.Errorf("エラー = %v, want 404", err)
		}
	}
}

func TestActionSessionCreateForksSummaryAndAppliesModelEffort(t *testing.T) {
	f := newFixture(t, 3)
	provider := sseServer(t, []string{"了解"}, nil, nil)
	f.useProvider(provider.URL, "", "")
	parent := f.createSession("model-a")
	if _, err := f.service.Start(t.Context(), parent.ID(), "親の最初の質問"); err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.runs.Wait(ctx); err != nil {
		t.Fatalf("親ターンの終了に失敗しました: %v", err)
	}

	// summary 引き継ぎ + 最初の指示（ラップなし）+ モデル/Thinking Level 指定
	modelIndex := 0
	reqSummaryRun := actionRequest(chat.ActionSessionCreate, map[string]string{
		"title": "要約分岐", "inherit": "summary", "handoff_summary": "設計が固まった", "instruction": "続きの質問",
	})
	reqSummaryRun.ModelIndex = &modelIndex
	reqSummaryRun.ReasoningEffort = "high"
	startedSummaryRun, err := f.service.StartActionRun(t.Context(), parent.ID(), reqSummaryRun)
	if err != nil {
		t.Fatalf("summary 引き継ぎの作成に失敗しました: %v", err)
	}
	waitTurnFinished(t, f, startedSummaryRun.TurnID)
	waitActionFinished(t, f, parent.ID(), startedSummaryRun.Run.ID)

	summaryRunSess, err := f.sessions.Open(t.Context(), startedSummaryRun.SessionID)
	if err != nil {
		t.Fatalf("作成セッションの取得に失敗しました: %v", err)
	}
	if got := f.service.SessionReasoningEffort(summaryRunSess); got != "high" {
		t.Errorf("reasoning_effort = %q, want high", got)
	}
	summaryRunMsgs, err := f.repos.Messages.ListBySession(t.Context(), startedSummaryRun.SessionID)
	if err != nil {
		t.Fatalf("メッセージ取得に失敗しました: %v", err)
	}
	var sawSummary, sawRawInstruction, sawParent bool
	for _, m := range summaryRunMsgs {
		if strings.Contains(m.Content, "設計が固まった") && transcript.IsHandoffSummary(transcript.Message{Role: m.Role, Content: transcript.TextContent(m.Content)}) {
			sawSummary = true
		}
		if m.Role == "user" && !strings.Contains(m.Content, "<user_data") &&
			strings.HasSuffix(strings.TrimSpace(m.Content), "続きの質問") {
			sawRawInstruction = true
		}
		if strings.Contains(m.Content, "親の最初の質問") {
			sawParent = true
		}
		if strings.Contains(m.Content, "<user_data") {
			t.Errorf("最初の指示が <user_data> でラップされています: %q", m.Content)
		}
	}
	if !sawSummary || !sawRawInstruction || sawParent {
		t.Errorf("summary 履歴/指示が不適切です: sawSummary=%v sawRawInstruction=%v sawParent=%v", sawSummary, sawRawInstruction, sawParent)
	}

	// 指示なし summary 引き継ぎ（タイトル未指定なら親タイトル + " (分岐)"）
	reqSummary := actionRequest(chat.ActionSessionCreate, map[string]string{
		"inherit": "summary", "handoff_summary": "設計が固まった",
	})
	startedSummary, err := f.service.StartActionRun(t.Context(), parent.ID(), reqSummary)
	if err != nil {
		t.Fatalf("summary 引き継ぎの作成に失敗しました: %v", err)
	}
	waitActionFinished(t, f, parent.ID(), startedSummary.Run.ID)
	summarySess, err := f.sessions.Open(t.Context(), startedSummary.SessionID)
	if err != nil {
		t.Fatalf("要約セッションの取得に失敗しました: %v", err)
	}
	if want := "親の最初の質問 (分岐)"; summarySess.Title() != want {
		t.Errorf("自動タイトル = %q, want %q", summarySess.Title(), want)
	}
	summaryMsgs, err := f.repos.Messages.ListBySession(t.Context(), startedSummary.SessionID)
	if err != nil {
		t.Fatalf("要約セッションのメッセージ取得に失敗しました: %v", err)
	}
	if len(summaryMsgs) != 1 {
		t.Errorf("要約メッセージは 1 件だけのはず: %+v", summaryMsgs)
	}
	if len(summaryMsgs) > 0 && (!strings.Contains(summaryMsgs[0].Content, "設計が固まった") ||
		!transcript.IsHandoffSummary(transcript.Message{Role: summaryMsgs[0].Role, Content: transcript.TextContent(summaryMsgs[0].Content)})) {
		t.Errorf("要約メッセージが引き継がれていません: %+v", summaryMsgs)
	}
}

func TestActionSessionCreateAutoSummarizesWholeHistory(t *testing.T) {
	f := newFixture(t, 2)
	var summaryCalled atomic.Bool
	var sawWholeHistory atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(text, "Summarize the entire conversation history below for handoff") {
			summaryCalled.Store(true)
			if strings.Contains(text, "最初の話題") && strings.Contains(text, "直近の話題") {
				sawWholeHistory.Store(true)
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"自動要約テキスト\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"了解しました\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	f.useProvider(server.URL, "", "")

	parent := f.createSession("model-a")
	for _, msg := range []string{"最初の話題", "直近の話題"} {
		if _, err := f.service.Start(t.Context(), parent.ID(), msg); err != nil {
			t.Fatalf("親ターンの開始に失敗しました: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := f.runs.Wait(ctx)
		cancel()
		if err != nil {
			t.Fatalf("親ターンの終了に失敗しました: %v", err)
		}
	}

	started, err := f.service.StartActionRun(t.Context(), parent.ID(), actionRequest(chat.ActionSessionCreate, map[string]string{
		"inherit": "summary",
	}))
	if err != nil {
		t.Fatalf("自動要約付き作成に失敗しました: %v", err)
	}
	if !summaryCalled.Load() || !sawWholeHistory.Load() {
		t.Errorf("要約リクエストの呼び出し状態 = called:%v wholeHistory:%v", summaryCalled.Load(), sawWholeHistory.Load())
	}
	waitActionFinished(t, f, parent.ID(), started.Run.ID)
	msgs, err := f.repos.Messages.ListBySession(t.Context(), started.SessionID)
	if err != nil {
		t.Fatalf("メッセージ取得に失敗しました: %v", err)
	}
	if len(msgs) != 1 {
		t.Errorf("新セッションは要約 1 件だけのはず: %+v", msgs)
	}
	for _, m := range msgs {
		if !strings.Contains(m.Content, "自動要約テキスト") ||
			!transcript.IsHandoffSummary(transcript.Message{Role: m.Role, Content: transcript.TextContent(m.Content)}) {
			t.Errorf("要約メッセージが正しくありません: %+v", m)
		}
		if strings.Contains(m.Content, "最初の話題") || strings.Contains(m.Content, "直近の話題") {
			t.Errorf("親の生履歴がコピーされています: %+v", m)
		}
	}
}

func TestActionSessionCreateAutoSummaryFailsWithoutFallback(t *testing.T) {
	f := newFixture(t, 2)
	var failSummary atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if failSummary.Load() && strings.Contains(string(body), "Summarize the entire conversation history below for handoff") {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"summary boom"}}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"了解\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()
	f.useProvider(server.URL, "", "")

	parent := f.createSession("model-a")
	for _, msg := range []string{"古い会話", "新しい会話"} {
		if _, err := f.service.Start(t.Context(), parent.ID(), msg); err != nil {
			t.Fatalf("親ターンの開始に失敗しました: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := f.runs.Wait(ctx)
		cancel()
		if err != nil {
			t.Fatalf("親ターンの終了に失敗しました: %v", err)
		}
	}
	before, err := f.service.ListSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	failSummary.Store(true)
	if _, err := f.service.StartActionRun(t.Context(), parent.ID(), actionRequest(chat.ActionSessionCreate, map[string]string{
		"inherit": "summary",
	})); err == nil {
		t.Fatal("要約失敗時にフォールバックせずエラーを返すべきです")
	}
	after, err := f.service.ListSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("要約失敗時にセッションが増えています: before=%d after=%d", len(before), len(after))
	}
}

func TestActionSessionCreateRejectsTooLongHandoffSummary(t *testing.T) {
	f := newFixture(t, 1)
	f.useProvider("http://127.0.0.1:0", "", "")
	parent := f.createSession("model-a")
	tooLong := strings.Repeat("あ", session.MaxHandoffSummaryRunes+1)
	_, err := f.service.StartActionRun(t.Context(), parent.ID(), actionRequest(chat.ActionSessionCreate, map[string]string{
		"inherit": "summary", "handoff_summary": tooLong,
	}))
	if err == nil {
		t.Fatal("上限を超えた handoff_summary が受け付けられました")
	}
	if !strings.Contains(err.Error(), "引き継ぎ要約が長すぎます") {
		t.Errorf("エラー文言が不正です: %v", err)
	}
}
