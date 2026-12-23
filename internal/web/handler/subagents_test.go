package handler

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
	"freeman/internal/web/middleware"
)

// subagentsFixture は Subagents.Events ハンドラのテスト用一式を用意する。
type subagentsFixture struct {
	service  *chat.Service
	manager  *subagent.Manager
	cfg      *config.Config
	repos    *repository.Repos
	sessions *session.Manager
	parent   *session.Session
	turnID   string
	server   *httptest.Server
}

// subTestPreset はテスト用プリセット。既定プリセットの解決はハッシュ参照で行う。
var subTestPreset = config.SubagentPreset{
	Name: "既定サブ", Provider: "opencode-go", Model: "parent-model", Description: "テスト既定",
}

// subTestPresetHash は実装側と同じ入力（説明・名前）でプリセットハッシュを計算する。
func subTestPresetHash() string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(subTestPreset.Description) + "\x00" + strings.TrimSpace(subTestPreset.Name)))
	return hex.EncodeToString(sum[:])[:8]
}

// scriptedChildChat は子モデル応答を 1 回だけ返す fake プロバイダ。
type scriptedChildChat struct{}

func (scriptedChildChat) Stream(_ context.Context, _ provider.Request) (<-chan provider.Event, error) {
	events := make(chan provider.Event, 16)
	go func() {
		defer close(events)
		events <- provider.Event{Kind: provider.EventDelta, Text: "子完了"}
		events <- provider.Event{Kind: provider.EventDone, Text: "子完了"}
	}()
	return events, nil
}

// newSubagentsFixture は一時 DB・実サーバ・subagent.Manager 配線済みでハンドラを立てる。
func newSubagentsFixture(t *testing.T) *subagentsFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	cfg.Subagent.Presets = []config.SubagentPreset{subTestPreset}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	sessions, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	models := provider.NewModelsStore(home)
	parent, err := sessions.Create(context.Background(), session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "parent-model",
	})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	// subagent_runs.parent_turn_id の外部キー制約のため、実在する親ターンを確定しておく。
	turn, err := parent.StartTurn(context.Background(), transcript.TextContent("親のターン"))
	if err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	if err := parent.FinishTurn(context.Background(), turn.ID, session.TurnResult{
		Status: repository.TurnReplied,
	}); err != nil {
		t.Fatalf("親ターンの確定に失敗しました: %v", err)
	}
	childRuns := run.New(run.Options{
		Base: context.Background(), MaxConcurrent: 4, Logger: logger,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = childRuns.Finalize(ctx)
	})
	// heartbeat はテスト中は来ないよう長くする（順序検証が heartbeat と競合しないため）。
	manager, err := subagent.NewManager(subagent.Options{
		Startup:      subagent.StartupLimits{MaxTasks: 8, TaskMaxChars: 20000, MaxConcurrent: 4},
		Sessions:     sessions,
		Repos:        repos,
		Models:       models,
		Runs:         childRuns,
		RunHeartbeat: time.Hour,
		NewChat: func(string, config.ProviderConfig, provider.Options) (agent.Streamer, error) {
			return scriptedChildChat{}, nil
		},
		ConfigResolver: func(sess *session.Session) (*config.Config, error) {
			snap := sess.Snapshot()
			if snap == nil {
				return nil, nil
			}
			return cfg.ForSession(snap), nil
		},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("subagent.Manager の作成に失敗しました: %v", err)
	}
	runs := run.New(run.Options{
		Base: context.Background(), MaxConcurrent: 2, Heartbeat: time.Hour, Logger: logger,
	})
	service, err := chat.New(chat.Options{
		Config: cfg, Sessions: sessions, Repos: repos, Models: models, Runs: runs,
		Subagents: manager, Logger: logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	service.SetSubagentRunSnapshot()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Finalize(ctx)
	})
	e := echo.New()
	e.GET("/sessions/:id/subagents/events", NewSubagents(service, logger).Events)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return &subagentsFixture{
		service: service, manager: manager, cfg: cfg, repos: repos, sessions: sessions,
		parent: parent, turnID: turn.ID, server: server,
	}
}

// serviceCreateChild は snapshot 検証用の子セッションを作る。
func (f *subagentsFixture) serviceCreateChild(t *testing.T) (*session.Session, error) {
	t.Helper()
	return f.sessions.Create(context.Background(), session.CreateInput{
		CWD: f.parent.CWD(), Provider: "opencode-go", Model: "parent-model",
		Kind: repository.KindSubagent, ParentID: f.parent.ID(), Title: "subagent: 調査",
	})
}

// seedRun は subagent_runs へ 1 行仕込む（snapshot 供給の元データ）。
func (f *subagentsFixture) seedRun(t *testing.T, run repository.Run) error {
	t.Helper()
	run.ParentSessionID = f.parent.ID()
	return f.repos.SubagentRuns.Create(context.Background(), run)
}

// eventsURL は親セッション向け SSE の URL を返す。
func (f *subagentsFixture) eventsURL() string {
	return f.server.URL + "/sessions/" + f.parent.ID() + "/subagents/events"
}

// connectSubagentsEvents は SSE へ接続し、レスポンスとキャンセルを返す。
func connectSubagentsEvents(t *testing.T, url string) (*http.Response, context.CancelFunc, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("SSE の接続に失敗しました: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	return resp, cancel, bufio.NewReader(resp.Body)
}

// waitRunNoSubscribers は切断後に購読者数が 0 へ戻るのを待つ（購読解除の確認）。
func (f *subagentsFixture) waitRunNoSubscribers(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.manager.RunSubscriberCount(f.parent.ID()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("切断後も購読者が残っています: %d", f.manager.RunSubscriberCount(f.parent.ID()))
}

// TestSubagentsEventsSnapshotOnConnect は接続直後の snapshot と Content-Type を固定し、
// 切断後に購読者数が 0 へ戻ること（購読解除）まで確認する。
func TestSubagentsEventsSnapshotOnConnect(t *testing.T) {
	f := newSubagentsFixture(t)
	// 同形 JSON の中身を検証するため、未通知の完了行を 1 件仕込む。
	child, err := f.serviceCreateChild(t)
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	ended := now.Add(time.Second)
	label := "調査"
	if err := f.seedRun(t, repository.Run{
		ID: "sub_snap0001", ChildSessionID: child.ID(), Label: &label,
		Task: "調べてください", Provider: "opencode-go", Model: "parent-model",
		Status: repository.RunCompleted, StartedAt: now, EndedAt: &ended, Async: true,
	}); err != nil {
		t.Fatalf("run の作成に失敗しました: %v", err)
	}

	resp, cancel, reader := connectSubagentsEvents(t, f.eventsURL())
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	name, data := readSSEEvent(t, reader)
	if name != subagent.RunSnapshotEvent {
		t.Fatalf("イベント名 = %q, want %q", name, subagent.RunSnapshotEvent)
	}
	if !strings.Contains(data, `"runs":`) || !strings.Contains(data, `"unnotified":`) {
		t.Fatalf("snapshot JSON = %s, want runs/unnotified を含む同形 JSON", data)
	}
	var snapshot chat.SubagentsView
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatalf("snapshot の JSON が不正です: %v (%s)", err, data)
	}
	if len(snapshot.Runs) != 1 || snapshot.Runs[0].ID != "sub_snap0001" || snapshot.Unnotified != 1 {
		t.Fatalf("snapshot = %+v, want sub_snap0001 1 件と unnotified 1", snapshot)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitRunNoSubscribers(t)
}

// TestSubagentsEventsChangedOnFinish は子の確定（store.finish 成功）で changed と
// run_id が伝播することを固定する。子は Manager.RunCall で実際に実行して確定させる。
func TestSubagentsEventsChangedOnFinish(t *testing.T) {
	f := newSubagentsFixture(t)
	resp, cancel, reader := connectSubagentsEvents(t, f.eventsURL())

	name, _ := readSSEEvent(t, reader)
	if name != subagent.RunSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want %q", name, subagent.RunSnapshotEvent)
	}

	result, err := f.manager.RunCall(context.Background(), f.parent, f.cfg, f.turnID, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Label: "子", Preset: subTestPresetHash()}},
	}, nil)
	if err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}
	if len(result.Outcomes) != 1 || result.Outcomes[0].RunID == "" {
		t.Fatalf("Outcomes = %+v, want run_id ありの 1 件", result.Outcomes)
	}

	name, data := readSSEEvent(t, reader)
	if name != subagent.RunChangedEvent {
		t.Fatalf("イベント名 = %q, want %q", name, subagent.RunChangedEvent)
	}
	var changed subagent.RunChanged
	if err := json.Unmarshal([]byte(data), &changed); err != nil {
		t.Fatalf("changed の JSON が不正です: %v (%s)", err, data)
	}
	if changed.RunID != result.Outcomes[0].RunID {
		t.Fatalf("changed.run_id = %q, want %q", changed.RunID, result.Outcomes[0].RunID)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitRunNoSubscribers(t)
}

// TestSubagentsEventsUnderBasePath はベースパス配下で snapshot を受信できることを固定する。
// 実サーバは internal/app/server.go と同じ Group(basePath) の登録を最小構成で再現する。
func TestSubagentsEventsUnderBasePath(t *testing.T) {
	f := newSubagentsFixture(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := echo.New()
	g := e.Group("/freeman")
	g.GET("/sessions/:id/subagents/events", NewSubagents(f.service, logger).Events)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})

	url := server.URL + "/freeman/sessions/" + f.parent.ID() + "/subagents/events"
	resp, cancel, reader := connectSubagentsEvents(t, url)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ベースパス付き SSE のステータス = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	name, data := readSSEEvent(t, reader)
	if name != subagent.RunSnapshotEvent {
		t.Fatalf("イベント名 = %q, want %q", name, subagent.RunSnapshotEvent)
	}
	var snapshot chat.SubagentsView
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatalf("snapshot の JSON が不正です: %v (%s)", err, data)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitRunNoSubscribers(t)
}

// TestSubagentsEventsRejectsDisallowedHost は AllowedHosts 不一致時に 400 で
// SSE 接続が張られず snapshot が届かないことを固定する。
func TestSubagentsEventsRejectsDisallowedHost(t *testing.T) {
	f := newSubagentsFixture(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := echo.New()
	e.Pre(middleware.AllowedHosts([]string{"localhost", "127.0.0.1"}))
	e.GET("/sessions/:id/subagents/events", NewSubagents(f.service, logger).Events)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		server.URL+"/sessions/"+f.parent.ID()+"/subagents/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("リクエストの送信に失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("レスポンス本文の読み込みに失敗しました: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("Host 不一致時のステータス = %d, want 400 (body: %s)", resp.StatusCode, body)
	}
	if strings.Contains(string(body), subagent.RunSnapshotEvent) {
		t.Fatalf("Host 不一致にもかかわらず snapshot が届いています: %s", body)
	}
	if n := f.manager.RunSubscriberCount(f.parent.ID()); n != 0 {
		t.Fatalf("Host 不一致にもかかわらず購読者が残っています: %d", n)
	}
}
