package handler

import (
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"

	"freeman/internal/logx"
	"freeman/internal/web/chat"
	"freeman/internal/web/sse"
)

// Subagents は親セッションの子 run 一覧を扱う（第2期 §8.1）。
type Subagents struct {
	service *chat.Service
	logger  *slog.Logger
}

// NewSubagents は Subagents ハンドラを生成する。
func NewSubagents(service *chat.Service, logger *slog.Logger) *Subagents {
	return &Subagents{service: service, logger: logx.Or(logger)}
}

// List は GET /sessions/:id/subagents の JSON を返す。
// 停止ボタン用の POST /subagents/:run_id/stop は作らない（D2-9）。
func (h *Subagents) List(c *echo.Context) error {
	sessionID := c.Param("id")
	view, err := h.service.SubagentRuns(c.Request().Context(), sessionID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view)
}

// Events は親セッションの子 run 横断購読を SSE で流す（SSE 化計画書 §5.4）。
//
// 接続直後に snapshot が届き、その後は changed / heartbeat が届く。
// 親 ID の存在確認はしない（既存 List も空ビューを返す流儀）。
func (h *Subagents) Events(c *echo.Context) error {
	ctx := c.Request().Context()
	sub := h.service.SubscribeSubagentRuns(c.Param("id"))
	defer sub.Cancel()

	writer := sse.NewWriter(c.Response())
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return nil
		}
		if err := writer.Event(event.Name, event.Payload); err != nil {
			// クライアント切断は購読解除として扱う（生成には影響しない）。
			h.logger.Debug("SSE の送信を終了しました", "error", err)
			return nil
		}
	}
}
