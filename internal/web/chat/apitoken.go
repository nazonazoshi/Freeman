package chat

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"freeman/internal/apperr"
	"freeman/internal/config"
)

// msgAPITokenTooShort はトークンが短いときの文言。
const msgAPITokenTooShort = "API トークンは 32 文字以上で指定してください。"

// msgAPITokenAlreadyConfigured は発行済みトークンへの再発行を拒む文言。
const msgAPITokenAlreadyConfigured = "API トークンは発行済みです。再発行する場合は先に無効化してください。"

// msgAPITokenFromEnv は環境変数優先時の発行・無効化を拒む文言。
const msgAPITokenFromEnv = "環境変数 FREEMAN_API_TOKEN が設定されているため、画面では発行・無効化できません。環境変数を外して再起動してください。"

// effectiveAPIToken は起動解決値（環境変数優先）を優先し、未指定なら設定値を返す。
func effectiveAPIToken(resolved, configured string) string {
	if strings.TrimSpace(resolved) != "" {
		return strings.TrimSpace(resolved)
	}
	return strings.TrimSpace(configured)
}

// APIToken は現在の有効な API トークンを返す。空なら API は無効（404）。
func (s *Service) APIToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.apiToken)
}

// APITokenConfigured は API トークンが設定済みかを返す（平文は返さない）。
// 起動解決で環境変数が優先された場合も設定済みとみなす。
func (s *Service) APITokenConfigured() bool {
	return s.apiTokenFromEnv || s.APIToken() != ""
}

// APITokenFromEnv は起動解決で環境変数 FREEMAN_API_TOKEN が優先されたかを返す。
func (s *Service) APITokenFromEnv() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.apiTokenFromEnv
}

// IssueAPIToken は 32 バイト乱数の hex（64 文字）を生成して暗号化保存し、平文を一度だけ返す。
//
// 反映は即時である（認証ミドルウェアが毎リクエスト現在の有効トークンを引くため）。
// 発行済みの間は再発行できず（先に無効化が必要）、環境変数由来の間は発行できない。
func (s *Service) IssueAPIToken(ctx context.Context) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("API トークンの生成に失敗しました: %w", err)
	}
	token := hex.EncodeToString(buf)
	if err := s.SetAPIToken(ctx, token); err != nil {
		return "", err
	}
	return token, nil
}

// SetAPIToken は API トークンを検証して暗号化保存する。空文字は無効化する。
func (s *Service) SetAPIToken(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token != "" && utf8.RuneCountInString(token) < config.MinAPITokenLength {
		return apperr.New(apperr.KindValidation, msgAPITokenTooShort, nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// 環境変数由来の間は画面から発行・無効化できない（有効値は環境変数のまま）。
	if s.apiTokenFromEnv {
		return apperr.New(apperr.KindForbidden, msgAPITokenFromEnv, nil)
	}
	// 発行済みの間は再発行できない。先に無効化してから発行する。
	if token != "" && strings.TrimSpace(s.apiToken) != "" {
		return apperr.New(apperr.KindConflict, msgAPITokenAlreadyConfigured, nil)
	}
	previous := s.cfg.Server.APIToken
	previousEffective := s.apiToken
	restore := func() {
		s.cfg.Server.APIToken = previous
		s.apiToken = previousEffective
	}
	if s.repos != nil && s.repos.Config != nil {
		if err := s.cfg.SetAPIToken(ctx, s.repos.Config, token); err != nil {
			restore()
			return fmt.Errorf("API トークンの保存に失敗しました: %w", err)
		}
	} else if err := func() error {
		s.cfg.Server.APIToken = token
		if err := s.cfg.Save(); err != nil {
			restore()
			return err
		}
		return nil
	}(); err != nil {
		restore()
		return fmt.Errorf("API トークンの保存に失敗しました: %w", err)
	}
	// 認証ミドルウェアは毎リクエスト有効トークンを引くため、ここで即時反映される。
	// 環境変数由来の場合は上で拒否済みなので、到達しない。
	s.apiToken = token
	s.logger.Info("API トークンを保存しました", "cleared", token == "")
	return nil
}
