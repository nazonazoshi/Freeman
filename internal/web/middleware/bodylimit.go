package middleware

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"
)

// BodyLimitConfig はリクエスト本文の上限設定。
type BodyLimitConfig struct {
	// MaxBytes は受け付ける本文の最大バイト数。
	MaxBytes int64
	// PathSuffixes は対象パスの接尾辞（例: "/attachments"）。空なら全リクエストが対象。
	PathSuffixes []string
}

// BodyLimit は対象リクエストの本文を MaxBytes で打ち切る。
//
// CSRF ミドルウェアはフォーム値を読むために本文を解析するため、上限はそれより外側
// （e.Pre）で適用する必要がある。超過時は後続の読み取りが *http.MaxBytesError を返し、
// ハンドラが 422 の日本語メッセージへ変換する。
func BodyLimit(cfg BodyLimitConfig) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			if cfg.MaxBytes > 0 && matchesPathSuffix(c.Request().URL.Path, cfg.PathSuffixes) {
				c.Request().Body = http.MaxBytesReader(
					c.Response(), c.Request().Body, cfg.MaxBytes)
			}
			return next(c)
		}
	}
}

// matchesPathSuffix は path がいずれかの接尾辞で終わるかを返す。
func matchesPathSuffix(path string, suffixes []string) bool {
	if len(suffixes) == 0 {
		return true
	}
	for _, suffix := range suffixes {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}
