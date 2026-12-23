package handler

import (
	"html/template"
	"time"

	"freeman/internal/config"
	"freeman/internal/format"
	"freeman/internal/i18n"
	"freeman/internal/web/chat"
)

// optionsSessionRetentionDTO はセッション保持設定の DTO。
type optionsSessionRetentionDTO struct {
	MaxSessionsPerCWD  int `json:"max_sessions_per_cwd"`
	TrashRetentionDays int `json:"trash_retention_days"`
}

// newOptionsSessionRetentionDTO は保持設定を DTO へ変換する。
func newOptionsSessionRetentionDTO(retention config.SessionRetentionConfig) optionsSessionRetentionDTO {
	return optionsSessionRetentionDTO{
		MaxSessionsPerCWD:  retention.MaxSessionsPerCWD,
		TrashRetentionDays: retention.TrashRetentionDays,
	}
}

// optionsMaintenanceStatsDTO はゴミ箱の片付け画面の状態表示用 DTO。
type optionsMaintenanceStatsDTO struct {
	TrashedSessions  int                        `json:"trashed_sessions"`
	DBFileBytesLabel string                     `json:"db_file_bytes_label"`
	Retention        optionsSessionRetentionDTO `json:"retention"`
}

// optionsMaintenanceResultDTO はゴミ箱の片付けの実行結果用 DTO。
type optionsMaintenanceResultDTO struct {
	Sessions       int    `json:"sessions"`
	Orphans        int    `json:"orphans"`
	FileBytesLabel string `json:"file_bytes_label"`
}

// optionTrashAutoDeleteNone は自動削除が無効（trash_retention_days = 0）のときの予定日表示。
const optionTrashAutoDeleteNone = "なし（手動のみ）"

// optionsTrashedItemDTO はゴミ箱の一覧 1 件の DTO。
type optionsTrashedItemDTO struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	DeletedAtLabel  string `json:"deleted_at_label"`
	AutoDeleteLabel string `json:"auto_delete_label"`
	CWD             string `json:"cwd"`
}

// newOptionsTrashedItemDTOs はゴミ箱の一覧を DTO へ変換する。
// 戻り値は常に非 nil（空一覧は [] で出す）。
// 自動削除予定日は item.AutoDeleteAt（サービス層が現在の保持設定で計算済み）を使う。
func newOptionsTrashedItemDTOs(items []chat.TrashedSessionItem, locales ...i18n.Locale) []optionsTrashedItemDTO {
	locale := localeOf(locales...)
	dtos := make([]optionsTrashedItemDTO, 0, len(items))
	for _, item := range items {
		autoDeleteLabel := localized(locale, "options.maintenance.auto_delete_none", optionTrashAutoDeleteNone)
		if !item.AutoDeleteAt.IsZero() {
			autoDeleteLabel = item.AutoDeleteAt.In(time.Local).Format("2006-01-02 15:04")
		}
		dtos = append(dtos, optionsTrashedItemDTO{
			ID:              item.ID,
			Title:           item.Title,
			DeletedAtLabel:  item.DeletedAt.In(time.Local).Format("2006-01-02 15:04"),
			AutoDeleteLabel: autoDeleteLabel,
			CWD:             item.CWD,
		})
	}
	return dtos
}

// optionsMaintenanceDTO はゴミ箱の片付け画面（Svelte アイランド）へ埋め込む初期データ。
type optionsMaintenanceDTO struct {
	Stats       optionsMaintenanceStatsDTO   `json:"stats"`
	Blocked     string                       `json:"blocked"`
	Notice      string                       `json:"notice"`
	Error       string                       `json:"error"`
	Result      *optionsMaintenanceResultDTO `json:"result"`
	Warnings    int                          `json:"warnings"`
	TrashItems  []optionsTrashedItemDTO      `json:"trash_items"`
	TrashTotal  int                          `json:"trash_total"`
	TrashOffset int                          `json:"trash_offset"`
	HasMore     bool                         `json:"has_more"`
	BasePath    string                       `json:"base_path"`
	CSRFToken   string                       `json:"csrf_token"`
}

// newOptionsMaintenanceDTO は optionsMaintenanceView から埋め込み用 DTO を作る。
func newOptionsMaintenanceDTO(view optionsMaintenanceView, basePath, csrfToken string, locales ...i18n.Locale) optionsMaintenanceDTO {
	locale := localeOf(locales...)
	dto := optionsMaintenanceDTO{
		Stats: optionsMaintenanceStatsDTO{
			TrashedSessions:  view.Stats.TrashedSessions,
			DBFileBytesLabel: format.FormatBytes(view.Stats.DBFileBytes),
			Retention:        newOptionsSessionRetentionDTO(view.Stats.Retention),
		},
		Blocked:   view.Blocked,
		Notice:    view.Notice,
		Error:     view.Error,
		Warnings:  view.Warnings,
		BasePath:  basePath,
		CSRFToken: csrfToken,
	}
	if view.Result != nil {
		dto.Result = &optionsMaintenanceResultDTO{
			Sessions:       view.Result.Sessions,
			Orphans:        view.Result.Orphans,
			FileBytesLabel: format.FormatBytes(view.Result.FileBytes),
		}
	}
	dto.TrashItems = newOptionsTrashedItemDTOs(view.TrashItems, locale)
	dto.TrashTotal = view.TrashTotal
	dto.TrashOffset = view.TrashOffset
	dto.HasMore = view.TrashOffset+len(view.TrashItems) < view.TrashTotal
	return dto
}

// optionsMaintenanceResponse は POST /options/maintenance の成功応答。
type optionsMaintenanceResponse struct {
	Stats       optionsMaintenanceStatsDTO   `json:"stats"`
	Blocked     string                       `json:"blocked"`
	Notice      string                       `json:"notice"`
	Result      *optionsMaintenanceResultDTO `json:"result"`
	Warnings    int                          `json:"warnings"`
	TrashItems  []optionsTrashedItemDTO      `json:"trash_items"`
	TrashTotal  int                          `json:"trash_total"`
	TrashOffset int                          `json:"trash_offset"`
	HasMore     bool                         `json:"has_more"`
}

// optionsRestorePreviewResponse は GET /options/maintenance/restore-preview の成功応答。
type optionsRestorePreviewResponse struct {
	EvictCount int    `json:"evict_count"`
	TargetCWD  string `json:"target_cwd"`
}

// optionsRestoreRequest は POST /options/maintenance/restore のリクエスト。
type optionsRestoreRequest struct {
	ID string `json:"id"`
}

// optionsRestoreResponse は POST /options/maintenance/restore の成功応答。
type optionsRestoreResponse struct {
	Stats       optionsMaintenanceStatsDTO `json:"stats"`
	TrashItems  []optionsTrashedItemDTO    `json:"trash_items"`
	TrashTotal  int                        `json:"trash_total"`
	TrashOffset int                        `json:"trash_offset"`
	HasMore     bool                       `json:"has_more"`
	Notice      string                     `json:"notice"`
}

// optionsRetentionRequest は POST /options/maintenance/retention のリクエスト。
type optionsRetentionRequest struct {
	MaxSessionsPerCWD  int `json:"max_sessions_per_cwd"`
	TrashRetentionDays int `json:"trash_retention_days"`
}

// optionsRetentionResponse は POST /options/maintenance/retention の成功応答。
type optionsRetentionResponse struct {
	Stats     optionsMaintenanceStatsDTO `json:"stats"`
	Retention optionsSessionRetentionDTO `json:"retention"`
	Notice    string                     `json:"notice"`
	// 一覧は保存後の保持設定で計算し直した予定日を返す（決定事項 11）。
	TrashItems  []optionsTrashedItemDTO `json:"trash_items"`
	TrashTotal  int                     `json:"trash_total"`
	TrashOffset int                     `json:"trash_offset"`
	HasMore     bool                    `json:"has_more"`
}

// optionsMaintenancePage はゴミ箱の片付け画面 shell の描画内容。
type optionsMaintenancePage struct {
	// InitialDataJSON は Svelte アイランドへ埋め込む初期データ JSON。
	// template.JS 型にすることで html/template に二重エンコードさせない（sessionPage の前例）。
	InitialDataJSON template.JS
}
