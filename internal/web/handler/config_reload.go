package handler

import (
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/web/middleware"
	"freeman/internal/web/render"
)

// 設定の再読み込みの通知・警告文言。
const (
	noticeConfigReloaded = "config.json を再読み込みしました。新しいセッションから新しい設定で実行します。"
	// msgConfigReloadBusy は実行中のターンがあるときの文言。
	msgConfigReloadBusy = "ターンを実行中は config.json の再読み込みを行えません。実行中のターンが終わるか停止してから再試行してください。"
	// msgConfigReloadBlocked は実行中のターンがあるときにボタンを無効化する説明。
	msgConfigReloadBlocked = "ターンを実行中のため実行できません。実行中のターンが終わるか停止してから再試行してください。"
	// msgConfigReloadFailed は再読み込みに失敗したときの文言。
	msgConfigReloadFailed = "config.json を再読み込みできませんでした。内容を確認して再試行してください。"

	keyNoticeConfigReloaded = "options.config.notice_reloaded"
	keyConfigReloadBusy     = "options.config.reload_busy"
	keyConfigReloadBlocked  = "options.config.reload_blocked"
	keyConfigReloadFailed   = "options.config.reload_failed"
)

// optionsConfigView は設定の再読み込みの画面の描画内容。
type optionsConfigView struct {
	// Changed はディスクの内容が読み込み済みから変わっているかを表す。
	Changed bool
	// Blocked は実行中のターンがあり実行できないことを表す。
	Blocked string
	// Notice は再読み込み成功の文言。
	Notice string
	// Error は再読み込み時の失敗理由。
	Error string
}

// optionsConfigResponse は POST /options/config の成功応答。
type optionsConfigResponse struct {
	Changed bool   `json:"changed"`
	Blocked string `json:"blocked"`
	Notice  string `json:"notice"`
}

// Config は設定の再読み込みの画面を描画する（GET /options/config）。
func (h *Options) Config(c *echo.Context) error {
	view := optionsConfigView{
		Changed: h.service.ConfigChanged(),
	}
	if isJSONRequest(c) {
		if view.Notice == "" && h.service.ActiveRuns() > 0 {
			view.Blocked = h.localized(keyConfigReloadBlocked, msgConfigReloadBlocked)
		}
		return c.JSON(http.StatusOK, newOptionsConfigDTO(view, h.pages.rendererBasePath(), middleware.Token(c), h.pages.localeValue()))
	}
	return h.renderConfig(c, view, http.StatusOK)
}

// ReloadConfig は config.json を読み直してメモリ上の設定を差し替える（POST /options/config）。
//
// 実行中のターンが 1 つでもあれば 409 で断る。
func (h *Options) ReloadConfig(c *echo.Context) error {
	if err := h.service.ReloadConfig(c.Request().Context()); err != nil {
		if appErr, ok := errors.AsType[*apperr.Error](err); ok && appErr.Kind == apperr.KindConflict {
			return apperrKey(apperr.KindConflict, keyConfigReloadBusy, msgConfigReloadBusy, err)
		}
		return echo.NewHTTPError(http.StatusInternalServerError, h.localized(keyConfigReloadFailed, msgConfigReloadFailed))
	}
	blocked := ""
	if h.service.ActiveRuns() > 0 {
		blocked = h.localized(keyConfigReloadBlocked, msgConfigReloadBlocked)
	}
	return c.JSON(http.StatusOK, optionsConfigResponse{
		Changed: h.service.ConfigChanged(),
		Blocked: blocked,
		Notice:  h.localized(keyNoticeConfigReloaded, noticeConfigReloaded),
	})
}

// optionsLocaleRequest は POST /options/config/locale の本文。
type optionsLocaleRequest struct {
	Locale string `json:"locale"`
}

// SaveLocale は表示言語を保存する（POST /options/config/locale）。
// 画面は成功後に再読み込みし、テンプレートと Svelte を新しい言語で描画し直す。
func (h *Options) SaveLocale(c *echo.Context) error {
	var req optionsLocaleRequest
	if err := decodeOptionsBody(c, &req, h.pages.localeValue()); err != nil {
		return err
	}
	if err := h.service.SetLocale(c.Request().Context(), req.Locale); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]string{"locale": string(h.service.Locale())})
}

// renderConfig は設定の再読み込みの画面を描画する。
// 画面本体は Svelte アイランド（ConfigOptions.svelte）で描く。
func (h *Options) renderConfig(c *echo.Context, view optionsConfigView, status int) error {
	if view.Notice == "" && view.Error == "" && view.Blocked == "" && h.service.ActiveRuns() > 0 {
		view.Blocked = h.localized(keyConfigReloadBlocked, msgConfigReloadBlocked)
	}
	dto := newOptionsConfigDTO(view, h.pages.rendererBasePath(), middleware.Token(c), h.pages.localeValue())
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsConfig, optionsConfigPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(status, html)
}
