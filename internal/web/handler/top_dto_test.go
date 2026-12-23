package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
	"freeman/internal/web/render"
	"freeman/web"

	"freeman/internal/i18n"
)

func TestNewTopDTOConversionAndSelection(t *testing.T) {
	t.Parallel()
	now := time.Now()
	rows := []chat.SessionRow{
		{
			ID: "s1", Title: "親セッション", CWD: "/tmp/proj-a", UpdatedAt: now.Add(-2 * time.Minute), Running: true,
			Children: []chat.SessionRow{
				{
					ID: "c1", Title: "subagent: 調査", Kind: repository.KindSubagent, Preset: "上位サブ", Label: "調査",
					UpdatedAt: now.Add(-time.Minute), Running: true,
				},
				{
					ID: "c2", Title: "子タイトル", Kind: repository.KindSubagent, Preset: "プリセット名",
					UpdatedAt: now,
				},
			},
		},
		{ID: "s2", Title: "別セッション", CWD: "/tmp/proj-b", UpdatedAt: now},
		{ID: "s3", Title: "パスなし", CWD: "", UpdatedAt: time.Time{}},
	}
	sel := chat.DefaultSelection{
		Provider: "openrouter", Model: "beta/model",
		Options: []chat.DefaultOption{
			{Index: 0, Provider: "opencode-go", ID: "alpha/model", Name: "Alpha"},
			{Index: 1, Provider: "openrouter", ID: "beta/model", Name: "Beta"},
			{Index: 2, Provider: "openrouter", ID: "alpha/model", Name: "同名"},
		},
	}
	dto := newTopDTO(rows, "/tmp/proj-a", sel, nil, "通知文", "/base", "token-1", i18n.LocaleJA)

	if dto.DefaultCWD != "/tmp/proj-a" || dto.Notice != "通知文" || dto.BasePath != "/base" || dto.CSRFToken != "token-1" {
		t.Errorf("DTO 基本情報 = %+v", dto)
	}
	if len(dto.Groups) != 3 {
		t.Fatalf("グループ数 = %d, want 3: %+v", len(dto.Groups), dto.Groups)
	}
	g0 := dto.Groups[0]
	if g0.Path != "/tmp/proj-a" || !g0.HasPath || g0.Label != "proj-a" || !g0.Running {
		t.Errorf("グループ0 = %+v", g0)
	}
	if len(g0.Rows) != 1 {
		t.Fatalf("グループ0 の行数 = %d, want 1", len(g0.Rows))
	}
	row := g0.Rows[0]
	if row.ID != "s1" || row.Title != "親セッション" || !row.Running {
		t.Errorf("親行 = %+v", row)
	}
	if row.UpdatedAtLabel != render.TimeAgo(now.Add(-2*time.Minute)) || row.UpdatedAtLabel == "" {
		t.Errorf("親行の相対時刻ラベル = %q", row.UpdatedAtLabel)
	}
	if len(row.Children) != 2 {
		t.Fatalf("子の件数 = %d, want 2", len(row.Children))
	}
	// DisplayTitle は Label 優先、次に Preset。
	if row.Children[0].DisplayTitle != "調査" || row.Children[0].Preset != "上位サブ" || !row.Children[0].Running {
		t.Errorf("子0 = %+v", row.Children[0])
	}
	if row.Children[1].DisplayTitle != "プリセット名" || row.Children[1].Running {
		t.Errorf("子1 = %+v", row.Children[1])
	}
	if dto.Groups[2].HasPath || dto.Groups[2].Path != "(作業ディレクトリなし)" {
		t.Errorf("パスなしグループ = %+v", dto.Groups[2])
	}
	if dto.Groups[2].Rows[0].UpdatedAtLabel != "" {
		t.Errorf("ゼロ時刻のラベル = %q, want 空", dto.Groups[2].Rows[0].UpdatedAtLabel)
	}
	// selected は Provider と ID の両方が一致するときだけ（同名 ID でも別 Provider は選ばれない）。
	wantSelected := []bool{false, true, false}
	if len(dto.DefaultSelection.Options) != 3 {
		t.Fatalf("選択肢数 = %d, want 3", len(dto.DefaultSelection.Options))
	}
	for i, opt := range dto.DefaultSelection.Options {
		if opt.Selected != wantSelected[i] {
			t.Errorf("選択肢%d selected = %v, want %v (%+v)", i, opt.Selected, wantSelected[i], opt)
		}
	}
	if dto.DefaultSelection.Provider != "openrouter" || dto.DefaultSelection.Model != "beta/model" {
		t.Errorf("既定選択 = %+v", dto.DefaultSelection)
	}
}

func TestTopDTOShellAndJSONEscape(t *testing.T) {
	t.Parallel()
	renderer, err := render.New(web.FS, "")
	if err != nil {
		t.Fatalf("テンプレートの解析に失敗しました: %v", err)
	}
	rows := []chat.SessionRow{
		{ID: "s1", Title: "</script><b>危険</b>", CWD: "/tmp/proj", UpdatedAt: time.Now()},
	}
	dto := newTopDTO(rows, "/tmp/proj", chat.DefaultSelection{}, nil, "", "", "token", i18n.LocaleJA)
	initialJSON, err := embedInitialData(dto)
	if err != nil {
		t.Fatalf("初期データの JSON 化に失敗しました: %v", err)
	}
	html, err := renderer.Render(render.TemplateIndex, topPage{InitialDataJSON: initialJSON},
		render.ViewFuncs("token", markdown.New().Render))
	if err != nil {
		t.Fatalf("shell の描画に失敗しました: %v", err)
	}
	for _, want := range []string{
		`id="top-root"`, `id="initial-data"`, `assets/top.js`, `id="confirm-root"`,
		`id="top-action-open"`, `aria-label="アクション"`,
		`自由に動くエージェント`, `読み込み中…`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("shell に %q がありません", want)
		}
	}
	// 旧 JS4本と断片テンプレートへの参照が残らないこと。
	for _, unwanted := range []string{"session-list.js", "session-tabs.js", "session-running.js", "dir-picker.js", `id="dir-picker"`} {
		if strings.Contains(html, unwanted) {
			t.Errorf("shell に不要な参照 %q が残っています", unwanted)
		}
	}
	// JSON エスケープ: </script> がそのまま埋め込まれると script が壊れるため、
	// \u003c 形式（json.Marshal の既定）になっていること。
	if strings.Contains(html, "</script><b>危険</b>") {
		t.Error("タイトルがエスケープされずに埋め込まれています（XSS）")
	}
	if !strings.Contains(html, `\u003c/script\u003e`) {
		t.Errorf("JSON エスケープされていません: %.500s", html)
	}
	// 初期データ JSON を取り出して DTO として読めること。
	start := strings.Index(html, `id="initial-data"`)
	open := strings.Index(html[start:], ">")
	contentStart := start + open + 1
	end := strings.Index(html[contentStart:], "</script>")
	var decoded topDTO
	if err := json.Unmarshal([]byte(html[contentStart:contentStart+end]), &decoded); err != nil {
		t.Fatalf("埋め込み JSON の復号に失敗しました: %v", err)
	}
	if len(decoded.Groups) != 1 || decoded.Groups[0].Rows[0].Title != "</script><b>危険</b>" {
		t.Errorf("復号した DTO = %+v", decoded)
	}
}
