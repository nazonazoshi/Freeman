package handler

import "html/template"

// optionsAPIDTO は API トークン設定画面（Svelte アイランド）へ埋め込む初期データ。
type optionsAPIDTO struct {
	Configured  bool   `json:"configured"`
	FromEnv     bool   `json:"from_env"`
	IssuedToken string `json:"issued_token"`
	Notice      string `json:"notice"`
	BasePath    string `json:"base_path"`
	CSRFToken   string `json:"csrf_token"`
}

// newOptionsAPIDTO は optionsAPIView から埋め込み用 DTO を作る。
func newOptionsAPIDTO(view optionsAPIView, basePath, csrfToken string) optionsAPIDTO {
	return optionsAPIDTO{
		Configured:  view.Configured,
		FromEnv:     view.FromEnv,
		IssuedToken: view.IssuedToken,
		Notice:      view.Notice,
		BasePath:    basePath,
		CSRFToken:   csrfToken,
	}
}

// optionsAPIPage は API トークン設定画面 shell の描画内容。
type optionsAPIPage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
