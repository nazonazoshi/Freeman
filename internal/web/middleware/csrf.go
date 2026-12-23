package middleware

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/labstack/echo/v5"
)

// 既定値。
const (
	defaultCSRFCookieName = "csrf_token"
	defaultCSRFTokenBytes = 32
)

// msgInvalidCSRFToken は CSRF 検証失敗時のメッセージ。
const msgInvalidCSRFToken = "CSRFトークンが無効です。ページを再読み込みしてください。"

// ctxKeyCSRFToken はリクエストスコープの CSRF トークンを Context に格納するキー。
const ctxKeyCSRFToken = "freeman.csrf_token"

// CSRFConfig は CSRF ミドルウェアの設定。
type CSRFConfig struct {
	// CookieName はクッキー名。
	CookieName string
	// TokenBytes は生成する乱数のバイト数。
	TokenBytes int
	// TrustedProxies は X-Forwarded-Proto を信頼する送信元 IP。
	TrustedProxies []string
	// CookiePath はクッキーの Path 属性。空なら "/"。
	CookiePath string
	// BasePath はベースパス（正規化済み）。空ならルート直下。
	BasePath string
}

// CSRF は Double Submit Cookie 方式の CSRF 検証を提供する。
//
// GET / HEAD ではクッキー未発行時にトークンを発行し、それ以外のメソッドでは
// フォーム値 `_csrf_token` → ヘッダ `X-CSRF-Token` の順に取得してクッキー値と比較する。
// クエリ文字列のトークンは受け付けない。
func CSRF(cfg CSRFConfig) echo.MiddlewareFunc {
	if cfg.CookieName == "" {
		cfg.CookieName = defaultCSRFCookieName
	}
	if cfg.TokenBytes <= 0 {
		cfg.TokenBytes = defaultCSRFTokenBytes
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			// API（Bearer 認証）は CSRF 検証の対象外。パス境界を意識して除外する。
			if isAPIPath(cfg.BasePath, c.Request().URL.Path) {
				return next(c)
			}
			// ルーティングされていないリクエストは 404 / 405 のままにする。
			if !isRouted(c) {
				return next(c)
			}

			switch c.Request().Method {
			case http.MethodGet, http.MethodHead:
				if err := issueToken(c, cfg); err != nil {
					return err
				}
				return next(c)
			}

			if err := verifyToken(c, cfg); err != nil {
				return err
			}
			return next(c)
		}
	}
}

// isAPIPath はパスがベースパス配下の /api/v1 かどうかを返す。
// 完全一致 (/api/v1) または /api/v1/ で始まる場合のみが対象で、/api/v1foo は対象外。
func isAPIPath(basePath, path string) bool {
	if basePath != "" {
		if path != basePath && !strings.HasPrefix(path, basePath+"/") {
			return false
		}
		path = strings.TrimPrefix(path, basePath)
	}
	return path == "/api/v1" || strings.HasPrefix(path, "/api/v1/")
}

// Token はリクエストの CSRF トークンを返す。ミドルウェア未適用なら空文字。
func Token(c *echo.Context) string {
	if token, ok := c.Get(ctxKeyCSRFToken).(string); ok {
		return token
	}
	return ""
}

// isRouted はリクエストがルートに一致したかを返す。
func isRouted(c *echo.Context) bool {
	switch c.RouteInfo().Name {
	case echo.NotFoundRouteName, echo.MethodNotAllowedRouteName:
		return false
	}
	return true
}

// issueToken はクッキー未発行ならトークンを発行し、リクエストスコープへ保持する。
func issueToken(c *echo.Context, cfg CSRFConfig) error {
	if cookie, err := c.Cookie(cfg.CookieName); err == nil && cookie.Value != "" {
		c.Set(ctxKeyCSRFToken, cookie.Value)
		return nil
	}

	token, err := newToken(cfg.TokenBytes)
	if err != nil {
		return err
	}
	cookiePath := cfg.CookiePath
	if cookiePath == "" {
		cookiePath = "/"
	}
	cookie := &http.Cookie{
		Name:     cfg.CookieName,
		Value:    token,
		Path:     cookiePath,
		Secure:   isSecure(c.Request(), cfg.TrustedProxies),
		HttpOnly: false,
		SameSite: http.SameSiteStrictMode,
	}
	c.SetCookie(cookie)
	// 同一リクエスト内（テンプレートの csrf_token）から参照できるようにする。
	c.Request().AddCookie(cookie)
	c.Set(ctxKeyCSRFToken, token)
	return nil
}

// verifyToken はクッキー値とリクエスト値の一致を検証する。
func verifyToken(c *echo.Context, cfg CSRFConfig) error {
	cookie, err := c.Cookie(cfg.CookieName)
	if err != nil || cookie.Value == "" {
		return echo.NewHTTPError(http.StatusForbidden, msgInvalidCSRFToken)
	}

	// クエリ文字列の同名パラメータは受け付けず、フォーム本文とヘッダのみを参照する。
	token := c.Request().PostFormValue("_csrf_token")
	if token == "" {
		token = c.Request().Header.Get("X-CSRF-Token")
	}
	if token == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(token)) != 1 {
		return echo.NewHTTPError(http.StatusForbidden, msgInvalidCSRFToken)
	}
	// POST 応答で描画する断片（OOB で差し替えるフォーム）も同じトークンを埋め込めるよう、
	// 検証済みの値をリクエストスコープへ保持する。
	c.Set(ctxKeyCSRFToken, cookie.Value)
	return nil
}

// newToken は暗号論的乱数を hex 化した文字列を返す。
func newToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("CSRFトークンの生成に失敗しました: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// isSecure は HTTPS 接続かを判定する。
// TLS でない場合でも、信頼できるプロキシからの X-Forwarded-Proto: https のみ信頼する。
func isSecure(r *http.Request, trustedProxies []string) bool {
	if r.TLS != nil {
		return true
	}
	if !isTrustedProxy(r.RemoteAddr, trustedProxies) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// isTrustedProxy は送信元 IP が trustedProxies に含まれるかを返す。
func isTrustedProxy(remoteAddr string, trustedProxies []string) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	return slices.Contains(trustedProxies, host)
}
