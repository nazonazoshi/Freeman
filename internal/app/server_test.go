package app_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/app"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/testutil"
	"freeman/internal/web/chat"
)

// testAPITokenFromEnv はテストで環境変数由来を立てたい場合の差し替え口。
// 既定は環境変数 FREEMAN_API_TOKEN の有無ではなく設定値のみで判定する（false）。
// 画面の環境変数表示テストでは os 環境変数を立ててから構築する前提で、
// ここでは単純に false を返すよう差し替え可能な変数にしている。
var testAPITokenFromEnvFlag bool

func testAPITokenFromEnv() bool { return testAPITokenFromEnvFlag }

// newTestConfig は一時 FREEMAN_HOME に既定設定を生成して返す。
func newTestConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv(config.EnvHome, t.TempDir())
	cfg, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	return cfg
}

// reloadConfigWithDB は config.json を読み直して config テーブルの値を重ねる（再起動相当）。
func reloadConfigWithDB(t *testing.T, cfg *config.Config) *config.Config {
	t.Helper()
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	reloaded, err := config.Load(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("設定の再読み込みに失敗しました: %v", err)
	}
	if err := reloaded.ApplyAppConfig(t.Context(), repository.New(database).Config); err != nil {
		t.Fatalf("DB の設定の読み込みに失敗しました: %v", err)
	}
	return reloaded
}

// newDBModelsStore は cfg.DB.Path の一時 DB へ接続したモデルストアを返す。
// サーバ構築前のシード用（本番配線と同じ DB 版ストアを使う）。
func newDBModelsStore(t *testing.T, cfg *config.Config) *provider.ModelsStore {
	t.Helper()
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	return provider.NewModelsStoreDB(database)
}

// newTestServer はテスト用に構築したサーバとハンドラを返す。
func newTestServer(t *testing.T, cfg *config.Config) *app.Server {
	t.Helper()
	return newTestServerWith(t, cfg, nil)
}

// newTestServerWith は Options を差し替えてサーバを構築する。
func newTestServerWith(t *testing.T, cfg *config.Config, mutate func(*app.Options)) *app.Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts := newTestOptions(t, cfg, logger)
	if mutate != nil {
		mutate(&opts)
	}
	srv, err := app.New(cfg, logger, opts)
	if err != nil {
		t.Fatalf("サーバの構築に失敗しました: %v", err)
	}
	return srv
}

// newTestOptions は DB と会話サービスを用意した Options を返す。
func newTestOptions(t *testing.T, cfg *config.Config, logger *slog.Logger) app.Options {
	t.Helper()
	store, err := app.OpenStore(t.Context(), cfg, logger)
	if err != nil {
		t.Fatalf("永続化基盤の準備に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runs := run.New(run.Options{
		// Base はアプリ寿命 context。テスト終了時は Finalize の Cleanup で終端確定まで
		// 待つため、t.Context() にはしない（t.Context は Cleanup より先にキャンセルされ、
		// CancelAll が 0 を返して待機もしなくなる）。
		Base:          context.Background(),
		MaxConcurrent: cfg.Server.MaxConcurrentRuns,
		Logger:        logger,
	})
	service, err := chat.New(chat.Options{
		Config:          cfg,
		Sessions:        store.Sessions,
		Repos:           store.Repos,
		Models:          provider.NewModelsStoreDB(store.DB),
		Runs:            runs,
		Logger:          logger,
		APITokenFromEnv: testAPITokenFromEnv(),
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	// ターン終了時に追記キューを起動する（R-AGT-10）。
	runs.SetOnFinish(service.OnRunFinish())
	t.Cleanup(func() {
		// 終端確定待ちは Cleanup の中で行うため、t.Context() ではなく
		// context.Background() を期限付きで使う（t.Context は Cleanup より先に
		// キャンセルされ、待たずに戻ってしまう）。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Finalize(ctx)
	})
	return app.Options{
		Store:        store,
		Chat:         service,
		FinalizeRuns: service.Finalize,
		OpenBrowser:  func(string) error { return nil },
		Stderr:       io.Discard,
	}
}

// freeAddr は 127.0.0.1 の空きポートアドレスを返す。
func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("空きポートの取得に失敗しました: %v", err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("リスナのクローズに失敗しました: %v", err)
	}
	return addr
}

// waitForHealth は /healthz が 200 を返すまで待つ。
func waitForHealth(t *testing.T, addr string) {
	t.Helper()
	client := &http.Client{Timeout: 500 * time.Millisecond}
	url := "http://" + addr + "/healthz"
	healthy := testutil.EventuallyWithin(5*time.Second, func() bool {
		resp, err := client.Get(url)
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	if !healthy {
		t.Fatalf("サーバが %s で応答しませんでした", url)
	}
}

func TestHandlerHealthz(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	resp, err := http.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz が失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200", resp.StatusCode)
	}
	if contentType := resp.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}
	if id := resp.Header.Get("X-Request-Id"); !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Errorf("X-Request-Id = %q, want 32 桁の hex", id)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	if string(body) != `{"status":"ok"}` {
		t.Errorf("本文 = %q, want {\"status\":\"ok\"}", body)
	}
}

func TestHandlerIndexAndAssets(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	resp, err := http.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("GET / が失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ステータス = %d, want 200", resp.StatusCode)
	}
	if contentType := resp.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", contentType)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	page := string(body)
	if !strings.Contains(page, "Freeman") {
		t.Errorf("トップページに Freeman がありません: %s", page)
	}

	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "csrf_token" || cookies[0].Value == "" {
		t.Fatalf("CSRF クッキーが発行されていません: %v", cookies)
	}
	match := regexp.MustCompile(`<meta name="csrf-token" content="([0-9a-f]+)">`).FindStringSubmatch(page)
	if match == nil {
		t.Fatalf("テンプレートに CSRF トークンがありません: %s", page)
	}
	if match[1] != cookies[0].Value {
		t.Errorf("テンプレートの CSRF トークン = %q, want クッキー値 %q", match[1], cookies[0].Value)
	}
	if !regexp.MustCompile(`href="/assets/style\.css\?v=[0-9a-f]{8}"`).MatchString(page) {
		t.Errorf("アセット URL に版が付いていません: %s", page)
	}

	asset, err := http.Get(server.URL + "/assets/style.css")
	if err != nil {
		t.Fatalf("GET /assets/style.css が失敗しました: %v", err)
	}
	defer func() { _ = asset.Body.Close() }()
	if asset.StatusCode != http.StatusOK {
		t.Fatalf("アセットのステータス = %d, want 200", asset.StatusCode)
	}
	if cache := asset.Header.Get("Cache-Control"); cache != "public, max-age=31536000" {
		t.Errorf("Cache-Control = %q, want public, max-age=31536000", cache)
	}
	if contentType := asset.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/css") {
		t.Errorf("アセットの Content-Type = %q, want text/css", contentType)
	}
}

func TestHandlerBasePath(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.BasePath = "/freeman"
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	tests := []struct {
		path       string
		wantStatus int
	}{
		{path: "/healthz", wantStatus: http.StatusOK},
		{path: "/freeman/", wantStatus: http.StatusOK},
		{path: "/freeman/assets/style.css", wantStatus: http.StatusOK},
		{path: "/", wantStatus: http.StatusNotFound},
		{path: "/assets/style.css", wantStatus: http.StatusNotFound},
	}
	for _, tt := range tests {
		resp, err := http.Get(server.URL + tt.path)
		if err != nil {
			t.Fatalf("GET %s が失敗しました: %v", tt.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tt.wantStatus {
			t.Errorf("GET %s のステータス = %d, want %d", tt.path, resp.StatusCode, tt.wantStatus)
		}
	}

	resp, err := http.Get(server.URL + "/freeman/")
	if err != nil {
		t.Fatalf("GET /freeman/ が失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(body), `href="/freeman/assets/style.css?v=`) {
		t.Errorf("アセット URL にベースパスがありません: %s", body)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Path != "/freeman/" {
		t.Errorf("CSRF クッキーの Path がベースパスに追従していません: %v", cookies)
	}
}

func TestHandlerRejectsInvalidHost(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("リクエストが失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("ステータス = %d, want 400", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(body), "ホストヘッダが不正です") {
		t.Errorf("エラー本文が不正です: %s", body)
	}
}

func TestHandlerAllowsLocalhostHost(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Host = "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("リクエストが失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("ステータス = %d, want 200", resp.StatusCode)
	}
}

func TestRunGracefulShutdown(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Addr = freeAddr(t)
	cfg.Server.OpenBrowser = true

	opened := make(chan string, 1)
	srv := newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.OpenBrowser = func(url string) error {
			opened <- url
			return nil
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	waitForHealth(t, cfg.Server.Addr)

	select {
	case got := <-opened:
		want := "http://" + cfg.Server.Addr + "/"
		if got != want {
			t.Errorf("開いた URL = %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ブラウザを開く処理が呼ばれませんでした")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run が失敗しました: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("グレースフルシャットダウンが完了しませんでした")
	}

	client := &http.Client{Timeout: 200 * time.Millisecond}
	if resp, err := client.Get("http://" + cfg.Server.Addr + "/healthz"); err == nil {
		_ = resp.Body.Close()
		t.Error("シャットダウン後もサーバが応答しています")
	}
}

type addrOverrideListener struct {
	net.Listener
	addr net.Addr
}

func (l *addrOverrideListener) Addr() net.Addr { return l.addr }

// TestRunOpensLoopbackURLForUnspecifiedAddr は --addr 0.0.0.0:8108 のような
// ワイルドカード待受でも、ブラウザへ 127.0.0.1 の URL を渡すことを固定する。
// 0.0.0.0 のまま開くと Host ヘッダ検証で「ホストヘッダが不正です」になる。
// 実際の待受は 127.0.0.1 で行い、Windows ファイアウォール警告を避ける。
func TestRunOpensLoopbackURLForUnspecifiedAddr(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ループバック待受に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	tcpAddr := ln.Addr().(*net.TCPAddr)
	port := strconv.Itoa(tcpAddr.Port)

	cfg := newTestConfig(t)
	cfg.Server.Addr = "0.0.0.0:" + port
	cfg.Server.OpenBrowser = true

	opened := make(chan string, 1)
	listened := make(chan string, 1)
	srv := newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.Listen = func(network, address string) (net.Listener, error) {
			if network != "tcp" {
				t.Errorf("Listen network = %q, want %q", network, "tcp")
			}
			listened <- address
			return &addrOverrideListener{
				Listener: ln,
				addr:     &net.TCPAddr{IP: net.IPv4zero, Port: tcpAddr.Port},
			}, nil
		}
		opts.OpenBrowser = func(url string) error {
			opened <- url
			return nil
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	waitForHealth(t, "127.0.0.1:"+port)
	select {
	case gotAddr := <-listened:
		if gotAddr != cfg.Server.Addr {
			t.Errorf("Listen addr = %q, want %q", gotAddr, cfg.Server.Addr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Listen が呼ばれませんでした")
	}

	select {
	case got := <-opened:
		want := "http://127.0.0.1:" + port + "/"
		if got != want {
			t.Errorf("開いた URL = %q, want %q", got, want)
		}
		resp, err := http.Get(got + "healthz")
		if err != nil {
			t.Fatalf("開いた URL へのリクエストが失敗しました: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("開いた URL のステータス = %d, want 200", resp.StatusCode)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ブラウザを開く処理が呼ばれませんでした")
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run が失敗しました: %v", err)
	}
}

func TestRunPrintsURL(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Addr = freeAddr(t)
	cfg.Server.OpenBrowser = true

	var stderr bytes.Buffer
	srv := newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.OpenBrowser = func(string) error { return errors.New("ブラウザがありません") }
		opts.Stderr = &stderr
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	waitForHealth(t, cfg.Server.Addr)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run が失敗しました: %v", err)
	}

	want := "URL: http://" + cfg.Server.Addr + "/"
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr に URL がありません: %q, want %q", stderr.String(), want)
	}
}

func TestRunDoesNotOpenBrowserWhenDisabled(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Addr = freeAddr(t)
	cfg.Server.OpenBrowser = false

	opened := make(chan string, 1)
	srv := newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.OpenBrowser = func(url string) error {
			opened <- url
			return nil
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	waitForHealth(t, cfg.Server.Addr)
	select {
	case url := <-opened:
		t.Errorf("open_browser=false なのにブラウザを開きました: %s", url)
	default:
	}

	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run が失敗しました: %v", err)
	}
}

func TestRunWaitsForFinalizeRuns(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Addr = freeAddr(t)
	cfg.Server.OpenBrowser = false
	cfg.Server.ShutdownTimeoutSec = 1

	var mu sync.Mutex
	called := false
	srv := newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.FinalizeRuns = func(ctx context.Context) error {
			mu.Lock()
			called = true
			mu.Unlock()
			<-ctx.Done()
			return ctx.Err()
		}
	})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- srv.Run(ctx) }()

	waitForHealth(t, cfg.Server.Addr)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("終端確定待ちのタイムアウト後に Run が失敗しました: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run が終了しませんでした")
	}

	mu.Lock()
	gotCalled := called
	mu.Unlock()
	if !gotCalled {
		t.Error("FinalizeRuns が呼ばれていません")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Errorf("シャットダウンに %v かかりました", elapsed)
	}
}

func TestRunListenError(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.Addr = "127.0.0.1:99999"
	cfg.Server.OpenBrowser = false

	opened := false
	srv := newTestServerWith(t, cfg, func(opts *app.Options) {
		opts.OpenBrowser = func(string) error {
			opened = true
			return nil
		}
	})

	if err := srv.Run(t.Context()); err == nil {
		t.Fatal("不正なアドレスで Run が成功しました")
	}
	if opened {
		t.Error("待受失敗後にブラウザを開こうとしています")
	}
}
