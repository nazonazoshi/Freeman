package handler

import (
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v5"

	"freeman/internal/logx"
	"freeman/internal/web/chat"
	"freeman/internal/web/sse"
)

// Running は実行中ターン一覧の横断 SSE を扱う。
type Running struct {
	service *chat.Service
	logger  *slog.Logger
}

// NewRunning は Running ハンドラを生成する。
func NewRunning(service *chat.Service, logger *slog.Logger) *Running {
	return &Running{service: service, logger: logx.Or(logger)}
}

// Events は親マネージャの実行中ターンを購読し、SSE で流す。
// 正本はターンだが、用途は TOP のセッション行スピナー切替である。
// 接続直後に snapshot が届き、その後は started / finished / heartbeat が届く。
func (h *Running) Events(c *echo.Context) error {
	ctx := c.Request().Context()
	sub := h.service.SubscribeActiveTurns()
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

// Sessions は閲覧中のセッション以外で実行中のターン一覧を JSON で返す。
func (h *Running) Sessions(c *echo.Context) error {
	view, err := h.service.RunningSessions(c.Request().Context(), c.Param("id"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, view)
}

// SessionsEvents は実行中の別セッション一覧を SSE で流す。
// 接続直後に snapshot、その後は changed / heartbeat を送る。
func (h *Running) SessionsEvents(c *echo.Context) error {
	ctx := c.Request().Context()
	sub := h.service.SubscribeRunningSessions(ctx, c.Param("id"))
	defer sub.Cancel()

	writer := sse.NewWriter(c.Response())
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return nil
		}
		if err := writer.Event(event.Name, event.Payload); err != nil {
			h.logger.Debug("SSE の送信を終了しました", "error", err)
			return nil
		}
	}
}
