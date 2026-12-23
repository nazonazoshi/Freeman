package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/i18n"
	"freeman/internal/logx"
	"freeman/internal/run"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
	"freeman/internal/web/render"
)

// msgInternalError は内部エラー時に利用者へ返す文言。
const msgInternalError = "サーバ内部エラーが発生しました。"

// ErrorHandler はハンドラとミドルウェアのエラーを HTTP レスポンスへ変換する。
type ErrorHandler struct {
	logger *slog.Logger
	pages  pageRenderer
	locale LocaleFunc
}

// NewErrorHandler は ErrorHandler を生成する。
func NewErrorHandler(logger *slog.Logger, renderer *render.Renderer, md *markdown.Renderer) *ErrorHandler {
	return &ErrorHandler{logger: logx.Or(logger), pages: pageRenderer{renderer: renderer, markdown: md}}
}

// WithLocale は表示言語の解決子を注入する（既存呼び出しのシグネチャを保つ）。
func (h *ErrorHandler) WithLocale(locale LocaleFunc) *ErrorHandler {
	h.locale = locale
	h.pages.locale = locale
	return h
}

// localeValue は現在ロケールを返す。未設定なら ja。
func (h *ErrorHandler) localeValue() i18n.Locale {
	return resolveLocale(h.locale)
}

// resolveLocale は LocaleFunc から現在ロケールを解決する。nil・空は ja。
func resolveLocale(locale LocaleFunc) i18n.Locale {
	if locale != nil {
		if current := locale(); current != "" {
			return i18n.Normalize(string(current))
		}
	}
	return i18n.LocaleJA
}

// localeOf は省略可能なロケール引数から現在ロケールを返す。省略・空は ja。
func localeOf(locales ...i18n.Locale) i18n.Locale {
	if len(locales) > 0 && locales[0] != "" {
		return i18n.Normalize(string(locales[0]))
	}
	return i18n.LocaleJA
}

// localized は locale に応じた翻訳文を返す。キーが無ければ fallback を返す。
func localized(locale i18n.Locale, key, fallback string) string {
	if message := i18n.T(locale, key, nil); message != key {
		return message
	}
	return fallback
}

// apperrKey は翻訳キー付きの apperr.Error を作る。Message は段階移行のフォールバック。
func apperrKey(kind apperr.Kind, key, message string, err error) *apperr.Error {
	return apperrKeyArgs(kind, key, message, nil, err)
}

// apperrKeyArgs は補間引数付きの翻訳キー付き apperr.Error を作る。
func apperrKeyArgs(kind apperr.Kind, key, message string, args map[string]any, err error) *apperr.Error {
	appErr := apperr.New(kind, message, err)
	appErr.Key = key
	appErr.Args = args
	return appErr
}

// apperrValidationKey は翻訳キー付きの入力検証エラーを作る。
func apperrValidationKey(key, message string) error {
	return apperrKey(apperr.KindValidation, key, message, nil)
}

// apperrValidation は入力検証の失敗（422）を作る。
func apperrValidation(message string) error {
	return apperr.New(apperr.KindValidation, message, nil)
}

// Handle はエラーを JSON のエラーレスポンスへ変換する。
//
// apperr.Error は利用者向け文言をそのまま返し、echo.HTTPError と
// echo.HTTPStatusCoder はそれぞれのステータスを返す。それ以外は内部情報を隠して 500 にする。
func (h *ErrorHandler) Handle(c *echo.Context, err error) {
	if res, unwrapErr := echo.UnwrapResponse(c.Response()); unwrapErr == nil && res.Committed {
		h.logger.Error("レスポンス送信後のエラーです",
			"error", err, "method", c.Request().Method, "path", c.Request().URL.Path)
		return
	}

	status, message := errorStatus(err, h.localeValue())
	if status >= http.StatusInternalServerError {
		h.logger.Error("リクエストの処理に失敗しました",
			"error", err, "method", c.Request().Method, "path", c.Request().URL.Path)
	}

	// HEAD は本文を返さない。
	if c.Request().Method == http.MethodHead {
		if writeErr := c.NoContent(status); writeErr != nil {
			h.logger.Error("エラーレスポンスの送信に失敗しました", "error", writeErr)
		}
		return
	}

	// ブラウザからの画面遷移には HTML のエラーページを返す（JSON をそのまま見せない）。
	// API パスは HTML エラーページにしない（ブラウザ経由でも JSON）。
	if !isAPIPath(c.Request().URL.Path) && wantsHTML(c.Request()) && h.writeHTMLPage(c, status, message) {
		return
	}

	// API パスは Accept が text/html でも常に JSON を返す（§4.10）。
	if isAPIPath(c.Request().URL.Path) {
		h.writeJSON(c, status, message, apiErrCode(err, status, message))
		return
	}
	h.writeJSON(c, status, message, errorCode(status))
}

// errorStatus はエラーの種別からステータスコードと利用者向け文言を決める。
func errorStatus(err error, locale i18n.Locale) (int, string) {
	status := http.StatusInternalServerError
	message := ""

	// apperr.Error を先に調べ、次に echo.HTTPError、最後に echo のステータスコードを見る。
	if appErr, ok := errors.AsType[*apperr.Error](err); ok {
		status = appErr.Kind.Status()
		if appErr.Key != "" {
			message = i18n.T(locale, appErr.Key, appErr.Args)
			if message == appErr.Key {
				message = appErr.Message
			}
		} else {
			message = appErr.Message
		}
	} else if httpErr, ok := errors.AsType[*echo.HTTPError](err); ok {
		status = httpErr.Code
		message = httpErr.Message
	} else if code := echo.StatusCode(err); code != 0 {
		status = code
	}
	if message == "" {
		message = statusMessage(status, locale)
	}
	return status, message
}

// writeHTMLPage はブラウザからの画面遷移に HTML のエラーページを返す（JSON をそのまま見せない）。
// ページを送ったときは true を返す。
func (h *ErrorHandler) writeHTMLPage(c *echo.Context, status int, message string) bool {
	data := struct {
		Status  int
		Message string
	}{Status: status, Message: message}
	html, renderErr := h.pages.render(c, render.TemplateError, data)
	if renderErr != nil {
		return false
	}
	if writeErr := c.HTML(status, html); writeErr != nil {
		h.logger.Error("エラーページの送信に失敗しました", "error", writeErr)
	}
	return true
}

// isAPIPath はベースパス配下の /api/v1 配下かどうかを境界一致で判定する。
// "/api/v1foo" は API パスではない。
func isAPIPath(path string) bool {
	// ベースパス付き("/freeman/api/v1/...")にも対応するため、"/api/v1" の位置を探す。
	// パス境界: "/api/v1" の直後が終端か "/" のときだけ一致とみなす。
	before, rest, found := strings.Cut(path, "api/v1")
	if !found {
		return false
	}
	// "api/v1" の直前が "/" かパス先頭であること（例: "/xapi/v1" を弾く）。
	if before != "" && !strings.HasSuffix(before, "/") {
		return false
	}
	return rest == "" || strings.HasPrefix(rest, "/")
}

// apiErrCode は API 用の機械可読コードをエラー種別から決定的に導く（§4.10）。
// 汎用 {error} 応答への code 追加は後方互換。
func apiErrCode(err error, status int, message string) string {
	// 実行中ターンの有無で分岐する衝突は、文言ではなく種別と sentinel で判定する。
	if errors.Is(err, run.ErrSessionBusy) {
		return "session_busy"
	}
	if errors.Is(err, chat.ErrTurnNotRunning) {
		return "turn_not_running"
	}
	if idempotencyErr, ok := errors.AsType[*chat.IdempotencyError](err); ok {
		return idempotencyErr.Code()
	}
	if appErr, ok := errors.AsType[*apperr.Error](err); ok && appErr.Kind == apperr.KindConflict {
		return "session_busy"
	}
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "session_busy"
	case http.StatusUnprocessableEntity:
		return "validation"
	default:
		return errorCode(status)
	}
}

// errorCode はステータスに対応する機械可読コードを返す。対応が無ければ空文字。
func errorCode(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusNotFound:
		return "not_found"
	default:
		return ""
	}
}

// writeJSON は JSON のエラーレスポンスを返す。code が空でなければ機械可読コードも含める。
func (h *ErrorHandler) writeJSON(c *echo.Context, status int, message, code string) {
	body, marshalErr := json.Marshal(struct {
		Error string `json:"error"`
		Code  string `json:"code,omitempty"`
	}{Error: message, Code: code})
	if marshalErr != nil {
		h.logger.Error("エラーレスポンスの生成に失敗しました", "error", marshalErr)
		body, _ = json.Marshal(struct {
			Error string `json:"error"`
		}{Error: i18n.T(h.localeValue(), "error.internal", nil)})
	}
	if writeErr := c.JSONBlob(status, body); writeErr != nil {
		h.logger.Error("エラーレスポンスの送信に失敗しました", "error", writeErr)
	}
}

// wantsHTML はブラウザからの画面遷移かを返す。
// fetch は Accept: application/json を送るので、JSON が指定されていれば HTML を返さない。
func wantsHTML(r *http.Request) bool {
	accept := r.Header.Get("Accept")
	if accept == "" || strings.Contains(accept, "application/json") {
		return false
	}
	return strings.Contains(accept, "text/html")
}

// statusMessage はエラー本文に使う既定の文言を返す。
func statusMessage(status int, locale i18n.Locale) string {
	switch status {
	case http.StatusBadRequest:
		return i18n.T(locale, "status.bad_request", nil)
	case http.StatusForbidden:
		return i18n.T(locale, "status.forbidden", nil)
	case http.StatusNotFound:
		return i18n.T(locale, "status.not_found", nil)
	case http.StatusMethodNotAllowed:
		return i18n.T(locale, "status.method_not_allowed", nil)
	case http.StatusRequestEntityTooLarge:
		return i18n.T(locale, "status.request_entity_too_large", nil)
	case http.StatusTooManyRequests:
		return i18n.T(locale, "status.too_many_requests", nil)
	default:
		if status < http.StatusInternalServerError {
			return http.StatusText(status)
		}
		return i18n.T(locale, "error.internal", nil)
	}
}
