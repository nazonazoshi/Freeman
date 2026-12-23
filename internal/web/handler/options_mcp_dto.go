package handler

import (
	"html/template"
	"strings"
)

// optionsMCPCountsDTO はツール数の内訳の DTO（mcp.ToolCounts に対応）。
type optionsMCPCountsDTO struct {
	Published int `json:"published"`
	Cached    int `json:"cached"`
	Dropped   int `json:"dropped"`
}

// optionsMCPServerDTO は MCP サーバ 1 台の DTO。
type optionsMCPServerDTO struct {
	Name           string `json:"name"`
	Transport      string `json:"transport"`
	Target         string `json:"target"`
	Enabled        bool   `json:"enabled"`
	StateLabel     string `json:"state_label"`
	StateTone      string `json:"state_tone"`
	CachedTools    int    `json:"cached_tools"`
	PublishedTools int    `json:"published_tools"`
	Cached         bool   `json:"cached"`
	Stale          bool   `json:"stale"`
	LastError      string `json:"last_error"`
	PendingRestart bool   `json:"pending_restart"`
	EnabledAction  string `json:"enabled_action"`
}

// optionsMCPRefreshDTO は「最新の状態に更新」の結果の DTO。
type optionsMCPRefreshDTO struct {
	AtLabel string   `json:"at_label"`
	Lines   []string `json:"lines"`
}

// optionsMCPSectionDTO は MCP の節の DTO。
type optionsMCPSectionDTO struct {
	Servers           []optionsMCPServerDTO `json:"servers"`
	Counts            optionsMCPCountsDTO   `json:"counts"`
	MaxTools          int                   `json:"max_tools"`
	ConfigChanged     bool                  `json:"config_changed"`
	Error             string                `json:"error"`
	LastRefresh       *optionsMCPRefreshDTO `json:"last_refresh"`
	AlwaysPublicTools int                   `json:"always_public_tools"`
}

// optionsMCPDTO は MCP サーバ設定画面（Svelte アイランド）へ埋め込む初期データ。
type optionsMCPDTO struct {
	Notice    string                `json:"notice"`
	MCP       *optionsMCPSectionDTO `json:"mcp"`
	BasePath  string                `json:"base_path"`
	CSRFToken string                `json:"csrf_token"`
}

// mcpStateTone は badge クラス文字列（"badge-info" 等）を tone 文字列へ変換する。
func mcpStateTone(badge string) string {
	tone := strings.TrimPrefix(badge, "badge-")
	if tone == "" {
		return "ghost"
	}
	return tone
}

// newOptionsMCPDTO は optionsMCPPageView から埋め込み用 DTO を作る。
func newOptionsMCPDTO(view optionsMCPPageView, basePath, csrfToken string) optionsMCPDTO {
	dto := optionsMCPDTO{
		Notice:    view.Notice,
		BasePath:  basePath,
		CSRFToken: csrfToken,
	}
	if view.MCP == nil {
		return dto
	}
	section := &optionsMCPSectionDTO{
		Servers:           []optionsMCPServerDTO{},
		Counts:            optionsMCPCountsDTO{Published: view.MCP.Counts.Published, Cached: view.MCP.Counts.Cached, Dropped: view.MCP.Counts.Dropped},
		MaxTools:          view.MCP.MaxTools,
		ConfigChanged:     view.MCP.ConfigChanged,
		Error:             view.MCP.Error,
		AlwaysPublicTools: view.MCP.AlwaysPublicTools,
	}
	for _, server := range view.MCP.Servers {
		section.Servers = append(section.Servers, optionsMCPServerDTO{
			Name:           server.Name,
			Transport:      server.Transport,
			Target:         server.Target,
			Enabled:        server.Enabled,
			StateLabel:     server.StateLabel,
			StateTone:      mcpStateTone(server.StateBadge),
			CachedTools:    server.CachedTools,
			PublishedTools: server.PublishedTools,
			Cached:         server.Cached,
			Stale:          server.Stale,
			LastError:      server.LastError,
			PendingRestart: server.PendingRestart,
			EnabledAction:  server.EnabledAction,
		})
	}
	if view.MCP.LastRefresh != nil {
		lines := view.MCP.LastRefresh.Lines
		if lines == nil {
			lines = []string{}
		}
		section.LastRefresh = &optionsMCPRefreshDTO{
			AtLabel: view.MCP.LastRefresh.AtLabel,
			Lines:   lines,
		}
	}
	dto.MCP = section
	return dto
}

// optionsMCPPage は MCP サーバ設定画面 shell の描画内容。
type optionsMCPPage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
