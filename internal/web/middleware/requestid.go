// Package middleware は Freeman の Web 共通ミドルウェアを提供する。
package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"

	"github.com/labstack/echo/v5"

	"freeman/internal/logx"
)

// requestIDBytes はリクエスト ID に使う乱数のバイト数（hex で 32 文字）。
const requestIDBytes = 16

// ctxKeyRequestID はリクエスト ID を Context に格納するキー。
const ctxKeyRequestID = "freeman.request_id"

// RequestID はリクエストごとに ID を生成し、Context とレスポンスヘッダへ設定する。
//
// クライアントが送る X-Request-Id は採用しない。ログの相関 ID を外部から
// 偽装されないようにするため、常にサーバー側で生成する。
func RequestID() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			id, err := newRequestID()
			if err != nil {
				return err
			}
			c.Set(ctxKeyRequestID, id)
			c.Response().Header().Set(echo.HeaderXRequestID, id)
			return next(c)
		}
	}
}

// RequestIDFrom はリクエスト ID を返す。未設定なら空文字。
func RequestIDFrom(c *echo.Context) string {
	if id, ok := c.Get(ctxKeyRequestID).(string); ok {
		return id
	}
	return ""
}

// Logger はリクエスト ID を付与した slog.Logger を返す。
func Logger(c *echo.Context) *slog.Logger {
	logger := logx.Or(nil)
	if id := RequestIDFrom(c); id != "" {
		return logger.With("request_id", id)
	}
	return logger
}

// newRequestID は暗号論的乱数を hex 化したリクエスト ID を返す。
func newRequestID() (string, error) {
	buf := make([]byte, requestIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("リクエスト ID の生成に失敗しました: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
