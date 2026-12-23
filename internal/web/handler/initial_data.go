package handler

import (
	"encoding/json"
	"html/template"
)

// embedInitialData は Svelte アイランドへ埋め込む初期データ JSON を template.JS 化する。
// HTML エスケープは無効化しないこと（json.Marshal の既定で <, >, & を
// \u003c 等へ逃がす）。SetEscapeHTML(false) を使うと </script> が混入して
// 埋め込みが壊れる（XSS）ため、エンコーダの差し替えは禁止。
func embedInitialData[T any](data T) (template.JS, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	return template.JS(raw), nil
}
