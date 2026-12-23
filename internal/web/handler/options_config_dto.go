package handler

import (
	"html/template"

	"freeman/internal/i18n"
)

// optionsConfigDTO は設定の再読み込み画面（Svelte アイランド）へ埋め込む初期データ。
type optionsConfigDTO struct {
	Changed   bool   `json:"changed"`
	Locale    string `json:"locale"`
	Blocked   string `json:"blocked"`
	Notice    string `json:"notice"`
	Error     string `json:"error"`
	BasePath  string `json:"base_path"`
	CSRFToken string `json:"csrf_token"`
}

// newOptionsConfigDTO は optionsConfigView から埋め込み用 DTO を作る。
func newOptionsConfigDTO(view optionsConfigView, basePath, csrfToken string, locale i18n.Locale) optionsConfigDTO {
	return optionsConfigDTO{
		Changed:   view.Changed,
		Locale:    string(locale),
		Blocked:   view.Blocked,
		Notice:    view.Notice,
		Error:     view.Error,
		BasePath:  basePath,
		CSRFToken: csrfToken,
	}
}

// optionsConfigPage は設定の再読み込み画面 shell の描画内容。
type optionsConfigPage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
