package chat

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"freeman/internal/apperr"
)

// 追記プロンプトの上限と文言。
const (
	// maxSystemPromptAppendRunes はシステムプロンプトへ追記できる文字数。
	maxSystemPromptAppendRunes = 20000
	// msgSystemPromptAppendTooLong は追記が上限を超えたときの文言。
	msgSystemPromptAppendTooLong = "システムプロンプトへの追記は 20,000 文字以内にしてください。"
)

// SystemPromptAppend はシステムプロンプトへ追記する本文を返す（R-PRM-6）。
func (s *Service) SystemPromptAppend() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Agent.SystemPromptAppend
}

// SetSystemPromptAppend はシステムプロンプトへ追記する本文を保存する。
//
// 空文字で追記を削除する。セッション開始時に固定されるため、反映は新しく開始した
// セッションからになる（R-PRM-6 / R-CFG-2）。
func (s *Service) SetSystemPromptAppend(ctx context.Context, text string) error {
	// ブラウザの textarea は CRLF を送るので LF に揃える。
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxSystemPromptAppendRunes {
		return apperr.New(apperr.KindValidation, msgSystemPromptAppendTooLong, nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.cfg.Agent.SystemPromptAppend
	// DB 経路（config テーブル）を正とする。Repos が無いテストでは従来どおりファイルへ書く。
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetSystemPromptAppend(ctx, s.repos.Config, text); err != nil {
			s.cfg.Agent.SystemPromptAppend = previous
			return fmt.Errorf("システムプロンプトの追記を保存できませんでした: %w", err)
		}
	} else if err := func() error {
		s.cfg.Agent.SystemPromptAppend = text
		if err := s.cfg.Save(); err != nil {
			s.cfg.Agent.SystemPromptAppend = previous
			return err
		}
		return nil
	}(); err != nil {
		return fmt.Errorf("システムプロンプトの追記を保存できませんでした: %w", err)
	}
	s.logger.Info("システムプロンプトの追記を保存しました", "cleared", text == "")
	return nil
}
