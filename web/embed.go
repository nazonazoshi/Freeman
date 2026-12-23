// Package web は埋め込みテンプレートと静的アセットを提供する。
package web

import "embed"

// FS は templates と assets を埋め込んだファイルシステム。
//
//go:embed templates assets
var FS embed.FS
