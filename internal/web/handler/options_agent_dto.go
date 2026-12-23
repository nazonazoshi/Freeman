package handler

import "html/template"

// optionsAgentView はエージェント設定画面の描画内容。
type optionsAgentView struct {
	MaxDurationMin int
	Notice         string
}

// optionsAgentDTO はエージェント設定画面（Svelte アイランド）へ埋め込む初期データ。
type optionsAgentDTO struct {
	MaxDurationMin int    `json:"max_duration_m"`
	Notice         string `json:"notice"`
	BasePath       string `json:"base_path"`
	CSRFToken      string `json:"csrf_token"`
}

// newOptionsAgentDTO は optionsAgentView から埋め込み用 DTO を作る。
func newOptionsAgentDTO(view optionsAgentView, basePath, csrfToken string) optionsAgentDTO {
	return optionsAgentDTO{
		MaxDurationMin: view.MaxDurationMin,
		Notice:         view.Notice,
		BasePath:       basePath,
		CSRFToken:      csrfToken,
	}
}

// optionsAgentPage はエージェント設定画面 shell の描画内容。
type optionsAgentPage struct {
	InitialDataJSON template.JS
}
