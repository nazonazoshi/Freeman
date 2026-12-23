package web_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"freeman/web"
)

// templateSources は templates/ 配下の全ファイルをパスをキーにして返す。
//
// ページを増やしたときに共通部分の検査から漏れないよう、対象を列挙して読む。
func templateSources(t *testing.T) map[string]string {
	t.Helper()
	sources := make(map[string]string)
	err := fs.WalkDir(web.FS, "templates", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := web.FS.ReadFile(path)
		if err != nil {
			return err
		}
		sources[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("テンプレートを列挙できませんでした: %v", err)
	}
	if len(sources) == 0 {
		t.Fatal("テンプレートがありません")
	}
	return sources
}

// TestHeadIsDefinedOnce は、<head> を layout.part.tmpl だけが定義していることを固定する。
//
// head をページごとに書くと、meta やアセットの追加が 1 ページだけ漏れる。共通化した
// こと自体を検査し、ページ側へ写しが戻る事故を止める。<header> は別の要素なので、
// タグ名の直後が空白か ">" のものだけを数える。
func TestHeadIsDefinedOnce(t *testing.T) {
	const layout = "templates/partials/layout.part.tmpl"
	sources := templateSources(t)
	if _, ok := sources[layout]; !ok {
		t.Fatalf("%s がありません", layout)
	}
	headTag := regexp.MustCompile(`<head[\s>]`)
	for path, source := range sources {
		count := len(headTag.FindAllStringIndex(source, -1))
		if path == layout {
			if count != 1 {
				t.Errorf("%s の <head> が %d 個です（1 個にしてください）", path, count)
			}
			continue
		}
		if count != 0 {
			t.Errorf("%s が <head> を定義しています（%s へ集約してください）", path, layout)
		}
	}
}

// TestPagesHaveSkipLinkAndMain は、各ページが本文へ移動するスキップリンクと main の id を持つ
// （options ページは共通 partial options-body に持つ）ことを固定する。
//
// スキップリンクはキーボード利用者がヘッダーの操作群を飛ばす唯一の手段で、リンク先の
// id が無いと機能しない。ページを増やすときも同じ組み合わせを保つ。
func TestPagesHaveSkipLinkAndMain(t *testing.T) {
	pages := []string{
		"templates/index.html.tmpl",
		"templates/session.html.tmpl",
		"templates/options-prompt.html.tmpl",
		"templates/options-providers.html.tmpl",
		"templates/error.html.tmpl",
	}
	sources := templateSources(t)
	checkCommon := func(path, source string) {
		t.Helper()
		if !strings.Contains(source, `class="skip-link"`) {
			t.Errorf("%s にスキップリンクがありません", path)
		}
		if !strings.Contains(source, `href="#main"`) {
			t.Errorf("%s のスキップリンクが #main を指していません", path)
		}
		if !strings.Contains(source, `id="main"`) {
			t.Errorf("%s に id=\"main\" がありません", path)
		}
	}
	// options ページは共通 partial に外枠を持つ。
	const optionsPartial = "templates/partials/options-page.part.tmpl"
	if source, ok := sources[optionsPartial]; ok {
		checkCommon(optionsPartial, source)
	} else {
		t.Errorf("%s がありません", optionsPartial)
	}
	for _, path := range pages {
		source, ok := sources[path]
		if !ok {
			t.Errorf("%s がありません", path)
			continue
		}
		if strings.HasPrefix(path, "templates/options-") {
			if !strings.Contains(source, `{{template "options-body"`) {
				t.Errorf("%s が共通 partial options-body を呼んでいません", path)
			}
			continue
		}
		checkCommon(path, source)
	}
}

// TestIndexHasOneH1 は、トップ画面の h1 がちょうど 1 つであることを固定する。
//
// h1 はページの主見出しで、複数あると読み上げの目次が分裂する。<header> や h2 以降を
// 数えないよう、タグ名の直後が空白か ">" の <h1 だけを数える。
// P1-2 で本体は Svelte 側（shell には読み込み中プレースホルダのみ）へ移ったため、
// 対象は frontend/src/top/Top.svelte とする。
func TestIndexHasOneH1(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "frontend", "src", "top", "Top.svelte"))
	if err != nil {
		t.Fatalf("Top.svelte を読めませんでした: %v", err)
	}
	h1 := regexp.MustCompile(`<h1[\s>]`)
	if got := len(h1.FindAllStringIndex(string(data), -1)); got != 1 {
		t.Errorf("Top.svelte の <h1> が %d 個です（1 個にしてください）", got)
	}
	// shell 側に h1 を残さない（Svelte 側で描く）。
	if got := len(h1.FindAllStringIndex(templateSources(t)["templates/index.html.tmpl"], -1)); got != 0 {
		t.Errorf("index shell の <h1> が %d 個残っています（Svelte 側で描く）", got)
	}
}

// TestToolRunIsCollapsedByDefault は、ツール実行の行を既定で閉じていることを固定する。
//
// 失敗した実行まで自動展開すると、grep の一致 0 件（exit code 1）のような正常な結果が
// 画面いっぱいに開き、利用者が毎回それを読み飛ばすことになる。開くかどうかは利用者に
// 任せ、状態は要約行のバッジ（失敗 / 完了）で示す。
// svelteComponentSource は frontend/src/chat/components/<name> を読む。
func svelteComponentSource(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "frontend", "src", "chat", "components", name))
	if err != nil {
		t.Fatalf("%s を読めませんでした: %v", name, err)
	}
	return string(data)
}

func TestToolRunIsCollapsedByDefault(t *testing.T) {
	// S1-4: ツール行は Svelte（ToolRun.svelte）で描く。既定で閉じていることと
	// 失敗バッジをソースで固定する（旧 conversation.part.tmpl の二重実装は除去済み）。
	body := svelteComponentSource(t, "ToolRun.svelte")
	details := body
	if index := strings.Index(details, "<details"); index >= 0 {
		details = details[index:]
		if closeIndex := strings.Index(details, ">"); closeIndex >= 0 {
			details = details[:closeIndex]
		}
	} else {
		t.Fatal("ToolRun.svelte に details がありません")
	}
	if strings.Contains(details, " open") || strings.Contains(details, "open=") {
		t.Errorf("tool-run の details が自動展開されています: %s", details)
	}
	if !strings.Contains(body, "badge-error") {
		t.Error("tool-run が失敗をバッジで示していません")
	}
}

// TestSessionHeaderRenameIsCollapsed は、タイトル変更の入力欄が既定で隠れていることを固定する。
//
// 入力欄を常時表示すると、狭い画面でヘッダーが埋まってタイトルが読めなくなる。
// 変更は鉛筆ボタンで開き、閉じるボタンで元へ戻す（Chat.svelte が hidden を切り替える）。
func TestSessionHeaderRenameIsCollapsed(t *testing.T) {
	data, err := web.FS.ReadFile("templates/session.html.tmpl")
	if err != nil {
		t.Fatalf("テンプレートを読めませんでした: %v", err)
	}
	page := string(data)
	form := ""
	if index := strings.Index(page, `id="rename-form"`); index >= 0 {
		start := strings.LastIndex(page[:index], "<form")
		end := strings.Index(page[index:], "</form>")
		if start >= 0 && end >= 0 {
			form = page[start : index+end+len("</form>")]
		}
	}
	if form == "" {
		t.Fatal("rename-form がありません")
	}
	if !strings.Contains(form, "hidden") {
		t.Errorf("rename-form が常時表示されています: %s", form)
	}
	// ヘッダーのタイトルは JS が差し替えられるよう id を持つ。
	if !strings.Contains(page, `id="session-title"`) {
		t.Error("ヘッダーのタイトルに id がありません")
	}
	if !strings.Contains(page, `id="rename-open"`) {
		t.Error("タイトル変更を開くボタンがありません")
	}
	if !strings.Contains(form, `w-64`) || !strings.Contains(form, `sm:w-96`) {
		t.Error("タイトル編集欄の幅が十分に確保されていません")
	}
	copyButton := strings.Index(page, `id="session-id-copy"`)
	deleteForm := strings.Index(page, `action="{{url (print "/sessions/" .Session.ID "/delete")}}"`)
	if copyButton < 0 || deleteForm < 0 || copyButton > deleteForm {
		t.Error("セッションIDのコピーボタンが削除フォームの前にありません")
	}
}

// TestToolGroupIsCollapsedByDefault は、連続するツール実行の見出しも既定で閉じていることを
// 固定する。見出しを開いたままにすると、グループ化した意味がなくなる。
func TestToolGroupIsCollapsedByDefault(t *testing.T) {
	body := svelteComponentSource(t, "ToolGroup.svelte")
	if !strings.Contains(body, `<details class="collapse collapse-arrow tool-group`) {
		t.Errorf("tool-group が collapse の details ではありません")
	}
	if !strings.Contains(body, "data-group-badge") {
		t.Error("tool-group が件数と状態の更新用属性を持っていません")
	}
	// 旧二重実装テンプレートが戻っていないこと。
	if _, err := web.FS.ReadFile("templates/partials/conversation.part.tmpl"); err == nil {
		t.Error("conversation.part.tmpl が残っています（Svelte 化済みのはず）")
	}
}

// TestSettingsSelectTextDoesNotOverlapArrow は、長いモデル名が右端の ▼ に
// 重ならないことを固定する。Chrome の base-select では selectedcontent が
// 無いと選択中テキストの切り詰めが効かず、padding を広げても文字列が
// 矢印の下まで伸びる（app.css の .settings-panel .select 参照）。
func TestSettingsSelectTextDoesNotOverlapArrow(t *testing.T) {
	body := svelteComponentSource(t, "Settings.svelte")
	if strings.Count(body, "<selectedcontent>") != 2 {
		t.Errorf("Settings.svelte の selectedcontent が %d 個です（モデルと Thinking Level の両方に必要です）", strings.Count(body, "<selectedcontent>"))
	}
	css, err := os.ReadFile(filepath.Join("..", "frontend", "src", "styles", "markdown.css"))
	if err != nil {
		t.Fatalf("styles/markdown.css を読めませんでした: %v", err)
	}
	for _, want := range []string{".settings-panel .select {", "appearance: none;", "& selectedcontent {"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("styles/markdown.css に %q がありません（モデル名が ▼ に重なります）", want)
		}
	}
}

// TestComposerSticksToViewportBottom は、改行で textarea が伸びても
// 送信ボタンが画面下からはみ出さないこと、およびエラー表示が
// 作曲欄と同じ下端固定のまとまりの中にあることを固定する。
//
// 作曲欄はページ全体スクロールの中で通常配置だと、会話が長いときに
// 画面の外（文書の下の方）にあり、field-sizing-content で伸びるたびに
// さらに下へ押し出される。sticky bottom-3 のラッパー（Chat.svelte）で
// 画面下端に張り付けて防ぐ（headless Chrome で位置を実測済み。
// app.css の #composer.dragging 参照）。
func TestComposerSticksToViewportBottom(t *testing.T) {
	composer := svelteComponentSource(t, "Composer.svelte")
	if strings.Contains(composer, "sticky") {
		t.Error("Composer.svelte に sticky が残っています（Chat.svelte のラッパーへ移動済み）")
	}
	chat := svelteComponentSource(t, "Chat.svelte")
	marker := `class="sticky bottom-3 z-10 mx-3 mt-auto mb-3 flex flex-col gap-2"`
	idx := strings.Index(chat, marker)
	if idx < 0 {
		t.Fatal("Chat.svelte に作曲欄の sticky ラッパーがありません（改行で送信ボタンが画面下へ押し出されます）")
	}
	tail := chat[idx:]
	for _, want := range []string{`role="alert"`, `data-subagent-readonly`, "<Composer"} {
		if !strings.Contains(tail, want) {
			t.Errorf("下端固定のまとまりに %q がありません（エラーが会話の先頭に戻ると見落とします）", want)
		}
	}
	if strings.Contains(chat[:idx], `role="alert"`) {
		t.Error("Chat.svelte の sticky ラッパーより前に role=\"alert\" が残っています（エラーが画面外に出ます）")
	}
}

// TestSessionHeaderTitleDoesNotWrap は、ヘッダーのタイトル領域が幅を取りすぎて
// 右側のボタンが次の行へ押し出されないことを固定する。
//
// 幅を占有するとヘッダーが 2 行以上に折り返し、sticky のヘッダー高さが固定値
// （lg:top-16）を超えてサイドバーの先頭に重なる。
func TestSessionHeaderTitleDoesNotWrap(t *testing.T) {
	data, err := web.FS.ReadFile("templates/session.html.tmpl")
	if err != nil {
		t.Fatalf("テンプレートを読めませんでした: %v", err)
	}
	page := string(data)
	// grow（flex-grow:1）だけだと、min-w-0 でも内容の幅を要求して折り返す。
	// basis-0（flex-basis:0）で幅の取り合いを 0 から始める。
	if !strings.Contains(page, `class="min-w-0 flex-1 basis-0"`) {
		t.Error("ヘッダーのタイトル領域に basis-0 がありません（右側のボタンが折り返します）")
	}
}

// TestSiteHeaderSticksToViewportTop は、site-header（TOP / オプション / エラー）が
// session 画面と同じく画面上端へ固定されることを固定する。
//
// 固定されていないと、サイドバーの lg:top-16（navbar の min-height 4rem）が
// 宙に浮き、スクロールでヘッダーが消えてしまう。
func TestSiteHeaderSticksToViewportTop(t *testing.T) {
	data, err := web.FS.ReadFile("templates/partials/layout.part.tmpl")
	if err != nil {
		t.Fatalf("テンプレートを読めませんでした: %v", err)
	}
	marker := `<header class="sticky top-0 z-10 border-b border-surface-700 bg-surface-900/95 backdrop-blur">`
	if !strings.Contains(string(data), marker) {
		t.Errorf("site-header に上端固定の指定 %q がありません（ヘッダーが画面上端へ固定されません）", marker)
	}
}

// TestPageTitlePutsAppNameFirst は、タブのタイトルが「Freeman - ページ名」の順で
// 揃っていることを固定する。
//
// セッション画面のタイトルは、最初の応答で付く自動タイトルを chat.js が
// document.title へ書き戻す。サーバ描画と JS で順序が食い違うと、応答が返った
// 時点でタブ名が入れ替わる。
func TestPageTitlePutsAppNameFirst(t *testing.T) {
	sources := templateSources(t)
	for path, source := range sources {
		if !strings.Contains(source, `{{template "page-head"`) {
			continue
		}
		for _, line := range strings.Split(source, "\n") {
			if !strings.Contains(line, `{{template "page-head"`) {
				continue
			}
			if !strings.Contains(line, `"Freeman`) {
				t.Errorf("%s: ページタイトルが Freeman で始まっていません: %s", path, line)
			}
		}
	}

	// S1-3 でタイトル同期は Chat.svelte へ移った。ビルド済み chat.js は minify されるため
	// Svelte ソースで代入形式を固定する。
	script := svelteSources(t)
	assign := regexp.MustCompile("document\\.title = `([^`]*)`").FindStringSubmatch(script)
	if assign == nil {
		t.Fatal("chat.js に document.title の代入がありません")
	}
	if !strings.HasPrefix(assign[1], "Freeman - ") {
		t.Errorf("chat.js のタイトル = %q, want \"Freeman - ${title}\"", assign[1])
	}
}
