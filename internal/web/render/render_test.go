package render_test

import (
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"freeman/internal/provider"
	"freeman/internal/web/render"
)

// testFS はテンプレートとアセットを持つ最小の FS を返す。
//
// New は templates/*.tmpl と templates/partials/*.tmpl の両方をパースするため、
// 部分テンプレートも 1 つ置く。
func testFS() fstest.MapFS {
	return fstest.MapFS{
		"templates/page.tmpl": &fstest.MapFile{Data: []byte(
			`{{define "page"}}` +
				`{{asset "/assets/app.js"}}{{asset "/assets/style.css"}}{{asset "/assets/logo.png"}}` +
				`{{url "/sessions"}}|{{base_path}}` +
				`{{end}}`),
		},
		"templates/partials/part.tmpl": &fstest.MapFile{Data: []byte(`{{define "part"}}part{{end}}`)},
		"assets/app.js":                &fstest.MapFile{Data: []byte("console.log(1);\n")},
		"assets/style.css":             &fstest.MapFile{Data: []byte("body{margin:0}\n")},
		"assets/logo.png":              &fstest.MapFile{Data: []byte("png")},
	}
}

// TestRenderAssetsAndBasePath はアセットの版付きタグとベースパスの前置を固定する。
func TestRenderAssetsAndBasePath(t *testing.T) {
	renderer, err := render.New(testFS(), "/base")
	if err != nil {
		t.Fatalf("New が失敗しました: %v", err)
	}
	page, err := renderer.Render("page", nil, nil)
	if err != nil {
		t.Fatalf("Render が失敗しました: %v", err)
	}

	if !regexp.MustCompile(`<script type="module" src="/base/assets/app\.js\?v=[0-9a-f]{8}"></script>`).MatchString(page) {
		t.Fatalf("JS のタグが不正です: %s", page)
	}
	if !regexp.MustCompile(`<link rel="stylesheet" href="/base/assets/style\.css\?v=[0-9a-f]{8}">`).MatchString(page) {
		t.Fatalf("CSS のタグが不正です: %s", page)
	}
	// 対応外の拡張子はエラーコメントに落として描画を止めない。
	if !strings.Contains(page, "<!-- error! asset -->") {
		t.Fatalf("対応外の拡張子がエラーコメントになっていません: %s", page)
	}
	if !strings.Contains(page, "/base/sessions|/base") {
		t.Fatalf("url / base_path の出力が不正です: %s", page)
	}
}

// TestRenderAppliesViewFuncs は描画時にだけリクエスト依存の関数を差し替えることを固定する。
func TestRenderAppliesViewFuncs(t *testing.T) {
	fsys := fstest.MapFS{
		"templates/view.tmpl":          &fstest.MapFile{Data: []byte(`{{define "view"}}{{csrf_token}}|{{markdown "本文"}}{{end}}`)},
		"templates/partials/part.tmpl": &fstest.MapFile{Data: []byte(`{{define "part"}}part{{end}}`)},
		"assets/app.js":                &fstest.MapFile{Data: []byte("x")},
	}
	renderer, err := render.New(fsys, "")
	if err != nil {
		t.Fatalf("New が失敗しました: %v", err)
	}
	funcs := render.ViewFuncs("token-1", nil)
	view, err := renderer.Render("view", nil, funcs)
	if err != nil {
		t.Fatalf("Render が失敗しました: %v", err)
	}
	// markdown が nil のときはエスケープした <pre> で表示する。
	if got, want := view, "token-1|<pre>本文</pre>"; got != want {
		t.Fatalf("描画結果 = %q, want %q", got, want)
	}
	// 2 回目も同じテンプレートを複製して描画できる（Clone してから実行するため）。
	if _, err := renderer.Render("view", nil, funcs); err != nil {
		t.Fatalf("2 回目の Render が失敗しました: %v", err)
	}
}

// TestRenderUnknownTemplate は未定義のテンプレート名でエラーになることを固定する。
func TestRenderUnknownTemplate(t *testing.T) {
	renderer, err := render.New(testFS(), "")
	if err != nil {
		t.Fatalf("New が失敗しました: %v", err)
	}
	if _, err := renderer.Render("missing", nil, nil); err == nil {
		t.Fatal("未定義のテンプレートでエラーになりませんでした")
	}
}

// TestVisionBadge はビジョン非対応が判明しているモデルだけ印を返すことを固定する（R-PRV-13）。
func TestVisionBadge(t *testing.T) {
	fsys := testFS()
	fsys["templates/view.tmpl"] = &fstest.MapFile{Data: []byte(`{{define "view"}}{{vision_badge .}}{{end}}`)}
	renderer, err := render.New(fsys, "")
	if err != nil {
		t.Fatalf("New が失敗しました: %v", err)
	}
	funcs := render.ViewFuncs("token-1", nil)
	notVision := false
	tests := []struct {
		name  string
		model provider.Model
		want  string
	}{
		{name: "ビジョン対応", model: provider.Model{ID: "a", VisionSupported: new(true)}, want: ""},
		{name: "ビジョン非対応", model: provider.Model{ID: "b", VisionSupported: &notVision}, want: "画像入力非対応"},
		{name: "不明", model: provider.Model{ID: "c"}, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			view, err := renderer.Render("view", test.model, funcs)
			if err != nil {
				t.Fatalf("Render が失敗しました: %v", err)
			}
			if view != test.want {
				t.Fatalf("描画結果 = %q, want %q", view, test.want)
			}
		})
	}
}

// TestURL はハンドラ向けの URL 前置を固定する。
func TestURL(t *testing.T) {
	renderer, err := render.New(testFS(), "/base/")
	if err != nil {
		t.Fatalf("New が失敗しました: %v", err)
	}
	if got, want := renderer.URL("/sessions/1"), "/base/sessions/1"; got != want {
		t.Fatalf("URL = %q, want %q", got, want)
	}
}

// TestIcon は既知のアイコンを span で包み、未知の名前はコメントにすることを固定する。
func TestIcon(t *testing.T) {
	if got := string(render.Icon("arrow-left")); !strings.HasPrefix(got, `<span class="icon" aria-hidden="true">`) {
		t.Fatalf("既知のアイコン = %q", got)
	}
	if got := string(render.Icon("no-such-icon")); got != "<!-- unknown icon: no-such-icon -->" {
		t.Fatalf("未知のアイコン = %q", got)
	}
}

// TestTimeAgo は相対時刻の表示を固定する。
func TestTimeAgo(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		at   time.Time
		want string
	}{
		{name: "ゼロ値は空", at: time.Time{}, want: ""},
		{name: "1 分未満", at: now.Add(-30 * time.Second), want: "たった今"},
		{name: "分", at: now.Add(-3 * time.Minute), want: "3分前"},
		{name: "時間", at: now.Add(-2 * time.Hour), want: "2時間前"},
		{name: "日", at: now.Add(-3 * 24 * time.Hour), want: "3日前"},
		{name: "30 日以上は日付", at: now.Add(-40 * 24 * time.Hour), want: now.Add(-40 * 24 * time.Hour).Local().Format("2006-01-02")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := render.TimeAgo(test.at); got != test.want {
				t.Fatalf("TimeAgo = %q, want %q", got, test.want)
			}
		})
	}
}

// TestExcerpt は 1 行要約の整形を固定する。
func TestExcerpt(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		limit int
		want  string
	}{
		{name: "空白を詰める", text: "  あい\n うえ ", limit: 10, want: "あい うえ"},
		{name: "既定の長さで切る", text: strings.Repeat("あ", 100), limit: 0, want: strings.Repeat("あ", 80) + "…"},
		{name: "文字数で切る", text: "あいうえお", limit: 3, want: "あいう…"},
		{name: "上限以内はそのまま", text: "あい", limit: 3, want: "あい"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := render.Excerpt(test.text, test.limit); got != test.want {
				t.Fatalf("Excerpt = %q, want %q", got, test.want)
			}
		})
	}
}

// TestTitleShort はヘッダーのタイトル省略を固定する（40 文字超で末尾に …）。
func TestTitleShort(t *testing.T) {
	if got := render.TitleShort("あいうえお", 3); got != "あいう…" {
		t.Errorf("TitleShort = %q, want あいう…", got)
	}
	if got := render.TitleShort("あい", 40); got != "あい" {
		t.Errorf("TitleShort = %q, want あい", got)
	}
	if got := render.TitleShort(strings.Repeat("あ", 40), 40); got != strings.Repeat("あ", 40) {
		t.Errorf("TitleShort(ちょうど上限) = %q", got)
	}
	if got := render.TitleShort(strings.Repeat("あ", 45), 0); got != strings.Repeat("あ", 40)+"…" {
		t.Errorf("TitleShort(既定) = %q", got)
	}
}

// TestDict は部分テンプレートへ任意引数を渡す map の作り方を固定する。
//
// html/template はテンプレートへ 1 つの値しか渡せないため、page-head / site-header は
// `(dict "Title" ... "CSRF" true)` で引数を受け取る。キーが無い引数は省略を意味する。
func TestDict(t *testing.T) {
	values, err := render.Dict("Title", "Freeman", "CSRF", true, "Badge", "")
	if err != nil {
		t.Fatalf("Dict が失敗しました: %v", err)
	}
	if values["Title"] != "Freeman" || values["CSRF"] != true || values["Badge"] != "" {
		t.Fatalf("Dict = %+v", values)
	}
	if _, ok := values["Missing"]; ok {
		t.Error("指定していないキーが入っています")
	}
	if _, err := render.Dict("Title"); err == nil {
		t.Error("キーだけの引数がエラーになりません")
	}
	if _, err := render.Dict(1, "Freeman"); err == nil {
		t.Error("文字列でないキーがエラーになりません")
	}
}

// TestAssetURL は画像アセットの版付き URL を固定する。
//
// img の src はタグではなく URL で渡す必要があるため、asset（タグ）とは別に
// asset_url を用意している。ベースパスの前置と内容ハッシュの付与を確認する。
func TestAssetURL(t *testing.T) {
	fsys := fstest.MapFS{
		"templates/page.tmpl":          &fstest.MapFile{Data: []byte(`{{define "page"}}{{asset_url "assets/logo.png"}}|{{asset_url "assets/missing.png"}}{{end}}`)},
		"templates/partials/part.tmpl": &fstest.MapFile{Data: []byte(`{{define "part"}}part{{end}}`)},
		"assets/logo.png":              &fstest.MapFile{Data: []byte("png")},
	}
	renderer, err := render.New(fsys, "/base")
	if err != nil {
		t.Fatalf("New が失敗しました: %v", err)
	}
	page, err := renderer.Render("page", nil, nil)
	if err != nil {
		t.Fatalf("Render が失敗しました: %v", err)
	}
	if !regexp.MustCompile(`^/base/assets/logo\.png\?v=[0-9a-f]{8}\|$`).MatchString(page) {
		t.Errorf("asset_url の出力 = %q", page)
	}
}
