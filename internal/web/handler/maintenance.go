package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v5"

	"freeman/internal/apperr"
	"freeman/internal/format"
	"freeman/internal/web/chat"
	"freeman/internal/web/middleware"
	"freeman/internal/web/render"
)

// ゴミ箱の片付けの通知・警告文言。
const (
	noticeMaintenanceDone = "ゴミ箱を片付けました。削除したセッションは元に戻せません。"
	// msgMaintenanceBusy は実行中のターンがあるときの文言。
	msgMaintenanceBusy = "ターンを実行中はゴミ箱を片付けられません。実行中のターンが終わるか停止してから再試行してください。"
	// msgMaintenanceBlocked は実行中のターンがあり実行できないことを表す。
	msgMaintenanceBlocked = "ターンを実行中のため実行できません。実行中のターンが終わるか停止してから再試行してください。"
	// msgMaintenanceFailed は片付けに失敗したときの文言。
	msgMaintenanceFailed = "ゴミ箱を片付けられませんでした。時間をおいて再試行してください。"
	// noticeSessionRestored は復元成功の文言。
	noticeSessionRestored = "セッションを復元しました。"
	// noticeRetentionSaved は保持設定保存成功の文言。
	noticeRetentionSaved = "保持設定を保存しました。"

	keyNoticeMaintenanceDone = "options.maintenance.notice_done"
	keyMaintenanceBusy       = "options.maintenance.busy"
	keyMaintenanceBlocked    = "options.maintenance.blocked"
	keyMaintenanceFailed     = "options.maintenance.failed"
	keyNoticeSessionRestored = "options.maintenance.notice_restored"
	keyNoticeRetentionSaved  = "options.maintenance.notice_retention_saved"
	keyMaintenanceIDRequired = "options.maintenance.id_required"
)

// trashPageSize はゴミ箱一覧の 1 ページ件数。
const trashPageSize = 20

// optionsMaintenanceView はゴミ箱の片付けの画面の描画内容。
type optionsMaintenanceView struct {
	// Stats は実行前の状態。
	Stats chat.MaintenanceStats
	// Blocked は実行中のターンがあり実行できないことを表す。
	Blocked string
	// Notice は実行成功の文言。
	Notice string
	// Error は実行時の失敗理由。
	Error string
	// Result は直前に実行した結果。未実行なら nil。
	Result *chat.MaintenanceResult
	// Warnings は個別の失敗の件数。詳細はログにある。
	Warnings int
	// TrashItems はゴミ箱のルート一覧（ページ分）。
	TrashItems []chat.TrashedSessionItem
	// TrashTotal はゴミ箱のルート総数（一時セッションを除く）。
	TrashTotal int
	// TrashOffset は今回の一覧の開始位置。
	TrashOffset int
}

// parseTrashOffset は trash_offset クエリを解析する。不正値・負値は 0 に落とす。
func parseTrashOffset(raw string) int {
	if raw == "" {
		return 0
	}
	offset, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || offset < 0 {
		return 0
	}
	return offset
}

// maintenanceTrash は trash_offset で続きを取るゴミ箱一覧を読む（JSON リクエスト時のみ）。
func (h *Options) maintenanceTrash(c *echo.Context) (chat.TrashedList, int, error) {
	offset := 0
	if isJSONRequest(c) {
		offset = parseTrashOffset(c.QueryParam("trash_offset"))
	}
	list, err := h.service.TrashedSessions(c.Request().Context(), trashPageSize, offset)
	if err != nil {
		return chat.TrashedList{}, 0, err
	}
	return list, offset, nil
}

// maintenanceTrashHead はゴミ箱一覧の先頭 20 件を読む（片付け・復元後の応答用）。
func (h *Options) maintenanceTrashHead(c *echo.Context) (chat.TrashedList, int, error) {
	list, err := h.service.TrashedSessions(c.Request().Context(), trashPageSize, 0)
	if err != nil {
		return chat.TrashedList{}, 0, err
	}
	return list, 0, nil
}

// statsDTO は chat.MaintenanceStats を DTO へ変換する。
func statsDTO(stats chat.MaintenanceStats) optionsMaintenanceStatsDTO {
	return optionsMaintenanceStatsDTO{
		TrashedSessions:  stats.TrashedSessions,
		DBFileBytesLabel: format.FormatBytes(stats.DBFileBytes),
		Retention:        newOptionsSessionRetentionDTO(stats.Retention),
	}
}

// Maintenance はゴミ箱の片付けの画面を描画する（GET /options/maintenance）。
func (h *Options) Maintenance(c *echo.Context) error {
	if isJSONRequest(c) {
		dto, err := h.maintenanceDTO(c, optionsMaintenanceView{})
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, dto)
	}
	return h.renderMaintenance(c, optionsMaintenanceView{}, http.StatusOK)
}

// RunMaintenance はゴミ箱の片付けを実行する（POST /options/maintenance）。
//
// 実行中のターンが 1 つでもあれば 409 で断る。
func (h *Options) RunMaintenance(c *echo.Context) error {
	result, err := h.service.Maintenance(c.Request().Context())
	if err != nil {
		if appErr, ok := errors.AsType[*apperr.Error](err); ok && appErr.Kind == apperr.KindConflict {
			return apperrKey(apperr.KindConflict, keyMaintenanceBusy, msgMaintenanceBusy, err)
		}
		return echo.NewHTTPError(http.StatusInternalServerError, h.localized(keyMaintenanceFailed, msgMaintenanceFailed))
	}
	stats, err := h.service.MaintenanceStats(c.Request().Context())
	if err != nil {
		return err
	}
	blocked := ""
	if h.service.ActiveRuns() > 0 {
		blocked = h.localized(keyMaintenanceBlocked, msgMaintenanceBlocked)
	}
	// 片付け直後の画面を再描画できるよう、先頭 20 件のゴミ箱一覧も含める。
	trash, trashOffset, err := h.maintenanceTrashHead(c)
	if err != nil {
		return err
	}
	items := newOptionsTrashedItemDTOs(trash.Items, h.pages.localeValue())
	return c.JSON(http.StatusOK, optionsMaintenanceResponse{
		Stats:   statsDTO(stats),
		Blocked: blocked,
		Notice:  h.localized(keyNoticeMaintenanceDone, noticeMaintenanceDone),
		Result: &optionsMaintenanceResultDTO{
			Sessions:       result.Sessions,
			Orphans:        result.Orphans,
			FileBytesLabel: format.FormatBytes(result.FileBytes),
		},
		Warnings:    len(result.Warnings),
		TrashItems:  items,
		TrashTotal:  trash.Total,
		TrashOffset: trashOffset,
		HasMore:     trashOffset+len(items) < trash.Total,
	})
}

// RestorePreview は復元の事前確認を返す（GET /options/maintenance/restore-preview?id=<id>）。
func (h *Options) RestorePreview(c *echo.Context) error {
	id := strings.TrimSpace(c.QueryParam("id"))
	if id == "" {
		return apperrValidationKey(keyMaintenanceIDRequired, "id を指定してください。")
	}
	preview, err := h.service.RestorePreview(c.Request().Context(), id)
	if err != nil {
		if appErr, ok := errors.AsType[*apperr.Error](err); ok {
			return appErr
		}
		return err
	}
	return c.JSON(http.StatusOK, optionsRestorePreviewResponse{
		EvictCount: preview.EvictCount,
		TargetCWD:  preview.TargetCWD,
	})
}

// RestoreSession はゴミ箱のセッションを復元する（POST /options/maintenance/restore）。
//
// 実行中のターンがあっても 409 にしない（決定事項13）。
func (h *Options) RestoreSession(c *echo.Context) error {
	var body optionsRestoreRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		return apperrValidationKey(keyMaintenanceIDRequired, "id を指定してください。")
	}
	if _, err := h.service.RestoreSession(c.Request().Context(), id); err != nil {
		if appErr, ok := errors.AsType[*apperr.Error](err); ok {
			return appErr
		}
		return err
	}
	stats, err := h.service.MaintenanceStats(c.Request().Context())
	if err != nil {
		return err
	}
	trash, trashOffset, err := h.maintenanceTrashHead(c)
	if err != nil {
		return err
	}
	items := newOptionsTrashedItemDTOs(trash.Items, h.pages.localeValue())
	return c.JSON(http.StatusOK, optionsRestoreResponse{
		Stats:       statsDTO(stats),
		TrashItems:  items,
		TrashTotal:  trash.Total,
		TrashOffset: trashOffset,
		HasMore:     trashOffset+len(items) < trash.Total,
		Notice:      h.localized(keyNoticeSessionRestored, noticeSessionRestored),
	})
}

// SaveRetention はセッション保持設定を保存する（POST /options/maintenance/retention）。
func (h *Options) SaveRetention(c *echo.Context) error {
	var body optionsRetentionRequest
	if err := decodeOptionsBody(c, &body, h.pages.localeValue()); err != nil {
		return err
	}
	retention, err := h.service.UpdateSessionRetention(c.Request().Context(),
		body.MaxSessionsPerCWD, body.TrashRetentionDays)
	if err != nil {
		if appErr, ok := errors.AsType[*apperr.Error](err); ok {
			return appErr
		}
		return err
	}
	stats, err := h.service.MaintenanceStats(c.Request().Context())
	if err != nil {
		return err
	}
	// 保存後の保持設定で計算し直した一覧を返す（予定日表示を即時に追従させる。決定事項 11）。
	trash, trashOffset, err := h.maintenanceTrashHead(c)
	if err != nil {
		return err
	}
	items := newOptionsTrashedItemDTOs(trash.Items, h.pages.localeValue())
	return c.JSON(http.StatusOK, optionsRetentionResponse{
		Stats:       statsDTO(stats),
		Retention:   newOptionsSessionRetentionDTO(retention),
		Notice:      h.localized(keyNoticeRetentionSaved, noticeRetentionSaved),
		TrashItems:  items,
		TrashTotal:  trash.Total,
		TrashOffset: trashOffset,
		HasMore:     trashOffset+len(items) < trash.Total,
	})
}

// maintenanceDTO は最新の統計とゴミ箱一覧を添えて DTO を組み立てる。
func (h *Options) maintenanceDTO(c *echo.Context, view optionsMaintenanceView) (optionsMaintenanceDTO, error) {
	stats, err := h.service.MaintenanceStats(c.Request().Context())
	if err != nil {
		return optionsMaintenanceDTO{}, err
	}
	view.Stats = stats
	if view.Notice == "" && view.Error == "" && view.Blocked == "" && h.service.ActiveRuns() > 0 {
		view.Blocked = h.localized(keyMaintenanceBlocked, msgMaintenanceBlocked)
	}
	// ゴミ箱一覧は常に先頭 20 件から（JSON 時のみ trash_offset で続きを取る）。
	trash, offset, err := h.maintenanceTrash(c)
	if err != nil {
		return optionsMaintenanceDTO{}, err
	}
	view.TrashItems = trash.Items
	view.TrashTotal = trash.Total
	view.TrashOffset = offset
	return newOptionsMaintenanceDTO(view, h.pages.rendererBasePath(), middleware.Token(c), h.pages.localeValue()), nil
}

// renderMaintenance はゴミ箱の片付けの画面を、最新の統計を添えて描画する。
// 画面本体は Svelte アイランド（MaintenanceOptions.svelte）で描く。
func (h *Options) renderMaintenance(c *echo.Context, view optionsMaintenanceView, status int) error {
	dto, err := h.maintenanceDTO(c, view)
	if err != nil {
		return err
	}
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		return err
	}
	html, err := h.pages.render(c, render.TemplateOptionsMaintenance, optionsMaintenancePage{
		InitialDataJSON: initialJSON,
	})
	if err != nil {
		return err
	}
	return c.HTML(status, html)
}
