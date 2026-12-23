package app_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

// TestOptionsConfigPage は設定の再読み込みの画面が shell と初期データを出すことを固定する。
// 画面本体は Svelte アイランド（ConfigOptions.svelte）が描く。
func TestOptionsConfigPage(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/config")
	if status != http.StatusOK {
		t.Fatalf("GET /options/config のステータス = %d, want 200", status)
	}
	for _, want := range []string{
		"Freeman - 言語と設定",
		`id="options-config-root"`,
		`<script type="application/json" id="initial-data">`,
		"options-config.js",
		`"changed":false`,
		`"blocked":""`,
		`"notice":""`,
		`"error":""`,
		`"csrf_token":`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("再読み込みの画面に %q がありません", want)
		}
	}
	// 画面本体（フォーム・状態文言）は Svelte 側が描くため、shell に残っていないこと。
	if strings.Contains(page, `name="_csrf_token"`) {
		t.Error("shell にフォームフィールドが残っています（Svelte へ移したはず）")
	}
	if strings.Contains(page, "config.json に変更はありません") {
		t.Error("shell に状態文言が残っています（Svelte へ移したはず）")
	}
	// P1-4: プロバイダ画面も Svelte アイランド化され、ナビはコンポーネントが描く。
	// shell の有無と初期データで固定し、ナビ項目は Svelte テストで固定する。
	_, providers := b.get("/options/providers")
	if !strings.Contains(providers, `id="options-providers-root"`) || !strings.Contains(providers, "options-providers.js") {
		t.Error("プロバイダ画面の shell がありません")
	}
}

// TestOptionsConfigReloadApplies は手編集した config.json が新しいセッションへ反映されることを固定する。
func TestOptionsConfigReloadApplies(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	// 手編集相当: config.json 専用項目（bash_timeout_s）を変えて保存し、画面から再読み込みする。
	// max_duration_m は DB（config テーブル）管理のため config.json の手編集では上書きされない。
	cfg.Agent.BashTimeoutSec = 240
	if err := cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}
	cfg.Agent.BashTimeoutSec = 120

	resp, body := b.postJSON("/options/config", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("再読み込みのステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"notice":"config.json を再読み込みしました`) || !strings.Contains(string(body), `"changed":false`) {
		t.Errorf("再読み込み応答 JSON が不正です: %s", body)
	}
	if got := cfg.Agent.BashTimeoutSec; got != 240 {
		t.Errorf("再読み込み後の bash_timeout_s = %d, want 240", got)
	}

	// 新しく作るセッションの作成後も config.json の値が保たれている。
	sessionID := createSession(t, b, t.TempDir())
	_ = sessionID
	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("config.json の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(data), `"bash_timeout_s": 240`) {
		t.Errorf("config.json に bash_timeout_s 240 がありません")
	}

	status, jsonBody := b.getJSON("/options/config")
	if status != http.StatusOK || !strings.Contains(jsonBody, `"changed":false`) {
		t.Errorf("GET JSON /options/config = %d %s", status, jsonBody)
	}
	_, page := b.get("/options/config")
	if !strings.Contains(page, `"changed":false`) {
		t.Error("再読み込み後に変更なしの初期データになっていません")
	}
}

// TestOptionsConfigReloadRejectsRunningTurn は実行中のターンがあると拒否することを固定する。
func TestOptionsConfigReloadRejectsRunningTurn(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, release := blockedProvider(t, "最初の応答")
	defer release.Do(func() { close(gate) })
	useFakeProvider(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, "")
	sessionID := createSession(t, b, t.TempDir())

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

	_, page := b.get("/options/config")
	if !strings.Contains(page, `"blocked":"ターンを実行中のため実行できません`) {
		t.Error("実行中の警告が初期データに出ていません")
	}

	conflict, conflictBody := b.postJSON("/options/config", nil)
	if conflict.StatusCode != http.StatusConflict {
		t.Errorf("実行中の再読み込みのステータス = %d, want 409", conflict.StatusCode)
	}
	if !strings.Contains(string(conflictBody), `"error":"ターンを実行中は config.json の再読み込みを行えません`) {
		t.Errorf("409 JSON 応答にブロック理由がありません: %s", conflictBody)
	}
	release.Do(func() { close(gate) })
	stop := b.postForm("/turns/"+started.TurnID+"/stop", url.Values{})
	_ = stop.Body.Close()
}

// TestOptionsConfigReloadInvalidKeepsCurrent は壊れた config.json でエラー画面になり、
// 現在の設定が変わらないことを固定する。
func TestOptionsConfigReloadInvalidKeepsCurrent(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	if err := os.WriteFile(cfg.ConfigPath, []byte("{壊れた_json"), 0o600); err != nil {
		t.Fatalf("壊れた config.json の書き込みに失敗しました: %v", err)
	}
	resp, errBody := b.postJSON("/options/config", nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("壊れた config.json での再読み込みのステータス = %d, want 500: %s", resp.StatusCode, errBody)
	}
	if !strings.Contains(string(errBody), `"error":"config.json を再読み込みできませんでした`) {
		t.Errorf("エラーの文言が JSON 応答に出ていません: %s", errBody)
	}
	if cfg.Agent.MaxDurationMin != 0 {
		t.Errorf("失敗後の max_duration_m = %d, want 0", cfg.Agent.MaxDurationMin)
	}
}
