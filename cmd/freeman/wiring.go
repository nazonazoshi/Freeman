package main

import (
	"context"
	"io"
	"log/slog"

	"freeman/internal/app"
	"freeman/internal/config"
	"freeman/internal/logx"
	"freeman/internal/mcp"
	"freeman/internal/provider"
	runmgr "freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/web/chat"
)

// newLogger は設定に従ってロガーを用意する。
// log.dir が空なら stderr のみ、指定時は日次ファイルにも出力する。
func newLogger(cfg *config.Config, stderr io.Writer) (*slog.Logger, io.Closer, error) {
	return logx.NewLogger(cfg.Log.Dir, stderr)
}

// newStore は SQLite・リポジトリ・セッション管理を開き、起動時回復まで済ませる。
func newStore(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*app.Store, error) {
	return app.OpenStore(ctx, cfg, logger)
}

// newMCP は MCP サーバの状態を用意する。
//
// 起動時は SQLite のキャッシュ（mcp_cache_* テーブル）だけを読み、外部へは接続しない
// （A41 / D-MCP-2）。mcp が未設定なら MCP ツール 0 件で何もしない。
func newMCP(cfg *config.Config, logger *slog.Logger, store *app.Store) (*mcp.Manager, error) {
	manager := mcp.NewWithDB(cfg, logger, store.DB)
	if err := manager.Load(); err != nil {
		return nil, err
	}
	return manager, nil
}

// newServer はアプリケーションサーバを組み立てる。
//
// RunManager はアプリ寿命 context（シグナルで終了する ctx）から生成し、SSE の切断に
// 影響されずに生成を継続させる（R-WEB-7）。シャットダウン時は FinalizeRuns が
// shutdown_timeout_sec の範囲で終端確定を待つ（R-CLI-4）。予約トークンの定期削除も
// 同じ ctx に紐づけ、終了時に goroutine が抜ける。
func newServer(
	ctx context.Context, cfg *config.Config, logger *slog.Logger, store *app.Store, mcpManager *mcp.Manager,
) (*app.Server, error) {
	runs := runmgr.New(runmgr.Options{
		Base:          ctx,
		MaxConcurrent: cfg.Server.MaxConcurrentRuns,
		Logger:        logger,
	})
	// サブエージェント専用の実行枠。子も同じ基盤で走るため、親ターンと共有すると
	// 親1＋子N が親上限を食って並列上限が下がる。子は subagent.max_concurrent の枠で回す。
	subagentRuns := runmgr.New(runmgr.Options{
		Base:          ctx,
		MaxConcurrent: cfg.Subagent.MaxConcurrent,
		Logger:        logger,
	})
	tokens := runmgr.NewTokens(runmgr.DefaultTokenTTL)
	tokens.StartPurge(ctx, runmgr.DefaultPurgeInterval)
	// モデルカタログのストアは chat と subagent で共有する（子のコスト解決に使う）。
	models := provider.NewModelsStoreDB(store.DB)
	// subagent の上限は起動時の設定で固定し、一覧は関数で渡す（R-SUB-15a / R-SUB-22）。
	subagents, err := subagent.NewManager(subagent.Options{
		Startup: subagent.StartupLimits{
			MaxTasks:      cfg.Subagent.MaxTasks,
			TaskMaxChars:  cfg.Subagent.TaskMaxChars,
			MaxConcurrent: cfg.Subagent.MaxConcurrent,
		},
		Sessions: store.Sessions,
		Repos:    store.Repos,
		Models:   models,
		Runs:     subagentRuns,
		MCPTools: mcpManager.Tools,
		Logger:   logger,
	})
	if err != nil {
		return nil, err
	}
	// API トークンは起動時に 1 回だけ解決する（環境変数を優先。短い値はエラー）。
	// 由来を Service へ渡し、画面が誤って「未設定」と表示しないようにする。
	apiToken, apiTokenFromEnv, err := cfg.ResolveAPITokenSource()
	if err != nil {
		return nil, err
	}
	service, err := chat.New(chat.Options{
		Config:    cfg,
		Sessions:  store.Sessions,
		Repos:     store.Repos,
		Models:    models,
		Runs:      runs,
		Tokens:    tokens,
		MCP:       mcpManager,
		Subagents: subagents,
		// 子画面の active 判定・ターン購読・実行中の別セッション一覧は子専用 Manager も引く。
		SubagentRuns:    subagentRuns,
		APIToken:        apiToken,
		APITokenFromEnv: apiTokenFromEnv,
		Logger:          logger,
	})
	if err != nil {
		return nil, err
	}
	// resume 時の子設定解決を注入する（第2期 §7.4）。
	// 時間上限のライブ getter は chat.New 内で自動配線される。
	service.SetSubagentConfigResolver()
	service.SetSubagentNotifier()
	service.SetSubagentRunSnapshot()
	// 異常終了後に残ったアクション実行と一時セッションを回収する。running ターンは OpenStore 済み。
	if _, err := service.SweepActionRuns(ctx); err != nil {
		logger.Warn("アクション実行の起動時回収に失敗しました", "error", err)
	}
	// 第3期: ゴミ箱の期限切れセッションを物理削除する（trash_retention_days が 0 なら何もしない）。
	// 物理削除が 1 件以上あったときだけ VACUUM する（決定事項 10）。失敗しても起動は継続する。
	if purged, err := service.SweepExpiredTrash(ctx); err != nil {
		logger.Warn("ゴミ箱の期限切れ掃除に失敗しました", "sessions", purged.Sessions, "error", err)
	}
	// 第2期: cwd ごとの保持件数の超過分を起動時に自動ゴミ箱行きする。失敗しても起動は継続する。
	if _, err := service.SweepSessionRetention(ctx); err != nil {
		logger.Warn("セッション保持の起動時掃除に失敗しました", "error", err)
	}
	// ターン終了時に追記キューを起動する（R-AGT-10）。
	runs.SetOnFinish(service.OnRunFinish())
	// セッション一覧の変化（作成・改名・削除）をトップページの横断 SSE へ相乗りさせる（通知のみ）。
	store.Sessions.SetOnCreated(func(info session.CreatedInfo) {
		if info.Ephemeral {
			return
		}
		runs.PublishSessionsChanged(runmgr.SessionsChanged{
			SessionID: info.SessionID, Kind: info.Kind, ParentID: info.ParentID,
			Change: runmgr.SessionsCreated,
		})
	})
	store.Sessions.SetOnChanged(func(info session.ChangedInfo) {
		if info.Ephemeral {
			return
		}
		runs.PublishSessionsChanged(runmgr.SessionsChanged{
			SessionID: info.SessionID, Kind: info.Kind, ParentID: info.ParentID,
			Change: info.Change,
		})
	})
	return app.New(cfg, logger, app.Options{
		Store:        store,
		Chat:         service,
		MCP:          mcpManager,
		FinalizeRuns: service.Finalize,
	})
}
