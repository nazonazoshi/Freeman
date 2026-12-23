package handler

import (
	"os"
	"strings"
	"testing"
)

// TestSessionTemplateHeaderButtons は実行中無効化の目印がヘッダーの
// タイトル変更ボタンと削除ボタンに付くことを固定する（R-SES-9a）。
func TestSessionTemplateHeaderButtons(t *testing.T) {
	content, err := os.ReadFile("../../../web/templates/session.html.tmpl")
	if err != nil {
		t.Fatalf("テンプレートが読めません: %v", err)
	}
	tmpl := string(content)
	if got := strings.Count(tmpl, "data-disable-while-running"); got != 2 {
		t.Fatalf("data-disable-while-running の出現回数 = %d, want 2", got)
	}
	for _, want := range []string{
		`id="rename-open"`,
		`title="{{t "session.rename_open"}}"`,
		`title="{{t "session.delete"}}"`,
		`aria-label="{{t "session.delete"}}"`,
	} {
		if !strings.Contains(tmpl, want) {
			t.Errorf("テンプレートに %q がありません", want)
		}
	}
	// 未使用だった削除フォームの id は生やさない。
	if strings.Contains(tmpl, "session-delete-form") {
		t.Error("未使用の session-delete-form id が残っています")
	}
}

// TestSessionHeaderOptionsIsRightmost は、オプションボタンがヘッダーの
// 一番右（削除ボタンより後）に置かれていることを固定する。
func TestSessionHeaderOptionsIsRightmost(t *testing.T) {
	content, err := os.ReadFile("../../../web/templates/session.html.tmpl")
	if err != nil {
		t.Fatalf("テンプレートが読めません: %v", err)
	}
	tmpl := string(content)
	options := strings.Index(tmpl, `{{template "header-options"}}`)
	remove := strings.Index(tmpl, `title="{{t "session.delete"}}"`)
	if options < 0 || remove < 0 {
		t.Fatal("header-options または削除ボタンが見つかりません")
	}
	if options < remove {
		t.Error("オプションボタンが削除ボタンより左にあります（一番右に置いてください）")
	}
}

// TestSessionMenuBetweenTopAndTitle は既存セッションメニューが TOP ボタンの右・
// タイトルの左に置かれ、サブエージェント画面には出ないことを固定する。
func TestSessionMenuBetweenTopAndTitle(t *testing.T) {
	content, err := os.ReadFile("../../../web/templates/session.html.tmpl")
	if err != nil {
		t.Fatalf("テンプレートが読めません: %v", err)
	}
	tmpl := string(content)
	if got := strings.Count(tmpl, `id="session-menu-root"`); got != 1 {
		t.Fatalf("session-menu-root の出現回数 = %d, want 1（通常セッション画面だけ）", got)
	}
	top := strings.Index(tmpl, `{{template "header-back"}}`)
	menu := strings.Index(tmpl, `id="session-menu-root"`)
	title := strings.Index(tmpl, `id="session-title"`)
	if top < 0 || menu < 0 || title < 0 {
		t.Fatalf("位置確認用の要素が見つかりません: top=%d menu=%d title=%d", top, menu, title)
	}
	if top >= menu || menu >= title {
		t.Errorf("並びが TOP(%d) → メニュー(%d) → タイトル(%d) になっていません", top, menu, title)
	}
}

// TestSessionRenameFormOverlaysTitle は、タイトル編集の入力欄がタイトルの上に
// 重ねて出る配置（absolute で position 付きの親の中）であることを固定する。
func TestSessionRenameFormOverlaysTitle(t *testing.T) {
	content, err := os.ReadFile("../../../web/templates/session.html.tmpl")
	if err != nil {
		t.Fatalf("テンプレートが読めません: %v", err)
	}
	tmpl := string(content)
	index := strings.Index(tmpl, `id="rename-form"`)
	if index < 0 {
		t.Fatal("rename-form がありません")
	}
	form := tmpl[index:]
	if end := strings.Index(form, ">"); end >= 0 {
		form = form[:end]
	}
	for _, want := range []string{"absolute", "top-1/2", "-translate-y-1/2", "z-20", "bg-surface-900"} {
		if !strings.Contains(form, want) {
			t.Errorf("rename-form に %q がありません（タイトルへ重ねて表示する配置）: %s", want, form)
		}
	}
	title := strings.Index(tmpl, `id="session-title"`)
	if title < 0 || title > index {
		t.Error("rename-form がタイトルより前にあります（タイトルの上に重ねてください）")
	}
}
