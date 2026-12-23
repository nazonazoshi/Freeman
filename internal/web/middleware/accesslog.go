package middleware

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/logx"
)

// AccessLog はリクエストの結果を slog に 1 行で記録する。
// path は URL.Path のみとし、クエリ文字列は記録しない。
func AccessLog(logger *slog.Logger) echo.MiddlewareFunc {
	logger = logx.Or(logger)

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			start := time.Now()
			err := next(c)

			r := c.Request()
			attrs := []any{
				"request_id", RequestIDFrom(c),
				"ip", c.RealIP(),
				"method", r.Method,
				"path", r.URL.Path,
				"status", statusOf(c, err),
				"duration_ms", time.Since(start).Milliseconds(),
			}
			if err != nil {
				attrs = append(attrs, "error", err)
			}
			logger.Info("access", attrs...)
			return err
		}
	}
}

// statusOf は実際に返されるステータスコードを解決する。
// エラー時は中央のエラーハンドラが書き込む前なので、エラーから解決する。
func statusOf(c *echo.Context, err error) int {
	if err != nil {
		if code := echo.StatusCode(err); code != 0 {
			return code
		}
		return http.StatusInternalServerError
	}
	if res, unwrapErr := echo.UnwrapResponse(c.Response()); unwrapErr == nil && res.Status != 0 {
		return res.Status
	}
	return http.StatusOK
}
