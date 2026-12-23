package handler

import "html/template"

// optionsSubagentDTO はサブエージェント設定画面（Svelte アイランド）へ埋め込む初期データ。
type optionsSubagentDTO struct {
	MaxDurationMin int                        `json:"max_duration_m"`
	Presets        []optionsSubagentPresetDTO `json:"presets"`
	Groups         []optionsSubagentGroupDTO  `json:"groups"`
	Notice         string                     `json:"notice"`
	Error          string                     `json:"error"`
	BasePath       string                     `json:"base_path"`
	CSRFToken      string                     `json:"csrf_token"`
}

// optionsSubagentPresetDTO はプリセット 1 行の DTO。
type optionsSubagentPresetDTO struct {
	Name                 string   `json:"name"`
	Description          string   `json:"description"`
	Provider             string   `json:"provider"`
	Model                string   `json:"model"`
	ReasoningEffort      string   `json:"reasoning_effort"`
	ReasoningLevels      []string `json:"reasoning_levels"`
	InvalidSelection     bool     `json:"invalid_selection"`
	StaleReasoningEffort bool     `json:"stale_reasoning_effort"`
}

// optionsSubagentGroupDTO は provider ごとのモデル選択肢 DTO。
type optionsSubagentGroupDTO struct {
	Provider string                     `json:"provider"`
	Options  []optionsSubagentOptionDTO `json:"options"`
}

// optionsSubagentOptionDTO はモデル選択肢 1 件の DTO。
type optionsSubagentOptionDTO struct {
	Index           int      `json:"index"`
	Provider        string   `json:"provider"`
	Model           string   `json:"model"`
	ReasoningLevels []string `json:"reasoning_levels"`
}

// newOptionsSubagentDTO は optionsSubagentView から埋め込み用 DTO を作る。
func newOptionsSubagentDTO(view optionsSubagentView, basePath, csrfToken string) optionsSubagentDTO {
	dto := optionsSubagentDTO{
		MaxDurationMin: view.MaxDurationMin,
		Presets:        []optionsSubagentPresetDTO{},
		Groups:         []optionsSubagentGroupDTO{},
		Notice:         view.Notice,
		Error:          view.Error,
		BasePath:       basePath,
		CSRFToken:      csrfToken,
	}
	for _, preset := range view.Presets {
		levels := preset.ReasoningLevels
		if levels == nil {
			levels = []string{}
		}
		dto.Presets = append(dto.Presets, optionsSubagentPresetDTO{
			Name:                 preset.Name,
			Description:          preset.Description,
			Provider:             preset.Provider,
			Model:                preset.Model,
			ReasoningEffort:      preset.ReasoningEffort,
			ReasoningLevels:      append([]string{}, levels...),
			InvalidSelection:     preset.InvalidSelection,
			StaleReasoningEffort: preset.StaleReasoningEffort,
		})
	}
	for _, group := range view.Groups {
		item := optionsSubagentGroupDTO{
			Provider: group.Provider,
			Options:  []optionsSubagentOptionDTO{},
		}
		for _, option := range group.Options {
			levels := option.ReasoningLevels
			if levels == nil {
				levels = []string{}
			}
			item.Options = append(item.Options, optionsSubagentOptionDTO{
				Index:           option.Index,
				Provider:        option.Provider,
				Model:           option.Model,
				ReasoningLevels: append([]string{}, levels...),
			})
		}
		dto.Groups = append(dto.Groups, item)
	}
	return dto
}

// optionsSubagentPage はサブエージェント設定画面 shell の描画内容。
type optionsSubagentPage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
