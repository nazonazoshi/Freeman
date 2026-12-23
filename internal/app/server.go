// Package app は Freeman の HTTP サーバ構築・起動・グレースフルシャットダウンを担う。
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/labstack/echo/v5"
	echomw "github.com/labstack/echo/v5/middleware"

	"freeman/internal/attachment"
	"freeman/internal/basepath"
	"freeman/internal/config"
	"freeman/internal/logx"
	"freeman/internal/mcp"
	"freeman/internal/web/chat"
	"freeman/internal/web/handler"
	"freeman/internal/web/markdown"
	mw "freeman/internal/web/middleware"
	"freeman/internal/web/render"
	"freeman/web"
)

const (
	// assetCacheControl は静的アセットの Cache-Control。
	assetCacheControl = "public, max-age=31536000"
	// readHeaderTimeout はリクエストヘッダの読み取り上限。
	readHeaderTimeout = 10 * time.Second
)

// Options はサーバの差し替え口。
type Options struct {
	// OpenBrowser は既定ブラウザで URL を開く。nil なら OS の既定実装を使う。
	OpenBrowser func(url string) error
	// FinalizeRuns はシャットダウン時に実行中の Run を中断し、終端確定を待つ。
	// ctx は server.shutdown_timeout_sec で区切られる。M4 の RunManager が差し込む。
	// nil なら待たない。実装は ctx の完了時に戻らなければならない。
	FinalizeRuns func(ctx context.Context) error
	// Store は SQLite・リポジトリ・セッション管理。Run の終了時に Close する。
	Store *Store
	// Chat はターン・モデル操作のサービス。必須。
	Chat *chat.Service
	// MCP は MCP サーバのキャッシュと遅延接続。nil なら MCP の節を出さない。
	MCP *mcp.Manager
	// Stderr は起動メッセージの出力先。nil なら os.Stderr。
	Stderr io.Writer
	// Listen は待受ソケットを生成する。nil なら net.Listen を使う。
	Listen func(network, address string) (net.Listener, error)
}

// Server は HTTP サーバとその依存を保持する。
type Server struct {
	cfg          *config.Config
	logger       *slog.Logger
	echo         *echo.Echo
	http         *http.Server
	openBrowser  func(url string) error
	finalizeRuns func(ctx context.Context) error
	store        *Store
	chat         *chat.Service
	mcp          *mcp.Manager
	stderr       io.Writer
	listen       func(network, address string) (net.Listener, error)
}

// New はミドルウェアとルートを登録したサーバを生成する。
// 待受は Run で開始する。
func New(cfg *config.Config, logger *slog.Logger, opts Options) (*Server, error) {
	logger = logx.Or(logger)
	if cfg == nil {
		return nil, errors.New("設定が nil です")
	}

	if opts.Store == nil {
		return nil, errors.New("永続化基盤が未設定です")
	}
	if opts.Chat == nil {
		return nil, errors.New("会話サービスが未設定です")
	}

	renderer, err := render.New(web.FS, cfg.Server.BasePath)
	if err != nil {
		return nil, err
	}
	markdownRenderer := markdown.New()

	e := echo.New()
	e.Logger = logger
	e.HTTPErrorHandler = handler.NewErrorHandler(logger, renderer, markdownRenderer).WithLocale(opts.Chat.Locale).Handle

	openBrowserFunc := opts.OpenBrowser
	if openBrowserFunc == nil {
		openBrowserFunc = openBrowser
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	listenFunc := opts.Listen
	if listenFunc == nil {
		listenFunc = net.Listen
	}

	s := &Server{
		cfg:    cfg,
		logger: logger,
		echo:   e,
		http: &http.Server{
			Addr:              cfg.Server.Addr,
			Handler:           e,
			ReadHeaderTimeout: readHeaderTimeout,
			// SSE の長時間接続を見据えて WriteTimeout は設定しない。
			WriteTimeout: 0,
		},
		openBrowser:  openBrowserFunc,
		finalizeRuns: opts.FinalizeRuns,
		store:        opts.Store,
		chat:         opts.Chat,
		mcp:          opts.MCP,
		stderr:       stderr,
		listen:       listenFunc,
	}
	s.middleware()
	if err := s.routes(renderer, markdownRenderer); err != nil {
		return nil, err
	}
	return s, nil
}

// middleware はリクエストの前後に挟むミドルウェアを登録する。
//
// 登録順 = 実行順（外側から）。拒否応答もアクセスログに残すため AccessLog を最外殻にし、
// Recover が変換した panic も記録する。
func (s *Server) middleware() {
	e := s.echo
	e.Pre(mw.AccessLog(s.logger))
	e.Pre(echomw.Recover())
	e.Pre(mw.RequestID())
	e.Pre(mw.Normalize(s.cfg.Server.BasePath))
	e.Pre(mw.AllowedHosts(s.cfg.Server.AllowedHosts))
	// 添付本文の上限は CSRF が本文を解析するより外側で適用する（§4.14）。
	requestBytes := int64(s.cfg.Limits.AttachmentRequestBytes)
	if requestBytes <= 0 || requestBytes > attachment.MaxRequestBytes {
		// 仕様の上限（4 MiB）を超える設定は丸める。
		requestBytes = attachment.MaxRequestBytes
	}
	e.Pre(mw.BodyLimit(mw.BodyLimitConfig{
		MaxBytes:     requestBytes,
		PathSuffixes: []string{"/attachments"},
	}))
	e.Use(mw.NoStore)
	e.Use(mw.CSRF(mw.CSRFConfig{
		CookiePath: basepath.CookiePath(s.cfg.Server.BasePath),
		BasePath:   s.cfg.Server.BasePath,
	}))
}

// routes はハンドラを組み立ててルートを登録する。
//
// ベースパスが空のときの Group は e への直接登録と等価（R-WEB-1）。
func (s *Server) routes(renderer *render.Renderer, markdownRenderer *markdown.Renderer) error {
	e := s.echo

	// 監視用ヘルスチェックはベースパス外の /healthz に固定する。
	e.GET("/healthz", handler.Health)

	g := e.Group(s.cfg.Server.BasePath)
	sessions := handler.NewSessions(renderer, markdownRenderer, s.chat)
	turns := handler.NewTurns(s.chat, s.logger)
	running := handler.NewRunning(s.chat, s.logger)
	attachments := handler.NewAttachments(s.chat)
	subagents := handler.NewSubagents(s.chat, s.logger)
	options := handler.NewOptions(renderer, markdownRenderer, s.chat, s.mcp)
	directories := handler.NewDirectories()
	actions := handler.NewActions(s.chat, markdownRenderer)

	g.GET("/", sessions.Index)
	g.GET("/session-list", sessions.ListJSON)
	g.GET("/sessions/:id/session-menu", sessions.MenuJSON)
	g.GET("/sessions/:id", sessions.Show)
	g.GET("/sessions/:id/subagents", subagents.List)
	g.GET("/sessions/:id/subagents/events", subagents.Events)
	g.GET("/sessions/:id/running-sessions", running.Sessions)
	g.GET("/sessions/:id/running-sessions/events", running.SessionsEvents)
	g.POST("/sessions", sessions.Create)
	g.POST("/sessions/delete-cwd", sessions.DeleteCWD)
	g.POST("/sessions/:id/turns", turns.Create)
	g.POST("/sessions/:id/action-runs", actions.Create)
	g.GET("/sessions/:id/action-runs/:run_id", actions.Get)
	g.POST("/action-runs", actions.CreateTop)
	g.GET("/action-runs/:run_id", actions.GetTop)
	g.POST("/sessions/:id/attachments", attachments.Upload)
	g.GET("/attachments/:id", attachments.Show)
	g.GET("/turns/:id/events", turns.Events)
	g.GET("/active-turns/events", running.Events)
	g.POST("/turns/:id/stop", turns.Stop)
	g.POST("/sessions/:id/inject", turns.Inject)
	g.POST("/sessions/:id/followup", turns.Followup)
	g.DELETE("/sessions/:id/followup/:followup_id", turns.CancelFollowup)
	g.POST("/sessions/:id/rename", sessions.Rename)
	g.POST("/sessions/:id/settings", sessions.UpdateSettings)
	g.POST("/sessions/:id/delete", sessions.Delete)
	// 非同期 HTTP API（M2: セッション・ターンの読み書き）。Bearer 認証はグループ単位で強制する。
	// ルートごとに渡す形だと新規ルートで渡し忘れても登録できてしまうため、グループに寄せる。
	api := handler.NewAPI(s.cfg.Server.BasePath, s.chat, s.logger)
	apiGroup := g.Group("/api/v1", mw.APIAuth(s.chat.APIToken), mw.APIJSON())
	apiGroup.GET("", api.Discovery)
	apiGroup.GET("/", api.Discovery)
	apiGroup.GET("/openapi.json", api.OpenAPI)
	apiGroup.GET("/guide.md", api.Guide)
	apiGroup.GET("/models", api.Models)
	apiGroup.POST("/sessions", api.CreateSession)
	apiGroup.GET("/sessions", api.ListSessions)
	apiGroup.GET("/sessions/:id", api.ShowSession)
	apiGroup.GET("/sessions/:id/messages", api.ListMessages)
	apiGroup.POST("/sessions/:id/messages", api.SendMessage)
	apiGroup.POST("/sessions/:id/attachments", api.UploadAttachments)
	apiGroup.GET("/turns/:id", api.ShowTurn)
	apiGroup.GET("/turns/:id/events", api.TurnEvents)
	apiGroup.POST("/turns/:id/cancel", api.CancelTurn)
	apiGroup.DELETE("/sessions/:id", api.DeleteSession)
	apiGroup.GET("/maintenance", api.Maintenance)
	apiGroup.POST("/maintenance", api.RunMaintenance)
	apiGroup.Any("/*", api.NotFound)

	g.GET("/directories", directories.List)
	g.GET("/options", options.Index)
	g.GET("/options/prompt", options.Prompt)
	g.GET("/options/agent", options.Agent)
	g.GET("/options/providers", options.Providers)
	g.GET("/options/mcp", options.MCP)
	g.GET("/options/subagent", options.Subagent)
	g.GET("/options/maintenance", options.Maintenance)
	g.POST("/options/maintenance", options.RunMaintenance)
	g.GET("/options/maintenance/restore-preview", options.RestorePreview)
	g.POST("/options/maintenance/restore", options.RestoreSession)
	g.POST("/options/maintenance/retention", options.SaveRetention)
	g.GET("/options/config", options.Config)
	g.POST("/options/config", options.ReloadConfig)
	g.POST("/options/config/locale", options.SaveLocale)
	g.POST("/options/providers/:name/api-key", options.SaveAPIKey)
	g.POST("/options/providers/:name/models", options.SaveModels)
	g.POST("/default-model", sessions.SaveDefaultModel)
	g.POST("/options/prompt", options.SavePrompt)
	g.POST("/options/agent", options.SaveAgent)
	g.POST("/options/providers/:name/sync", options.SyncModels)
	g.POST("/options/mcp/refresh", options.RefreshMCP)
	g.POST("/options/mcp/:name/enabled", options.SetMCPEnabled)
	g.POST("/options/subagent", options.SaveSubagent)
	g.POST("/options/subagent/max-duration", options.SaveSubagentMaxDuration)
	g.GET("/options/api", options.APITokenPage)
	g.POST("/options/api/issue", options.IssueAPIToken)
	g.POST("/options/api/token", options.ClearAPIToken)

	assets, err := fs.Sub(web.FS, "assets")
	if err != nil {
		return fmt.Errorf("アセットの読み込みに失敗しました: %w", err)
	}
	g.StaticFS("/assets", assets, cacheControl)
	return nil
}

// Store はサーバが保持する永続化基盤を返す。nil なら DB 未接続。
func (s *Server) Store() *Store { return s.store }

// Handler はテストやミドルウェア検証用に HTTP ハンドラを返す。
func (s *Server) Handler() http.Handler { return s.echo }

// Routes は登録済みルート一覧を返す（OpenAPI 契約テスト用）。
func (s *Server) Routes() echo.Routes { return s.echo.Router().Routes() }

// Run は待受を開始し、ctx のキャンセルまたは待受エラーまでブロックする。
// ctx のキャンセル時はグレースフルシャットダウンする。DB は Run の終了時に閉じる。
func (s *Server) Run(ctx context.Context) error {
	defer s.closeStore()
	if err := ctx.Err(); err != nil {
		return nil
	}

	listener, err := s.listen("tcp", s.cfg.Server.Addr)
	if err != nil {
		return fmt.Errorf("サーバの待受に失敗しました: %s: %w", s.cfg.Server.Addr, err)
	}
	url := s.url(listener.Addr().String())
	s.logger.Info("Freeman を開始しました", "url", url)

	if s.cfg.Server.OpenBrowser {
		if err := s.openBrowser(url); err != nil {
			s.logger.Warn("ブラウザを開けませんでした", "error", err, "url", url)
		}
	}
	// ブラウザを開けたかどうかに関わらず、利用者が URL を辿れるように stderr へ 1 行出す。
	_, _ = fmt.Fprintf(s.stderr, "URL: %s\n", url)

	serveErr := make(chan error, 1)
	go func() { serveErr <- s.http.Serve(listener) }()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("HTTP サーバが停止しました: %w", err)
	case <-ctx.Done():
	}

	return s.shutdown(serveErr)
}

// shutdown は HTTP サーバの終了と実行中 Run の終端確定を shutdown_timeout_sec 内で行う。
// 時間内に終わらない場合は強制終了し、警告だけを残して正常終了として扱う。
func (s *Server) shutdown(serveErr <-chan error) error {
	timeout := time.Duration(s.cfg.Server.ShutdownTimeoutSec) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// 先に待受を止め、新しいリクエストを受け付けないようにする。
	// Shutdown は実行中のハンドラの終了を待つため、下の FinalizeRuns と並行させる。
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- s.http.Shutdown(ctx) }()

	var errs []error
	if s.finalizeRuns != nil {
		if err := s.finalizeRuns(ctx); err != nil {
			if ctx.Err() != nil {
				s.logger.Warn("実行中のターンの終端確定が shutdown_timeout_sec を超えました。中断として扱います",
					"timeout_sec", s.cfg.Server.ShutdownTimeoutSec)
			} else {
				errs = append(errs, fmt.Errorf("実行中のターンの終端確定に失敗しました: %w", err))
			}
		}
	}

	if err := <-shutdownErr; err != nil {
		if ctx.Err() != nil {
			s.logger.Warn("グレースフルシャットダウンが shutdown_timeout_sec 内に完了しませんでした。強制終了します",
				"error", err)
		} else {
			errs = append(errs, fmt.Errorf("グレースフルシャットダウンに失敗しました: %w", err))
		}
		if closeErr := s.http.Close(); closeErr != nil {
			errs = append(errs, fmt.Errorf("HTTP サーバの強制終了に失敗しました: %w", closeErr))
		}
	}

	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		errs = append(errs, fmt.Errorf("HTTP サーバが停止しました: %w", err))
	}
	return errors.Join(errs...)
}

// url は起動時に表示・ブラウザへ渡す URL を返す。
// 待受アドレスが 0.0.0.0 / :: のワイルドカードの場合はそのままでは
// ブラウザで開けず（Host ヘッダ検証で 400 になる）、到達可能性もないため、
// 表示・自動起動用にはループバックへ読み替える。実際の待受は変えない。
func (s *Server) url(addr string) string {
	if host, port, err := net.SplitHostPort(addr); err == nil {
		if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
			addr = net.JoinHostPort("127.0.0.1", port)
		}
	}
	return "http://" + addr + basepath.Join(s.cfg.Server.BasePath, "/")
}

// closeStore は DB を閉じ、失敗は警告に留める。
func (s *Server) closeStore() {
	if s.store == nil {
		return
	}
	if err := s.store.Close(); err != nil {
		s.logger.Warn("DB のクローズに失敗しました", "error", err)
	}
}

// cacheControl は静的アセットに長期キャッシュを付与する。
// 404 などの失敗応答に長期キャッシュを付けない（存在しないアセットが
// 一年間キャッシュされ、後から追加しても読めなくなるのを防ぐ）。
func cacheControl(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		c.Response().Header().Set(echo.HeaderCacheControl, assetCacheControl)
		err := next(c)
		if err != nil {
			c.Response().Header().Del(echo.HeaderCacheControl)
		}
		return err
	}
}
