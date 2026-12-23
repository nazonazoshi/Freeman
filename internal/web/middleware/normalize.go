package middleware

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"
)

// Normalize はパスに大文字が含まれる場合、小文字化したパスへ 301 リダイレクトする。
// クエリ文字列はそのまま保持する。
// /assets 配下は大文字小文字を区別する静的ファイル（Svelte のチャンク等）なので対象外とする。
func Normalize(basePath string) echo.MiddlewareFunc {
	assetPrefix := strings.TrimSuffix(basePath, "/") + "/assets"
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			r := c.Request()
			p := r.URL.Path
			if p == assetPrefix || strings.HasPrefix(p, assetPrefix+"/") {
				return next(c)
			}
			lowerPath := strings.ToLower(p)
			if lowerPath == p {
				return next(c)
			}

			target := lowerPath
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			// 301 はブラウザに永続キャッシュされるため、ルート変更後に古いリダイレクトが
			// 残らないよう保存を禁止する。
			c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
			return c.Redirect(http.StatusMovedPermanently, target)
		}
	}
}
