package middleware

import (
	"strings"

	"github.com/labstack/echo/v5"
)

// APIJSON は API の JSON 応答へ Cache-Control: no-store を付けるグループ用ミドルウェア。
// SSE（text/event-stream）には付けない。
func APIJSON() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			res, err := echo.UnwrapResponse(c.Response())
			if err == nil && res != nil {
				res.Before(func() {
					ct := c.Response().Header().Get(echo.HeaderContentType)
					if strings.HasPrefix(ct, "application/json") && c.Response().Header().Get(echo.HeaderCacheControl) == "" {
						c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
					}
				})
			}
			// 未登録パスやメソッド不一致はグループのミドルウェアを通らず
			// Echo のデフォルト 404 へ落ちる。その場合も API の JSON エラーとして
			// no-store を付け、{error, code} 形式で返す（§4.10）。
			if err := next(c); err != nil {
				if strings.HasPrefix(ctOf(c), "application/json") {
					return err
				}
				if !errResCommitted(c) {
					setAPIJSONNoStore(c)
				}
				return err
			}
			return nil
		}
	}
}

// ctOf は現在の Content-Type を返す（未設定なら空）。
func ctOf(c *echo.Context) string { return c.Response().Header().Get(echo.HeaderContentType) }

// errResCommitted はレスポンスが送信済みかどうかを返す。
func errResCommitted(c *echo.Context) bool {
	res, err := echo.UnwrapResponse(c.Response())
	return err == nil && res != nil && res.Committed
}

// setAPIJSONNoStore は JSON 応答前提で no-store ヘッダを立てる。
func setAPIJSONNoStore(c *echo.Context) {
	if c.Response().Header().Get(echo.HeaderCacheControl) == "" {
		c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
	}
}
