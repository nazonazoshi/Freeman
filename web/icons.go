// Package web は埋め込みテンプレートと静的アセットを提供する。
package web

import (
	"path"
	"strings"
)

// iconDir は SVG アイコンの埋め込み先。
const iconDir = "assets/icons"

// Icon は assets/icons/<name>.svg の内容を返す。未知の名前は ok=false を返す。
//
// name にパス区切り・拡張子・ドットを許さないことで、埋め込み外のファイルを
// 読み出せないようにする。
func Icon(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, `/\\.`) {
		return "", false
	}
	body, err := FS.ReadFile(path.Join(iconDir, name+".svg"))
	if err != nil {
		return "", false
	}
	return string(body), true
}
