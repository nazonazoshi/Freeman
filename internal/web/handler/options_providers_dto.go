package handler

import (
	"html/template"

	"freeman/internal/format"
)

// optionsProvidersDTO はプロバイダ設定画面（Svelte アイランド）へ埋め込む初期データ。
type optionsProvidersDTO struct {
	Profiles  []optionsProviderProfileDTO `json:"profiles"`
	BasePath  string                      `json:"base_path"`
	CSRFToken string                      `json:"csrf_token"`
}

// optionsProviderProfileDTO は 1 プロファイル分の DTO。API キー自体は載せない。
type optionsProviderProfileDTO struct {
	Name             string                    `json:"name"`
	DefaultProfile   bool                      `json:"default_profile"`
	DefaultModel     string                    `json:"default_model"`
	APIKeyConfigured bool                      `json:"api_key_configured"`
	APIKeyEnv        string                    `json:"api_key_env"`
	HasModels        bool                      `json:"has_models"`
	Notice           *optionsProviderNoticeDTO `json:"notice"`
	Models           []optionsProviderModelDTO `json:"models"`
}

// optionsProviderNoticeDTO はセクション内通知の DTO。無ければ null。
type optionsProviderNoticeDTO struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// optionsProviderModelDTO はモデル 1 件の DTO。
type optionsProviderModelDTO struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Disabled           bool   `json:"disabled"`
	ContextTokensLabel string `json:"context_tokens_label"`
}

// newOptionsProvidersDTO は optionsProvidersView から埋め込み用 DTO を作る。
func newOptionsProvidersDTO(view optionsProvidersView, basePath, csrfToken string) optionsProvidersDTO {
	dto := optionsProvidersDTO{
		Profiles:  []optionsProviderProfileDTO{},
		BasePath:  basePath,
		CSRFToken: csrfToken,
	}
	for _, profile := range view.Profiles {
		item := optionsProviderProfileDTO{
			Name:             profile.Name,
			DefaultProfile:   profile.Default,
			DefaultModel:     profile.DefaultModel,
			APIKeyConfigured: profile.APIKeyConfigured,
			APIKeyEnv:        profile.APIKeyEnv,
			HasModels:        len(profile.Models) > 0,
			Models:           []optionsProviderModelDTO{},
		}
		if notice := view.ProviderNotices[profile.Name]; notice != nil {
			item.Notice = &optionsProviderNoticeDTO{Kind: notice.Kind, Message: notice.Message}
		}
		for _, model := range profile.Models {
			label := ""
			if model.ContextLength > 0 {
				label = format.FormatTokens(model.ContextLength)
			}
			item.Models = append(item.Models, optionsProviderModelDTO{
				ID:                 model.ID,
				Name:               model.Name,
				Disabled:           model.Disabled,
				ContextTokensLabel: label,
			})
		}
		dto.Profiles = append(dto.Profiles, item)
	}
	return dto
}

// optionsProvidersPage はプロバイダ設定画面 shell の描画内容。
type optionsProvidersPage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
