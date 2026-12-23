// Package markdown は会話本文の Markdown を HTML へ変換する。
//
// goldmark の WithUnsafe() は使わず、生の HTML は出力しない。さらに出力を bluemonday で
// サニタイズし、script・イベントハンドラ・危険な URL を除去する（A31）。
package markdown

import (
	"bytes"
	"html/template"
	"regexp"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
)

// Renderer は Markdown の変換器。並行して使える。
type Renderer struct {
	md     goldmark.Markdown
	policy *bluemonday.Policy
}

// New は変換器を作る。GFM の表・打ち消し線・自動リンクを有効にし、生 HTML は無効のままにする。
// 段落内の単一改行は <br> にする（HTML は改行を空白へ畳むため、そのままでは改行が消える）。
func New() *Renderer {
	// リンク・表・強調など表示に必要な要素だけを許可し、script / style / iframe は落とす。
	policy := bluemonday.UGCPolicy()
	// コードブロックの言語クラスは highlight.js の手掛かりになるため、language-* だけ許可する。
	policy.AllowAttrs("class").Matching(regexp.MustCompile(`^language-[A-Za-z0-9_+-]+$`)).OnElements("code")
	return &Renderer{
		md: goldmark.New(
			goldmark.WithExtensions(extension.GFM),
			goldmark.WithRendererOptions(html.WithHardWraps()),
		),
		policy: policy,
	}
}

// Render は Markdown をサニタイズ済みの HTML へ変換する。
//
// 変換に失敗した場合は、入力をエスケープした <pre> を返す（表示を止めない）。
func (r *Renderer) Render(source string) template.HTML {
	if source == "" {
		return ""
	}
	var buf bytes.Buffer
	if err := r.md.Convert([]byte(source), &buf); err != nil {
		return template.HTML("<pre>" + template.HTMLEscapeString(source) + "</pre>")
	}
	return template.HTML(r.policy.SanitizeBytes(buf.Bytes()))
}
