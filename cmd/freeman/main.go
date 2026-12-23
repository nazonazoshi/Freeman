// Command freeman は Freeman のローカル Web サーバを起動する。
//
// 起動フラグ（--addr / --port / --home / --help）は config.json の読み込み後に
// 上書きする（ファイルへは書き戻さない）。サブコマンドは受け付けない。
// 設定は $FREEMAN_HOME/config.json（既定 ~/.freeman/config.json）で行う。
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"freeman/internal/config"
	"freeman/internal/logx"
	"freeman/internal/skill"
)

// exitUsage はフラグが不正な起動時の終了コード。
const exitUsage = 2

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// run は Freeman を起動し、プロセスの終了コードを返す。
func run(args []string, stderr io.Writer) int {
	opts, help, err := parseArgs(args)
	if help {
		_, _ = fmt.Fprint(stderr, usage)
		return 0
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "エラー:", err)
		_, _ = fmt.Fprint(stderr, usage)
		return exitUsage
	}

	// 設定を読む前は log.dir が不明なため、stderr のみのロガーを使う。
	bootstrap, closeBootstrap, err := logx.NewLogger("", stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	loadOpts := config.LoadOptions{}
	if opts.homeSet {
		home, herr := opts.homeDir()
		if herr != nil {
			_, _ = fmt.Fprintln(stderr, herr)
			return 1
		}
		loadOpts.Home = home
	}
	cfg, err := config.LoadWithOptions(bootstrap, loadOpts)
	closeErr := closeBootstrap.Close()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if closeErr != nil {
		_, _ = fmt.Fprintln(stderr, closeErr)
		return 1
	}
	if err := applyOptions(cfg, opts); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	// 埋め込みスキルを home/skills へ展開する。freeman-* は常に上書き・整理し、
	// それ以外は既存ファイルを上書きしない。失敗しても起動は止めない。
	if err := skill.Deploy(cfg.Home); err != nil {
		_, _ = fmt.Fprintln(stderr, "スキルの展開に失敗しました:", err)
	}

	logger, closeLog, err := newLogger(cfg, stderr)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() {
		if err := closeLog.Close(); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
		}
	}()
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 起動時に DB を開き、マイグレーションと running ターンの中断確定を行う。
	// 外部ネットワークへはアクセスしない。
	store, err := newStore(ctx, cfg, logger)
	if err != nil {
		logger.Error("永続化基盤の準備に失敗しました", "error", err)
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() {
		if err := store.Close(); err != nil {
			logger.Warn("DB のクローズに失敗しました", "error", err)
		}
	}()

	// MCP はキャッシュだけを読み、接続は初回のツール呼び出しと /options の更新に限る。
	mcpManager, err := newMCP(cfg, logger, store)
	if err != nil {
		logger.Error("MCP の設定を読み込めませんでした", "error", err)
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	// SIGTERM / SIGINT の ctx キャンセル → server.Run の戻り → 接続の切断 → DB のクローズ、の順。
	defer mcpManager.Close()

	server, err := newServer(ctx, cfg, logger, store, mcpManager)
	if err != nil {
		logger.Error("サーバの構築に失敗しました", "error", err)
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	if err := server.Run(ctx); err != nil {
		logger.Error("サーバが異常終了しました", "error", err)
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
