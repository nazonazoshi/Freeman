package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"freeman/internal/attachment"
	"freeman/internal/tool"
)

// msgArgumentsNotObject は引数が JSON オブジェクトでないときの文言（§12.6）。
const msgArgumentsNotObject = "ERROR: %s: arguments は JSON オブジェクトである必要があります"

// flattenResult は tools/call の結果を 1 本のテキストへ平坦化する（§12.6）。
//
// 切り詰めと全文保存は tool.Registry.Execute に任せ、ここでは行わない（R-MCP-7）。
// 内容が空なら `OK: <ツール名> (no content)`、isError なら先頭に `ERROR: ` を付ける。
// maxBytes は連結後のテキストの上限で、0 以下なら上限なし。content 1 件が上限内でも
// 連結すると超えるため、ここでも打ち切る（D-MCP-12）。打ち切っても ERROR: にはしない
// （内容の一部は正しく取れているため）。
func flattenResult(mcpName string, result *mcp.CallToolResult, maxBytes int) tool.Outcome {
	if result == nil {
		return tool.Outcome{Text: fmt.Sprintf("OK: %s (no content)", mcpName)}
	}
	parts := make([]string, 0, len(result.Content)+1)
	var images []tool.Image
	for _, content := range result.Content {
		if item, ok := content.(*mcp.ImageContent); ok {
			if image, ok := imageContent(item); ok {
				images = append(images, image)
			}
		}
		if text := flattenContent(content); text != "" {
			parts = append(parts, text)
		}
	}
	if structured := flattenStructured(result.StructuredContent); structured != "" {
		parts = append(parts, structured)
	}

	text := truncateText(strings.Join(parts, "\n\n"), maxBytes)
	if result.IsError {
		// ツールの失敗は ERROR: 接頭辞で表し、ターンは継続する（R-MCP-3）。
		outcome := tool.Outcome{Failed: true, ExitCode: 0, Text: "ERROR: " + text, Images: images}
		if text == "" {
			outcome.Text = fmt.Sprintf("ERROR: %s (no content)", mcpName)
		}
		return outcome
	}
	if text == "" {
		text = fmt.Sprintf("OK: %s (no content)", mcpName)
	}
	return tool.Outcome{Text: text, Images: images}
}

// imageContent は MCP の画像 content をツール画像へ変換する。
//
// 判定はマジックバイトではなく MIME 種別で行う。対応種別（添付として保存できる
// jpeg / png / webp / gif）以外は画像として返さない。実データの形式検証は
// 添付の取り込み（StoreToolImages）で行うため、ここでは種別と空判定だけを見る。
//
// SDK は wire の base64 を []byte へ復号して渡すため通常は生バイト列だが、
// base64 文字列のまま渡されたものは復号する。空は画像として返さない。
func imageContent(item *mcp.ImageContent) (tool.Image, bool) {
	if item == nil || len(item.Data) == 0 {
		return tool.Image{}, false
	}
	mimeType := normalizeMIMEType(item.MIMEType)
	if _, ok := attachment.ExtensionForMIME(mimeType); !ok {
		return tool.Image{}, false
	}
	data := item.Data
	if looksLikeBase64(data) {
		if decoded, err := base64.StdEncoding.DecodeString(string(data)); err == nil && len(decoded) > 0 {
			data = decoded
		}
	}
	return tool.Image{MIMEType: mimeType, Data: data}, true
}

// normalizeMIMEType は MIME 種別を小文字化し、パラメータ（; 以降）を落とす。
func normalizeMIMEType(mimeType string) string {
	if media, _, found := strings.Cut(mimeType, ";"); found {
		mimeType = media
	}
	return strings.ToLower(strings.TrimSpace(mimeType))
}

// looksLikeBase64 はデータ全体が base64 文字列らしいかを返す。
// 生バイト列の画像は通常 base64 の文字集合に収まらないため、生データと区別できる。
func looksLikeBase64(data []byte) bool {
	if len(data) == 0 || len(data)%4 != 0 {
		return false
	}
	for _, b := range data {
		switch {
		case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '+', b == '/', b == '=':
		default:
			return false
		}
	}
	return true
}

// truncateText は text を maxBytes バイトまで残し、末尾に打ち切り注記を付ける（D-MCP-12）。
//
// 打ち切り位置が UTF-8 の途中なら直前のルーン開始バイトまで戻す（壊れた文字を出さない）。
// 文字数ではなくバイト数で数えるため、注記の N と残したバイト数が一致する。
func truncateText(text string, maxBytes int) string {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return fmt.Sprintf("%s\n[truncated at %d bytes]", text[:cut], cut)
}

// flattenContent は content 1 件をテキストにする。
func flattenContent(content mcp.Content) string {
	switch item := content.(type) {
	case *mcp.TextContent:
		// 本文はそのまま。複数の text は呼び出し側が空行区切りで連結する。
		return item.Text
	case *mcp.ImageContent:
		return fmt.Sprintf("[image: %s, %d bytes]", item.MIMEType, decodedLen(item.Data))
	case *mcp.AudioContent:
		return fmt.Sprintf("[audio: %s, %d bytes]", item.MIMEType, decodedLen(item.Data))
	case *mcp.EmbeddedResource:
		if item.Resource == nil {
			return ""
		}
		text := fmt.Sprintf("[resource: %s]", item.Resource.URI)
		if item.Resource.Text != "" {
			// テキストがある resource は本文も返す。
			text += "\n" + item.Resource.Text
		}
		return text
	case *mcp.ResourceLink:
		return fmt.Sprintf("[resource_link: %s]", item.URI)
	default:
		// 未知の content は固定文言だけ残し、ターンを止めない。
		// SDK の内部型名を露出させない（未知の型への耐性のための分岐）。
		return "[unknown content]"
	}
}

// decodedLen は base64 で運ばれる本文の元のバイト数を返す。
//
// 復号せずにパディングの分だけ引く（画像を丸ごと複製しない）。
func decodedLen(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	padding := 0
	if data[len(data)-1] == '=' {
		padding++
	}
	if len(data) > 1 && data[len(data)-2] == '=' {
		padding++
	}
	return base64.StdEncoding.DecodedLen(len(data)) - padding
}

// flattenStructured は structuredContent を <structured> ブロックにする。
func flattenStructured(value any) string {
	if value == nil {
		return ""
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return "<structured>" + string(encoded) + "</structured>"
}

// validateArguments は引数が JSON オブジェクトかを調べる（§12.6）。
//
// 配列・スカラー・null・不正 JSON は実行せず、ERROR: の結果にしてターンを継続する。
func validateArguments(name string, args json.RawMessage) (tool.Outcome, bool) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return tool.Outcome{
			Text:   fmt.Sprintf(msgArgumentsNotObject, name),
			Failed: true,
		}, false
	}
	return tool.Outcome{}, true
}
