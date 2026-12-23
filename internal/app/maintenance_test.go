package app_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOptionsMaintenancePage はゴミ箱の片付けの画面が shell と初期データを出すことを固定する（R-SES-9）。
// 画面本体は Svelte アイランド（MaintenanceOptions.svelte）が描く。
func TestOptionsMaintenancePage(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/maintenance")
	if status != http.StatusOK {
		t.Fatalf("GET /options/maintenance のステータス = %d, want 200", status)
	}
	for _, want := range []string{
		"Freeman - ゴミ箱の片付け",
		`id="options-maintenance-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-maintenance.js",
		`"trashed_sessions":0`,
		`"db_file_bytes_label":`,
		`"blocked":""`,
		`"notice":""`,
		`"error":""`,
		`"result":null`,
		`"warnings":0`,
		`"csrf_token":`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("片付けの画面に %q がありません", want)
		}
	}
	if strings.Contains(page, `id="confirm-root"`) || strings.Contains(page, "confirm.js") {
		t.Error("shell に confirm-dialog が残っています（Svelte Dialog へ移したはず）")
	}
	// 画面本体（フォーム・ボタン・状態文言）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(page, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if strings.Contains(page, "完全に削除する") {
		t.Error("shell にボタン文言が残っています（Svelte へ移したはず）")
	}
	if strings.Contains(page, "data-confirm=") {
		t.Error("shell に data-confirm が残っています（Svelte へ移したはず）")
	}
	// P1-4: プロバイダ画面も Svelte アイランド化され、ナビはコンポーネントが描く。
	// shell の有無と初期データで固定し、ナビ項目は Svelte テストで固定する。
	_, providers := b.get("/options/providers")
	if !strings.Contains(providers, `id="options-providers-root"`) || !strings.Contains(providers, "options-providers.js") {
		t.Error("プロバイダ画面の shell がありません")
	}
}

// TestOptionsMaintenanceRun は実行ボタンでゴミ箱が空になり、画面に結果が出ることを固定する（A61）。
func TestOptionsMaintenanceRun(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	sessionID := createSession(t, b, t.TempDir())
	resp := b.postForm("/sessions/"+sessionID+"/delete", url.Values{})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("セッション削除のステータス = %d, want 303", resp.StatusCode)
	}
	trashed := filepath.Join(cfg.Home, "trash", sessionID)
	if _, err := os.Stat(trashed); err != nil {
		t.Fatalf("trash に移っていません: %v", err)
	}

	// 初期データには削除待ちの件数が入る。
	_, page := b.get("/options/maintenance")
	if !strings.Contains(page, `"trashed_sessions":1`) {
		t.Errorf("ゴミ箱の件数が初期データにありません")
	}

	resp, body := b.postJSON("/options/maintenance", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("片付けのステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	for _, want := range []string{
		`"notice":"ゴミ箱を片付けました`,
		`"sessions":1`,
		`"orphans":`,
		`"file_bytes_label":`,
		`"warnings":0`,
		`"trashed_sessions":0`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("片付け応答 JSON に %q がありません: %s", want, body)
		}
	}
	status, jsonBody := b.getJSON("/options/maintenance")
	if status != http.StatusOK || !strings.Contains(jsonBody, `"trashed_sessions":0`) {
		t.Errorf("GET JSON /options/maintenance = %d %s", status, jsonBody)
	}

	// ディスクからは消え、セッション一覧にも出ない。
	if _, err := os.Stat(trashed); !os.IsNotExist(err) {
		t.Errorf("trash が残っています: %v", err)
	}
	status, _ = b.get("/sessions/" + sessionID)
	if status != http.StatusNotFound {
		t.Errorf("削除済みセッションのステータス = %d, want 404", status)
	}
}

// TestOptionsMaintenanceRejectsRunningTurn は実行中のターンがあると拒否することを固定する。
func TestOptionsMaintenanceRejectsRunningTurn(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, release := blockedProvider(t, "最初の応答")
	defer release.Do(func() { close(gate) })
	useFakeProvider(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, "")
	sessionID := createSession(t, b, t.TempDir())

	// 応答を止めたままターンを開始し、実行中の状態を作る。
	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "テスト"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v", err)
	}

	// 実行中は初期データに警告が入り、ボタン無効化は Svelte 側が出す。
	_, page := b.get("/options/maintenance")
	if !strings.Contains(page, `"blocked":"ターンを実行中のため実行できません`) {
		t.Error("実行中の警告が初期データに出ていません")
	}

	// POST はサーバ側でも 409 JSON エラーで拒否する。
	conflict, conflictBody := b.postJSON("/options/maintenance", nil)
	if conflict.StatusCode != http.StatusConflict {
		t.Errorf("実行中の片付けのステータス = %d, want 409", conflict.StatusCode)
	}
	if !strings.Contains(string(conflictBody), `"error":"ターンを実行中はゴミ箱を片付けられません`) {
		t.Errorf("409 JSON 応答にブロック理由がありません: %s", conflictBody)
	}
	// ターンの終端確定まで待ってから終わる。待たずに TempDir を消すと同期の書き込みと競合する。
	release.Do(func() { close(gate) })
	stop := b.postForm("/turns/"+started.TurnID+"/stop", url.Values{})
	_ = stop.Body.Close()
	if stop.StatusCode != http.StatusNoContent && stop.StatusCode != http.StatusOK {
		t.Errorf("停止のステータス = %d", stop.StatusCode)
	}
}

// TestOptionsMaintenanceRestoreAndRetention は復元プレビュー・復元・保持設定保存の
// HTTP 層（ステータスと主なボディ固定）を固定する（M8）。
func TestOptionsMaintenanceRestoreAndRetention(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	sessionID := createSession(t, b, t.TempDir())
	resp := b.postForm("/sessions/"+sessionID+"/delete", url.Values{})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("セッション削除のステータス = %d, want 303", resp.StatusCode)
	}

	// プレビュー: id 無しは 422。
	status, body := b.getJSON("/options/maintenance/restore-preview")
	if status != http.StatusUnprocessableEntity {
		t.Errorf("id 無しプレビューのステータス = %d, want 422: %s", status, body)
	}
	// プレビュー: 正常系は 200 で evict_count / target_cwd を返す。
	status, body = b.getJSON("/options/maintenance/restore-preview?id=" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("プレビューのステータス = %d, want 200: %s", status, body)
	}
	for _, want := range []string{`"evict_count":`, `"target_cwd":`} {
		if !strings.Contains(body, want) {
			t.Errorf("プレビュー応答に %q がありません: %s", want, body)
		}
	}
	// プレビュー: 存在しない ID は 404。
	status, body = b.getJSON("/options/maintenance/restore-preview?id=20990101-000000-ffffffff")
	if status != http.StatusNotFound {
		t.Errorf("存在しない ID のプレビューのステータス = %d, want 404: %s", status, body)
	}

	// 復元: 正常系は 200 で notice と統計を返す。
	rresp, rbody := b.postJSON("/options/maintenance/restore", map[string]string{"id": sessionID})
	if rresp.StatusCode != http.StatusOK {
		t.Fatalf("復元のステータス = %d, want 200: %s", rresp.StatusCode, rbody)
	}
	for _, want := range []string{
		`"notice":"セッションを復元しました。"`,
		`"trashed_sessions":0`,
		`"trash_items":[]`,
	} {
		if !strings.Contains(string(rbody), want) {
			t.Errorf("復元応答に %q がありません: %s", want, rbody)
		}
	}
	if _, err := os.Stat(filepath.Join(cfg.Home, "sessions", sessionID)); err != nil {
		t.Errorf("復元後に sessions/ へ戻っていません: %v", err)
	}
	// 復元: もうゴミ箱に無いセッションは 422。
	rresp, rbody = b.postJSON("/options/maintenance/restore", map[string]string{"id": sessionID})
	if rresp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("復元済みセッションの復元のステータス = %d, want 422: %s", rresp.StatusCode, rbody)
	}
	// 復元: id 無しは 422。
	rresp, rbody = b.postJSON("/options/maintenance/restore", map[string]string{"id": ""})
	if rresp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("id 無し復元のステータス = %d, want 422: %s", rresp.StatusCode, rbody)
	}

	// 保持設定保存: 正常系は 200 で保存値と統計を返す。
	sresp, sbody := b.postJSON("/options/maintenance/retention", map[string]int{
		"max_sessions_per_cwd": 7, "trash_retention_days": 14,
	})
	if sresp.StatusCode != http.StatusOK {
		t.Fatalf("保持設定保存のステータス = %d, want 200: %s", sresp.StatusCode, sbody)
	}
	for _, want := range []string{
		`"notice":"保持設定を保存しました。"`,
		`"max_sessions_per_cwd":7`, `"trash_retention_days":14`,
	} {
		if !strings.Contains(string(sbody), want) {
			t.Errorf("保持設定応答に %q がありません: %s", want, sbody)
		}
	}
	// 保持設定保存: 負値は 422。
	sresp, sbody = b.postJSON("/options/maintenance/retention", map[string]int{
		"max_sessions_per_cwd": -1, "trash_retention_days": 14,
	})
	if sresp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("負値の保持設定保存のステータス = %d, want 422: %s", sresp.StatusCode, sbody)
	}
}
