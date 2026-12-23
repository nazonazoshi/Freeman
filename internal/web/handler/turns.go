package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/logx"
	"freeman/internal/run"
	"freeman/internal/web/chat"
	"freeman/internal/web/sse"

	"log/slog"
)

// turnRequestBodyLimit は POST /turns の本文上限。入力上限（20,000 文字）に余裕を足す。
const turnRequestBodyLimit = 1 << 20

// 利用者向けメッセージ。
const (
	// msgInvalidTurnBody はターン開始の本文が読めないときの文言。
	msgInvalidTurnBody = "リクエスト本文が不正です。"
)

// turnRequest は POST /sessions/:id/turns の本文。
// Attachments は事前に POST /sessions/:id/attachments で受け付けた添付 ID。
type turnRequest struct {
	Text        string   `json:"text"`
	Attachments []string `json:"attachments"`
	InjectID    string   `json:"inject_id,omitempty"`
}

// turnResponse は POST /sessions/:id/turns の応答。トークンは本文だけで返す（R-WEB-6）。
type turnResponse struct {
	TurnID string `json:"turn_id"`
	Token  string `json:"token"`
	Seq    int    `json:"seq"`
}

// Turns はターンの開始・購読・停止を扱う。
type Turns struct {
	service *chat.Service
	logger  *slog.Logger
}

// NewTurns は Turns ハンドラを生成する。
func NewTurns(service *chat.Service, logger *slog.Logger) *Turns {
	return &Turns{service: service, logger: logx.Or(logger)}
}

// Create はターンを開始し、購読用のターン ID と予約トークンを返す。
func (h *Turns) Create(c *echo.Context) error {
	var body turnRequest
	decoder := json.NewDecoder(io.LimitReader(c.Request().Body, turnRequestBodyLimit))
	if err := decoder.Decode(&body); err != nil {
		return apperrKey(apperr.KindValidation, "turns.error.invalid_body", msgInvalidTurnBody, err)
	}
	started, err := h.service.StartWithAttachments(
		c.Request().Context(), c.Param("id"), body.Text, body.Attachments)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, turnResponse{
		TurnID: started.Turn.ID,
		Token:  started.Token,
		Seq:    started.Turn.Seq,
	})
}

// Events は実行中のターンへ購読し、SSE でイベントを流す。
//
// 予約トークンはヘッダだけで受け取り、消費する（R-WEB-6）。切断は購読解除だけで、
// 生成には影響しない（R-WEB-7）。既に終了したターンには終端イベントを 1 つ返す。
func (h *Turns) Events(c *echo.Context) error {
	ctx := c.Request().Context()
	turnID := c.Param("id")
	token := c.Request().Header.Get(chat.TurnTokenHeader)

	sub, err := h.service.Subscribe(turnID, token)
	if err != nil {
		if errors.Is(err, chat.ErrTurnFinished) {
			event, terminalErr := h.service.Terminal(ctx, turnID)
			if terminalErr != nil {
				return terminalErr
			}
			return h.writeSingleEvent(c, event)
		}
		return err
	}
	defer sub.Cancel()

	writer := sse.NewWriter(c.Response())
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return nil
		}
		var writeErr error
		if event.Comment != "" {
			writeErr = writer.Comment(event.Comment)
		} else {
			writeErr = writer.Event(event.Name, event.Payload)
		}
		if writeErr != nil {
			// クライアントの切断は購読解除として扱い、生成は継続させる。
			h.logger.Debug("SSE の送信を終了しました", "turn_id", turnID, "error", writeErr)
			return nil
		}
	}
}

// writeSingleEvent は終了済みターンの終端イベントを 1 つだけ送る。
func (h *Turns) writeSingleEvent(c *echo.Context, event run.Event) error {
	writer := sse.NewWriter(c.Response())
	if err := writer.Event(event.Name, event.Payload); err != nil {
		h.logger.Debug("SSE の終端イベント送信に失敗しました", "error", err)
	}
	return nil
}

// Stop は実行中のターンを停止する。
func (h *Turns) Stop(c *echo.Context) error {
	if err := h.service.Stop(c.Request().Context(), c.Param("id")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// Inject は実行中のターンへ利用者メッセージを差し込む（R-AGT-9）。
//
// ターンを止めずに末尾へ積み、次のモデル呼び出しの直前で transcript へ追記する。
// 受け付けた本文は SSE の inject イベントでも配信する。
func (h *Turns) Inject(c *echo.Context) error {
	var body turnRequest
	decoder := json.NewDecoder(io.LimitReader(c.Request().Body, turnRequestBodyLimit))
	if err := decoder.Decode(&body); err != nil {
		return apperrKey(apperr.KindValidation, "turns.error.invalid_body", msgInvalidTurnBody, err)
	}
	if _, err := h.service.InjectWithID(c.Request().Context(), c.Param("id"), body.Text, body.Attachments, body.InjectID); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// Followup はメッセージを追記キューへ積む（R-AGT-10）。
//
// 実行中のターンがあれば終了時に即座に次のターンとして実行し、無ければその場で開始する。
// その場で開始できた場合は Create と同じ形（turn_id / token / seq）を返し、待ち行列へ
// 積んだ場合は 202 と followup_id を返す。開始は必ずキュー経由で行うため、実行枠が
// 埋まっている間に積んだ項目も、空いた時点で順に実行される。
func (h *Turns) Followup(c *echo.Context) error {
	var body turnRequest
	decoder := json.NewDecoder(io.LimitReader(c.Request().Body, turnRequestBodyLimit))
	if err := decoder.Decode(&body); err != nil {
		return apperrKey(apperr.KindValidation, "turns.error.invalid_body", msgInvalidTurnBody, err)
	}
	started, err := h.service.Followup(c.Request().Context(), c.Param("id"), body.Text, body.Attachments)
	if err != nil {
		return err
	}
	if started == nil {
		return c.JSON(http.StatusAccepted, followupResponse{Queued: true})
	}
	if started.Turn == nil {
		// 待ち行列へ積んだ（実行中のターンが終わるか、実行枠が空くと開始する）。
		return c.JSON(http.StatusAccepted, followupResponse{
			Queued:     true,
			FollowupID: started.FollowupID,
		})
	}
	return c.JSON(http.StatusOK, turnResponse{
		TurnID: started.Turn.ID,
		Token:  started.Token,
		Seq:    started.Turn.Seq,
	})
}

// CancelFollowup は追記キューから 1 件を取り消す（R-AGT-10）。
// DELETE /sessions/:id/followup/:followup_id 。
// 既に実行された項目・存在しない項目は 409。
func (h *Turns) CancelFollowup(c *echo.Context) error {
	if err := h.service.CancelFollowup(c.Request().Context(), c.Param("id"), c.Param("followup_id")); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

// followupResponse は追記キューへ積んだときの応答。
type followupResponse struct {
	Queued bool `json:"queued"`
	// FollowupID は積んだ 1 件の ID。
	FollowupID string `json:"followup_id,omitempty"`
}
