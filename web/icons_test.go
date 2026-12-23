package web_test

import (
	"strings"
	"testing"

	"freeman/web"
)

// TestIconReturnsEmbeddedSVG は埋め込んだ SVG が読めることを確認する。
func TestIconReturnsEmbeddedSVG(t *testing.T) {
	svg, ok := web.Icon("trash")
	if !ok {
		t.Fatal("trash アイコンを読めませんでした")
	}
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "currentColor") {
		t.Errorf("SVG の内容が想定と違います: %q", svg)
	}
}

// TestIconRejectsTraversal は埋め込み外のパスを読ませないことを確認する。
func TestIconRejectsTraversal(t *testing.T) {
	for _, name := range []string{"", "../embed", "assets/icons/trash", "trash.svg", `..\trash`} {
		if _, ok := web.Icon(name); ok {
			t.Errorf("Icon(%q) が成功しました。未知の名前は失敗させてください", name)
		}
	}
}
