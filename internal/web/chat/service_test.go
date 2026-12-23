package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/testutil"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
)

// fixture は一時 FREEMAN_HOME に会話サービス一式を用意する。
type fixture struct {
	t        *testing.T
	cfg      *config.Config
	home     string
	repos    *repository.Repos
	sessions *session.Manager
	models   *provider.ModelsStore
	runs     *run.Manager
	service  *chat.Service
	cwd      string
}

// newFixture は DB・セッション管理・会話サービスを作る。
func newFixture(t *testing.T, maxConcurrent int) *fixture {
	t.Helper()
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	// テストでは再試行と待ち時間を無効にし、失敗を即座に返す。
	cfg.Agent.RequestMaxRetries = 0
	cfg.Agent.StreamMaxRetries = 0
	if maxConcurrent > 0 {
		cfg.Server.MaxConcurrentRuns = maxConcurrent
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	sessions, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	models := provider.NewModelsStoreDB(database)
	runs := run.New(run.Options{
		// Base はアプリ寿命 context。テスト終了時は Finalize の Cleanup で終端確定まで
		// 待つため、t.Context() にはしない（t.Context は Cleanup より先にキャンセルされ、
		// CancelAll が 0 を返して待機もしなくなる）。
		Base:          context.Background(),
		MaxConcurrent: cfg.Server.MaxConcurrentRuns,
		Logger:        logger,
	})
	service, err := chat.New(chat.Options{
		Config: cfg, Sessions: sessions, Repos: repos, Models: models, Runs: runs, Logger: logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	// ターン終了時に追記キューを起動する（R-AGT-10）。
	// 終了通知は別 goroutine で非同期に呼ばれるため、DB のクローズと競合しないよう
	// finishMu で通知実行とクリーンアップを直列化する。
	var finishMu sync.Mutex
	runs.SetOnFinish(func(sessionID string) {
		finishMu.Lock()
		defer finishMu.Unlock()
		service.OnRunFinish()(sessionID)
	})
	t.Cleanup(func() {
		// 終端確定待ちは Cleanup の中で行うため、t.Context() ではなく
		// context.Background() を期限付きで使う（t.Context は Cleanup より先に
		// キャンセルされ、待たずに戻ってしまう）。
		// 通知実行中・実行待ちのコールバックが DB を触らないよう、ロックを保持したまま
		// Finalize と DB のクローズをまとめて行う（待機中の通知はクローズ後の空振りになる）。
		finishMu.Lock()
		defer finishMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runs.Finalize(ctx)
		_ = database.Close()
	})
	return &fixture{
		t: t, cfg: cfg, home: home, repos: repos, sessions: sessions,
		models: models, runs: runs, service: service, cwd: cwd,
	}
}

// useProvider はテスト用プロファイルを設定へ足す。
func (f *fixture) useProvider(baseURL, modelsURL, sessionHeader string) {
	f.cfg.Providers["fake"] = config.ProviderConfig{
		Protocol:      "openai-chat",
		BaseURL:       baseURL,
		ModelsURL:     modelsURL,
		APIKey:        "secret-key",
		DefaultModel:  "",
		SessionHeader: sessionHeader,
		UserAgent:     "freeman/test",
	}
}

// createSession はテスト用プロファイルでセッションを作る。
func (f *fixture) createSession(model string) *session.Session {
	f.t.Helper()
	created, err := f.sessions.Create(f.t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: model,
	})
	if err != nil {
		f.t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return created
}

// sseServer は Chat Completions の SSE スタブを立てる。
//
// gate が nil でなければ 2 つ目の delta の直前で待つ。header には受信ヘッダを書き戻す。
func sseServer(t *testing.T, deltas []string, gate <-chan struct{}, header *http.Header) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if header != nil {
			*header = r.Header.Clone()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		write := func(payload string) bool {
			if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
				return false
			}
			flusher.Flush()
			return true
		}
		for index, delta := range deltas {
			if index == 1 && gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
			body, err := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": delta}}},
			})
			if err != nil {
				t.Errorf("delta の JSON 変換に失敗しました: %v", err)
				return
			}
			if !write(string(body)) {
				return
			}
		}
		write(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
		write("[DONE]")
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server
}

// waitTerminal は購読で終端イベントを待つ。
func waitTerminal(t *testing.T, sub *run.Subscription) run.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			t.Fatal("購読が終端前に閉じました")
		}
		if event.Name == run.EventDone || event.Name == run.EventError {
			return event
		}
	}
}

// TestStartValidatesInputAndSession は入力検証とセッション解決を固定する。
func TestStartValidatesInputAndSession(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	sess := f.createSession("model-a")
	ctx := t.Context()

	if _, err := f.service.Start(ctx, sess.ID(), "   "); err == nil {
		t.Fatal("空のメッセージが受け付けられました")
	} else {
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
			t.Fatalf("空のメッセージのエラー = %v, want 422", err)
		}
	}
	long := strings.Repeat("あ", f.cfg.Limits.MessageMaxRunes+1)
	if _, err := f.service.Start(ctx, sess.ID(), long); err == nil {
		t.Fatal("上限超過のメッセージが受け付けられました")
	}
	if _, err := f.service.Start(ctx, "missing", "hello"); err == nil {
		t.Fatal("存在しないセッションが受け付けられました")
	}
}

// TestStartStreamsAndEmitsDone は 1 ターンの生成と done までを固定する（A13/A14）。
func TestStartStreamsAndEmitsDone(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"こんに", "ちは"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	if started.Token == "" || started.Turn.ID == "" {
		t.Fatal("ターン ID かトークンが空です")
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	event := waitTerminal(t, sub)
	if event.Name != run.EventDone {
		t.Fatalf("終端イベント = %q, want done: %+v", event.Name, event.Payload)
	}
	if done := event.Payload.(run.Done); done.Status != "replied" {
		t.Fatalf("done のステータス = %q", done.Status)
	}

	messages, err := f.service.Messages(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("メッセージの取得に失敗しました: %v", err)
	}
	if len(messages) < 2 || messages[len(messages)-1].Content != "こんにちは" {
		t.Fatalf("会話が保存されていません: %+v", messages)
	}
}

// TestTokenIsSingleUseAndReconnectWorks はトークンの 1 回消費と再接続を固定する（A35/R-WEB-11）。
func TestTokenIsSingleUseAndReconnectWorks(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first ", "second"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	if _, err := f.service.Subscribe(started.Turn.ID, started.Token); !errors.Is(err, run.ErrTokenInvalid) {
		t.Fatalf("トークンの再利用 = %v, want ErrTokenInvalid", err)
	}
	// 再接続はトークンなしで同じターンへ購読できる。
	reconnected, err := f.service.Subscribe(started.Turn.ID, "")
	if err != nil {
		t.Fatalf("再接続が失敗しました: %v", err)
	}
	close(gate)
	waitTerminal(t, reconnected)
	waitTerminal(t, sub)
	if _, err := f.service.Subscribe(started.Turn.ID, ""); !errors.Is(err, chat.ErrTurnFinished) {
		t.Fatalf("終端後の購読 = %v, want ErrTurnFinished", err)
	}
}

// TestSecondTurnOnSameSessionIsConflict は二重送信が 409 になることを固定する（A17）。
func TestSecondTurnOnSameSessionIsConflict(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"a", "b"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "1 回目")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	if _, err := f.service.Start(t.Context(), sess.ID(), "2 回目"); !errors.Is(err, run.ErrSessionBusy) {
		t.Fatalf("二重送信 = %v, want ErrSessionBusy", err)
	}
	f.runs.Stop(started.Turn.ID)
	close(gate)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.runs.Wait(ctx); err != nil {
		t.Fatalf("Wait が失敗しました: %v", err)
	}
}

// TestConcurrentRunLimitIsJapaneseMessage は同時実行上限が 429 と日本語になることを固定する（R-WEB-10）。
func TestConcurrentRunLimitIsJapaneseMessage(t *testing.T) {
	f := newFixture(t, 1)
	gate := make(chan struct{})
	server := sseServer(t, []string{"a", "b"}, gate, nil)
	f.useProvider(server.URL, "", "")
	first := f.createSession("model-a")
	second := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), first.ID(), "1 回目")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	_, err = f.service.Start(t.Context(), second.ID(), "2 回目")
	if !errors.Is(err, run.ErrRunLimit) {
		t.Fatalf("上限超過 = %v, want ErrRunLimit", err)
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		t.Fatalf("上限超過のエラー型 = %T", err)
	}
	if appErr.Kind != apperr.KindRunLimit || !strings.Contains(appErr.Message, "上限") {
		t.Fatalf("上限超過のメッセージ = %q", appErr.Message)
	}
	f.runs.Stop(started.Turn.ID)
	close(gate)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_ = f.runs.Wait(ctx)
}

// TestStopFinalizesTurn は Stop がターンを中断として確定することを固定する。
func TestStopFinalizesTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "停止テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	if err := f.service.Stop(t.Context(), started.Turn.ID); err != nil {
		t.Fatalf("Stop が失敗しました: %v", err)
	}
	event := waitTerminal(t, sub)
	if event.Name != run.EventError {
		t.Fatalf("停止後の終端 = %q, want error", event.Name)
	}
	close(gate)
	terminal, err := f.service.Terminal(t.Context(), started.Turn.ID)
	if err != nil {
		t.Fatalf("Terminal が失敗しました: %v", err)
	}
	if terminal.Name != run.EventError {
		t.Fatalf("終了済みターンのイベント = %q, want error", terminal.Name)
	}
	if err := f.service.Stop(t.Context(), started.Turn.ID); err == nil {
		t.Fatal("終了済みターンの Stop が成功しました")
	}
}

// TestTrashSessionRejectsRunningTurn は実行中セッションの削除が 409 で拒否され、
// ターンとセッションがそのまま残ることを固定する。
// 停止は利用者が先に行う（実行中のまま移すと running が DB に残る）。
func TestTrashSessionRejectsRunningTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	defer close(gate)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	if _, err := f.service.Start(t.Context(), sess.ID(), "削除テスト"); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err := f.service.TrashSession(ctx, sess.ID())
	if !errors.Is(err, run.ErrSessionBusy) {
		t.Fatalf("実行中の TrashSession のエラー = %v, want ErrSessionBusy", err)
	}

	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッションの取得に失敗しました: %v", err)
	}
	if record.DeletedAt != nil {
		t.Fatal("実行中なのにセッションが削除されています")
	}
	if _, err := os.Stat(f.sessions.SessionDir(sess.ID())); err != nil {
		t.Fatalf("セッションディレクトリが消えています: %v", err)
	}
}

// TestRenameSessionRejectsRunningTurn は実行中のリネームを 409 で拒否することを固定する。
// 実行中のターンが保持する Session オブジェクトには DB 更新が追従せず、
// 次ターンの meta イベントで画面が古いタイトルへ戻ってしまうためである。
func TestRenameSessionRejectsRunningTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	defer close(gate)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	if _, err := f.service.Start(t.Context(), sess.ID(), "実行中テスト"); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}

	_, err := f.service.RenameSession(t.Context(), sess.ID(), "新しいタイトル")
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindConflict {
		t.Fatalf("実行中の RenameSession のエラー = %v, want 409", err)
	}
	// 開始直後に自動タイトル（最初のユーザーメッセージ）が付くため、前値との
	// 厳密比較で「新しいタイトル」へ変わっていないことを確認する。
	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッション取得に失敗しました: %v", err)
	}
	title := ""
	if record.Title != nil {
		title = *record.Title
	}
	if title == "新しいタイトル" {
		t.Fatal("実行中にタイトルが変更されています")
	}
}

// TestTrashSessionRejectsRunningTurnWithFollowups は実行中＋追記キューありの削除が
// 409 で拒否され、キューとターンがそのまま残ることを固定する。
func TestTrashSessionRejectsRunningTurnWithFollowups(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	defer close(gate)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "実行中テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	if _, err := f.service.Followup(t.Context(), sess.ID(), "追記テキスト", nil); err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := f.service.TrashSession(ctx, sess.ID()); !errors.Is(err, run.ErrSessionBusy) {
		t.Fatalf("実行中の TrashSession のエラー = %v, want ErrSessionBusy", err)
	}

	// キューは残り、次ターンも作られていない。
	if items := f.service.Followups(sess.ID()); len(items) == 0 {
		t.Fatal("拒否なのにキューが消えています")
	}
	turns, err := f.service.Turns(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if len(turns) != 1 || turns[0].ID != started.Turn.ID {
		t.Fatalf("余分なターンが作られています: %+v", turns)
	}
	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッション取得に失敗しました: %v", err)
	}
	if record.DeletedAt != nil {
		t.Fatal("実行中なのにセッションが削除されています")
	}
}

// TestRenameSessionAfterTurnFinished はターン終了後のリネームが成功することを固定する
// （実行中ガードで正常系を壊していないこと）。
func TestRenameSessionAfterTurnFinished(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"ok"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "実行中テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	waitTurnFinished(t, f, started.Turn.ID)

	// 最初のターンで自動タイトルが付く前に、完全 ID でリネームする。
	if _, err := f.service.RenameSession(t.Context(), sess.ID(), "終了後タイトル"); err != nil {
		t.Fatalf("終了後の RenameSession が失敗しました: %v", err)
	}
	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッション取得に失敗しました: %v", err)
	}
	if record.Title == nil || *record.Title != "終了後タイトル" {
		t.Fatalf("タイトル = %v, want 終了後タイトル", record.Title)
	}
}

// TestRenameSessionTruncatesTooLongTitle は上限を超えるタイトルをエラーにせず
// 先頭 80 ルーンへ切り詰めて保存することを固定する（R-SES-9）。
func TestRenameSessionTruncatesTooLongTitle(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("", "", "")
	sess := f.createSession("model-a")

	long := strings.Repeat("あ", session.TitleMaxRunes) + "い"
	if _, err := f.service.RenameSession(t.Context(), sess.ID(), long); err != nil {
		t.Fatalf("上限超過の RenameSession が失敗しました: %v", err)
	}
	record, err := f.repos.Sessions.Get(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("セッション取得に失敗しました: %v", err)
	}
	want := strings.Repeat("あ", session.TitleMaxRunes)
	if record.Title == nil || *record.Title != want {
		t.Fatalf("タイトル = %v, want %q", record.Title, want)
	}
}

// TestTrashParentRejectsRunningChildKeepsFollowups は子実行中で親削除が 409 になったとき、
// 追記キューが消えずに残ることを固定する（退避前に子チェックへ戻す回帰防止）。
func TestTrashParentRejectsRunningChildKeepsFollowups(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	defer close(gate)
	f.useProvider(server.URL, "", "")
	parent := f.createSession("model-a")
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a",
		Kind: repository.KindSubagent, ParentID: parent.ID(),
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	turn, err := child.StartTurn(t.Context(), transcript.TextContent("子の作業"))
	if err != nil {
		t.Fatalf("子ターンの作成に失敗しました: %v", err)
	}
	defer func() {
		_ = child.FinishTurn(t.Context(), turn.ID, session.TurnResult{Status: repository.TurnError})
	}()

	if _, err := f.service.Start(t.Context(), parent.ID(), "実行中テスト"); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	if _, err := f.service.Followup(t.Context(), parent.ID(), "追記テキスト", nil); err != nil {
		t.Fatalf("Followup が失敗しました: %v", err)
	}

	_, terr := f.service.TrashSession(t.Context(), parent.ID())
	var appErr *apperr.Error
	if !errors.As(terr, &appErr) || appErr.Kind != apperr.KindConflict {
		t.Fatalf("TrashSession のエラー = %v, want 409", terr)
	}
	if items := f.service.Followups(parent.ID()); len(items) != 1 || items[0].Text != "追記テキスト" {
		t.Fatalf("削除拒否後にキューが消えています: %+v", items)
	}
}

// TestTrashParentRejectsRunningChild は放棄された子が実行中なら親の削除を 409 で拒否することを
// 確認する（§4.3.5 / R-SUB-17）。
//
// 子は run.Manager に居ないため、run.ActiveSession ではなく turns.status で判定する。
func TestTrashParentRejectsRunningChild(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"ok"}, nil, nil)
	f.useProvider(server.URL, "", "")
	parent := f.createSession("model-a")
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a",
		Kind: repository.KindSubagent, ParentID: parent.ID(),
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	// 起動時回復で確定されないまま残った子ターンを再現する。
	turn, err := child.StartTurn(t.Context(), transcript.TextContent("子の作業"))
	if err != nil {
		t.Fatalf("子ターンの作成に失敗しました: %v", err)
	}

	_, err = f.service.TrashSession(t.Context(), parent.ID())
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindConflict {
		t.Fatalf("TrashSession のエラー = %v, want 409", err)
	}

	// 子ターンが確定すれば親を削除できる（子も一緒に trash へ移る）。
	if err := child.FinishTurn(t.Context(), turn.ID, session.TurnResult{Status: repository.TurnError}); err != nil {
		t.Fatalf("子ターンの確定に失敗しました: %v", err)
	}
	if _, err := f.service.TrashSession(t.Context(), parent.ID()); err != nil {
		t.Fatalf("TrashSession が失敗しました: %v", err)
	}
	for _, id := range []string{parent.ID(), child.ID()} {
		record, err := f.repos.Sessions.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("セッションの取得に失敗しました: %v", err)
		}
		if record.DeletedAt == nil {
			t.Fatalf("セッション %s が削除済みになっていません", id)
		}
	}
}

// TestSubagentRunResolvesThroughChatService は子専用 Manager で走る子ターンを、
// 親 Service の ActiveTurn と Subscribe で解決できることを固定する。
// これが無いと子画面の初期データが active_turn_id を持たず、自動購読が始まらない。
func TestSubagentRunResolvesThroughChatService(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	parent := f.createSession("model-a")
	child, err := f.sessions.Create(t.Context(), session.CreateInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a",
		Kind: repository.KindSubagent, ParentID: parent.ID(),
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	turn, err := child.StartTurn(t.Context(), transcript.TextContent("子の作業"))
	if err != nil {
		t.Fatalf("子ターンの作成に失敗しました: %v", err)
	}
	gate := make(chan struct{})
	subagentRuns := run.New(run.Options{MaxConcurrent: 1})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = subagentRuns.Finalize(ctx)
	})
	if err := subagentRuns.Start(run.StartInput{
		TurnID: turn.ID, SessionID: child.ID(),
		Turn: run.TurnState{ID: turn.ID, Seq: turn.Seq, Status: run.StatusRunning},
		Exec: func(ctx context.Context, emitter *run.Emitter) run.Outcome {
			emitter.Delta("子の本文")
			<-gate
			return run.Outcome{Status: "replied"}
		},
	}); err != nil {
		t.Fatalf("子ターンの開始に失敗しました: %v", err)
	}
	service, err := chat.New(chat.Options{
		Config: f.cfg, Sessions: f.sessions, Repos: f.repos, Models: f.models,
		Runs: f.runs, SubagentRuns: subagentRuns,
	})
	if err != nil {
		t.Fatalf("Service の作成に失敗しました: %v", err)
	}
	if got, ok := service.ActiveTurn(child.ID()); !ok || got != turn.ID {
		t.Fatalf("ActiveTurn = %q, %v; want %q, true", got, ok, turn.ID)
	}
	sub, err := service.Subscribe(turn.ID, "")
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	close(gate)
	event := waitTerminal(t, sub)
	sub.Cancel()
	if event.Name != run.EventDone {
		t.Fatalf("終端イベント = %q, want done: %+v", event.Name, event.Payload)
	}
}

// TestSessionHeaderCarriesSessionID はプロバイダへセッション ID を送ることを固定する（R-PRV-9）。
func TestSessionHeaderCarriesSessionID(t *testing.T) {
	f := newFixture(t, 2)
	var header http.Header
	server := sseServer(t, []string{"ok"}, nil, &header)
	f.useProvider(server.URL, "", "x-opencode-session")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	waitTerminal(t, sub)
	if got := header.Get("x-opencode-session"); got != sess.ID() {
		t.Fatalf("x-opencode-session = %q, want %q", got, sess.ID())
	}
	if got := header.Get("User-Agent"); got != "freeman/test" {
		t.Fatalf("User-Agent = %q", got)
	}
	if got := header.Get("Authorization"); !strings.Contains(got, "secret-key") {
		t.Fatalf("Authorization が設定されていません: %q", got)
	}
}

// TestSyncModelsUsesFirstModelAsDefault はモデル同期の既定モデル決定を固定する（A23）。
func TestSyncModelsUsesFirstModelAsDefault(t *testing.T) {
	f := newFixture(t, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"data":[{"id":"zeta-1","context_length":128000},`+
			`{"id":"alpha-2","context_length":64000}]}`); err != nil {
			t.Errorf("応答の書き込みに失敗しました: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	f.useProvider("http://127.0.0.1:1", server.URL, "")

	result, err := f.service.SyncModels(t.Context(), "fake")
	if err != nil {
		t.Fatalf("SyncModels が失敗しました: %v", err)
	}
	if result.DefaultModel != "zeta-1" {
		t.Fatalf("既定モデル = %q, want zeta-1", result.DefaultModel)
	}
	entry, ok := f.models.Entry("fake")
	if !ok || entry.DefaultModel != "zeta-1" || len(entry.Models) != 2 {
		t.Fatalf("models.json の内容 = %+v", entry)
	}
	// DB 版ストアなのでファイルは作られない。
	if f.models.Path() != "" {
		t.Errorf("DB 版ストアの Path = %q, want 空", f.models.Path())
	}
	// 同期後は新しいセッションの既定モデルにも反映される。
	sess, err := f.service.CreateSession(t.Context(), chat.CreateSessionInput{CWD: f.cwd, Provider: "fake"})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	if sess.Model() != "zeta-1" {
		t.Fatalf("セッションのモデル = %q, want zeta-1", sess.Model())
	}
}

// TestCreateSessionRequiresModel はモデル未取得時の作成を拒否することを固定する。
func TestCreateSessionRequiresModel(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	_, err := f.service.CreateSession(t.Context(), chat.CreateSessionInput{CWD: f.cwd, Provider: "fake"})
	if err == nil {
		t.Fatal("モデル未設定のセッションが作成されました")
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
		t.Fatalf("エラー = %v, want 422", err)
	}
	if _, err := f.service.CreateSession(t.Context(), chat.CreateSessionInput{
		CWD: f.cwd, Provider: "fake", Model: "model-a",
	}); err != nil {
		t.Fatalf("モデル指定の作成が失敗しました: %v", err)
	}
}

// TestDefaultCWD は新規セッションの初期値が前回作成した親セッションの CWD で、
// 無ければホームディレクトリへ戻ることを確認する。
func TestDefaultCWD(t *testing.T) {
	home := t.TempDir()
	testutil.SetUserHome(t, home)

	oldCWD := t.TempDir()
	newCWD := t.TempDir()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []chat.SessionRow{
		{ID: "newest", CWD: newCWD, CreatedAt: base.Add(2 * time.Hour), Kind: "root"},
		{ID: "older", CWD: oldCWD, CreatedAt: base.Add(time.Hour), Kind: "root"},
		// 子セッションは前回作成の対象にしない。
		{ID: "child", CWD: "/child", CreatedAt: base.Add(3 * time.Hour), Kind: "subagent"},
	}
	if got := chat.DefaultCWD(rows); got != newCWD {
		t.Errorf("DefaultCWD = %q, want %q", got, newCWD)
	}
	if got := chat.DefaultCWD(nil); got != home {
		t.Errorf("セッションが無いときの DefaultCWD = %q, want ホーム %q", got, home)
	}
}

// TestFinalizeInterruptsRunningTurn はシャットダウン時に実行中のターンを中断して確定することを
// 固定する（R-CLI-4）。停止の記録はターンの error として残る。
func TestFinalizeInterruptsRunningTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"first", "second"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "終了テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	close(gate)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.service.Finalize(ctx); err != nil {
		t.Fatalf("Finalize が失敗しました: %v", err)
	}
	event, err := f.service.Terminal(t.Context(), started.Turn.ID)
	if err != nil {
		t.Fatalf("Terminal が失敗しました: %v", err)
	}
	if event.Name != run.EventDone && event.Name != run.EventError {
		t.Fatalf("終端イベント = %q", event.Name)
	}
	turn, err := f.repos.Turns.Get(t.Context(), started.Turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if turn.Status == repository.TurnRunning {
		t.Fatal("実行中のターンが残っています")
	}
}

// TestModelProtocolsWiredInNewChat は models.json のモデル protocol が
// newChat 経由で Responses へ振り分けられることを確認する（A95）。
func TestModelProtocolsWiredInNewChat(t *testing.T) {
	f := newFixture(t, 2)
	var mu sync.Mutex
	var gotPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPaths = append(gotPaths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		write := func(payload string) {
			_, _ = io.WriteString(w, "data: "+payload+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
		if r.URL.Path == "/responses" {
			write(`{"type":"response.output_text.delta","delta":"resp"}`)
			write(`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`)
			return
		}
		write(`{"choices":[{"delta":{"content":"chat"},"finish_reason":null}]}`)
		write(`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		write("[DONE]")
	}))
	defer server.Close()
	f.useProvider(server.URL, "", "")
	// models.json にモデル単位 protocol を保存する。
	if err := f.models.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"fake": {Models: []provider.Model{
				{ID: "resp-model", Protocol: "openai-responses"},
				{ID: "chat-model", Protocol: "openai-chat"},
			}},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	runTurn := func(model string) {
		t.Helper()
		sess := f.createSession(model)
		started, err := f.service.Start(t.Context(), sess.ID(), "hello")
		if err != nil {
			t.Fatalf("Start(%s) に失敗しました: %v", model, err)
		}
		sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
		if err != nil {
			t.Fatalf("Subscribe(%s) に失敗しました: %v", model, err)
		}
		event := waitTerminal(t, sub)
		if event.Name == run.EventError {
			t.Fatalf("Start(%s) のターンがエラーになっています: %+v", model, event)
		}
	}
	runTurn("resp-model")
	runTurn("chat-model")

	mu.Lock()
	defer mu.Unlock()
	if len(gotPaths) != 2 || gotPaths[0] != "/responses" || gotPaths[1] != "/chat/completions" {
		t.Errorf("paths = %v, want [/responses /chat/completions]", gotPaths)
	}
}

// TestListSessionsParentRunningFromManager は親行の Running / RunningSince が
// DB ではなく Manager（ActiveTurns）基準で立つことを固定する。
// Manager へ直接ターンを開始して実行中状態にし、親行が StartedAt と一致することを確かめる。
func TestListSessionsParentRunningFromManager(t *testing.T) {
	f := newFixture(t, 2)
	f.useProvider("http://127.0.0.1:1", "", "")
	sess := f.createSession("model-a")

	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	startedAt := time.Now().Truncate(time.Second)
	turnID := "turn-list-sessions-running"
	if err := f.runs.Start(run.StartInput{
		TurnID:    turnID,
		SessionID: sess.ID(),
		Meta: run.Meta{
			TurnID:    turnID,
			Model:     "model-a",
			Provider:  "fake",
			StartedAt: startedAt,
		},
		Turn: run.TurnState{ID: turnID, Seq: 1, Status: run.StatusRunning},
		Exec: func(ctx context.Context, _ *run.Emitter) run.Outcome {
			select {
			case <-gate:
			case <-ctx.Done():
				return run.Outcome{Status: run.StatusError, Error: "中断しました"}
			}
			return run.Outcome{Status: "replied", Summary: "完了"}
		},
	}); err != nil {
		t.Fatalf("Manager への直接 Start が失敗しました: %v", err)
	}
	// goroutine は残さない: 終了時に gate を開いて Exec を終端確定させ、
	// fixture の Cleanup（Finalize）より前に Wait で全て回収する。
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = f.runs.Finalize(ctx)
	})

	rows, err := f.service.ListSessions(t.Context())
	if err != nil {
		t.Fatalf("ListSessions が失敗しました: %v", err)
	}
	var parent *chat.SessionRow
	for i := range rows {
		if rows[i].ID == sess.ID() {
			parent = &rows[i]
			break
		}
	}
	if parent == nil {
		t.Fatalf("対象セッションの親行がありません: %+v", rows)
	}
	if !parent.Running {
		t.Fatalf("親行の Running = false, want true（Manager 基準）")
	}
	if !parent.RunningSince.Equal(startedAt) {
		t.Fatalf("親行の RunningSince = %v, want %v（Manager の StartedAt）", parent.RunningSince, startedAt)
	}
}
