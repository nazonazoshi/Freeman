package chat

import (
	"context"
	"fmt"
	"strings"

	"freeman/internal/apperr"
	"freeman/internal/i18n"
)

// Locale は現在の表示言語を返す。未設定なら ja。
func (s *Service) Locale() i18n.Locale {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg == nil {
		return i18n.LocaleJA
	}
	return i18n.Normalize(s.cfg.UI.Locale)
}

// untitledTitle はタイトル未設定のセッションに表示する文言を返す。
func (s *Service) untitledTitle() string {
	return i18n.T(s.Locale(), "session.untitled", nil)
}

// untitledSubagentName は名前の候補が無いサブエージェントに表示する文言を返す。
func (s *Service) untitledSubagentName() string {
	return i18n.T(s.Locale(), "chat.subagents.untitled", nil)
}

// currentModelLabel は使用対象外の現在モデルに付ける表示名を返す。
func (s *Service) currentModelLabel() string {
	return i18n.T(s.Locale(), "session.current_model", nil)
}

// apperrKey は翻訳キー付きの apperr.Error を作る。Message は段階移行のフォールバック。
func apperrKey(kind apperr.Kind, key, message string, err error) *apperr.Error {
	return apperrKeyArgs(kind, key, message, nil, err)
}

// apperrKeyArgs は補間引数付きの翻訳キー付き apperr.Error を作る。
func apperrKeyArgs(kind apperr.Kind, key, message string, args map[string]any, err error) *apperr.Error {
	appErr := apperr.New(kind, message, err)
	appErr.Key = key
	appErr.Args = args
	return appErr
}

// SetLocale は表示言語を保存する。
//
// 許容値は ja / en のみ。既存セッションの実行設定スナップショットには影響しないため、
// 実行中ターンがあってもブロックせず s.mu で排他する。
func (s *Service) SetLocale(ctx context.Context, locale string) error {
	locale = strings.TrimSpace(locale)
	if !i18n.Valid(locale) {
		err := apperr.New(apperr.KindValidation, "表示言語の指定が不正です。", nil)
		err.Key = "options.config.language.invalid"
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.cfg.UI.Locale
	// DB 経路（config テーブル）を正とする。Repos が無いテストではファイルへ書く。
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetLocale(ctx, s.repos.Config, locale); err != nil {
			s.cfg.UI.Locale = previous
			return fmt.Errorf("表示言語を保存できませんでした: %w", err)
		}
	} else if err := func() error {
		s.cfg.UI.Locale = locale
		if err := s.cfg.Save(); err != nil {
			s.cfg.UI.Locale = previous
			return err
		}
		return nil
	}(); err != nil {
		return fmt.Errorf("表示言語を保存できませんでした: %w", err)
	}
	s.logger.Info("表示言語を保存しました", "locale", locale)
	return nil
}
