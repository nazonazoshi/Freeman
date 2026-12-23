package handler

import "html/template"

// optionsPromptDTO はプロンプト設定画面（Svelte アイランド）へ埋め込む初期データ。
type optionsPromptDTO struct {
	SystemPromptAppend string `json:"system_prompt_append"`
	Notice             string `json:"notice"`
	BasePath           string `json:"base_path"`
	CSRFToken          string `json:"csrf_token"`
}

// newOptionsPromptDTO は optionsPromptView から埋め込み用 DTO を作る。
func newOptionsPromptDTO(view optionsPromptView, basePath, csrfToken string) optionsPromptDTO {
	return optionsPromptDTO{
		SystemPromptAppend: view.SystemPromptAppend,
		Notice:             view.Notice,
		BasePath:           basePath,
		CSRFToken:          csrfToken,
	}
}

// optionsPromptPage はプロンプト設定画面 shell の描画内容。
type optionsPromptPage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
