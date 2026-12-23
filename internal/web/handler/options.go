package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/i18n"
	"freeman/internal/mcp"
	"freeman/internal/provider"
	"freeman/internal/reasoning"
	"freeman/internal/tool"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
	"freeman/internal/web/middleware"
	"freeman/internal/web/render"
)

// オプション画面の通知文言。
const (
	noticeAPIKeySaved         = "APIキーを保存しました。"
	noticeAPIKeyCleared       = "APIキーを削除しました。"
	noticeAPIKeyUnchanged     = "APIキーは変更していません。"
	noticeModelsSaved         = "モデルの利用設定を保存しました。"
	noticeModelsSynced        = "モデル一覧を更新しました。"
	noticePromptSaved         = "システムプロンプトの追記を保存しました。"
	noticeAgentSaved          = "エージェントの実行時間上限を保存しました。稼働中のターンも含め、次の判定タイミングから即時反映されます。"
	noticeMCPRefreshed        = "MCP サーバへ接続し、ツール一覧を更新しました。次に開始するターンから使えます。"
	noticeMCPRefreshedPartial = "MCP サーバへ接続しました。接続できなかったサーバは一覧の理由を確認してください。更新できたサーバのツールは次に開始するターンから使えます。"
	noticeMCPEnabled          = "MCP サーバを有効にしました。「最新の状態に更新」でツールを取得すると、次に開始するターンから使えます。"
	noticeMCPDisabled         = "MCP サーバを無効にしました。「最新の状態に更新」で一覧を更新すると、ツールも公開をやめます。"
	noticeSubagentPresets     = "サブエージェントのプリセットを保存しました。反映は次に開始するターンからです。"
	noticeSubagentMaxDuration = "サブエージェントの実行時間上限を保存しました。稼働中のサブエージェントも含め、次の判定タイミングから即時反映されます。"
	noticeAPITokenCleared     = "API トークンを無効化しました。"
)

// 利用者向けメッセージ。
const (
	msgMCPNoManager     = "MCP の設定が読み込まれていません。"
	msgMCPRunActive     = "ターンを実行中は MCP の接続更新を行えません。実行中のターンが終わるか停止してから再試行してください。"
	msgMCPRefreshFailed = "MCP の接続更新に失敗しました。"
)

// Options はプロファイル別の API キーとモデルの利用設定を扱う。
type Options struct {
	pages   pageRenderer
	service *chat.Service
	// mcp は MCP サーバのキャッシュ生成を担う。nil なら MCP の節を出さない。
	mcp *mcp.Manager
}

// NewOptions は Options ハンドラを生成する。mcpManager は nil でもよい。
func NewOptions(renderer *render.Renderer, md *markdown.Renderer, service *chat.Service, mcpManager *mcp.Manager) *Options {
	return &Options{
		pages:   pageRenderer{renderer: renderer, markdown: md, locale: localeFuncFor(service)},
		service: service,
		mcp:     mcpManager,
	}
}

// localized は Options ハンドラの現在ロケールで翻訳文を返す。
func (h *Options) localized(key, fallback string) string {
	return localized(h.pages.localeValue(), key, fallback)
}

// optionsPromptView はシステムプロンプトへの追記画面の描画内容。
type optionsPromptView struct {
	// SystemPromptAppend はシステムプロンプトへ追記する本文。
	SystemPromptAppend string
	Notice             string
}

// optionsMCPPageView は MCP サーバの設定画面の描画内容。
type optionsMCPPageView struct {
	Notice string
	// MCP は MCP の節の描画内容。
	MCP *optionsMCPView
}

// optionsProviderNotice はセクション内に出す通知の種類と文言。
type optionsProviderNotice struct {
	// Kind は "notice"（成功）または "error"（検証の失敗）。
	Kind string
	// Message は利用者向け文言。
	Message string
}

// optionsProvidersView はプロファイル設定画面の描画内容。
type optionsProvidersView struct {
	Profiles []chat.ProfileModels
	// ProviderNotices はプロファイル名をキーにした通知。
	// 通知が無いプロファイルにはキーが無い。
	ProviderNotices map[string]*optionsProviderNotice
}

// optionsMCPView は MCP の節の描画内容（§12.14）。
type optionsMCPView struct {
	// Servers は config.json のサーバ（名前昇順）。
	Servers []optionsMCPServerView
	// Counts はツール数の内訳（max_tools の打ち切り表示に使う）。
	Counts mcp.ToolCounts
	// MaxTools は mcp.max_tools。
	MaxTools int
	// ConfigChanged は起動後に config.json が変わったことを表す（§12.14）。
	ConfigChanged bool
	// Error は直近の更新の致命的な失敗理由。
	Error string
	// LastRefresh は直近の「最新の状態に更新」の結果。未実行なら nil。
	LastRefresh *optionsMCPRefreshView
	// AlwaysPublicTools は現在の MCP 一覧に存在する always_public の数。
	// 内部の基本公開数（組み込み 3 + メタ 2）は固定なので画面には出さない。
	AlwaysPublicTools int
}

// optionsMCPServerView は MCP サーバ 1 台の描画内容。
//
// env / headers の値は持たない（R-MCP-8 / A45）。
type optionsMCPServerView struct {
	// Name はサーバ名。
	Name string
	// Transport は "stdio" または "http"。
	Transport string
	// Target は command（stdio）または url（http）。
	Target string
	// Enabled は config.json の値。
	Enabled bool
	// StateLabel / StateBadge は状態の表示。
	StateLabel string
	StateBadge string
	// CachedTools はキャッシュにあるツール数。
	CachedTools int
	// PublishedTools は公開しているツール数。
	PublishedTools int
	// Cached はキャッシュがあるか。
	Cached bool
	// Stale は「キャッシュが古い」（config_sha256 の不一致）。
	Stale bool
	// LastError は直近の接続失敗の理由。
	LastError string
	// PendingRestart は enabled の変更が「最新の状態に更新」で反映されることを表す。
	PendingRestart bool
	// EnabledAction は有効・無効を切り替える POST のパス（base_path 抜き・名前はエスケープ済み）。
	EnabledAction string
}

// optionsMCPRefreshView は「最新の状態に更新」の結果表示。
type optionsMCPRefreshView struct {
	// AtLabel は実行時刻。
	AtLabel string
	// Lines はサーバごとの結果（1 サーバ 1 行）。
	Lines []string
}

// optionsSubagentView はサブエージェントの設定画面の描画内容（R-SUB-22a）。
type optionsSubagentView struct {
	// MaxDurationMin はサブエージェントの実行時間上限（分、0 は無制限）。
	MaxDurationMin int
	// Presets は編集中のプリセット行。
	Presets []optionsSubagentPresetView
	// Groups は provider ごとにグループ化した有効モデルの選択肢。全行で共有する。
	Groups []optionsSubagentModelGroupView
	// Notice は保存成功の文言。
	Notice string
	// Error は保存時の検証エラー。
	Error string
}

// optionsSubagentPresetView はプリセット 1 行の描画内容。
type optionsSubagentPresetView struct {
	// Name はプリセット名。
	Name string
	// Description は用途説明。
	Description string
	// Provider / Model は選択中の provider + model の組。
	Provider string
	Model    string
	// ReasoningEffort は選択中の Thinking Level。空なら親を引き継ぐ。
	ReasoningEffort string
	// ReasoningLevels は選択中モデルで選べる Thinking Level の選択肢。
	ReasoningLevels []string
	// StaleReasoningEffort は保存中の Thinking Level が選択肢に無いことを表す。
	// テンプレートは警告を出し、保存し直すときに選び直させる。
	StaleReasoningEffort bool
	// InvalidSelection は選択中の組が有効一覧に無いことを表す。
	// その場合は警告を出し、保存し直すときに選び直させる（R-SUB-22a）。
	InvalidSelection bool
}

// optionsSubagentModelGroupView は provider ごとのモデル選択肢。
type optionsSubagentModelGroupView struct {
	// Provider はプロファイル名。
	Provider string
	// Options はそのプロファイルの有効モデル。
	Options []optionsSubagentModelOptionView
}

// optionsSubagentModelOptionView はモデル選択肢 1 件。
type optionsSubagentModelOptionView struct {
	// Index は保存時に送る値。provider と model はサーバ側でこの添字から解決する
	// （model ID に / を含むため、区切り文字で連結しない）。
	Index int
	// Provider はプロファイル名。選択状態の判定に使う。
	Provider string
	// Model はモデル ID。
	Model string
	// ReasoningLevels はこのモデルで選べる Thinking Level。JS がモデル変更時に
	// 隣の Thinking Level 選択肢を差し替えるために使う。
	ReasoningLevels []string
}

// mcpStateView は状態の表示ラベルと badge クラス文字列を返す（§12.8）。
//
// 表示は接続の有無ではなく利用可否で見る: 未反映（定義なし）/ 使用可能（定義あり未接続）/
// 使用済（接続して使用中）/ 失敗あり（直近の接続・呼び出しに失敗）。
func mcpStateView(state mcp.State, locale i18n.Locale) (label, badge string) {
	switch state {
	case mcp.StateCached:
		return localized(locale, "options.mcp_state.available", "使用可能"), "badge-info"
	case mcp.StateConnected:
		return localized(locale, "options.mcp_state.used", "使用済"), "badge-success"
	case mcp.StateUnavailable:
		return localized(locale, "options.mcp_state.failed", "失敗あり"), "badge-error"
	default:
		return localized(locale, "options.mcp_state.not_reflected", "未反映"), "badge-ghost"
	}
}

// Prompt はシステムプロンプトへの追記画面を描画する（GET /options/prompt）。
//
// 画面本体は Svelte アイランド（PromptOptions.svelte）で描き、shell は
// 初期データを埋め込むだけにする（session Show の前例）。
func (h *Options) Prompt(c *echo.Context) error {
	view := optionsPromptView{
		SystemPromptAppend: h.service.SystemPromptAppend(),
	}
	dto := newOptionsPromptDTO(view, h.pages.rendererBasePath(), middleware.Token(c))
	if isJSONRequest(c) {
		return c.JSON(http.StatusOK, dto)
	}
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsPrompt, optionsPromptPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(http.StatusOK, html)
}

// Providers はopencode-go / openrouter の設定画面を描画する（GET /options/providers）。
func (h *Options) Providers(c *echo.Context) error {
	profiles := h.service.Profiles()
	view := optionsProvidersView{
		Profiles:        profiles,
		ProviderNotices: map[string]*optionsProviderNotice{},
	}
	dto := newOptionsProvidersDTO(view, h.pages.rendererBasePath(), middleware.Token(c))
	if isJSONRequest(c) {
		return c.JSON(http.StatusOK, dto)
	}
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsProviders, optionsProvidersPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(http.StatusOK, html)
}

// optionsAPIView は API トークン画面の描画内容。
type optionsAPIView struct {
	// Configured はトークンが設定済みか（平文は表示しない）。
	Configured bool
	// FromEnv は環境変数 FREEMAN_API_TOKEN が優先されているか（画面が「未設定」と誤表示しないため）。
	FromEnv bool
	// IssuedToken は発行直後の平文トークン。保存応答でのみ一度だけ表示する。
	IssuedToken string
	// Notice は保存成功の文言。
	Notice string
}

// APITokenPage は API トークンの画面を描画する（GET /options/api）。
func (h *Options) APITokenPage(c *echo.Context) error {
	view := optionsAPIView{
		Configured: h.service.APITokenConfigured(),
		FromEnv:    h.service.APITokenFromEnv(),
	}
	if isJSONRequest(c) {
		return c.JSON(http.StatusOK, newOptionsAPIDTO(view, h.pages.rendererBasePath(), middleware.Token(c)))
	}
	return h.renderAPIToken(c, view, http.StatusOK)
}

// optionsAPIIssueResponse / optionsAPITokenRequest は API トークン画面の JSON 入出力。
type optionsAPITokenRequest struct {
	Action string `json:"action"`
}

type optionsAPIResponse struct {
	Configured  bool   `json:"configured"`
	FromEnv     bool   `json:"from_env"`
	IssuedToken string `json:"issued_token"`
	Notice      string `json:"notice"`
}

// IssueAPIToken は API トークンを新規発行して保存する（POST /options/api/issue）。
//
// 平文はこの JSON 応答でのみ一度だけ返す。
func (h *Options) IssueAPIToken(c *echo.Context) error {
	token, err := h.service.IssueAPIToken(c.Request().Context())
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, optionsAPIResponse{
		Configured:  true,
		FromEnv:     h.service.APITokenFromEnv(),
		IssuedToken: token,
		Notice:      h.localized("options.api.notice_token_issued", "API トークンを発行しました。すぐに使えます。再表示はされません。"),
	})
}

// ClearAPIToken は API トークンを無効化する（POST /options/api/token, action=clear）。
// 手入力での保存は廃止し、発行は IssueAPIToken のみ。無効化は即時に反映される。
func (h *Options) ClearAPIToken(c *echo.Context) error {
	var body optionsAPITokenRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	if body.Action != "clear" {
		return apperrValidationKey("options.error.invalid_request", "不正なリクエストです。")
	}
	if err := h.service.SetAPIToken(c.Request().Context(), ""); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, optionsAPIResponse{
		Configured:  false,
		FromEnv:     h.service.APITokenFromEnv(),
		IssuedToken: "",
		Notice:      h.localized("options.notice.api_token_cleared", noticeAPITokenCleared),
	})
}

// renderAPIToken は API トークン画面を描画する。
// 画面本体は Svelte アイランド（ApiTokenOptions.svelte）で描く。
func (h *Options) renderAPIToken(c *echo.Context, view optionsAPIView, status int) error {
	dto := newOptionsAPIDTO(view, h.pages.rendererBasePath(), middleware.Token(c))
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsAPI, optionsAPIPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(status, html)
}

// MCP は MCP サーバの設定画面を描画する（GET /options/mcp）。
//
// 画面本体は Svelte アイランド（McpOptions.svelte）で描き、shell は
// 初期データを埋め込むだけにする（Prompt の前例）。
func (h *Options) MCP(c *echo.Context) error {
	view := optionsMCPPageView{}
	// 失敗理由は接続時のエラーで、env / headers の値は含まない（R-MCP-8）。
	view.MCP = h.mcpView(c.Request().Context(), "")
	dto := newOptionsMCPDTO(view, h.pages.rendererBasePath(), middleware.Token(c))
	if isJSONRequest(c) {
		return c.JSON(http.StatusOK, dto)
	}
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsMCP, optionsMCPPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(http.StatusOK, html)
}

// Index は旧オプション URL（GET /options）をプロファイル設定画面へ転送する。
func (h *Options) Index(c *echo.Context) error {
	return redirect(c, h.pages.url("/options/providers"))
}

// Subagent はサブエージェントの設定画面を描画する（GET /options/subagent）。
func (h *Options) Subagent(c *echo.Context) error {
	presets := h.service.SubagentPresets()
	forms := make([]subagentPresetForm, 0, len(presets))
	for _, preset := range presets {
		forms = append(forms, subagentPresetForm{
			Name:            preset.Name,
			Provider:        preset.Provider,
			Model:           preset.Model,
			ReasoningEffort: preset.ReasoningEffort,
			Description:     preset.Description,
		})
	}
	view := subagentView(forms, h.subagentModelChoices(), "", "")
	view.MaxDurationMin = h.service.SubagentMaxDurationMin()
	if isJSONRequest(c) {
		return c.JSON(http.StatusOK, newOptionsSubagentDTO(view, h.pages.rendererBasePath(), middleware.Token(c)))
	}
	return h.renderSubagent(c, view, http.StatusOK)
}

// optionsSubagentPresetInput / optionsSubagentSaveRequest / optionsSubagentResponse は
// サブエージェント設定画面の JSON 入出力。
type optionsSubagentPresetInput struct {
	Name            string `json:"name"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
	Description     string `json:"description"`
}

type optionsSubagentSaveRequest struct {
	Presets []optionsSubagentPresetInput `json:"presets"`
}

type optionsSubagentResponse struct {
	MaxDurationMin int                        `json:"max_duration_m"`
	Presets        []optionsSubagentPresetDTO `json:"presets"`
	Groups         []optionsSubagentGroupDTO  `json:"groups"`
	Notice         string                     `json:"notice"`
}

type optionsMaxDurationRequest struct {
	MaxDurationMin *int `json:"max_duration_m"`
}

type optionsMaxDurationResponse struct {
	MaxDurationMin int    `json:"max_duration_m"`
	Notice         string `json:"notice"`
}

// SaveSubagentMaxDuration はサブエージェントの実行時間上限（分）を保存する（POST /options/subagent/max-duration）。
func (h *Options) SaveSubagentMaxDuration(c *echo.Context) error {
	var body optionsMaxDurationRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	if body.MaxDurationMin == nil {
		return apperrValidationKey("options.error.max_duration_required", "max_duration_m を指定してください。")
	}
	if err := h.service.SetSubagentMaxDurationMin(c.Request().Context(), *body.MaxDurationMin); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, optionsMaxDurationResponse{
		MaxDurationMin: h.service.SubagentMaxDurationMin(),
		Notice:         h.localized("options.notice.subagent_max_duration", noticeSubagentMaxDuration),
	})
}

// SaveSubagent はサブエージェントのプリセット一覧を保存する（POST /options/subagent）。
//
// provider と model を JSON で直接受け、有効モデル一覧と照合する。
func (h *Options) SaveSubagent(c *echo.Context) error {
	var body optionsSubagentSaveRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	choices := h.subagentModelChoices()
	presets, err := subagentPresetsFromJSON(body.Presets, choices, h.pages.localeValue())
	if err != nil {
		return err
	}
	if err := h.service.SetSubagentPresets(c.Request().Context(), presets); err != nil {
		return err
	}
	saved := h.service.SubagentPresets()
	forms := make([]subagentPresetForm, 0, len(saved))
	for _, preset := range saved {
		forms = append(forms, subagentPresetForm{
			Name:            preset.Name,
			Provider:        preset.Provider,
			Model:           preset.Model,
			ReasoningEffort: preset.ReasoningEffort,
			Description:     preset.Description,
		})
	}
	view := subagentView(forms, choices, h.localized("options.notice.subagent_presets", noticeSubagentPresets), "")
	view.MaxDurationMin = h.service.SubagentMaxDurationMin()
	dto := newOptionsSubagentDTO(view, "", "")
	return c.JSON(http.StatusOK, optionsSubagentResponse{
		MaxDurationMin: dto.MaxDurationMin,
		Presets:        dto.Presets,
		Groups:         dto.Groups,
		Notice:         dto.Notice,
	})
}

// subagentPresetsFromJSON は送信されたプリセット一覧を検証し、空行を除いて返す。
func subagentPresetsFromJSON(inputs []optionsSubagentPresetInput, choices []subagentModelChoice, locale i18n.Locale) ([]config.SubagentPreset, error) {
	presets := make([]config.SubagentPreset, 0, len(inputs))
	for index, input := range inputs {
		name := strings.TrimSpace(input.Name)
		providerName := strings.TrimSpace(input.Provider)
		modelID := strings.TrimSpace(input.Model)
		effort := strings.ToLower(strings.TrimSpace(input.ReasoningEffort))
		description := strings.TrimSpace(input.Description)
		if name == "" && providerName == "" && modelID == "" && effort == "" && description == "" {
			continue
		}
		if providerName != "" || modelID != "" {
			var matched *subagentModelChoice
			for i := range choices {
				if choices[i].provider == providerName && choices[i].model == modelID {
					matched = &choices[i]
					break
				}
			}
			if matched == nil {
				return nil, apperrKeyArgs(apperr.KindValidation, "options.error.model_required_line", fmt.Sprintf("%d 行目のモデルを選択してください。", index+1), map[string]any{"line": index + 1}, nil)
			}
			if effort != "" && !reasoning.Valid(effort) {
				return nil, apperrKeyArgs(apperr.KindValidation, "options.error.thinking_invalid_line", fmt.Sprintf("%d 行目の Thinking Level が不正です。", index+1), map[string]any{"line": index + 1}, nil)
			}
			if effort != "" && !matched.modelInfo.ReasoningEffortAllowed(effort) {
				return nil, apperrKeyArgs(apperr.KindValidation, "options.error.thinking_unavailable_line", fmt.Sprintf("%d 行目の Thinking Level は選択したモデルでは使えません。", index+1), map[string]any{"line": index + 1}, nil)
			}
		} else if effort != "" && !reasoning.Valid(effort) {
			return nil, apperrKeyArgs(apperr.KindValidation, "options.error.thinking_invalid_line", fmt.Sprintf("%d 行目の Thinking Level が不正です。", index+1), map[string]any{"line": index + 1}, nil)
		}
		presets = append(presets, config.SubagentPreset{
			Name:            name,
			Provider:        providerName,
			Model:           modelID,
			ReasoningEffort: effort,
			Description:     description,
		})
	}
	return presets, nil
}

// renderSubagent はサブエージェントの設定画面を描画する。
// 画面本体は Svelte アイランド（SubagentOptions.svelte）で描く。
func (h *Options) renderSubagent(c *echo.Context, view optionsSubagentView, status int) error {
	dto := newOptionsSubagentDTO(view, h.pages.rendererBasePath(), middleware.Token(c))
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsSubagent, optionsSubagentPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(status, html)
}

// optionsProviderAPIKeyRequest / optionsProviderModelsRequest / optionsProviderResponse は
// プロバイダ設定画面の JSON 入出力。
type optionsProviderAPIKeyRequest struct {
	APIKey string `json:"api_key"`
	Action string `json:"action"`
}

type optionsProviderModelsRequest struct {
	Models []string `json:"models"`
}

type optionsProviderResponse struct {
	Profile optionsProviderProfileDTO `json:"profile"`
}

// providerProfileResponse は更新後の対象プロファイル DTO を通知付きで返す。
func (h *Options) providerProfileResponse(c *echo.Context, name, notice string) error {
	profiles := h.service.Profiles()
	dto := newOptionsProvidersDTO(optionsProvidersView{
		Profiles: profiles,
		ProviderNotices: map[string]*optionsProviderNotice{
			name: {Kind: "notice", Message: notice},
		},
	}, "", "")
	for _, profile := range dto.Profiles {
		if profile.Name == name {
			return c.JSON(http.StatusOK, optionsProviderResponse{Profile: profile})
		}
	}
	return apperrKey(apperr.KindNotFound, "options.error.profile_not_found", "プロファイルが見つかりません。", nil)
}

// SaveAPIKey はプロファイルの API キーを暗号化して保存する（POST /options/providers/:name/api-key）。
func (h *Options) SaveAPIKey(c *echo.Context) error {
	name := c.Param("name")
	var body optionsProviderAPIKeyRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	key := body.APIKey
	notice := h.localized("options.notice.api_key_saved", noticeAPIKeySaved)
	switch {
	case body.Action == "clear":
		key = ""
		notice = h.localized("options.notice.api_key_cleared", noticeAPIKeyCleared)
	case key == "":
		// 空欄は「変更しない」として扱う。
		return h.providerProfileResponse(c, name, h.localized("options.notice.api_key_unchanged", noticeAPIKeyUnchanged))
	}
	if err := h.service.SetProviderAPIKey(c.Request().Context(), name, key); err != nil {
		return err
	}
	return h.providerProfileResponse(c, name, notice)
}

// SaveModels は使用するモデルを保存する（POST /options/providers/:name/models）。
func (h *Options) SaveModels(c *echo.Context) error {
	name := c.Param("name")
	var body optionsProviderModelsRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	if err := h.service.SaveModelSelection(c.Request().Context(), name, body.Models); err != nil {
		return err
	}
	return h.providerProfileResponse(c, name, h.localized("options.notice.models_saved", noticeModelsSaved))
}

// SyncModels はプロファイルのモデル一覧を取得し直す（POST /options/providers/:name/sync）。
func (h *Options) SyncModels(c *echo.Context) error {
	name := c.Param("name")
	if _, err := h.service.SyncModels(c.Request().Context(), name); err != nil {
		return err
	}
	return h.providerProfileResponse(c, name, h.localized("options.notice.models_synced", noticeModelsSynced))
}

// optionsPromptRequest / optionsPromptResponse はプロンプト設定画面の JSON 入出力。
type optionsPromptRequest struct {
	SystemPromptAppend string `json:"system_prompt_append"`
}

type optionsPromptResponse struct {
	SystemPromptAppend string `json:"system_prompt_append"`
	Notice             string `json:"notice"`
}

// Agent はエージェント設定画面を描画する（GET /options/agent）。
func (h *Options) Agent(c *echo.Context) error {
	view := optionsAgentView{
		MaxDurationMin: h.service.AgentMaxDurationMin(),
	}
	dto := newOptionsAgentDTO(view, h.pages.rendererBasePath(), middleware.Token(c))
	if isJSONRequest(c) {
		return c.JSON(http.StatusOK, dto)
	}
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsAgent, optionsAgentPage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(http.StatusOK, html)
}

// SaveAgent はエージェントの実行時間上限（分）を保存する（POST /options/agent）。
func (h *Options) SaveAgent(c *echo.Context) error {
	var body optionsMaxDurationRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	if body.MaxDurationMin == nil {
		return apperrValidationKey("options.error.max_duration_required", "max_duration_m を指定してください。")
	}
	if err := h.service.SetAgentMaxDurationMin(c.Request().Context(), *body.MaxDurationMin); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, optionsMaxDurationResponse{
		MaxDurationMin: h.service.AgentMaxDurationMin(),
		Notice:         h.localized("options.notice.agent_saved", noticeAgentSaved),
	})
}

// SavePrompt はシステムプロンプトへ追記する本文を保存する（POST /options/prompt）。
func (h *Options) SavePrompt(c *echo.Context) error {
	var body optionsPromptRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	if err := h.service.SetSystemPromptAppend(c.Request().Context(), body.SystemPromptAppend); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, optionsPromptResponse{
		SystemPromptAppend: h.service.SystemPromptAppend(),
		Notice:             h.localized("options.notice.prompt_saved", noticePromptSaved),
	})
}

// mcpView は MCP の節の描画内容を作る。MCP が未配線なら nil。
//
// 状態・ツール数・最終エラーは Manager、enabled と target は config.json（Service）から作る。
// 両者が食い違うときは「「最新の状態に更新」で反映」を出す（§12.14）。
func (h *Options) mcpView(ctx context.Context, errorText string) *optionsMCPView {
	if h.mcp == nil {
		return nil
	}
	return newMCPView(h.mcp, h.service.MCPSettings(ctx), errorText, h.pages.localeValue())
}

// newMCPView は起動時スナップショットの状態と config.json の設定を突き合わせて描画内容を作る。
func newMCPView(manager *mcp.Manager, settings chat.MCPSettings, errorText string, locale i18n.Locale) *optionsMCPView {
	view := &optionsMCPView{
		Counts:        manager.ToolCounts(),
		MaxTools:      settings.MaxTools,
		ConfigChanged: settings.ConfigChanged,
		Error:         errorText,
	}
	view.AlwaysPublicTools = countAlwaysPublicTools(manager.Tools(), settings.AlwaysPublic)
	statuses := make(map[string]mcp.ServerStatus)
	for _, status := range manager.Statuses() {
		statuses[status.Name] = status
	}
	for _, server := range settings.Servers {
		item := optionsMCPServerView{
			Name:      server.Name,
			Transport: server.Transport,
			Target:    server.Target,
			Enabled:   server.Enabled,
			// サーバ名は URL のパスに埋め込むため、ここで 1 回だけエスケープする（§12.14）。
			EnabledAction: "/options/mcp/" + url.PathEscape(server.Name) + "/enabled",
		}
		status, started := statuses[server.Name]
		if started {
			item.StateLabel, item.StateBadge = mcpStateView(status.State, locale)
			item.CachedTools = status.CachedTools
			item.PublishedTools = status.PublishedTools
			item.Cached = status.Cached
			item.Stale = status.Stale
			item.LastError = status.LastError
		} else {
			// 起動時に無効だったサーバはキャッシュを読んでいない。
			item.StateLabel, item.StateBadge = mcpStateView(mcp.StateNoCache, locale)
		}
		// enabled の変更は「最新の状態に更新」で反映する（D-MCP-1 / D-MCP-3）。
		item.PendingRestart = server.Enabled != started
		view.Servers = append(view.Servers, item)
	}
	if result, ok := manager.LastRefresh(); ok {
		refresh := &optionsMCPRefreshView{AtLabel: result.At.Local().Format("2006-01-02 15:04:05")}
		for _, server := range result.Servers {
			if server.Err != "" {
				refresh.Lines = append(refresh.Lines, i18n.T(locale, "options.mcp.refresh_failed_line", map[string]any{"name": server.Name, "detail": server.Err}))
				continue
			}
			refresh.Lines = append(refresh.Lines, i18n.T(locale, "options.mcp.refresh_success_line", map[string]any{"name": server.Name, "count": server.Tools}))
		}
		view.LastRefresh = refresh
	}
	return view
}

// countAlwaysPublicTools は always_public のうち、現在の MCP 一覧に存在する数を返す（R-TS-16）。
func countAlwaysPublicTools(tools []tool.Tool, names []string) int {
	if len(tools) == 0 || len(names) == 0 {
		return 0
	}
	available := make(map[string]struct{}, len(tools))
	for _, item := range tools {
		available[item.Definition().Name] = struct{}{}
	}
	count := 0
	for _, name := range names {
		if _, ok := available[name]; ok {
			count++
		}
	}
	return count
}

// optionsMCPEnabledRequest / optionsMCPResponse は MCP 画面の JSON 入出力。
type optionsMCPEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

type optionsMCPResponse struct {
	Notice string                `json:"notice"`
	MCP    *optionsMCPSectionDTO `json:"mcp"`
}

// SetMCPEnabled は MCP サーバの有効・無効を保存する（POST /options/mcp/:name/enabled）。
//
// 反映は「最新の状態に更新」（D-MCP-1 / D-MCP-3）。存在しないサーバは 404 になる。
func (h *Options) SetMCPEnabled(c *echo.Context) error {
	var body optionsMCPEnabledRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	if err := h.service.SetMCPServerEnabled(c.Request().Context(), c.Param("name"), body.Enabled); err != nil {
		return err
	}
	notice := h.localized("options.notice.mcp_disabled", noticeMCPDisabled)
	if body.Enabled {
		notice = h.localized("options.notice.mcp_enabled", noticeMCPEnabled)
	}
	dto := newOptionsMCPDTO(optionsMCPPageView{Notice: notice, MCP: h.mcpView(c.Request().Context(), "")}, "", "")
	return c.JSON(http.StatusOK, optionsMCPResponse{Notice: dto.Notice, MCP: dto.MCP})
}

// RefreshMCP は config.json を読み直して MCP のツール一覧キャッシュを作り直す（§12.3.2）。
//
// 実行中のターンがあるときは、接続先の設定が変わりうるため 409 で断る。
// 致命的な検証・接続失敗は 502 JSON エラーを返し、クライアントが最新状態を再取得する。
func (h *Options) RefreshMCP(c *echo.Context) error {
	if h.mcp == nil {
		return apperrValidationKey("options.error.mcp_no_manager", msgMCPNoManager)
	}
	if h.service.ActiveRuns() > 0 {
		return apperrKey(apperr.KindConflict, "options.error.mcp_run_active", msgMCPRunActive, nil)
	}
	if err := h.mcp.Refresh(c.Request().Context()); err != nil {
		// 失敗の詳細はログに残し、応答には内部エラーやパスを含めない固定文言を返す。
		return apperrKey(apperr.KindUpstream, "options.error.mcp_refresh_failed", msgMCPRefreshFailed, err)
	}
	// MCP 更新が成功したので、MCP 画面の config.json 変更検知基準を更新する。
	h.service.MCPRefreshCompleted()
	// 接続できなかったサーバがあってもキャッシュは更新済み。理由は一覧に出す（§12.14）。
	notice := h.localized("options.notice.mcp_refreshed", noticeMCPRefreshed)
	if result, ok := h.mcp.LastRefresh(); ok && result.Failed() {
		notice = h.localized("options.notice.mcp_refreshed_partial", noticeMCPRefreshedPartial)
	}
	dto := newOptionsMCPDTO(optionsMCPPageView{Notice: notice, MCP: h.mcpView(c.Request().Context(), "")}, "", "")
	return c.JSON(http.StatusOK, optionsMCPResponse{Notice: dto.Notice, MCP: dto.MCP})
}

// subagentPresetForm は画面表示と保存で共有するプリセット 1 行の値。
type subagentPresetForm struct {
	// Name はプリセット名。
	Name string
	// Provider / Model は選択中の組。モデルの選択が解決できなければ空になる。
	Provider string
	Model    string
	// ReasoningEffort は Thinking Level。空なら親を引き継ぐ。
	ReasoningEffort string
	// Description は用途説明。
	Description string
}

// subagentModelChoice は選択できる provider と model の組。
type subagentModelChoice struct {
	provider string
	model    string
	// modelInfo は Thinking Level の対応判定に使うモデル情報。
	modelInfo provider.Model
	// levels はこのモデルで選べる Thinking Level（表示・保存時検証に使う）。
	levels []string
}

// subagentView は編集中の行と選択肢から描画内容を作る。
func subagentView(
	forms []subagentPresetForm, choices []subagentModelChoice, notice, errorText string,
) optionsSubagentView {
	view := optionsSubagentView{
		Groups: subagentModelGroups(choices),
		Notice: notice,
		Error:  errorText,
	}
	for _, form := range forms {
		var levels []string
		found := false
		for _, choice := range choices {
			if choice.provider == form.Provider && choice.model == form.Model {
				levels = choice.levels
				found = true
				break
			}
		}
		if !found {
			// 選択外モデルは全候補を出す（サーバ側で保存時に検証する）。
			levels = chat.ReasoningLevelsFor(nil)
		}
		effort := strings.ToLower(strings.TrimSpace(form.ReasoningEffort))
		// 保存中レベルが選択肢に無い（旧値 off や対応が変わった場合）ときは警告する。
		// off は auto へ寄せて表示する（セッション画面と同じ）。
		stale := effort != "" && !slices.Contains(levels, effort)
		if strings.EqualFold(effort, "off") {
			effort = "auto"
			stale = false
		}
		view.Presets = append(view.Presets, optionsSubagentPresetView{
			Name:                 form.Name,
			Description:          form.Description,
			Provider:             form.Provider,
			Model:                form.Model,
			ReasoningEffort:      effort,
			ReasoningLevels:      levels,
			StaleReasoningEffort: stale,
			// 現在値が有効一覧に無いプリセットは選択済みとして表示し、警告を出す（R-SUB-22a）。
			InvalidSelection: form.Provider != "" && !found,
		})
	}
	return view
}

// subagentModelChoices は選択できる provider + model の組をプロファイル名順で返す。
//
// 有効モデル（models.json で無効化していないモデル）だけを対象にする。
func (h *Options) subagentModelChoices() []subagentModelChoice {
	profiles := h.service.Profiles()
	choices := make([]subagentModelChoice, 0, len(profiles))
	for _, profile := range profiles {
		for _, model := range profile.EnabledModels() {
			levels := chat.ReasoningLevelsFor(&model)
			choices = append(choices, subagentModelChoice{
				provider:  profile.Name,
				model:     model.ID,
				modelInfo: model,
				levels:    levels,
			})
		}
	}
	return choices
}

// subagentModelGroups は選択肢を provider ごとの optgroup へまとめる。
func subagentModelGroups(choices []subagentModelChoice) []optionsSubagentModelGroupView {
	groups := make([]optionsSubagentModelGroupView, 0, len(choices))
	for index, choice := range choices {
		if len(groups) == 0 || groups[len(groups)-1].Provider != choice.provider {
			groups = append(groups, optionsSubagentModelGroupView{Provider: choice.provider})
		}
		group := &groups[len(groups)-1]
		group.Options = append(group.Options, optionsSubagentModelOptionView{
			Index:           index,
			Provider:        choice.provider,
			Model:           choice.model,
			ReasoningLevels: choice.levels,
		})
	}
	return groups
}
