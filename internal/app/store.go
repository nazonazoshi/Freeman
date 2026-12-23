package app

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/logx"
	"freeman/internal/repository"
	"freeman/internal/session"
)

// subagentInterruptedByRestart は起動時に running の run を確定する理由（§4.3.5）。
// ターンの中断理由（session パッケージの interruptedByRestart）と同じ文面にする。
const subagentInterruptedByRestart = "サーバ再起動により中断されました"

// Store は起動時に開く永続化基盤。DB・リポジトリ・セッション管理を束ねる。
//
// 起動時にマイグレーションと running ターンの中断確定を行い、
// シャットダウン時に Close で DB を閉じる。
type Store struct {
	// DB は SQLite の接続プール。
	DB *sql.DB
	// Repos は DB に束縛したリポジトリ。
	Repos *repository.Repos
	// Sessions はセッション管理。
	Sessions *session.Manager

	closeOnce sync.Once
	closeErr  error
}

// OpenStore は SQLite を開き、マイグレーションを適用し、running ターンを中断として確定する。
// 外部ネットワークへはアクセスしない。
func OpenStore(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*Store, error) {
	logger = logx.Or(logger)
	if cfg == nil {
		return nil, fmt.Errorf("設定が nil です")
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		return nil, err
	}
	store := &Store{
		DB:    database,
		Repos: repository.New(database),
	}
	if err := db.Migrate(ctx, database); err != nil {
		return nil, closeError(err, store.Close())
	}
	// 画面から変更する利用者設定は config テーブルが正。初回は config.json から移行し、
	// 以降は DB の値を config.json の上に重ねて検証する（起動順序: ファイル→DB→重ね）。
	if _, err := cfg.SeedAppConfigFromConfig(ctx, store.Repos.Config); err != nil {
		return nil, closeError(fmt.Errorf("設定の初回移行に失敗しました: %w", err), store.Close())
	}
	if err := cfg.ApplyAppConfig(ctx, store.Repos.Config); err != nil {
		return nil, closeError(fmt.Errorf("DB の設定の読み込みに失敗しました: %w", err), store.Close())
	}
	if err := cfg.ValidateForUse(); err != nil {
		return nil, closeError(err, store.Close())
	}
	manager, err := session.NewManager(cfg, store.Repos, logger)
	if err != nil {
		return nil, closeError(err, store.Close())
	}
	store.Sessions = manager

	report, err := manager.RecoverRunning(ctx)
	if err != nil {
		return nil, closeError(fmt.Errorf("起動時の中断確定に失敗しました: %w", err), store.Close())
	}
	for _, warning := range report.Warnings {
		logger.Warn("起動時の中断確定で問題がありました", "detail", warning)
	}
	if report.Turns > 0 {
		logger.Info("前回の running ターンを中断として確定しました",
			"sessions", report.Sessions, "turns", report.Turns)
	}
	// 子ターンの確定に合わせ、running のまま残った run も中断にする（§4.3.5）。
	// 記録の失敗で起動は止めない（run は監査用で、ターンの復旧が主）。
	runs, err := store.Repos.SubagentRuns.InterruptRunning(ctx, subagentInterruptedByRestart, time.Now())
	if err != nil {
		logger.Warn("前回のサブエージェント実行を中断として確定できませんでした", "error", err)
	} else if runs > 0 {
		logger.Info("前回のサブエージェント実行を中断として確定しました", "runs", runs)
	}
	return store, nil
}

// closeError は元のエラーに DB のクローズ失敗を付記する。
//
// 付記の書式は従来と同じ 1 行の日本語に保つ。2 つの %w で元のエラーとクローズの
// エラーをどちらも包み、errors.Is / errors.As から両方辿れるようにする。
func closeError(cause, closeErr error) error {
	if closeErr == nil {
		return cause
	}
	return fmt.Errorf("%w（DB のクローズにも失敗しました: %w）", cause, closeErr)
}

// Close は DB を閉じる。複数回呼んでも同じ結果を返す。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		if s.DB != nil {
			s.closeErr = s.DB.Close()
		}
	})
	return s.closeErr
}
