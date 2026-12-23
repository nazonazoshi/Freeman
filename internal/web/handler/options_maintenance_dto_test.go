package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/web/chat"
	"freeman/internal/web/render"
	"freeman/web"
)

// TestNewOptionsMaintenanceDTO は optionsMaintenanceView から DTO の各フィールドへ写ることを固定する。
func TestNewOptionsMaintenanceDTO(t *testing.T) {
	t.Parallel()
	dto := newOptionsMaintenanceDTO(optionsMaintenanceView{
		Stats: chat.MaintenanceStats{
			TrashedSessions: 3,
			DBFileBytes:     1536,
		},
		Blocked: msgMaintenanceBusy,
		Notice:  noticeMaintenanceDone,
		Error:   msgMaintenanceFailed,
		Result: &chat.MaintenanceResult{
			Sessions:  2,
			Orphans:   1,
			FileBytes: 2048,
			Warnings:  []string{"警告1", "警告2"},
		},
		Warnings: 2,
	}, "/base", "token-1")
	if dto.Stats.TrashedSessions != 3 {
		t.Errorf("Stats.TrashedSessions = %d", dto.Stats.TrashedSessions)
	}
	// FormatBytes(1536) = "1.5 KiB"。
	if dto.Stats.DBFileBytesLabel != "1.5 KiB" {
		t.Errorf("Stats.DBFileBytesLabel = %q, want %q", dto.Stats.DBFileBytesLabel, "1.5 KiB")
	}
	if dto.Blocked != msgMaintenanceBusy {
		t.Errorf("Blocked = %q", dto.Blocked)
	}
	if dto.Notice != noticeMaintenanceDone {
		t.Errorf("Notice = %q", dto.Notice)
	}
	if dto.Error != msgMaintenanceFailed {
		t.Errorf("Error = %q", dto.Error)
	}
	if dto.Result == nil {
		t.Fatal("Result は nil であってはならない")
	}
	if dto.Result.Sessions != 2 || dto.Result.Orphans != 1 {
		t.Errorf("Result = %+v", dto.Result)
	}
	// FormatBytes(2048) = "2.0 KiB"。
	if dto.Result.FileBytesLabel != "2.0 KiB" {
		t.Errorf("Result.FileBytesLabel = %q, want %q", dto.Result.FileBytesLabel, "2.0 KiB")
	}
	if dto.Warnings != 2 {
		t.Errorf("Warnings = %d", dto.Warnings)
	}
	if dto.BasePath != "/base" {
		t.Errorf("BasePath = %q", dto.BasePath)
	}
	if dto.CSRFToken != "token-1" {
		t.Errorf("CSRFToken = %q", dto.CSRFToken)
	}

	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"trashed_sessions":3`,
		`"db_file_bytes_label":"1.5 KiB"`,
		`"sessions":2`,
		`"orphans":1`,
		`"file_bytes_label":"2.0 KiB"`,
		`"warnings":2`,
		`"base_path":"/base"`,
		`"csrf_token":"token-1"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}
	// Warnings の詳細文字列は DTO に含めない（件数のみ）。
	if strings.Contains(string(raw), "警告1") {
		t.Error("DTO JSON に警告詳細が含まれています（件数だけを出すはず）")
	}
}

// TestNewOptionsMaintenanceDTONullResult は Result が未実行（nil）のとき null になることを固定する。
func TestNewOptionsMaintenanceDTONullResult(t *testing.T) {
	t.Parallel()
	dto := newOptionsMaintenanceDTO(optionsMaintenanceView{
		Stats: chat.MaintenanceStats{TrashedSessions: 0, DBFileBytes: 512},
	}, "", "token-1")
	if dto.Result != nil {
		t.Errorf("Result = %+v, want nil", dto.Result)
	}
	if dto.Stats.DBFileBytesLabel != "512 B" {
		t.Errorf("Stats.DBFileBytesLabel = %q, want %q", dto.Stats.DBFileBytesLabel, "512 B")
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	if !strings.Contains(string(raw), `"result":null`) {
		t.Errorf("DTO JSON に result:null がありません: %s", raw)
	}
}

// TestOptionsMaintenanceShell は shell が root と初期データ埋め込みを持つことを固定する。
func TestOptionsMaintenanceShell(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの読み込みに失敗しました: %v", err)
	}
	dto := newOptionsMaintenanceDTO(optionsMaintenanceView{
		Stats:   chat.MaintenanceStats{TrashedSessions: 1},
		Blocked: "blocked</script>",
	}, "", "token-1")
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの埋め込みに失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateOptionsMaintenance, optionsMaintenancePage{
		InitialDataJSON: initialJSON,
	}, render.ViewFuncs("token-1", nil))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		`class="skip-link" href="#main"`,
		`id="main"`,
		`id="options-maintenance-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-maintenance.js",
		`\u003c/script\u003e`,
		"Freeman - ゴミ箱の片付け",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	if strings.Contains(html, `id="confirm-root"`) || strings.Contains(html, "confirm.js") {
		t.Error("shell に confirm-dialog が残っています（Svelte Dialog へ移したはず）")
	}
	// 画面本体（フォーム・状態文言）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(html, "完全に削除する") {
		t.Error("shell にボタン文言が残っています（Svelte へ移したはず）")
	}
	if strings.Contains(html, `data-confirm=`) {
		t.Error("shell に data-confirm が残っています（Svelte へ移したはず）")
	}
}

// TestNewOptionsMaintenanceDTOWithTrash は retention と trash_items が埋まることを固定する。
func TestNewOptionsMaintenanceDTOWithTrash(t *testing.T) {
	t.Parallel()
	deletedAt := time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)
	dto := newOptionsMaintenanceDTO(optionsMaintenanceView{
		Stats: chat.MaintenanceStats{
			TrashedSessions: 2,
			Retention:       config.SessionRetentionConfig{MaxSessionsPerCWD: 7, TrashRetentionDays: 14},
		},
		TrashItems: []chat.TrashedSessionItem{
			{ID: "ses-1", Title: "タイトル1", DeletedAt: deletedAt, AutoDeleteAt: deletedAt.Add(14 * 24 * time.Hour), CWD: "/tmp/work"},
			{ID: "ses-2", Title: "", DeletedAt: deletedAt.Add(-time.Hour), CWD: "/tmp/work"},
		},
		TrashTotal:  25,
		TrashOffset: 0,
	}, "/base", "token-1")

	if dto.Stats.Retention.MaxSessionsPerCWD != 7 || dto.Stats.Retention.TrashRetentionDays != 14 {
		t.Errorf("Retention = %+v, want 7/14", dto.Stats.Retention)
	}
	if len(dto.TrashItems) != 2 {
		t.Fatalf("TrashItems = %+v, want 2 件", dto.TrashItems)
	}
	wantLabel := deletedAt.In(time.Local).Format("2006-01-02 15:04")
	if dto.TrashItems[0].DeletedAtLabel != wantLabel {
		t.Errorf("DeletedAtLabel = %q, want %q", dto.TrashItems[0].DeletedAtLabel, wantLabel)
	}
	// 自動削除予定日: 設定済みの行は日時、未設定（ゼロ値）の行は「なし（手動のみ）」。
	wantAutoLabel := deletedAt.Add(14 * 24 * time.Hour).In(time.Local).Format("2006-01-02 15:04")
	if dto.TrashItems[0].AutoDeleteLabel != wantAutoLabel {
		t.Errorf("AutoDeleteLabel = %q, want %q", dto.TrashItems[0].AutoDeleteLabel, wantAutoLabel)
	}
	if dto.TrashItems[1].AutoDeleteLabel != optionTrashAutoDeleteNone {
		t.Errorf("AutoDeleteLabel（無効時） = %q, want %q", dto.TrashItems[1].AutoDeleteLabel, optionTrashAutoDeleteNone)
	}
	if dto.TrashTotal != 25 || dto.TrashOffset != 0 || !dto.HasMore {
		t.Errorf("trash_total/offset/has_more = %d/%d/%v, want 25/0/true", dto.TrashTotal, dto.TrashOffset, dto.HasMore)
	}

	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	for _, want := range []string{
		`"retention":{"max_sessions_per_cwd":7,"trash_retention_days":14}`,
		`"trash_items":[{"id":"ses-1","title":"タイトル1","deleted_at_label":"` + wantLabel + `","auto_delete_label":"` + wantAutoLabel + `","cwd":"/tmp/work"}`,
		`"auto_delete_label":"` + optionTrashAutoDeleteNone + `"`,
		`"trash_total":25`,
		`"trash_offset":0`,
		`"has_more":true`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("DTO JSON に %q がありません: %s", want, raw)
		}
	}

	// 空の一覧は null ではなく [] で出す（has_more は false）。
	empty := newOptionsMaintenanceDTO(optionsMaintenanceView{}, "", "")
	if empty.TrashItems == nil {
		t.Error("空の一覧が nil になっています（[] で出すはず）")
	}
	if empty.HasMore {
		t.Error("空の一覧で has_more が true になっています")
	}
	raw, err = json.Marshal(empty)
	if err != nil {
		t.Fatalf("空 DTO の JSON 化に失敗しました: %v", err)
	}
	if !strings.Contains(string(raw), `"trash_items":[]`) {
		t.Errorf("空の一覧が [] で出ていません: %s", raw)
	}
}
