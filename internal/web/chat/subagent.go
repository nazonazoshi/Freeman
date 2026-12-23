package chat

import (
	"context"
	"fmt"

	"freeman/internal/apperr"
	"freeman/internal/config"
)

// SubagentPresets は config.json の subagent.presets を返す（R-SUB-22a）。
//
// 画面は GET のたびに現在値を読む。呼び出し側が書き換えても設定へ影響しないよう
// 複製を返す。
func (s *Service) SubagentPresets() []config.SubagentPreset {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePresets(s.cfg.Subagent.Presets)
}

// SetSubagentPresets はプリセット一覧を検証して config.json へ保存する。
//
// 検証は config.ValidateSubagentPresets（config.Load と同じ規則）を使い、画面と
// 設定読み込みで規則を二重実装しない。既存セッションのスナップショットへも反映し、
// 次のターン（tool_search / tool_invoke の時点）から新しい一覧が見える（R-SUB-22）。
// provider の存在とモデルの有効性は画面側で検証する。
func (s *Service) SetSubagentPresets(ctx context.Context, presets []config.SubagentPreset) error {
	if err := config.ValidateSubagentPresets(presets); err != nil {
		return apperr.New(apperr.KindValidation, err.Error(), err)
	}

	s.mu.Lock()
	previous := s.cfg.Subagent.Presets
	cloned := clonePresets(presets)
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetSubagentPresets(ctx, s.repos.Config, cloned); err != nil {
			s.cfg.Subagent.Presets = previous
			s.mu.Unlock()
			return fmt.Errorf("サブエージェントのプリセットを保存できませんでした: %w", err)
		}
	} else {
		s.cfg.Subagent.Presets = cloned
		if err := s.cfg.Save(); err != nil {
			s.cfg.Subagent.Presets = previous
			s.mu.Unlock()
			return fmt.Errorf("サブエージェントのプリセットを保存できませんでした: %w", err)
		}
	}
	s.mu.Unlock()
	// 既存セッションのスナップショット更新はセッション数に比例するため、s.mu を外して行う
	// （ターン開始の sessionConfig が RLock を取るため、ロック保持を短くする）。
	if s.sessions != nil {
		if err := s.sessions.RefreshSubagentPresets(ctx, cloned); err != nil {
			s.logger.Warn("既存セッションへサブエージェントのプリセットを反映できませんでした",
				"error", err)
		}
	}
	s.logger.Info("サブエージェントのプリセットを保存しました", "presets", len(presets))
	return nil
}

// SubagentMaxDurationMin はサブエージェントの実行時間上限（分）を返す。0 は無制限。
func (s *Service) SubagentMaxDurationMin() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Subagent.MaxDurationMin
}

// SetSubagentMaxDurationMin はサブエージェントの実行時間上限（分）を検証して保存する。
//
// 稼働中のサブエージェントも含め、次の prepareIteration() 境界から新しい値が即座に反映される。
func (s *Service) SetSubagentMaxDurationMin(ctx context.Context, minutes int) error {
	if minutes < 0 || minutes > config.MaxDurationMinLimit {
		return apperr.New(apperr.KindValidation, fmt.Sprintf("実行時間上限は 0〜%d の整数（分）で指定してください。", config.MaxDurationMinLimit), nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.cfg.Subagent.MaxDurationMin
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetSubagentMaxDurationMin(ctx, s.repos.Config, minutes); err != nil {
			s.cfg.Subagent.MaxDurationMin = previous
			return fmt.Errorf("サブエージェントの実行時間上限を保存できませんでした: %w", err)
		}
	} else {
		s.cfg.Subagent.MaxDurationMin = minutes
		if err := s.cfg.Save(); err != nil {
			s.cfg.Subagent.MaxDurationMin = previous
			return fmt.Errorf("サブエージェントの実行時間上限を保存できませんでした: %w", err)
		}
	}
	s.logger.Info("サブエージェントの実行時間上限を保存しました", "max_duration_m", minutes)
	return nil
}

// clonePresets はプリセット一覧を複製する。
func clonePresets(presets []config.SubagentPreset) []config.SubagentPreset {
	cloned := make([]config.SubagentPreset, len(presets))
	copy(cloned, presets)
	return cloned
}
