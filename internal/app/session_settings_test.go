package app_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/web/chat"
)

// TestRootPageOnlySelectsCWD はルート画面からプロファイル・モデル選択が消えたことを確認する。
func TestRootPageOnlySelectsCWD(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	status, page := b.get("/")
	if status != http.StatusOK {
		t.Fatalf("GET / のステータス = %d, want 200", status)
	}
	// P1-2: フォーム契約は Svelte ソース側で固定する（cwd / default_model_index / _csrf_token）。
	svelte := readTopSvelteSources(t)
	for _, want := range []string{`name="cwd"`, `name="default_model_index"`, `name="_csrf_token"`, `action="{basePath}/default-model"`} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
	for _, unwanted := range []string{`name="provider"`, `name="model"`, `id="model-panel"`} {
		if strings.Contains(page, unwanted) || strings.Contains(svelte, unwanted) {
			t.Errorf("ルート画面に %s が残っています", unwanted)
		}
	}
}

// TestSessionSettingsUIAndUpdate はセッション画面のモデル・Thinking Level 変更を確認する。
func TestSessionSettingsUIAndUpdate(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	saveSessionSettingsModels(t, cfg)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	sessionID := createSession(t, b, t.TempDir())

	status, page := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d, want 200", status)
	}
	// S1-3: 設定UIは Svelte アイランドで描くため、HTML には初期データ JSON が埋め込まれる。
	for _, want := range []string{`id="chat-root"`, `id="initial-data"`} {
		if !strings.Contains(page, want) {
			t.Errorf("セッション画面に %q がありません", want)
		}
	}
	initial := extractInitialData(t, page)
	if initial.Conversation.Footer.Model != "model-a" || initial.Conversation.Footer.Provider != "fake" {
		t.Errorf("フッターの初期モデル/プロバイダ = %q/%q, want model-a/fake", initial.Conversation.Footer.Model, initial.Conversation.Footer.Provider)
	}
	if initial.Settings == nil {
		t.Fatal("初期データに settings がありません")
	}
	if strings.Contains(page, "data-session-settings-submit") {
		t.Error("設定の適用ボタンが残っています（選択時に自動保存するため不要）")
	}

	resp := b.postForm("/sessions/"+sessionID+"/settings", url.Values{
		"model_index":      {sessionModelBIndex(page)},
		"reasoning_effort": {"low"},
	})
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("設定更新のステータス = %d, want 303", resp.StatusCode)
	}

	_, page = b.get("/sessions/" + sessionID)
	initial = extractInitialData(t, page)
	if initial.Conversation.Footer.Model != "model-b" {
		t.Errorf("変更後のモデル = %q, want model-b", initial.Conversation.Footer.Model)
	}
	if initial.Settings == nil || initial.Settings.ReasoningEffort != "low" {
		t.Errorf("変更後の Thinking Level = %+v, want low", initial.Settings)
	}
}

// TestSessionSettingsFetchDoesNotReload は、画面からの fetch による設定保存が
// ページ遷移（303）ではなく 204 を返すことを確認する。
// 303 を返すとブラウザが再読み込みし、スクロール位置が先頭へ戻ってしまう。
func TestSessionSettingsFetchDoesNotReload(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	saveSessionSettingsModels(t, cfg)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	sessionID := createSession(t, b, t.TempDir())

	_, page := b.get("/sessions/" + sessionID)
	form := url.Values{"model_index": {sessionModelBIndex(page)}, "reasoning_effort": {"low"}}
	form.Set("_csrf_token", b.csrf)
	req, err := http.NewRequest(http.MethodPost, b.base+"/sessions/"+sessionID+"/settings",
		strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("設定更新のリクエストに失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("fetch での設定更新のステータス = %d, want 204", resp.StatusCode)
	}
	if location := resp.Header.Get("Location"); location != "" {
		t.Errorf("fetch での設定更新に Location があります: %s", location)
	}
}

// saveSessionSettingsModels はセッション設定テスト用のモデル一覧を保存する。
func saveSessionSettingsModels(t *testing.T, cfg *config.Config) {
	t.Helper()
	store := newDBModelsStore(t, cfg)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"fake": {
				DefaultModel: "model-a",
				Models:       []provider.Model{{ID: "model-a"}, {ID: "model-b"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
}

// sessionModelBIndex は埋め込み初期データ JSON から model-b の選択肢の添字を取り出す（S1-3）。
func sessionModelBIndex(page string) string {
	initial := extractInitialData2(page)
	if initial == nil || initial.Settings == nil {
		panic("初期データに settings がありません")
	}
	for _, opt := range initial.Settings.ModelOptions {
		if opt.ModelID == "model-b" {
			return fmt.Sprintf("%d", opt.Index)
		}
	}
	panic("model-b の選択肢が初期データにありません")
}

type initialDataForTest struct {
	Conversation struct {
		Footer struct {
			Model               string `json:"model"`
			Provider            string `json:"provider"`
			ContextPercentLabel string `json:"context_percent_label"`
			TurnCount           int    `json:"turn_count"`
		} `json:"footer"`
		ActiveTurnID string `json:"active_turn_id"`
		Messages     []struct {
			Role        string `json:"role"`
			HTML        string `json:"html"`
			Attachments []struct {
				ID       string `json:"id"`
				Filename string `json:"filename"`
			} `json:"attachments"`
		} `json:"messages"`
	} `json:"conversation"`
	Settings *struct {
		CurrentModelIndex int      `json:"current_model_index"`
		ReasoningEffort   string   `json:"reasoning_effort"`
		ReasoningLevels   []string `json:"reasoning_levels"`
		ModelOptions      []struct {
			Index    int    `json:"index"`
			Provider string `json:"provider"`
			ModelID  string `json:"model_id"`
		} `json:"model_options"`
	} `json:"settings"`
}

func extractInitialData2(page string) *initialDataForTest {
	start := strings.Index(page, `id="initial-data"`)
	if start < 0 {
		return nil
	}
	open := strings.Index(page[start:], ">")
	if open < 0 {
		return nil
	}
	contentStart := start + open + 1
	end := strings.Index(page[contentStart:], "</script>")
	if end < 0 {
		return nil
	}
	raw := page[contentStart : contentStart+end]
	var data initialDataForTest
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return nil
	}
	return &data
}

func extractInitialData(t *testing.T, page string) initialDataForTest {
	t.Helper()
	data := extractInitialData2(page)
	if data == nil {
		t.Fatal("初期データ JSON が埋め込まれていません")
	}
	return *data
}

// TestSessionFooterShowsContextPercent はフッターの context 使用率と、
// ヘッダーからモデル名が消えたことを確認する。
func TestSessionFooterShowsContextPercent(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer := chatProvider(t)
	useFakeProvider(cfg, providerServer.URL)
	cfg.ModelOverrides = map[string]config.ModelOverride{
		"model-a": {ContextWindow: 1000},
	}
	server := newChatTestServer(t, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "テストして"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
	}

	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	streamResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	percent := ""
	for _, event := range readSSE(t, streamResp) {
		if event.Name != "status" {
			continue
		}
		value, _ := event.Data["contextPercentLabel"].(string)
		if value != "" {
			percent = value
		}
	}
	if percent == "" {
		t.Fatal("status イベントに contextPercentLabel がありません")
	}

	status, page := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d, want 200", status)
	}
	// フッターは最後のモデル呼び出しの文脈サイズ（9 + 4 = 13）を使う。
	// prompt_tokens の合算（14）をそのまま使うと使用率がずれる（S1-3: 初期データ JSON で確認）。
	initial := extractInitialData(t, page)
	if initial.Conversation.Footer.ContextPercentLabel != "1.3%" {
		t.Errorf("フッターの context 使用率 = %q, want 1.3%%", initial.Conversation.Footer.ContextPercentLabel)
	}
	// ヘッダーはタイトルだけ。cwd とプロバイダは右パネルのセッション欄に出す。
	if regexp.MustCompile(`<p class="truncate text-xs muted">`).MatchString(page) {
		t.Errorf("ヘッダーにサブタイトルが残っています: %s", page)
	}
}
