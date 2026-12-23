// Package locales は UI 文言の辞書 JSON を埋め込む。
// Go 側（internal/i18n）とフロントエンド（frontend/src/i18n）の両方がこの正本を参照する。
package locales

import "embed"

// FS は ja.json と en.json を埋め込んだファイルシステム。
//
//go:embed ja.json en.json
var FS embed.FS
