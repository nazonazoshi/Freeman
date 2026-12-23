// Package handler は Freeman の HTTP ハンドラとエラー変換を提供する。
package handler

import (
	"net/http"

	"github.com/labstack/echo/v5"
)

// Health はサーバ生存確認に応答する。
func Health(c *echo.Context) error {
	return c.JSONBlob(http.StatusOK, []byte(`{"status":"ok"}`))
}
