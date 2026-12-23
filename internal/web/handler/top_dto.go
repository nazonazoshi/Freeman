package handler

import (
	"html/template"

	"freeman/internal/i18n"
	"freeman/internal/web/chat"
	"freeman/internal/web/render"
)

// topDTO はトップ画面（Svelte アイランド）へ埋め込む初期データ。
type topDTO struct {
	Groups           []topGroupDTO          `json:"groups"`
	DefaultCWD       string                 `json:"default_cwd"`
	DefaultSelection topDefaultSelectionDTO `json:"default_selection"`
	Settings         *sessionSettingsDTO    `json:"settings"`
	Notice           string                 `json:"notice"`
	BasePath         string                 `json:"base_path"`
	CSRFToken        string                 `json:"csrf_token"`
}

// topGroupDTO は作業ディレクトリ単位のまとまり。
type topGroupDTO struct {
	ID      string             `json:"id"`
	Path    string             `json:"path"`
	HasPath bool               `json:"has_path"`
	Label   string             `json:"label"`
	Running bool               `json:"running"`
	Rows    []topSessionRowDTO `json:"rows"`
}

// topSessionRowDTO は親行1件。
type topSessionRowDTO struct {
	ID             string           `json:"id"`
	Title          string           `json:"title"`
	UpdatedAtLabel string           `json:"updated_at_label"`
	Running        bool             `json:"running"`
	Children       []topChildRowDTO `json:"children"`
}

// topChildRowDTO は子行1件。
type topChildRowDTO struct {
	ID             string `json:"id"`
	DisplayTitle   string `json:"display_title"`
	Preset         string `json:"preset"`
	UpdatedAtLabel string `json:"updated_at_label"`
	Running        bool   `json:"running"`
}

// topDefaultSelectionDTO は既定モデルの選択肢。
type topDefaultSelectionDTO struct {
	Provider string                `json:"provider"`
	Model    string                `json:"model"`
	Options  []topDefaultOptionDTO `json:"options"`
}

// topDefaultOptionDTO は選択肢1件。
type topDefaultOptionDTO struct {
	Index    int    `json:"index"`
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Selected bool   `json:"selected"`
}

// topPage は shell の描画内容。
type topPage struct {
	InitialDataJSON template.JS
}

// toTopGroups は cwdGroup 列を DTO へ変換する。
func toTopGroups(groups []cwdGroup, locale i18n.Locale) []topGroupDTO {
	out := make([]topGroupDTO, 0, len(groups))
	for _, g := range groups {
		dto := topGroupDTO{
			ID: g.ID, Path: g.Path, HasPath: g.HasPath, Label: g.Label, Running: g.Running,
			Rows: []topSessionRowDTO{},
		}
		for _, row := range g.Rows {
			r := topSessionRowDTO{
				ID: row.ID, Title: row.Title, UpdatedAtLabel: render.TimeAgoAt(row.UpdatedAt, locale), Running: row.Running,
				Children: []topChildRowDTO{},
			}
			for _, child := range row.Children {
				r.Children = append(r.Children, topChildRowDTO{
					ID: child.ID, DisplayTitle: child.DisplayTitle(), Preset: child.Preset,
					UpdatedAtLabel: render.TimeAgoAt(child.UpdatedAt, locale), Running: child.Running,
				})
			}
			dto.Rows = append(dto.Rows, r)
		}
		out = append(out, dto)
	}
	return out
}

// toTopDefaultSelection は既定モデル選択を DTO へ変換する。
func toTopDefaultSelection(sel chat.DefaultSelection) topDefaultSelectionDTO {
	options := make([]topDefaultOptionDTO, 0, len(sel.Options))
	for _, opt := range sel.Options {
		options = append(options, topDefaultOptionDTO{
			Index: opt.Index, Provider: opt.Provider, ID: opt.ID,
			Selected: opt.Provider == sel.Provider && opt.ID == sel.Model,
		})
	}
	return topDefaultSelectionDTO{Provider: sel.Provider, Model: sel.Model, Options: options}
}

// newTopDTO はトップ画面の初期データを組み立てる。
func newTopDTO(
	rows []chat.SessionRow, cwd string, sel chat.DefaultSelection, settings *sessionSettingsDTO,
	notice, basePath, csrfToken string, locale i18n.Locale,
) topDTO {
	return topDTO{
		Groups:           toTopGroups(groupSessionsByCWD(rows, locale), locale),
		DefaultCWD:       cwd,
		DefaultSelection: toTopDefaultSelection(sel),
		Settings:         settings,
		Notice:           notice,
		BasePath:         basePath,
		CSRFToken:        csrfToken,
	}
}
