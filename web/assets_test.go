package web_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"freeman/web"
)

// classInSource は、あるファイルの class 属性 1 つ分の値。
type classInSource struct {
	path  string
	value string
}

// templateClasses は templates/ 配下の class="..." の値を列挙する。
func templateClasses(t *testing.T) []classInSource {
	t.Helper()
	classAttr := regexp.MustCompile(`class="([^"]*)"`)
	var classes []classInSource
	for path, source := range templateSources(t) {
		for _, match := range classAttr.FindAllStringSubmatch(source, -1) {
			classes = append(classes, classInSource{path: path, value: match[1]})
		}
	}
	if len(classes) == 0 {
		t.Fatal("テンプレートに class 属性がありません")
	}
	sort.Slice(classes, func(i, j int) bool {
		if classes[i].path != classes[j].path {
			return classes[i].path < classes[j].path
		}
		return classes[i].value < classes[j].value
	})
	return classes
}

// hasClassName は class 属性の値に、その名前のクラスが含まれるかを返す。
func hasClassName(classValue, name string) bool {
	for _, token := range strings.Fields(classValue) {
		if token == name {
			return true
		}
	}
	return false
}

// containsClassName は、いずれかの class 属性の値に、その名前のクラスがあるかを返す。
func containsClassName(classValues []string, name string) bool {
	for _, value := range classValues {
		if hasClassName(value, name) {
			return true
		}
	}
	return false
}

// isToolRowClass は、ツール実行の行（tool / tool-group）のクラスかを返す。
func isToolRowClass(classValue string) bool {
	return hasClassName(classValue, "tool") || hasClassName(classValue, "tool-group")
}

// svelteSources は frontend/src/chat 配下の .svelte / .ts を読む。
// S1-3 でチャット描画は Svelte へ移ったため、旧 chat.js の静的結線テストは
// Svelte ソース＋ビルド済み chat.js の存在確認へ置き換える。
func svelteSources(t *testing.T) string {
	t.Helper()
	root := "../frontend/src/chat"
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".svelte") || strings.HasSuffix(path, ".ts") {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			b.Write(data)
			b.WriteString("\n")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Svelte ソースを読めませんでした: %v", err)
	}
	if b.Len() == 0 {
		t.Fatal("Svelte ソースがありません")
	}
	return b.String()
}

// chatJSSource は埋め込んだ（ビルド済み）chat.js の内容を返す。
func chatJSSource(t *testing.T) string {
	t.Helper()
	data, err := web.FS.ReadFile("assets/chat.js")
	if err != nil {
		t.Fatalf("chat.js を読めませんでした: %v", err)
	}
	return string(data)
}

// TestPanelAndMutedMatchSvelte は、panel / muted がテンプレートと Svelte で
// 同じ意味のクラスとして使われていることを固定する。
func TestPanelAndMutedMatchSvelte(t *testing.T) {
	classes := templateClasses(t)
	templateValues := make([]string, 0, len(classes))
	for _, class := range classes {
		templateValues = append(templateValues, class.value)
	}
	source := svelteSources(t)
	classAttr := regexp.MustCompile(`class="([^"]*)"`)
	var svValues []string
	for _, match := range classAttr.FindAllStringSubmatch(source, -1) {
		svValues = append(svValues, match[1])
	}
	// 動的クラス（{...} 付き）は class="..." には現れないため、生文字列でも探す。
	for _, name := range []string{"panel", "muted"} {
		if !containsClassName(templateValues, name) && !strings.Contains(source, name) {
			t.Errorf("テンプレートに %s クラスがありません", name)
		}
		if !containsClassName(svValues, name) && !strings.Contains(source, name) {
			t.Errorf("Svelte ソースに %s クラスがありません", name)
		}
	}
	const legacyPanel = "rounded-box border border-surface-700 bg-surface-950"
	for _, class := range classes {
		if isToolRowClass(class.value) {
			continue
		}
		if strings.Contains(class.value, legacyPanel) {
			t.Errorf("%s のクラスに旧表記 %q が残っています（panel へ置換してください）", class.path, legacyPanel)
		}
		if hasClassName(class.value, "opacity-60") {
			t.Errorf("%s のクラスに opacity-60 が残っています（muted へ置換してください）", class.path)
		}
	}
}

// TestChatUsesJSONRefetch は、完了時の再描画が HTML 断片ではなく JSON 再取得であることを固定する。
func TestChatUsesJSONRefetch(t *testing.T) {
	source := svelteSources(t)
	for _, want := range []string{"Accept: \"application/json\"", "replaceFromDTO"} {
		if !strings.Contains(source, want) {
			t.Errorf("Svelte ソースに %q がありません（完了時の JSON 再取得が壊れています）", want)
		}
	}
	for _, unwanted := range []string{"HX-Target"} {
		if strings.Contains(source, unwanted) {
			t.Errorf("Svelte ソースに旧来の %q が残っています", unwanted)
		}
	}
}

// TestChatLiveToolIsNotExpandable は、実行中のツール実行を開けないことを固定する。
//
// 検査対象はツール行そのもの（ToolRun / ToolGroup）だけに絞る。
// 実行中ターンで作業ログ全体を初期展開する処理（MessageList）と、
// 会話内検索で閉じた作業ログ内の一致箇所を開く処理（ChatTools の
// `el.open = true`）は別機能であり、ツール行の自動展開ではないため対象外とする。
func TestChatLiveToolIsNotExpandable(t *testing.T) {
	for _, component := range []string{"ToolRun.svelte", "ToolGroup.svelte"} {
		path := filepath.Join("../frontend/src/chat/components", component)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s を読めませんでした: %v", component, err)
		}
		source := string(data)
		if !strings.Contains(source, "preventDefault") {
			t.Errorf("%s に実行中のツール行を開けない処理がありません", component)
		}
		for _, unwanted := range []string{"open = true", ".open =", " open=", "open={"} {
			if strings.Contains(source, unwanted) {
				t.Errorf("%s が実行中のツール行を自動展開しています: %q", component, unwanted)
			}
		}
	}
}

// TestChatInterleavesTextAndTools は、本文とツール実行を blocks 順に描くことを固定する。
func TestChatInterleavesTextAndTools(t *testing.T) {
	source := svelteSources(t)
	if !strings.Contains(source, "msg.blocks") {
		t.Error("MessageList が blocks 順に描いていません")
	}
}

// TestChatFollowsBottom は、末尾追従（上スクロールで停止、送信で再開）を固定する。
func TestChatFollowsBottom(t *testing.T) {
	source := svelteSources(t)
	for _, want := range []string{"followBottom", "nearBottom", "scrollToBottom"} {
		if !strings.Contains(source, want) {
			t.Errorf("Svelte ソースに %q がありません", want)
		}
	}
	if strings.Contains(source, `behavior: "smooth"`) {
		t.Error("smooth スクロールを使っています（ストリーミング中に追従が遅れます）")
	}
}

// TestChatToolGroup は、連続するツール実行を 1 つの見出しにまとめることを固定する。
func TestChatToolGroup(t *testing.T) {
	source := svelteSources(t)
	for _, want := range []string{"ToolGroup", "group.runs.length === 1"} {
		if !strings.Contains(source, want) {
			t.Errorf("Svelte ソースに %q がありません", want)
		}
	}
}

// TestChatPhaseIndicator は、実行中表示が処理段階で切り替わることを固定する。
func TestChatPhaseIndicator(t *testing.T) {
	source := svelteSources(t)
	for _, want := range []string{"action.phase.model", "action.phase.tool", "action.phase.preparing"} {
		if !strings.Contains(source, want) {
			t.Errorf("Svelte ソースに %q がありません", want)
		}
	}
}

// TestNoComposerHint は、入力欄下に「文字まで」や操作の完了メッセージを出す
// ヒント表示が戻っていないことを固定する。
func TestNoComposerHint(t *testing.T) {
	for _, unwanted := range []string{"composer-hint", "文字まで", "差し込みました", "追記しました"} {
		if strings.Contains(svelteSources(t), unwanted) {
			t.Errorf("Svelte ソースに不要なヒント表記 %q が残っています", unwanted)
		}
		if strings.Contains(chatJSSource(t), unwanted) {
			t.Errorf("chat.js に不要なヒント表記 %q が残っています", unwanted)
		}
	}
	for path, tmpl := range templateSources(t) {
		if strings.Contains(tmpl, "composer-hint") {
			t.Errorf("%s に composer-hint が残っています", path)
		}
	}
}

// topSvelteSource はトップ画面の Svelte ソース（Top/Tabs）を連結して返す。
func topSvelteSource(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, name := range []string{"Top.svelte"} {
		data, err := os.ReadFile(filepath.Join("..", "frontend", "src", "top", name))
		if err != nil {
			t.Fatalf("%s を読めませんでした: %v", name, err)
		}
		b.Write(data)
		b.WriteString("\n")
	}
	data, err := os.ReadFile(filepath.Join("..", "frontend", "src", "ui", "Tabs.svelte"))
	if err != nil {
		t.Fatalf("Tabs.svelte を読めませんでした: %v", err)
	}
	b.Write(data)
	return b.String()
}

// TestSessionRunningTabIndicator は、非表示タブでも分かるよう実行中に
// ファビコンへ印を付ける処理を Top.svelte が配線し、タイトルは変えないことを固定する。
// ファビコン自体の挙動は frontend/src/top/favicon.test.ts で検証する。
func TestSessionRunningTabIndicator(t *testing.T) {
	source := topSvelteSource(t)
	for _, want := range []string{"updateTabIndicator", "favicon", "createFaviconController"} {
		if !strings.Contains(source, want) {
			t.Errorf("Top.svelte に %q がありません（タブ非表示時の実行中表示が壊れています）", want)
		}
	}
	if strings.Contains(source, "●実行中") || strings.Contains(source, "document.title =") {
		t.Error("Top.svelte がタイトルを書き換えています（ファビコンのみで示す方針）")
	}
}

// TestSessionRunningGroupTabIndicator は、タブの実行中印（.tab-running）が
// Tabs.svelte にあり、タブに件数バッジが残っていないことを固定する。
func TestSessionRunningGroupTabIndicator(t *testing.T) {
	t.Parallel()
	source := topSvelteSource(t)
	for _, want := range []string{"tab-running inline-flex items-center", `hidden={!item.running}`, `"knife"`} {
		if !strings.Contains(source, want) {
			t.Errorf("Tabs.svelte のタブ実行中印 %q がありません", want)
		}
	}
	if strings.Contains(source, "badge-ghost badge-xs") {
		t.Error("タブに件数バッジが残っています")
	}
	// Top 側は親行の running（activeTurns）からタブの running を組み立てる。
	for _, want := range []string{"session-running", "session-idle", "activeTurns"} {
		if !strings.Contains(source, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
}

// TestBuiltChatJSExists は、ビルド済み chat.js が埋め込まれていることを固定する。
func TestBuiltChatJSExists(t *testing.T) {
	if len(chatJSSource(t)) == 0 {
		t.Fatal("ビルド済み chat.js が空です")
	}
}

// TestBFcacheReloadScript は、bfcache から復元されたページを再読み込みする
// スクリプトが全ページの head から読み込まれることを固定する。
//
// Chrome 116 以降は Cache-Control: no-store でも bfcache に保存されるため、
// ビルド後に戻る操作をすると古い HTML・古い chat.js のまま表示される。
func TestBFcacheReloadScript(t *testing.T) {
	layout, err := web.FS.ReadFile("templates/partials/layout.part.tmpl")
	if err != nil {
		t.Fatalf("layout.part.tmpl を読めませんでした: %v", err)
	}
	if !strings.Contains(string(layout), `{{asset "assets/bfcache-reload.js"}}`) {
		t.Error("page-head に bfcache-reload.js の読み込みがありません")
	}
	js, err := web.FS.ReadFile("assets/bfcache-reload.js")
	if err != nil {
		t.Fatalf("bfcache-reload.js を読めませんでした: %v", err)
	}
	for _, want := range []string{`"pageshow"`, "event.persisted", "location.reload()"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("bfcache-reload.js に %q がありません", want)
		}
	}
}
