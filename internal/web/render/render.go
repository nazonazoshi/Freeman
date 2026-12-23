// Package render は html/template による HTML 描画とアセットの版管理を担う。
package render

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"strings"
	"time"

	"freeman/internal/basepath"
	"freeman/internal/format"
	"freeman/internal/i18n"
	"freeman/internal/provider"
	"freeman/web"
)

// テンプレート名。
const (
	// TemplateIndex はセッション一覧のトップページ。
	TemplateIndex = "index-page"
	// TemplateSession はセッション画面全体。
	TemplateSession = "session-page"
	// TemplateOptionsPrompt はシステムプロンプトへの追記の画面。
	TemplateOptionsPrompt = "options-prompt-page"
	// TemplateOptionsAgent はエージェントの実行時間上限などの設定画面。
	TemplateOptionsAgent = "options-agent-page"
	// TemplateOptionsProviders はプロファイル（opencode-go / openrouter）設定の画面。
	TemplateOptionsProviders = "options-providers-page"
	// TemplateOptionsMCP は MCP サーバの設定画面。
	TemplateOptionsMCP = "options-mcp-page"
	// TemplateOptionsSubagent はサブエージェントのプリセット設定画面。
	TemplateOptionsSubagent = "options-subagent-page"
	// TemplateOptionsMaintenance はゴミ箱の片付けの画面。
	TemplateOptionsMaintenance = "options-maintenance-page"
	// TemplateOptionsConfig は config.json の再読み込みの画面。
	TemplateOptionsConfig = "options-config-page"
	// TemplateOptionsAPI は非同期 HTTP API トークンの画面。
	TemplateOptionsAPI = "options-api-page"
	// TemplateError はブラウザ向けのエラーページ。
	TemplateError = "error-page"
)

// templatePatterns はパース対象のパターン。
// fs.Glob の * は / を跨がないため、部分テンプレートはディレクトリごとに指定する。
var templatePatterns = []string{"templates/*.tmpl", "templates/partials/*.tmpl"}

// assetVersionLength はアセットのバージョン文字列の長さ。
const assetVersionLength = 8

// assetError は asset がタグを生成できなかったときの出力。
const assetError = template.HTML("<!-- error! asset -->")

// Renderer はパース済みテンプレート一式を保持する。
type Renderer struct {
	templates *template.Template
	assets    map[string]string
	basePath  string
}

// New は埋め込み FS からテンプレートをパースし、アセットのバージョンを算出する。
func New(fsys fs.FS, basePath string) (*Renderer, error) {
	normalized, err := basepath.Normalize(basePath)
	if err != nil {
		return nil, err
	}
	versions, err := assetVersions(fsys)
	if err != nil {
		return nil, err
	}

	r := &Renderer{assets: versions, basePath: normalized}
	tmpl, err := template.New("").Funcs(r.funcs()).ParseFS(fsys, templatePatterns...)
	if err != nil {
		return nil, fmt.Errorf("テンプレートの解析に失敗しました: %w", err)
	}
	r.templates = tmpl
	return r, nil
}

// Render は name のテンプレートを data で描画して文字列を返す。
// funcs にはリクエストスコープの関数（csrf_token など）を渡す。nil でもよい。
//
// html/template は一度実行したテンプレートを複製できないため、常に複製してから
// 実行する（元のテンプレートは実行しない）。
func (r *Renderer) Render(name string, data any, funcs template.FuncMap) (string, error) {
	tmpl, err := r.templates.Clone()
	if err != nil {
		return "", fmt.Errorf("テンプレートの複製に失敗しました: %w", err)
	}
	if len(funcs) > 0 {
		tmpl = tmpl.Funcs(funcs)
	}

	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		return "", fmt.Errorf("テンプレートの描画に失敗しました: %s: %w", name, err)
	}
	return buf.String(), nil
}

// ViewFuncs は csrf_token と Markdown 変換を差し込んだテンプレート関数を返す。
// ロケールは既存呼び出し互換のため ja を既定にする。
func ViewFuncs(csrfToken string, markdown func(string) template.HTML) template.FuncMap {
	return ViewFuncsWithLocale(csrfToken, markdown, i18n.LocaleJA)
}

// ViewFuncsWithLocale は csrf_token・Markdown 変換・表示言語に応じた翻訳関数を返す。
// markdown が nil なら本文はエスケープしたままの <pre> で表示する。
func ViewFuncsWithLocale(csrfToken string, markdown func(string) template.HTML, locale i18n.Locale) template.FuncMap {
	render := func(source string) template.HTML {
		return template.HTML("<pre>" + template.HTMLEscapeString(source) + "</pre>")
	}
	if markdown != nil {
		render = markdown
	}
	return template.FuncMap{
		"csrf_token":   func() string { return csrfToken },
		"markdown":     render,
		"lang":         func() string { return string(locale) },
		"t":            templateTranslate(locale),
		"timeago":      func(at time.Time) string { return i18n.TimeAgo(at, locale) },
		"vision_badge": visionBadge(locale),
	}
}

// templateTranslate はテンプレート用の t 関数を返す。
// {{t "key"}} と {{t "key" (dict "n" 3)}} の両方を受け付ける。
func templateTranslate(locale i18n.Locale) func(string, ...map[string]any) string {
	return func(key string, params ...map[string]any) string {
		if len(params) == 0 {
			return i18n.T(locale, key, nil)
		}
		return i18n.T(locale, key, params[0])
	}
}

// visionBadge はビジョン非対応が判明しているモデルだけ印を返す。不明は空。
func visionBadge(locale i18n.Locale) func(provider.Model) string {
	return func(model provider.Model) string {
		if model.VisionSupported != nil && !*model.VisionSupported {
			return i18n.T(locale, "model.vision_unsupported", nil)
		}
		return ""
	}
}

// funcs はリクエスト非依存のテンプレート関数を返す。
//
// csrf_token と markdown はリクエスト依存だが、パース時に未定義だとエラーになるため
// 仮実装を登録しておき、描画時に ViewFuncs で差し替える。
func (r *Renderer) funcs() template.FuncMap {
	return template.FuncMap{
		"asset":       r.asset,
		"asset_url":   r.assetURL,
		"url":         r.url,
		"base_path":   func() string { return r.basePath },
		"csrf_token":  func() string { return "" },
		"markdown":    func(string) template.HTML { return "" },
		"tokens":      format.FormatTokens,
		"cost":        format.FormatCost,
		"bytes":       format.FormatBytes,
		"lang":        func() string { return string(i18n.LocaleJA) },
		"t":           templateTranslate(i18n.LocaleJA),
		"timeago":     TimeAgo,
		"excerpt":     Excerpt,
		"title_short": TitleShort,
		"icon":        Icon,
		"dict":        Dict,
		"reasoning_levels": func(model provider.Model) string {
			data, _ := json.Marshal(reasoningLevelsFor(model))
			return string(data)
		},
		"vision_badge": visionBadge(i18n.LocaleJA),
	}
}

// reasoningLevelsFor はモデルが選べる Thinking Level 一覧を返す。
func reasoningLevelsFor(model provider.Model) []string {
	candidates := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	if !model.ReasoningKnown() {
		return append([]string{"auto"}, candidates...)
	}
	if model.ReasoningSupported == nil || !*model.ReasoningSupported {
		return []string{"auto"}
	}
	if len(model.ReasoningEfforts) == 0 {
		return append([]string{"auto"}, candidates...)
	}
	levels := []string{"auto"}
	for _, effort := range model.ReasoningEfforts {
		effort = strings.ToLower(strings.TrimSpace(effort))
		if effort == "" || effort == "none" {
			continue
		}
		levels = append(levels, effort)
	}
	return levels
}

// Dict はテンプレートへ複数の名前付き引数を渡すための map を作る。
//
// html/template はテンプレートへ 1 つの値しか渡せないため、部分テンプレートの
// 任意引数は `(dict "Title" .Title "CSRF" true)` の形で渡す。
// 値が無いキーは描画時に空として扱われる（省略可能な引数）。
func Dict(pairs ...any) (map[string]any, error) {
	if len(pairs)%2 != 0 {
		return nil, fmt.Errorf("dict の引数はキーと値の組にしてください")
	}
	values := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict のキーは文字列にしてください: %v", pairs[i])
		}
		values[key] = pairs[i+1]
	}
	return values, nil
}

// Icon は埋め込み済みの SVG アイコンを span で包んで返す。
// 未知の名前はコメントを返し、描画を止めない。
func Icon(name string) template.HTML {
	svg, ok := web.Icon(name)
	if !ok {
		return template.HTML("<!-- unknown icon: " + template.HTMLEscapeString(name) + " -->")
	}
	return template.HTML(`<span class="icon" aria-hidden="true">` + svg + `</span>`)
}

// asset は /assets/xxx の URL に内容ハッシュを付けたタグを返す。
// 対応拡張子は .js / .css / .ico のみで、それ以外や未埋め込みは assetError を返す。
func (r *Renderer) asset(assetPath string) template.HTML {
	key := strings.TrimPrefix(assetPath, "/")
	version, ok := r.assets[key]
	if !ok {
		return assetError
	}
	assetURL := basepath.Join(r.basePath, "/"+key) + "?v=" + version

	switch strings.ToLower(path.Ext(key)) {
	case ".js":
		// 複数エントリ化で共通チャンクを import するため type=module が必要（defer は module で既定）。
		return template.HTML(`<script type="module" src="` + assetURL + `"></script>`)
	case ".css":
		return template.HTML(`<link rel="stylesheet" href="` + assetURL + `">`)
	case ".ico":
		return template.HTML(`<link rel="icon" href="` + assetURL + `" type="image/x-icon">`)
	default:
		return assetError
	}
}

// assetURL は内容ハッシュ付きのアセット URL を返す。未埋め込みなら空文字を返す。
func (r *Renderer) assetURL(assetPath string) string {
	key := strings.TrimPrefix(assetPath, "/")
	version, ok := r.assets[key]
	if !ok {
		return ""
	}
	return basepath.Join(r.basePath, "/"+key) + "?v=" + version
}

// BasePath は正規化済みのベースパスを返す（Svelte 初期データ用）。
func (r *Renderer) BasePath() string { return r.basePath }

// URL はベースパスを前置した URL を返す。ハンドラからも使う。
func (r *Renderer) URL(path string) string {
	return basepath.Join(r.basePath, path)
}

// url はテンプレートの URL にベースパスを前置する。
func (r *Renderer) url(rawURL string) string {
	return basepath.Join(r.basePath, rawURL)
}

// assetVersions は assets 配下の全ファイルについて、内容の SHA-256 先頭 8 文字を返す。
// キーは埋め込み FS 上のパス（例: "assets/style.css"）。
func assetVersions(fsys fs.FS) (map[string]string, error) {
	versions := make(map[string]string)
	err := fs.WalkDir(fsys, "assets", func(assetPath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		body, err := fs.ReadFile(fsys, assetPath)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		versions[assetPath] = hex.EncodeToString(sum[:])[:assetVersionLength]
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("アセットのバージョン算出に失敗しました: %w", err)
	}
	return versions, nil
}

// TimeAgo は相対時刻を返す（例: 3分前）。日本語既定の互換ラッパー。
func TimeAgo(at time.Time) string {
	return TimeAgoAt(at, i18n.LocaleJA)
}

// TimeAgoAt は指定ロケールで相対時刻を返す。
func TimeAgoAt(at time.Time, locale i18n.Locale) string {
	return i18n.TimeAgo(at, locale)
}

// TitleShort はヘッダー表示用にタイトルを指定ルーン数で切る。超えたら末尾に … を付ける。
func TitleShort(title string, limit int) string {
	if limit <= 0 {
		limit = 40
	}
	runes := []rune(title)
	if len(runes) <= limit {
		return title
	}
	return string(runes[:limit]) + "…"
}

// Excerpt は 1 行要約用に空白を詰め、指定文字数で切る。limit が 0 以下なら 80 文字。
func Excerpt(text string, limit int) string {
	if limit <= 0 {
		limit = 80
	}
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return text
}
