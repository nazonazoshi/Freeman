package middleware

import (
	"net"
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"
)

// msgInvalidHost は Host 検証失敗時のメッセージ。
const msgInvalidHost = "ホストヘッダが不正です。"

// AllowedHosts は Host ヘッダを検証する。
// allowedHosts が空の場合は全許可。比較は大文字小文字を区別せず、ポートは無視する。
func AllowedHosts(allowedHosts []string) echo.MiddlewareFunc {
	allowed := make(map[string]struct{}, len(allowedHosts))
	for _, host := range allowedHosts {
		if host = strings.ToLower(strings.TrimSpace(host)); host != "" {
			allowed[host] = struct{}{}
		}
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if len(allowed) == 0 {
				return next(c)
			}
			if _, ok := allowed[strings.ToLower(stripPort(c.Request().Host))]; !ok {
				return echo.NewHTTPError(http.StatusBadRequest, msgInvalidHost)
			}
			return next(c)
		}
	}
}

// stripPort は Host からポート番号を除去する。IPv6 の角括弧にも対応する。
func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	// ポートを含まない Host（例: example.com）はそのまま返す。
	return strings.Trim(host, "[]")
}
