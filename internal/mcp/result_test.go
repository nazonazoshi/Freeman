package mcp

import (
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestFlattenResultTextContents は text の連結を固定する（§12.6）。
func TestFlattenResultTextContents(t *testing.T) {
	outcome := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
		&sdkmcp.TextContent{Text: "1 行目"},
		&sdkmcp.TextContent{Text: "2 行目"},
	}}, 0)
	if outcome.Failed {
		t.Error("Failed = true, want false")
	}
	if want := "1 行目\n\n2 行目"; outcome.Text != want {
		t.Fatalf("Text = %q, want %q", outcome.Text, want)
	}
}

// TestFlattenResultNonTextContents は text 以外の content の表記を固定する（§12.6）。
func TestFlattenResultNonTextContents(t *testing.T) {
	tests := []struct {
		name    string
		content sdkmcp.Content
		want    string
	}{
		{
			name:    "image",
			content: &sdkmcp.ImageContent{MIMEType: "image/png", Data: []byte("QUJDRA==")},
			want:    "[image: image/png, 4 bytes]",
		},
		{
			name:    "audio",
			content: &sdkmcp.AudioContent{MIMEType: "audio/wav", Data: []byte("QUJD")},
			want:    "[audio: audio/wav, 3 bytes]",
		},
		{
			name: "resource（本文あり）",
			content: &sdkmcp.EmbeddedResource{Resource: &sdkmcp.ResourceContents{
				URI:  "file:///tmp/a.txt",
				Text: "本文です",
			}},
			want: "[resource: file:///tmp/a.txt]\n本文です",
		},
		{
			name:    "resource（本文なし）",
			content: &sdkmcp.EmbeddedResource{Resource: &sdkmcp.ResourceContents{URI: "file:///tmp/b.bin"}},
			want:    "[resource: file:///tmp/b.bin]",
		},
		{
			name:    "resource_link",
			content: &sdkmcp.ResourceLink{URI: "https://example.com/doc"},
			want:    "[resource_link: https://example.com/doc]",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outcome := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{
				Content: []sdkmcp.Content{test.content},
			}, 0)
			if outcome.Text != test.want {
				t.Fatalf("Text = %q, want %q", outcome.Text, test.want)
			}
		})
	}
}

// TestFlattenResultStructured は structuredContent が本文末尾に付くことを固定する（§12.6）。
func TestFlattenResultStructured(t *testing.T) {
	outcome := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{
		Content:           []sdkmcp.Content{&sdkmcp.TextContent{Text: "本文"}},
		StructuredContent: map[string]any{"count": 2},
	}, 0)
	want := "本文\n\n<structured>{\"count\":2}</structured>"
	if outcome.Text != want {
		t.Fatalf("Text = %q, want %q", outcome.Text, want)
	}
}

// TestFlattenResultIsError は isError の扱いを固定する（§12.6）。
func TestFlattenResultIsError(t *testing.T) {
	outcome := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "権限がありません"}},
		IsError: true,
	}, 0)
	if !outcome.Failed {
		t.Error("Failed = false, want true")
	}
	if outcome.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", outcome.ExitCode)
	}
	if want := "ERROR: 権限がありません"; outcome.Text != want {
		t.Fatalf("Text = %q, want %q", outcome.Text, want)
	}

	empty := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{IsError: true}, 0)
	if want := "ERROR: mcp__docs__read (no content)"; empty.Text != want {
		t.Fatalf("内容なしの isError = %q, want %q", empty.Text, want)
	}
	if !empty.Failed {
		t.Error("内容なしの isError で Failed = false")
	}
}

// TestFlattenResultEmpty は内容が空のときの文言を固定する（§12.6）。
func TestFlattenResultEmpty(t *testing.T) {
	for _, result := range []*sdkmcp.CallToolResult{{}, nil} {
		outcome := flattenResult("mcp__docs__read", result, 0)
		if want := "OK: mcp__docs__read (no content)"; outcome.Text != want {
			t.Fatalf("Text = %q, want %q", outcome.Text, want)
		}
		if outcome.Failed {
			t.Error("Failed = true, want false")
		}
	}
}

// TestValidateArguments は引数が JSON オブジェクトのみ受け付けることを固定する（§12.6）。
func TestValidateArguments(t *testing.T) {
	ok := []string{`{}`, `{"q":"x"}`, ` { "q": 1 } `}
	for _, args := range ok {
		if _, valid := validateArguments("mcp__docs__read", []byte(args)); !valid {
			t.Errorf("%q が拒否されました", args)
		}
	}

	ng := []string{``, `[]`, `"text"`, `1`, `null`, `true`, `{`, `{"q":}`}
	for _, args := range ng {
		outcome, valid := validateArguments("mcp__docs__read", []byte(args))
		if valid {
			t.Errorf("%q が受け付けられました", args)
			continue
		}
		if want := "ERROR: mcp__docs__read: arguments は JSON オブジェクトである必要があります"; outcome.Text != want {
			t.Errorf("Text = %q, want %q", outcome.Text, want)
		}
		if !outcome.Failed {
			t.Error("Failed = false, want true")
		}
	}
}

// TestNormalizeInputSchema は inputSchema の正規化を固定する（§12.6）。
func TestNormalizeInputSchema(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "そのまま", raw: `{"type":"object","properties":{"q":{"type":"string"}}}`,
			want: `{"properties":{"q":{"type":"string"}},"type":"object"}`},
		{name: "type が無い", raw: `{"properties":{"q":{"type":"string"}}}`,
			want: `{"properties":{"q":{"type":"string"}},"type":"object"}`},
		{name: "$schema を落とす", raw: `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`,
			want: `{"type":"object"}`},
		{name: "type が object 以外", raw: `{"type":"string"}`, want: `{"type":"object"}`},
		{name: "空", raw: ``, want: `{"type":"object","properties":{}}`},
		{name: "null", raw: `null`, want: `{"type":"object","properties":{}}`},
		{name: "配列", raw: `[1]`, want: `{"type":"object","properties":{}}`},
		{name: "壊れている", raw: `{`, want: `{"type":"object","properties":{}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := string(normalizeInputSchema([]byte(test.raw)))
			if got != test.want {
				t.Fatalf("normalizeInputSchema(%q) = %s, want %s", test.raw, got, test.want)
			}
		})
	}
}

// TestDecodedLen は base64 の本文サイズを復号せずに求めることを固定する。
func TestDecodedLen(t *testing.T) {
	tests := []struct {
		data string
		want int
	}{
		{data: "", want: 0},
		{data: "QUJD", want: 3},
		{data: "QUJDRA==", want: 4},
		{data: "QUJDREU=", want: 5},
	}
	for _, test := range tests {
		if got := decodedLen([]byte(test.data)); got != test.want {
			t.Errorf("decodedLen(%q) = %d, want %d", test.data, got, test.want)
		}
	}
}

// TestFlattenResultIgnoresUnknownContent は未知の content でもターンを止めないことを固定する。
//
// mcp.Content は非エクスポートの fromWire を持つため外部パッケージから自作型を実装できない。
// 代わりに sampling 専用の ToolUseContent（本実装で扱わない SDK 型）で default 分岐を通す。
func TestFlattenResultIgnoresUnknownContent(t *testing.T) {
	outcome := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{
			&sdkmcp.TextContent{Text: "a"},
			// sampling 専用の型（deprecated）を、本実装が扱わない未知の content として使う。
			//nolint:staticcheck // 未知の content への耐性を固定するための入力。
			&sdkmcp.ToolUseContent{ID: "u1", Name: "echo", Input: map[string]any{"q": "b"}},
		},
	}, 0)
	if !strings.Contains(outcome.Text, "a") {
		t.Fatalf("Text = %q", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "[unknown content]") {
		t.Fatalf("Text = %q, want [unknown content] を含む", outcome.Text)
	}
	if outcome.Failed {
		t.Error("Failed = true, want false")
	}
}

// TestFlattenResultCollectsImages は MCP 画像が Outcome.Images に集まることを固定する。
func TestFlattenResultCollectsImages(t *testing.T) {
	raw := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3}
	outcome := flattenResult("mcp__fake__shot", &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
		&sdkmcp.TextContent{Text: "撮りました"},
		&sdkmcp.ImageContent{MIMEType: "image/png", Data: raw},
		&sdkmcp.ImageContent{MIMEType: "image/png", Data: []byte("QUJD")},
	}}, 0)
	if outcome.Failed {
		t.Fatalf("Failed = true")
	}
	if len(outcome.Images) != 2 {
		t.Fatalf("Images = %d 件, want 2: %+v", len(outcome.Images), outcome.Images)
	}
	if outcome.Images[0].MIMEType != "image/png" || string(outcome.Images[0].Data) != string(raw) {
		t.Fatalf("1 枚目 = %+v", outcome.Images[0])
	}
	if string(outcome.Images[1].Data) != "ABC" {
		t.Fatalf("base64 文字列は復号されるはず: %q", outcome.Images[1].Data)
	}
	if !strings.Contains(outcome.Text, "[image: image/png,") {
		t.Fatalf("プレースホルダが残っていません: %q", outcome.Text)
	}
	empty := flattenResult("mcp__fake__shot", &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
		&sdkmcp.ImageContent{MIMEType: "image/png"},
	}}, 0)
	if len(empty.Images) != 0 {
		t.Fatalf("空画像は集めないはず: %+v", empty.Images)
	}
}

// TestFlattenResultImagesByMIMEType は判定がマジックバイトではなく MIME 種別で行われることを確認する。
func TestFlattenResultImagesByMIMEType(t *testing.T) {
	webp := []byte{'R', 'I', 'F', 'F', 0x24, 0, 0, 0, 'W', 'E', 'B', 'P', 1, 2}
	outcome := flattenResult("mcp__fake__shot", &sdkmcp.CallToolResult{Content: []sdkmcp.Content{
		// 対応種別に RIFF(WEBP) の実バイト列なら収集する。
		&sdkmcp.ImageContent{MIMEType: "image/webp", Data: webp},
		// 対応しない種別（SVG）は base64 として復号できても収集しない。
		&sdkmcp.ImageContent{MIMEType: "image/svg+xml", Data: []byte("PHN2Zz48L3N2Zz4=")},
		// 大文字・パラメータ付きでも対応種別として正規化する。
		&sdkmcp.ImageContent{MIMEType: " Image/PNG; charset=binary ", Data: []byte("QUJD")},
	}}, 0)
	if len(outcome.Images) != 2 {
		t.Fatalf("Images = %+v, want webp と png の 2 件", outcome.Images)
	}
	if outcome.Images[0].MIMEType != "image/webp" || string(outcome.Images[0].Data) != string(webp) {
		t.Fatalf("1 枚目 = %+v", outcome.Images[0])
	}
	if outcome.Images[1].MIMEType != "image/png" || string(outcome.Images[1].Data) != "ABC" {
		t.Fatalf("2 枚目 = %+v", outcome.Images[1])
	}
}
