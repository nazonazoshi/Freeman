package chat

import (
	"context"
	"fmt"

	"freeman/internal/apperr"
	"freeman/internal/config"
)

// AgentMaxDurationMin は親エージェントの実行時間上限（分）を返す。0 は無制限。
func (s *Service) AgentMaxDurationMin() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Agent.MaxDurationMin
}

// SetAgentMaxDurationMin は親エージェントの実行時間上限（分）を検証して保存する。
//
// 稼働中のターンも含め、次の prepareIteration() 境界から新しい値が即座に反映される。
func (s *Service) SetAgentMaxDurationMin(ctx context.Context, minutes int) error {
	if minutes < 0 || minutes > config.MaxDurationMinLimit {
		return apperr.New(apperr.KindValidation, fmt.Sprintf("実行時間上限は 0〜%d の整数（分）で指定してください。", config.MaxDurationMinLimit), nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.cfg.Agent.MaxDurationMin
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetAgentMaxDurationMin(ctx, s.repos.Config, minutes); err != nil {
			s.cfg.Agent.MaxDurationMin = previous
			return fmt.Errorf("エージェントの実行時間上限を保存できませんでした: %w", err)
		}
	} else {
		s.cfg.Agent.MaxDurationMin = minutes
		if err := s.cfg.Save(); err != nil {
			s.cfg.Agent.MaxDurationMin = previous
			return fmt.Errorf("エージェントの実行時間上限を保存できませんでした: %w", err)
		}
	}
	s.logger.Info("エージェントの実行時間上限を保存しました", "max_duration_m", minutes)
	return nil
}
