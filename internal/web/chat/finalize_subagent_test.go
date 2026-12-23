package chat_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/web/chat"
)

type subagentFixture struct {
	cfg          *config.Config
	service      *chat.Service
	runs         *run.Manager
	subagentRuns *run.Manager
	sessions     *session.Manager
	repos        *repository.Repos
	subagents    *subagent.Manager
}

type subagentFixtureOptions struct {
	providerCfg config.ProviderConfig
	newChat     func(string, config.ProviderConfig, provider.Options) (agent.Streamer, error)
}

// newSubagentFixture は chat.Service と subagent.Manager を同じ DB で組む。
func newSubagentFixture(t *testing.T, opts subagentFixtureOptions) *subagentFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	cfg.Agent.RequestMaxRetries = 0
	cfg.Agent.StreamMaxRetries = 0
	if opts.providerCfg.BaseURL != "" {
		cfg.Providers["fake"] = opts.providerCfg
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	sessions, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("セッション管理の作成に失敗しました: %v", err)
	}
	models := provider.NewModelsStoreDB(database)
	runs := run.New(run.Options{Base: context.Background(), MaxConcurrent: 2, Logger: logger})
	subagentRuns := run.New(run.Options{Base: context.Background(), MaxConcurrent: 2, Logger: logger})
	newChat := opts.newChat
	if newChat == nil {
		newChat = func(string, config.ProviderConfig, provider.Options) (agent.Streamer, error) {
			return nil, nil
		}
	}
	subagents, err := subagent.NewManager(subagent.Options{
		Startup:  subagent.StartupLimits{MaxTasks: 4, TaskMaxChars: 20000, MaxConcurrent: 2},
		Sessions: sessions,
		Repos:    repos,
		Models:   models,
		Runs:     subagentRuns,
		NewChat:  newChat,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("サブエージェント管理の作成に失敗しました: %v", err)
	}
	service, err := chat.New(chat.Options{
		Config: cfg, Sessions: sessions, Repos: repos, Models: models, Runs: runs,
		Subagents: subagents, SubagentRuns: subagentRuns, Logger: logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Finalize(ctx)
	})
	return &subagentFixture{
		cfg:          cfg,
		service:      service,
		runs:         runs,
		subagentRuns: subagentRuns,
		sessions:     sessions,
		repos:        repos,
		subagents:    subagents,
	}
}

// newBlockingSSEServer は 1 回目のリクエストを release が閉じるまで保留し、解放後に正常完了する。
// Cleanup のハングを防ぐため、server.Close より先に release を閉じる LIFO 順で登録する。
func newBlockingSSEServer(t *testing.T) (server *httptest.Server, inFlight <-chan struct{}, release func()) {
	t.Helper()
	releaseCh := make(chan struct{})
	inFlightCh := make(chan struct{}, 1)
	var once sync.Once
	closeRelease := func() { once.Do(func() { close(releaseCh) }) }

	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case inFlightCh <- struct{}{}:
		default:
		}
		<-releaseCh
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"完了\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	// t.Cleanup は LIFO なので closeRelease → server.Close の順で実行される。
	t.Cleanup(server.Close)
	t.Cleanup(closeRelease)
	return server, inFlightCh, closeRelease
}

// blockingStreamer は ctx がキャンセルされるまで待機する子エージェント用ストリーマ。
type blockingStreamer struct {
	started  chan struct{}
	canceled chan struct{}
	once     sync.Once
}

func (s *blockingStreamer) Stream(ctx context.Context, _ provider.Request) (<-chan provider.Event, error) {
	s.once.Do(func() { close(s.started) })
	ch := make(chan provider.Event)
	go func() {
		defer close(ch)
		<-ctx.Done()
		close(s.canceled)
	}()
	return ch, nil
}

// TestFinalizeInterruptsAsyncChildRuns はアプリ終了時に、実行中の親ターンの
// 非同期の子 run も中断として確定することを確認する（R-SUB-9）。
func TestFinalizeInterruptsAsyncChildRuns(t *testing.T) {
	f := newSubagentFixture(t, subagentFixtureOptions{})
	sess := &repository.Session{ID: "ses_parent"}
	if err := f.repos.Sessions.Create(t.Context(), repository.Session{
		ID: "ses_parent", CWD: t.TempDir(), Provider: "p", Model: "m",
	}); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	parentTurnID := "turn_parent"
	if err := f.repos.Sessions.Create(t.Context(), repository.Session{
		ID: "ses_child", CWD: t.TempDir(), Provider: "p", Model: "m",
		Kind: repository.KindSubagent, ParentID: &sess.ID,
	}); err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	if err := f.repos.Turns.Create(t.Context(), repository.Turn{
		ID: parentTurnID, SessionID: sess.ID, Status: repository.TurnRunning,
	}); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_x", ParentSessionID: sess.ID, ParentTurnID: &parentTurnID,
		ChildSessionID: "ses_child", Task: "調査", Provider: "p", Model: "m",
		Status: repository.RunRunning, Async: true,
	}); err != nil {
		t.Fatalf("子 run の作成に失敗しました: %v", err)
	}

	if err := f.runs.Start(run.StartInput{
		TurnID: parentTurnID, SessionID: sess.ID,
		Exec: func(ctx context.Context, _ *run.Emitter) run.Outcome {
			<-ctx.Done()
			return run.Outcome{Status: run.StatusError}
		},
	}); err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.service.Finalize(ctx); err != nil {
		t.Fatalf("Finalize が失敗しました: %v", err)
	}

	rows, err := f.repos.SubagentRuns.ListByParent(t.Context(), sess.ID)
	if err != nil {
		t.Fatalf("子 run の取得に失敗しました: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != repository.RunInterrupted || rows[0].EndedAt == nil {
		t.Fatalf("子 run = %+v, want interrupted", rows)
	}
	if rows[0].NotifiedAt != nil {
		t.Errorf("非同期の子 run の notified_at = %v, want NULL（親の次ターンで通知）", rows[0].NotifiedAt)
	}
}

// TestFinalizeStopsAsyncChildWithoutActiveParent は親ターンが実行中でなくても、
// running の非同期の子 run が終了時に中断されることを確認する（R-SUB-9）。
func TestFinalizeStopsAsyncChildWithoutActiveParent(t *testing.T) {
	f := newSubagentFixture(t, subagentFixtureOptions{})
	sess := &repository.Session{ID: "ses_parent_idle"}
	if err := f.repos.Sessions.Create(t.Context(), repository.Session{
		ID: "ses_parent_idle", CWD: t.TempDir(), Provider: "p", Model: "m",
	}); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	parentTurnID := "turn_parent_idle"
	if err := f.repos.Sessions.Create(t.Context(), repository.Session{
		ID: "ses_child_idle", CWD: t.TempDir(), Provider: "p", Model: "m",
		Kind: repository.KindSubagent, ParentID: &sess.ID,
	}); err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	if err := f.repos.Turns.Create(t.Context(), repository.Turn{
		ID: parentTurnID, SessionID: sess.ID, Status: repository.TurnError,
	}); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_idle", ParentSessionID: sess.ID, ParentTurnID: &parentTurnID,
		ChildSessionID: "ses_child_idle", Task: "調査", Provider: "p", Model: "m",
		Status: repository.RunRunning, Async: true,
	}); err != nil {
		t.Fatalf("子 run の作成に失敗しました: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := f.service.Finalize(ctx); err != nil {
		t.Fatalf("Finalize が失敗しました: %v", err)
	}

	rows, err := f.repos.SubagentRuns.ListByParent(t.Context(), sess.ID)
	if err != nil {
		t.Fatalf("子 run の取得に失敗しました: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != repository.RunInterrupted || rows[0].EndedAt == nil {
		t.Fatalf("子 run = %+v, want interrupted", rows)
	}
	if rows[0].NotifiedAt != nil {
		t.Errorf("非同期の子 run の notified_at = %v, want NULL", rows[0].NotifiedAt)
	}
}

// TestParentTurnEndFinalizesOrphanAsyncChildRun は親ターンが正常終了したときに、
// subagentRuns に登録のない孤児の running 子 run 行が finalizeOrphanRun 経由で
// 同期的に interrupted 確定されることを確認する。
func TestParentTurnEndFinalizesOrphanAsyncChildRun(t *testing.T) {
	server, inFlight, release := newBlockingSSEServer(t)
	f := newSubagentFixture(t, subagentFixtureOptions{
		providerCfg: config.ProviderConfig{
			Protocol: "openai-chat",
			BaseURL:  server.URL,
			APIKey:   "secret-key",
		},
	})

	parent, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "fake", Model: "model-a",
	})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	started, err := f.service.Start(t.Context(), parent.ID(), "親ターンテスト")
	if err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()

	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("親ターンが実行に入りませんでした")
	}
	parentID := parent.ID()
	parentTurnID := started.Turn.ID
	if err := f.repos.Sessions.Create(t.Context(), repository.Session{
		ID: "ses_child_orphan", CWD: t.TempDir(), Provider: "fake", Model: "model-a",
		Kind: repository.KindSubagent, ParentID: &parentID,
	}); err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	if err := f.repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID: "sub_orphan_stop", ParentSessionID: parentID, ParentTurnID: &parentTurnID,
		ChildSessionID: "ses_child_orphan", Task: "孤児の調査", Provider: "fake", Model: "model-a",
		Status: repository.RunRunning, Async: true,
	}); err != nil {
		t.Fatalf("子 run の作成に失敗しました: %v", err)
	}

	release()
	event := waitTerminal(t, sub)
	if event.Name != run.EventDone {
		t.Fatalf("終端イベント = %q, want done: %+v", event.Name, event.Payload)
	}

	rows, err := f.repos.SubagentRuns.ListByParent(t.Context(), parentID)
	if err != nil {
		t.Fatalf("子 run の取得に失敗しました: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != repository.RunInterrupted || rows[0].EndedAt == nil {
		t.Fatalf("子 run = %+v, want interrupted", rows)
	}
	if rows[0].NotifiedAt != nil {
		t.Errorf("非同期の子 run の notified_at = %v, want NULL（親の次ターンで通知）", rows[0].NotifiedAt)
	}
}

// TestParentTurnEndCancelsActiveAsyncChildRun は親ターンが正常終了したときに、
// handle を持つ実行中の async 子 run が run.Manager.Stop でキャンセルされ、
// 子 goroutine の終端確定後に DB が interrupted（notified_at=NULL）になることを確認する。
func TestParentTurnEndCancelsActiveAsyncChildRun(t *testing.T) {
	server, inFlight, release := newBlockingSSEServer(t)
	childStreamer := &blockingStreamer{
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	f := newSubagentFixture(t, subagentFixtureOptions{
		providerCfg: config.ProviderConfig{
			Protocol: "openai-chat",
			BaseURL:  server.URL,
			APIKey:   "secret-key",
		},
		newChat: func(string, config.ProviderConfig, provider.Options) (agent.Streamer, error) {
			return childStreamer, nil
		},
	})

	parent, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: t.TempDir(), Provider: "fake", Model: "model-a",
	})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	started, err := f.service.Start(t.Context(), parent.ID(), "親ターンテスト")
	if err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()

	select {
	case <-inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("親ターンが実行に入りませんでした")
	}

	// handle を持つ実際の async 子 run をこの親ターンに紐づけて起動する。
	preset := config.SubagentPreset{
		Name: "既定サブ", Provider: "fake", Model: "model-a", Description: "テスト既定",
	}
	f.cfg.Subagent.Presets = []config.SubagentPreset{preset}
	sum := sha256.Sum256([]byte(preset.Description + "\x00" + preset.Name))
	presetHash := hex.EncodeToString(sum[:])[:8]

	callRes, err := f.subagents.RunCall(
		t.Context(), parent, f.cfg, started.Turn.ID,
		subagent.CallInput{Tasks: []subagent.Input{{Task: "裏の調査", Preset: presetHash}}, Async: true},
		nil,
	)
	if err != nil {
		t.Fatalf("async 子の起動に失敗しました: %v", err)
	}
	if len(callRes.Outcomes) != 1 || callRes.Outcomes[0].ChildTurnID == "" {
		t.Fatalf("async 子の起動結果が不正です: %+v", callRes.Outcomes)
	}
	childTurnID := callRes.Outcomes[0].ChildTurnID

	select {
	case <-childStreamer.started:
	case <-time.After(5 * time.Second):
		t.Fatal("子エージェントのストリームが開始されませんでした")
	}

	// 親ターンを正常終了させる。
	release()
	event := waitTerminal(t, sub)
	if event.Name != run.EventDone {
		t.Fatalf("終端イベント = %q, want done: %+v", event.Name, event.Payload)
	}

	// handle 経路で子の ctx がキャンセルされ、子 goroutine が終端確定するのを待つ。
	select {
	case <-childStreamer.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("親ターン終了後に子エージェントの ctx がキャンセルされませんでした")
	}
	waitCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.subagentRuns.WaitTurn(waitCtx, childTurnID); err != nil {
		t.Fatalf("子ターンの終端待ちに失敗しました: %v", err)
	}

	rows, err := f.repos.SubagentRuns.ListByParent(t.Context(), parent.ID())
	if err != nil {
		t.Fatalf("子 run の取得に失敗しました: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != repository.RunInterrupted || rows[0].EndedAt == nil {
		t.Fatalf("子 run = %+v, want interrupted", rows)
	}
	if rows[0].NotifiedAt != nil {
		t.Errorf("非同期の子 run の notified_at = %v, want NULL（親の次ターンで通知）", rows[0].NotifiedAt)
	}
}
