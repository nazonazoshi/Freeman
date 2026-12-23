package handler

import (
	"github.com/labstack/echo/v5"

	"freeman/internal/i18n"
)

const msgInvalidOptionsBody = "リクエスト本文の JSON が不正です。"

// decodeOptionsBody はオプション画面 API の JSON 本文を 1MiB 上限で読む。
// 空本文は許容し、超過は 413、不正 JSON は 422 を返す。
func decodeOptionsBody(c *echo.Context, v any, locales ...i18n.Locale) error {
	return decodeJSONBody(c, v, "options.error.invalid_json_body", msgInvalidOptionsBody, localeOf(locales...))
}
