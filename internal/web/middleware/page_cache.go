package middleware

import (
	"strings"

	"github.com/labstack/echo/v5"
)

// NoStore は text/html レスポンスへ Cache-Control: no-store を付け、
// HTTP キャッシュへの保存を防ぐ。
//
// Chrome 116 以降は no-store のページも bfcache に保存されるため、これだけでは
// 古い DOM のまま復元されるのを防げない。復元時は web/assets/bfcache-reload.js が
// location.reload() する（SSE を張るページは pagehide で購読を閉じる）。
func NoStore(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		res, err := echo.UnwrapResponse(c.Response())
		if err == nil && res != nil {
			res.Before(func() {
				ct := c.Response().Header().Get(echo.HeaderContentType)
				if strings.HasPrefix(ct, "text/html") {
					c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
				}
			})
		}
		return next(c)
	}
}
