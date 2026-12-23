package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"
)

// Bearer 認証失敗時の文言（トークン自体は出さない）。
const (
	msgAPINotFound     = "API が無効です。"
	msgAPIUnauthorized = "認証に失敗しました。"
)

// APIAuth は非同期 HTTP API 用の Bearer 認証ミドルウェア。
//
// resolve は現在の有効トークンを返す関数で、発行・無効化の即時反映のため
// リクエストごとに呼ぶ。未設定（空）なら全て 404、設定済みでヘッダが
// 不一致・欠如なら 401 を返す。比較は SHA-256 ダイジェスト化してから
// 定数時間で行い、長さの違いを隠す。
func APIAuth(resolve func() string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			token := ""
			if resolve != nil {
				token = resolve()
			}
			if token == "" {
				return apiError(c, http.StatusNotFound, "not_found", msgAPINotFound)
			}
			provided := bearerToken(c.Request().Header.Get(echo.HeaderAuthorization))
			if provided == "" {
				return apiUnauthorized(c)
			}
			digest := sha256.Sum256([]byte(provided))
			expected := sha256.Sum256([]byte(token))
			if subtle.ConstantTimeCompare(digest[:], expected[:]) != 1 {
				return apiUnauthorized(c)
			}
			return next(c)
		}
	}
}

// bearerToken は Authorization ヘッダから Bearer トークンを取り出す。不一致形式なら空文字。
func bearerToken(header string) string {
	scheme, token, _ := strings.Cut(strings.TrimSpace(header), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// apiUnauthorized は 401 と WWW-Authenticate: Bearer を返す。
func apiUnauthorized(c *echo.Context) error {
	c.Response().Header().Set(echo.HeaderWWWAuthenticate, "Bearer")
	return apiError(c, http.StatusUnauthorized, "unauthorized", msgAPIUnauthorized)
}

// apiError は {error, code} 形式の JSON エラーを返す（既存 {error} 応答は壊さない）。
// APIAuth は APIJSON より先に応答するため、ここで Cache-Control: no-store を付ける。
func apiError(c *echo.Context, status int, code, message string) error {
	c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
	body, err := json.Marshal(struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}{Error: message, Code: code})
	if err != nil {
		return c.NoContent(status)
	}
	return c.JSONBlob(status, body)
}
