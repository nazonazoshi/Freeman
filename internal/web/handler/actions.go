package handler

import (
	"encoding/json"
	"html/template"
	"net/http"
	"time"

	"github.com/labstack/echo/v5"

	"freeman/internal/repository"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
)

// actionRunRequest は POST /sessions/:id/action-runs の本文。
type actionRunRequest struct {
	Action          string          `json:"action"`
	Params          json.RawMessage `json:"params"`
	ModelIndex      *int            `json:"model_index,omitempty"`
	ReasoningEffort string          `json:"reasoning_effort,omitempty"`
}

// actionRunResponse はアクション開始応答。
type actionRunResponse struct {
	RunID     string `json:"run_id"`
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id,omitempty"`
	Token     string `json:"token,omitempty"`
	Seq       int    `json:"seq,omitempty"`
}

// actionRunDTO は実行状態と結果の応答。
type actionRunDTO struct {
	ID               string        `json:"id"`
	Action           string        `json:"action"`
	Title            string        `json:"title"`
	Status           string        `json:"status"`
	SessionID        string        `json:"session_id"`
	TurnID           string        `json:"turn_id,omitempty"`
	ResultText       string        `json:"result_text,omitempty"`
	ResultHTML       template.HTML `json:"result_html,omitempty"`
	ErrorText        string        `json:"error_text,omitempty"`
	PromptTokens     int           `json:"prompt_tokens"`
	CompletionTokens int           `json:"completion_tokens"`
	CostUSD          *float64      `json:"cost_usd,omitempty"`
	CostKnown        bool          `json:"cost_known"`
	CreatedAt        time.Time     `json:"created_at"`
	EndedAt          *time.Time    `json:"ended_at,omitempty"`
}

// Actions は固定アクションの実行を扱う。
type Actions struct {
	service  *chat.Service
	markdown *markdown.Renderer
}

// NewActions は Actions ハンドラを生成する。
func NewActions(service *chat.Service, md *markdown.Renderer) *Actions {
	return &Actions{service: service, markdown: md}
}

// Create は POST /sessions/:id/action-runs を処理する。
func (h *Actions) Create(c *echo.Context) error {
	return h.create(c, c.Param("id"))
}

// CreateTop は POST /action-runs を処理する（TOP ページからの実行）。
func (h *Actions) CreateTop(c *echo.Context) error {
	return h.create(c, "")
}

func (h *Actions) create(c *echo.Context, parentID string) error {
	var body actionRunRequest
	if err := decodeBody(c, &body, h.service.Locale()); err != nil {
		return err
	}
	started, err := h.service.StartActionRun(c.Request().Context(), parentID, chat.ActionRequest{
		Action: body.Action, Params: body.Params,
		ModelIndex: body.ModelIndex, ReasoningEffort: body.ReasoningEffort,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, actionRunResponse{
		RunID: started.Run.ID, SessionID: started.SessionID, TurnID: started.TurnID,
		Token: started.Token, Seq: started.Seq,
	})
}

// Get は GET /sessions/:id/action-runs/:run_id を処理する。
func (h *Actions) Get(c *echo.Context) error {
	run, err := h.service.GetActionRun(c.Request().Context(), c.Param("id"), c.Param("run_id"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, actionRunDTOOf(run, h.markdown))
}

// GetTop は GET /action-runs/:run_id を処理する（TOP ページからの実行）。
func (h *Actions) GetTop(c *echo.Context) error {
	run, err := h.service.GetTopActionRun(c.Request().Context(), c.Param("run_id"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, actionRunDTOOf(run, h.markdown))
}

// actionRunDTOOf はリポジトリ型を画面用 DTO へ変換する。
func actionRunDTOOf(run *repository.ActionRun, md *markdown.Renderer) actionRunDTO {
	return actionRunDTO{
		ID: run.ID, Action: run.Action, Title: run.Title, Status: run.Status,
		SessionID: run.EphemeralSessionID, TurnID: run.TurnID,
		ResultText: run.ResultText, ResultHTML: md.Render(run.ResultText), ErrorText: run.ErrorText,
		PromptTokens: run.PromptTokens, CompletionTokens: run.CompletionTokens,
		CostUSD: run.CostUSD, CostKnown: run.CostKnown, CreatedAt: run.CreatedAt, EndedAt: run.EndedAt,
	}
}
