// Package basepath はサブディレクトリ設置のベースパスを取り扱う。
//
// ベースパスは "/sub" 形式（先頭スラッシュ + 英小文字・数字・-・_ の 1 階層）に
// 正規化したうえで扱う。空文字はルート直下を意味する。
package basepath

import (
	"fmt"
	"regexp"
	"strings"
)

// pattern は正規化後のベースパスの形式。
var pattern = regexp.MustCompile(`^/[a-z0-9_-]+$`)

// Normalize は入力を "/sub" 形式へ正規化する。空文字と "/" はルート（""）。
// 先頭スラッシュを補完し、末尾スラッシュを除去したうえで形式を検証する。
func Normalize(raw string) (string, error) {
	trimmed := strings.Trim(raw, "/")
	if trimmed == "" {
		return "", nil
	}
	normalized := "/" + trimmed
	if !pattern.MatchString(normalized) {
		return "", fmt.Errorf("server.base_path は \"/xxx\" 形式（英小文字・数字・-・_ の 1 階層）で指定してください: %q", raw)
	}
	return normalized, nil
}

// Join は base 配下の URL を返す。base が空なら path をそのまま返す。
//
// base は Normalize 済みであることを前提とする。
func Join(base, path string) string {
	if path == "" || path == "/" {
		path = "/"
	} else if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if base == "" {
		return path
	}
	if path == "/" {
		return base + "/"
	}
	return base + path
}

// CookiePath はクッキーの Path 属性を返す。ルートは "/"、サブディレクトリは "/sub/"。
//
// クッキーは "/sub" ではなく "/sub/" にして "/subfoo" への誤送信を避ける。
func CookiePath(base string) string {
	if base == "" {
		return "/"
	}
	return base + "/"
}
