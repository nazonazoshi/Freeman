package handler

import (
	"html/template"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v5"

	"freeman/internal/basepath"
	"freeman/internal/i18n"
	"freeman/internal/repository"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
	"freeman/internal/web/middleware"
	"freeman/internal/web/render"
)

// 利用者向けメッセージ。
const (
	// msgCWDRequired は作業ディレクトリ未指定のときの文言。
	msgCWDRequired = "作業ディレクトリを指定してください。"
)

// LocaleFunc は現在の表示言語を返すアクセサ。
type LocaleFunc func() i18n.Locale

// pageRenderer は CSRF トークンと Markdown 変換を差し込んでテンプレートを描画する。
type pageRenderer struct {
	renderer *render.Renderer
	markdown *markdown.Renderer
	locale   LocaleFunc
}

// localeValue は現在ロケールを返す。未設定なら ja。
func (p pageRenderer) localeValue() i18n.Locale {
	return resolveLocale(p.locale)
}

// render はテンプレートを描画する。
func (p pageRenderer) render(c *echo.Context, name string, data any) (string, error) {
	return p.renderer.Render(name, data, render.ViewFuncsWithLocale(middleware.Token(c), p.markdown.Render, p.localeValue()))
}

// localeFuncFor は service の Locale を LocaleFunc へ変換する。service が nil なら nil。
func localeFuncFor(service *chat.Service) LocaleFunc {
	if service == nil {
		return nil
	}
	return service.Locale
}

// url はベースパスを前置した URL を返す。
func (p pageRenderer) url(path string) string { return p.renderer.URL(path) }

// rendererBasePath は正規化済みのベースパスを返す。
func (p pageRenderer) rendererBasePath() string { return p.renderer.BasePath() }

// Sessions はセッションの一覧・作成・表示・変更・削除を扱う。
type Sessions struct {
	pages   pageRenderer
	service *chat.Service
}

// NewSessions は Sessions ハンドラを生成する。
func NewSessions(renderer *render.Renderer, md *markdown.Renderer, service *chat.Service) *Sessions {
	return &Sessions{pages: pageRenderer{renderer: renderer, markdown: md, locale: localeFuncFor(service)}, service: service}
}

// Index はセッション一覧と新規作成フォームを描画する（shell + Svelte 初期データ）。
func (h *Sessions) Index(c *echo.Context) error {
	rows, err := h.service.ListSessions(c.Request().Context())
	if err != nil {
		return err
	}
	cwd := chat.DefaultCWD(rows)
	defaults := h.service.DefaultSelection()
	modelOptions := h.service.SessionModelOptions(defaults.Provider, defaults.Model)
	effort := chat.NormalizeReasoningEffort(h.service.DefaultReasoningEffort())
	settings := toSessionSettingsDTO(modelOptions, defaults.Provider, defaults.Model, effort)
	dto := newTopDTO(rows, cwd, defaults, settings, indexNotice(c.QueryParam("saved"), h.pages.localeValue()), h.pages.rendererBasePath(), middleware.Token(c), h.pages.localeValue())
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateIndex, topPage{InitialDataJSON: initialJSON})
	if err != nil {
		return err
	}
	return c.HTML(http.StatusOK, html)
}

// ListJSON はセッション一覧を JSON で返す（トップページの SSE 受けての再取得用）。
func (h *Sessions) ListJSON(c *echo.Context) error {
	rows, err := h.service.ListSessions(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"groups": toTopGroups(groupSessionsByCWD(rows, h.pages.localeValue()), h.pages.localeValue())})
}

// SaveDefaultModel は新規セッションで使う既定のプロファイルとモデルを保存する（POST /default-model）。
func (h *Sessions) SaveDefaultModel(c *echo.Context) error {
	index, err := strconv.Atoi(c.FormValue("default_model_index"))
	if err != nil {
		return apperrValidationKey("options.error.default_model_required", "既定モデルを選んでください。")
	}
	if err := h.service.SaveDefaultSelection(c.Request().Context(), index); err != nil {
		return err
	}
	return redirect(c, h.pages.url("/?saved=default-model"))
}

// indexNotice はクエリ文字列の saved をトップページの通知文言へ変換する。
func indexNotice(saved string, locale i18n.Locale) string {
	if saved == "default-model" {
		return localized(locale, "options.notice.default_model_saved", "既定モデルを保存しました。")
	}
	return ""
}

// Show はセッション画面を描画する。Accept: application/json なら会話 DTO を返す（S1-4）。
func (h *Sessions) Show(c *echo.Context) error {
	ctx := c.Request().Context()
	sess, err := h.service.OpenSession(ctx, c.Param("id"))
	if err != nil {
		return err
	}
	messages, err := h.service.Messages(ctx, sess.ID())
	if err != nil {
		return err
	}
	turns, err := h.service.Turns(ctx, sess.ID())
	if err != nil {
		return err
	}
	attachments, err := h.service.Attachments(ctx, sess.ID())
	if err != nil {
		return err
	}
	activeTurnID, _ := h.service.ActiveTurn(sess.ID())
	followups := followupViews(h.pages.localeValue(), h.service.Followups(sess.ID()), attachments)
	build := func(msgs []repository.Message) conversationView {
		view := buildConversation(
			sess.ID(), msgs, turns, attachments, activeTurnID,
			h.service.SessionContextWindow(sess), h.pages.markdown, h.pages.localeValue())
		view.Footer.Provider = sess.Provider()
		view.Footer.Model = sess.Model()
		view.Followups = followups
		return view
	}

	// 同一 URL で HTML と JSON を出し分けるため、キャッシュが両者を混同しないよう Vary: Accept を付ける。
	// 後段ミドルウェアが Vary を追加しても重複しないよう Set を使う。
	c.Response().Header().Set(echo.HeaderVary, echo.HeaderAccept)

	// JSON 再取得（S1-1 / S1-4）: Accept: application/json のとき DTO を返す。
	// 案 A により実行中部分保存行を含まない DTO を返す（snapshot で再構築する）。
	// 会話の再描画は JSON 再取得に一本化する。
	if isJSONRequest(c) {
		c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
		return c.JSON(http.StatusOK, toDTO(build(excludeRunningPartial(messages, activeTurnID))))
	}

	conversation := build(messages)
	page := sessionPage{
		Session:            h.service.SessionRowOf(ctx, sess, turns),
		Conversation:       conversation,
		MaxRunes:           h.service.Config().Limits.MessageMaxRunes,
		RenameTitle:        sess.Title(),
		AttachmentMaxBytes: int64(h.service.Config().Limits.AttachmentMaxBytes),
	}
	if sess.Kind() != repository.KindSubagent {
		effort := chat.NormalizeReasoningEffort(h.service.SessionReasoningEffort(sess))
		modelOptions := h.service.SessionModelOptions(sess.Provider(), sess.Model())
		page.Settings = toSessionSettingsDTO(modelOptions, sess.Provider(), sess.Model(), effort)
	}
	// Svelte アイランド用初期データ（案A: 実行中部分保存行を除く）。
	dto := toDTO(build(excludeRunningPartial(messages, activeTurnID)))
	initial := buildChatInitialData(ctx, page, dto, h.pages.rendererBasePath(), middleware.Token(c))
	initialJSON, err := marshalInitialDataJSON(initial)
	if err != nil {
		return err
	}
	page.InitialDataJSON = template.JS(initialJSON)
	html, err := h.pages.render(c, render.TemplateSession, page)
	if err != nil {
		return err
	}
	return c.HTML(http.StatusOK, html)
}

// Create はセッションを作成し、セッション画面へ移動する。
func (h *Sessions) Create(c *echo.Context) error {
	cwd := strings.TrimSpace(c.FormValue("cwd"))
	if cwd == "" {
		return apperrValidationKey("options.error.cwd_required", msgCWDRequired)
	}
	sess, err := h.service.CreateSession(c.Request().Context(), chat.CreateSessionInput{
		CWD:      cwd,
		Provider: c.FormValue("provider"),
		Model:    c.FormValue("model"),
	})
	if err != nil {
		return err
	}
	return redirect(c, h.pages.url(basepath.Join("", "/sessions/"+sess.ID())))
}

// Rename はセッションのタイトルを変更する。
func (h *Sessions) Rename(c *echo.Context) error {
	id, err := h.service.RenameSession(c.Request().Context(), c.Param("id"), c.FormValue("title"))
	if err != nil {
		return err
	}
	return redirect(c, h.pages.url(basepath.Join("", "/sessions/"+id)))
}

// UpdateSettings はセッションのモデルと Thinking Level を更新する。
//
// 画面はスクロール位置を保つため、フォーム送信ではなく fetch で呼び、204 を受けて
// その場で表示（フッターのモデル名）を更新する。
func (h *Sessions) UpdateSettings(c *echo.Context) error {
	index, err := strconv.Atoi(c.FormValue("model_index"))
	if err != nil {
		return apperrValidationKey("options.error.model_required", "モデルを選んでください。")
	}
	id, err := h.service.UpdateSessionSettings(c.Request().Context(), c.Param("id"),
		index, c.FormValue("reasoning_effort"))
	if err != nil {
		return err
	}
	if isSettingsFetch(c) {
		return c.NoContent(http.StatusNoContent)
	}
	return redirect(c, h.pages.url(basepath.Join("", "/sessions/"+id)))
}

// isJSONRequest は Accept に application/json が含まれるリクエストかを返す。
//
// ブラウザは遷移時に text/html を先頭へ置くため、単純な部分一致だと
// text/html,application/json のような値でも JSON を返してしまう。ここでは
// メディア型ごとの q 値を見て、JSON が HTML と同等以上に優先されているかで判定する。
func isJSONRequest(c *echo.Context) bool {
	accept := c.Request().Header.Get("Accept")
	if !strings.Contains(accept, "application/json") {
		return false
	}
	if !strings.Contains(accept, "text/html") {
		return true
	}
	return qValue(accept, "application/json") >= qValue(accept, "text/html")
}

// qValue は Accept のメディア型 target の q 値を返す（省略時は 1、見つからなければ 0）。
func qValue(accept, target string) float64 {
	for part := range strings.SplitSeq(accept, ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err != nil || mediaType != target {
			continue
		}
		q, err := strconv.ParseFloat(params["q"], 64)
		if err != nil {
			return 1
		}
		return q
	}
	return 0
}

// isSettingsFetch は画面からの fetch による設定更新かを返す。
// フォーム送信（画面遷移）と区別するため、JSON を明示的に要求している場合だけ fetch とみなす。
func isSettingsFetch(c *echo.Context) bool {
	return strings.Contains(c.Request().Header.Get("Accept"), "application/json")
}

// DeleteCWD は作業ディレクトリのまとまりのセッションをすべて trash/ へ移す。
func (h *Sessions) DeleteCWD(c *echo.Context) error {
	values, err := c.FormValues()
	if err != nil {
		return err
	}
	cwdValues, ok := values["cwd"]
	if !ok || len(cwdValues) == 0 {
		return apperrValidationKey("options.error.cwd_required", msgCWDRequired)
	}
	if err := h.service.TrashSessionsByCWD(c.Request().Context(), cwdValues[0]); err != nil {
		return err
	}
	return redirect(c, h.pages.url("/"))
}

// Delete はセッションを trash/ へ移す（R-SES-8）。
func (h *Sessions) Delete(c *echo.Context) error {
	if _, err := h.service.TrashSession(c.Request().Context(), c.Param("id")); err != nil {
		return err
	}
	return redirect(c, h.pages.url("/"))
}

// redirect は 303 で移動させる。
func redirect(c *echo.Context, url string) error {
	return c.Redirect(http.StatusSeeOther, url)
}
