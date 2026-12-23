package markdown_test

import (
	"strings"
	"testing"

	"freeman/internal/web/markdown"
)

// TestRenderSanitizesScriptsAndHandlers は script とイベントハンドラを除去することを固定する（A31）。
func TestRenderSanitizesScriptsAndHandlers(t *testing.T) {
	renderer := markdown.New()
	html := string(renderer.Render("# 見出し\n\n<script>alert('xss')</script>\n\n" +
		"<img src=x onerror=\"alert(1)\">\n\n[危険](javascript:alert(1))\n\n**強調**"))

	for _, forbidden := range []string{"<script", "onerror", "javascript:"} {
		if strings.Contains(strings.ToLower(html), forbidden) {
			t.Fatalf("サニタイズ後に %q が残っています: %s", forbidden, html)
		}
	}
	if !strings.Contains(html, "<h1>見出し</h1>") {
		t.Fatalf("Markdown の見出しが変換されていません: %s", html)
	}
	if !strings.Contains(html, "<strong>強調</strong>") {
		t.Fatalf("強調が変換されていません: %s", html)
	}
}

// TestRenderKeepsSafeMarkup は通常のリンク・コードブロックを保持することを固定する。
func TestRenderKeepsSafeMarkup(t *testing.T) {
	renderer := markdown.New()
	html := string(renderer.Render("```go\nfmt.Println(\"hi\")\n```\n\n[example](https://example.com/)"))
	if !strings.Contains(html, "<pre><code class=\"language-go\">") {
		t.Fatalf("コードブロックが変換されていません: %s", html)
	}
	if !strings.Contains(html, `href="https://example.com/"`) {
		t.Fatalf("リンクが変換されていません: %s", html)
	}
	// 外部リンクは同じタブで開き、rel="nofollow" を付ける（target や noopener は付けない）。
	// 会話本文と引き継ぎ要約カードで扱いを揃えるため、ここで固定する。
	if !strings.Contains(html, `rel="nofollow"`) || strings.Contains(html, "target=") {
		t.Fatalf("リンクの属性が不正です: %s", html)
	}
}

// TestRenderKeepsSingleLineBreaks は段落内の改行が <br> になることを固定する。
func TestRenderKeepsSingleLineBreaks(t *testing.T) {
	renderer := markdown.New()
	html := string(renderer.Render("1行目\n2行目\n\n空行の後"))
	if !strings.Contains(html, "1行目<br>\n2行目") {
		t.Fatalf("段落内の改行が <br> になっていません: %q", html)
	}
	if !strings.Contains(html, "</p>\n<p>空行の後</p>") {
		t.Fatalf("空行が段落分けになっていません: %q", html)
	}
}

// TestRenderEscapesBrokenInput は空文字と長大な入力を安全に扱うことを固定する。
func TestRenderEscapesBrokenInput(t *testing.T) {
	renderer := markdown.New()
	if got := string(renderer.Render("")); got != "" {
		t.Fatalf("空文字の変換 = %q, want 空", got)
	}
	if got := string(renderer.Render("<b>装飾</b>")); strings.Contains(got, "<b>") {
		t.Fatalf("生 HTML が残っています: %s", got)
	}
}
