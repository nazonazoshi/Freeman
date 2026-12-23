package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/web/chat"
	"freeman/internal/web/middleware"
)

// runningFixture は Running ハンドラのテスト用一式を用意する。
type runningFixture struct {
	service      *chat.Service
	runs         *run.Manager
	subagentRuns *run.Manager
	sessions     *session.Manager
	server       *httptest.Server
}

// newRunningFixture は一時 DB と実サーバで Running ハンドラを立てる。
func newRunningFixture(t *testing.T) *runningFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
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
	models := provider.NewModelsStoreDB(database)
	// heartbeat はテスト中は来ないよう長くする（切断は ctx で検出する）。
	runs := run.New(run.Options{
		Base:          context.Background(),
		MaxConcurrent: 2,
		Heartbeat:     time.Hour,
		Logger:        logger,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runs.Finalize(ctx)
	})
	subagentRuns := run.New(run.Options{
		Base: context.Background(), MaxConcurrent: 2, Heartbeat: time.Hour, Logger: logger,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = subagentRuns.Finalize(ctx)
	})
	service, err := chat.New(chat.Options{
		Config: cfg, Sessions: sessions, Repos: repos, Models: models, Runs: runs,
		SubagentRuns: subagentRuns, Logger: logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	e := echo.New()
	running := NewRunning(service, logger)
	e.GET("/active-turns/events", running.Events)
	e.GET("/sessions/:id/running-sessions", running.Sessions)
	e.GET("/sessions/:id/running-sessions/events", running.SessionsEvents)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return &runningFixture{
		service: service, runs: runs, subagentRuns: subagentRuns, sessions: sessions, server: server,
	}
}

// connect は SSE へ接続し、レスポンスとキャンセルを返す。
func (f *runningFixture) connect(t *testing.T) (*http.Response, context.CancelFunc, *bufio.Reader) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.server.URL+"/active-turns/events", nil)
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

// readSSEEvent は 1 イベント（event 行と data 行）を読む。heartbeat は飛ばす。
func readSSEEvent(t *testing.T, r *bufio.Reader) (string, string) {
	t.Helper()
	var name, data string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("SSE の読み込みに失敗しました: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if name != "" {
				return name, data
			}
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
		if name == run.ActiveHeartbeatEvent && data != "" {
			name, data = "", ""
		}
	}
}

// waitNoSubscribers は切断後に購読者数が 0 へ戻るのを待つ。
func (f *runningFixture) waitNoSubscribers(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if f.runs.ActiveSubscriberCount() == 0 && f.subagentRuns.ActiveSubscriberCount() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("切断後も購読者が残っています: parent=%d child=%d",
		f.runs.ActiveSubscriberCount(), f.subagentRuns.ActiveSubscriberCount())
}

// startBlockingTurn は gate が開くまでブロックするターンを Manager へ直接開始する。
func (f *runningFixture) startBlockingTurn(t *testing.T, turnID, sessionID string, gate <-chan struct{}) {
	t.Helper()
	f.startBlockingTurnOn(t, f.runs, turnID, sessionID, gate)
}

func (f *runningFixture) startBlockingTurnOn(t *testing.T, manager *run.Manager, turnID, sessionID string, gate <-chan struct{}) {
	t.Helper()
	err := manager.Start(run.StartInput{
		TurnID:    turnID,
		SessionID: sessionID,
		Meta:      run.Meta{TurnID: turnID, Model: "model-a", Provider: "profile-a"},
		Turn:      run.TurnState{ID: turnID, Seq: 1, Status: run.StatusRunning},
		Exec: func(ctx context.Context, _ *run.Emitter) run.Outcome {
			select {
			case <-gate:
			case <-ctx.Done():
				return run.Outcome{Status: "error", Error: "中断しました"}
			}
			return run.Outcome{Status: "replied", Summary: "完了"}
		},
	})
	if err != nil {
		t.Fatalf("ターンの開始に失敗しました: %v", err)
	}
}

// TestRunningEventsSnapshotOnConnect は接続直後の snapshot と Content-Type を固定する。
func TestRunningEventsSnapshotOnConnect(t *testing.T) {
	f := newRunningFixture(t)
	resp, cancel, reader := f.connect(t)
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	name, data := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("イベント名 = %q, want %q", name, run.ActiveSnapshotEvent)
	}
	var snapshot run.ActiveSnapshot
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatalf("snapshot の JSON が不正です: %v (%s)", err, data)
	}
	if len(snapshot.Sessions) != 0 {
		t.Fatalf("snapshot に実行中ターンが含まれています: %+v", snapshot.Sessions)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}

// TestRunningEventsSnapshotIncludesActiveTurn は実行中ターンを含む snapshot を固定する。
func TestRunningEventsSnapshotIncludesActiveTurn(t *testing.T) {
	f := newRunningFixture(t)
	gate := make(chan struct{})
	f.startBlockingTurn(t, "turn-1", "session-1", gate)

	resp, cancel, reader := f.connect(t)
	name, data := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("イベント名 = %q, want %q", name, run.ActiveSnapshotEvent)
	}
	var snapshot run.ActiveSnapshot
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatalf("snapshot の JSON が不正です: %v (%s)", err, data)
	}
	if len(snapshot.Sessions) != 1 || snapshot.Sessions[0].SessionID != "session-1" || snapshot.Sessions[0].TurnID != "turn-1" {
		t.Fatalf("snapshot = %+v, want session-1/turn-1", snapshot.Sessions)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
	close(gate)
}

// TestRunningEventsStartedAndFinished は開始・終了イベントの伝播を固定する。
func TestRunningEventsStartedAndFinished(t *testing.T) {
	f := newRunningFixture(t)
	resp, cancel, reader := f.connect(t)

	name, _ := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want %q", name, run.ActiveSnapshotEvent)
	}

	gate := make(chan struct{})
	f.startBlockingTurn(t, "turn-1", "session-1", gate)
	name, data := readSSEEvent(t, reader)
	if name != run.ActiveStartedEvent {
		t.Fatalf("イベント名 = %q, want %q", name, run.ActiveStartedEvent)
	}
	var started run.ActiveStarted
	if err := json.Unmarshal([]byte(data), &started); err != nil {
		t.Fatalf("started の JSON が不正です: %v (%s)", err, data)
	}
	if started.SessionID != "session-1" || started.TurnID != "turn-1" || started.StartedAt.IsZero() {
		t.Fatalf("started = %+v, want session-1/turn-1 と開始時刻", started)
	}

	close(gate)
	name, data = readSSEEvent(t, reader)
	if name != run.ActiveFinishedEvent {
		t.Fatalf("イベント名 = %q, want %q", name, run.ActiveFinishedEvent)
	}
	var finished run.ActiveFinished
	if err := json.Unmarshal([]byte(data), &finished); err != nil {
		t.Fatalf("finished の JSON が不正です: %v (%s)", err, data)
	}
	if finished.SessionID != "session-1" || finished.TurnID != "turn-1" {
		t.Fatalf("finished = %+v, want session-1/turn-1", finished)
	}

	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}

// TestRunningEventsSessionsChanged はセッション作成通知が横断 SSE へ流れることを固定する。
func TestRunningEventsSessionsChanged(t *testing.T) {
	f := newRunningFixture(t)
	resp, cancel, reader := f.connect(t)
	name, _ := readSSEEvent(t, reader)
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want %q", name, run.ActiveSnapshotEvent)
	}
	f.runs.PublishSessionsChanged(run.SessionsChanged{SessionID: "session-new", Kind: "root"})
	name, data := readSSEEvent(t, reader)
	if name != run.ActiveSessionsChangedEvent {
		t.Fatalf("イベント名 = %q, want %q", name, run.ActiveSessionsChangedEvent)
	}
	var changed run.SessionsChanged
	if err := json.Unmarshal([]byte(data), &changed); err != nil {
		t.Fatalf("sessions_changed の JSON が不正です: %v (%v)", data, err)
	}
	if changed.SessionID != "session-new" || changed.Kind != "root" {
		t.Fatalf("changed = %+v, want session-new/root", changed)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}

// TestRunningEventsUnderBasePath はベースパス配下で snapshot を受信できることを固定する。
// 実サーバは internal/app/server.go と同じ Group(basePath) の登録を最小構成で再現する。
func TestRunningEventsUnderBasePath(t *testing.T) {
	f := newRunningFixture(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := echo.New()
	g := e.Group("/freeman")
	g.GET("/active-turns/events", NewRunning(f.service, logger).Events)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})

	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/freeman/active-turns/events", nil)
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
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ベースパス付き SSE のステータス = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	name, data := readSSEEvent(t, bufio.NewReader(resp.Body))
	if name != run.ActiveSnapshotEvent {
		t.Fatalf("イベント名 = %q, want %q", name, run.ActiveSnapshotEvent)
	}
	var snapshot run.ActiveSnapshot
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		t.Fatalf("snapshot の JSON が不正です: %v (%s)", err, data)
	}
	cancel()
	_ = resp.Body.Close()
	f.waitNoSubscribers(t)
}

// TestRunningEventsRejectsDisallowedHost は AllowedHosts 不一致時に 400 で
// SSE 接続が張られず snapshot が届かないことを固定する。
func TestRunningEventsRejectsDisallowedHost(t *testing.T) {
	f := newRunningFixture(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := echo.New()
	e.Pre(middleware.AllowedHosts([]string{"localhost", "127.0.0.1"}))
	e.GET("/active-turns/events", NewRunning(f.service, logger).Events)
	server := httptest.NewServer(e)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/active-turns/events", nil)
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
	if strings.Contains(string(body), run.ActiveSnapshotEvent) {
		t.Fatalf("Host 不一致にもかかわらず snapshot が届いています: %s", body)
	}
	if n := f.runs.ActiveSubscriberCount(); n != 0 {
		t.Fatalf("Host 不一致にもかかわらず購読者が残っています: %d", n)
	}
}
