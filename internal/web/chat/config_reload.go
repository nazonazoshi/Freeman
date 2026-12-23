package chat

import (
	"context"
	"fmt"

	"freeman/internal/apperr"
	"freeman/internal/config"
)

// msgConfigReloadBusy は実行中のターンがあるときに再読み込みを断る文言。
const msgConfigReloadBusy = "ターンを実行中は config.json の再読み込みを行えません。実行中のターンが終わるか停止してから再試行してください。"

// ConfigChanged はディスクの config.json が読み込み済みの内容から変わっているかを返す。
//
// MCPSettings の「config.json が変更されています」と同じ判定（§12.14）で、
// 再読み込みの画面で現在の状態を表示するために使う。
func (s *Service) ConfigChanged() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.configSHA256 == "" {
		return false
	}
	return configFileSHA256(configPath(s.cfg)) != s.configSHA256
}

// ReloadConfig は config.json を読み直し、メモリ上の設定を差し替える。
//
// 差し替えは共有している *config.Config の中身で行うため、chat.Service と
// session.Manager の両方が新しい設定を見る。既存セッションは DB の
// config_snapshot を優先するので影響を受けず、反映は新しいセッションからになる
// （R-CFG-2）。MCP のツール一覧は差し替えない（「最新の状態に更新」で反映する）。
//
// 起動時に生成箇所が固定される項目（server 節・db.path・log.dir・
// subagent.max_concurrent/max_tasks/task_max_chars・mcp.cache_file）は
// 起動時の値を保ち、再読み込みしても変わらない。
// 実行中のターンがあるときは競合を避けるため断る。
func (s *Service) ReloadConfig(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs.ActiveCount() > 0 {
		return apperr.New(apperr.KindConflict, msgConfigReloadBusy, nil)
	}
	fresh, err := config.ReloadWithOptions(s.logger, config.LoadOptions{Home: s.cfg.Home})
	if err != nil {
		s.logger.Warn("config.json を再読み込みできませんでした", "error", err)
		return fmt.Errorf("config.json を読み直せませんでした: %w", err)
	}
	// 画面から変更する利用者設定は config テーブルが正なので、読み直したファイル設定の上に
	// DB の値を重ね直す（ファイル側の古い値で DB の値を潰さない）。
	if s.repos != nil && s.repos.Config != nil {
		if err := fresh.ApplyAppConfig(ctx, s.repos.Config); err != nil {
			s.logger.Warn("config テーブルの再読み込みに失敗しました", "error", err)
			return fmt.Errorf("DB の設定の再読み込みに失敗しました: %w", err)
		}
	}
	if err := fresh.ValidateForUse(); err != nil {
		s.logger.Warn("config.json を再読み込みできませんでした", "error", err)
		return fmt.Errorf("config.json を読み直せませんでした: %w", err)
	}
	// 起動時に固定される項目は起動時の値を保つ。
	fresh.Server = s.cfg.Server
	fresh.DB = s.cfg.DB
	fresh.Log = s.cfg.Log
	fresh.Subagent.MaxConcurrent = s.cfg.Subagent.MaxConcurrent
	fresh.Subagent.MaxTasks = s.cfg.Subagent.MaxTasks
	fresh.Subagent.TaskMaxChars = s.cfg.Subagent.TaskMaxChars
	fresh.MCP.CacheFile = s.cfg.MCP.CacheFile
	*s.cfg = *fresh
	s.configSHA256 = configFileSHA256(configPath(s.cfg))
	s.logger.Info("config.json を再読み込みしました。新しいセッションから新しい設定で実行します")
	return nil
}
