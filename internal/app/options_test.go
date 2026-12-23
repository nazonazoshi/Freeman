package app_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"freeman/internal/provider"
)

func TestOptionsPageSavesEncryptedAPIKey(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/providers")
	if status != http.StatusOK {
		t.Fatalf("GET /options/providers のステータス = %d, want 200", status)
	}
	// P1-4: 画面本体は Svelte アイランド。shell は root と初期データ JSON を出す。
	for _, want := range []string{"Freeman - プロバイダの設定", `id="options-providers-root"`, `id="initial-data"`, `"name":"openrouter"`, `"csrf_token":`} {
		if !strings.Contains(page, want) {
			t.Errorf("オプション画面の shell に %q がありません", want)
		}
	}
	if !strings.Contains(page, "options-providers.js") {
		t.Error("オプション画面の shell に options-providers.js がありません")
	}
	if strings.Contains(page, "sk-live-secret") {
		t.Error("オプション画面に API キーの平文が載っています")
	}

	resp, body := b.postJSON("/options/providers/openrouter/api-key", map[string]string{"api_key": "sk-live-secret"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("API キー保存のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"api_key_configured":true`) || !strings.Contains(string(body), "APIキーを保存しました。") {
		t.Errorf("API キー保存応答 JSON が不正です: %s", body)
	}
	if strings.Contains(string(body), "sk-live-secret") {
		t.Error("保存応答 JSON に API キーの平文が含まれています")
	}

	// API キーは config テーブルへ暗号文で保存され、config.json には書かない。
	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("config.json の読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), "sk-live-secret") {
		t.Error("config.json に API キーが平文で保存されています")
	}
	if strings.Contains(string(data), "enc:v1:") {
		t.Error("config.json に暗号文が残っています（DB が正）")
	}
	if got := reloadConfigWithDB(t, cfg).Providers["openrouter"].APIKey; got != "sk-live-secret" {
		t.Errorf("再起動相当の api_key = %q, want sk-live-secret", got)
	}

	_, page = b.get("/options/providers")
	if !strings.Contains(page, `"api_key_configured":true`) {
		t.Error("保存後に API キー設定済みの初期データがありません")
	}
	if strings.Contains(page, "sk-live-secret") {
		t.Error("保存後に API キーの平文が初期データに載っています")
	}
}

func TestOptionsPageSavesModelSelection(t *testing.T) {
	cfg := newTestConfig(t)
	store := newDBModelsStore(t, cfg)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				DefaultModel: "alpha/model",
				Models:       []provider.Model{{ID: "alpha/model"}, {ID: "beta/model"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	resp, body := b.postJSON("/options/providers/openrouter/models", map[string]any{
		"models": []string{"beta/model"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("モデル保存のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "モデルの利用設定を保存しました。") {
		t.Errorf("モデル保存応答 JSON に notice がありません: %s", body)
	}

	file, err := store.Load()
	if err != nil {
		t.Fatalf("models.json の読み込みに失敗しました: %v", err)
	}
	entry := file.Providers["openrouter"]
	if entry.DefaultModel != "beta/model" {
		t.Errorf("default_model = %q, want beta/model", entry.DefaultModel)
	}
	if !entry.Models[0].Disabled || entry.Models[1].Disabled {
		t.Errorf("models = %+v", entry.Models)
	}
}

// TestOptionsPageSavesDefaultModel は既定のプロファイル・モデルが1組だけ保存されることを確認する。
//
// プロファイルごとに既定を持たせると、有効なプロファイルが 2 つあるときに既定が
// 2 つ見えてしまう。画面全体で 1 組に統一する。
func TestOptionsPageSavesDefaultModel(t *testing.T) {
	cfg := newTestConfig(t)
	store := newDBModelsStore(t, cfg)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {
				DefaultModel: "alpha/model",
				Models:       []provider.Model{{ID: "alpha/model"}},
			},
			"openrouter": {
				DefaultModel: "beta/model",
				Models:       []provider.Model{{ID: "beta/model"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	_, page := b.get("/")
	if got := strings.Count(page, "既定プロファイル"); got != 0 {
		t.Errorf("オプション画面以外に既定プロファイルの表示 = %d 件, want 0 件", got)
	}
	// P1-2: 既定モデル選択肢は初期データ JSON から取る。
	var index string
	for _, opt := range extractTopData(t, page).DefaultSelection.Options {
		if opt.ID == "beta/model" && opt.Provider == "openrouter" {
			index = strconv.Itoa(opt.Index)
			break
		}
	}
	if index == "" {
		t.Fatalf("既定モデルの選択肢に beta/model / openrouter がありません: %s", page)
	}

	resp := b.postForm("/default-model", url.Values{"default_model_index": {index}})
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("既定モデル保存のステータス = %d, want 303", resp.StatusCode)
	}
	if location := resp.Header.Get("Location"); location != "/?saved=default-model" {
		t.Errorf("Location = %q", location)
	}

	reloaded := reloadConfigWithDB(t, cfg)
	if reloaded.DefaultProvider != "openrouter" {
		t.Errorf("default_provider = %q, want openrouter", reloaded.DefaultProvider)
	}
	_, page = b.get("/?saved=default-model")
	if extractTopData(t, page).Notice != "既定モデルを保存しました。" {
		t.Error("保存後の通知がありません")
	}
}

// TestOptionsPageSavesSystemPromptAppend は追記プロンプトの保存と表示を確認する（R-PRM-6）。
func TestOptionsPageSavesSystemPromptAppend(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()

	resp, body := b.postJSON("/options/prompt", map[string]string{
		"system_prompt_append": "回答は日本語で行う。",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("追記の保存ステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if got := string(body); !strings.Contains(got, `"system_prompt_append":"回答は日本語で行う。"`) || !strings.Contains(got, "システムプロンプトの追記を保存しました。") {
		t.Errorf("保存応答 JSON が不正です: %s", got)
	}

	reloaded := reloadConfigWithDB(t, cfg)
	if got := reloaded.Agent.SystemPromptAppend; got != "回答は日本語で行う。" {
		t.Errorf("system_prompt_append = %q", got)
	}

	// GET (HTML shell): root と初期データ JSON を出す。
	_, page := b.get("/options/prompt")
	for _, want := range []string{
		`id="options-prompt-root"`,
		`id="initial-data"`,
		`"system_prompt_append":"回答は日本語で行う。"`,
		"options-prompt.js",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("プロンプト設定画面の shell に %q がありません", want)
		}
	}

	// GET (JSON): Accept: application/json なら DTO を返す。
	status, jsonBody := b.getJSON("/options/prompt")
	if status != http.StatusOK || !strings.Contains(jsonBody, `"system_prompt_append":"回答は日本語で行う。"`) {
		t.Errorf("GET JSON /options/prompt = %d %s", status, jsonBody)
	}
}

// TestOptionsPageIssuesAPIToken は画面発行・即時反映・発行ボタン非表示・無効化を確認する。
func TestOptionsPageIssuesAPIToken(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()

	status, page := b.get("/options/api")
	if status != http.StatusOK {
		t.Fatalf("GET /options/api のステータス = %d, want 200", status)
	}
	// P1-3b: 画面本体は Svelte アイランド。shell は root と初期データ JSON を出す。
	for _, want := range []string{
		`id="options-api-root"`,
		`id="initial-data"`,
		`"configured":false`,
		`"from_env":false`,
		`"issued_token":""`,
		"options-api.js",
		"Freeman - API トークンの設定",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("API トークン画面の shell に %q がありません", want)
		}
	}
	if strings.Contains(page, "手入力で設定") {
		t.Error("手入力フォームが残っています")
	}
	if strings.Contains(page, `name="_csrf_token"`) {
		t.Error("shell にフォームが残っています（Svelte へ移したはず）")
	}
	// 発行前は API 無効（404）。
	if s, _, _ := apiGet(t, server.URL+"/api/v1/", apiTokenForTest); s != http.StatusNotFound {
		t.Errorf("発行前の API ステータス = %d, want 404", s)
	}

	// 発行: 64 文字 hex が JSON 応答に一度だけ返り、Location は付かない。
	resp, body := b.postJSON("/options/api/issue", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("発行のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	issued := ""
	if m := regexp.MustCompile(`"issued_token":"([0-9a-f]{64})"`).FindStringSubmatch(string(body)); m != nil {
		issued = m[1]
	}
	if issued == "" {
		t.Fatalf("発行応答の JSON に 64 文字 hex がありません: %s", body)
	}
	if !strings.Contains(string(body), `"configured":true`) {
		t.Error("発行応答の JSON に configured:true がありません")
	}
	if location := resp.Header.Get("Location"); strings.Contains(location, issued) {
		t.Errorf("Location に平文が含まれています: %q", location)
	}
	// 発行は即時反映される（再起動なしで発行済みトークンが通る）。
	if s, _, _ := apiGet(t, server.URL+"/api/v1/", issued); s != http.StatusOK {
		t.Errorf("発行直後の API ステータス = %d, want 200", s)
	}
	// 再表示されないこと。初期データの issued_token は空へ戻る。
	_, page = b.get("/options/api")
	if strings.Contains(page, issued) {
		t.Error("トークンが再表示されています")
	}
	if !strings.Contains(page, `"configured":true`) || !strings.Contains(page, `"issued_token":""`) {
		t.Error("発行後の初期データが configured:true / issued_token 空になっていません")
	}
	status, jsonBody := b.getJSON("/options/api")
	if status != http.StatusOK || strings.Contains(jsonBody, issued) || !strings.Contains(jsonBody, `"issued_token":""`) {
		t.Errorf("GET JSON /options/api が不正です: %d %s", status, jsonBody)
	}
	// 発行済みの間は直接 POST しても再発行できず（409）、旧トークンが失効しないこと。
	resp2, _ := b.postJSON("/options/api/issue", nil)
	if resp2.StatusCode != http.StatusConflict {
		t.Errorf("発行済みでの再発行のステータス = %d, want 409", resp2.StatusCode)
	}
	if s, _, _ := apiGet(t, server.URL+"/api/v1/", issued); s != http.StatusOK {
		t.Errorf("再発行拒否後の API ステータス = %d, want 200", s)
	}
	// action=clear なしの POST では無効化されないこと（422）。
	resp2, _ = b.postJSON("/options/api/token", map[string]string{})
	if resp2.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("action なしの無効化のステータス = %d, want 422", resp2.StatusCode)
	}
	if s, _, _ := apiGet(t, server.URL+"/api/v1/", issued); s != http.StatusOK {
		t.Errorf("action なし POST 後の API ステータス = %d, want 200", s)
	}
	// 設定済み状態（configured:true）は Svelte テストでフォームの有無まで固定する。
	if !strings.Contains(page, `"configured":true`) {
		t.Error("発行後に configured:true がありません")
	}
	// DB には暗号文、config.json には平文も暗号文も書かない。
	if got := reloadConfigWithDB(t, cfg).Server.APIToken; got != issued {
		t.Errorf("再起動相当の api_token が発行値と一致しません")
	}
	data, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatalf("config.json の読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), issued) || strings.Contains(string(data), "enc:v1:") {
		t.Error("config.json にトークン（平文・暗号文）が残っています")
	}

	// 無効化すると空に戻り、即時に無効になる。
	resp, body = b.postJSON("/options/api/token", map[string]string{"action": "clear"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("無効化のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"configured":false`) || !strings.Contains(string(body), "API トークンを無効化しました。") {
		t.Errorf("無効化応答 JSON が不正です: %s", body)
	}
	if got := reloadConfigWithDB(t, cfg).Server.APIToken; got != "" {
		t.Errorf("無効化後の api_token = %q, want 空", got)
	}
	if s, _, _ := apiGet(t, server.URL+"/api/v1/", issued); s != http.StatusNotFound {
		t.Errorf("無効化直後の API ステータス = %d, want 404", s)
	}
	_, page = b.get("/options/api")
	if !strings.Contains(page, `"configured":false`) {
		t.Error("無効化後に configured:false がありません")
	}
}

// TestAPITokenPageShowsEnvSource は環境変数設定時に「未設定」と誤表示しないことを確認する。
func TestAPITokenPageShowsEnvSource(t *testing.T) {
	testAPITokenFromEnvFlag = true
	t.Cleanup(func() { testAPITokenFromEnvFlag = false })
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()
	status, page := b.get("/options/api")
	if status != http.StatusOK {
		t.Fatalf("GET /options/api = %d, want 200", status)
	}
	// P1-3b: バッジ文言・注意文は Svelte 側が描くため、shell は from_env の状態だけを出す。
	for _, want := range []string{
		`id="options-api-root"`,
		`"from_env":true`,
		"options-api.js",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("環境変数由来表示の shell に %q がありません", want)
		}
	}
	// 直接 POST しても発行・無効化できず（403）、保存値が変わらないこと。
	resp, _ := b.postJSON("/options/api/issue", nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("環境変数設定時の発行のステータス = %d, want 403", resp.StatusCode)
	}
	resp, _ = b.postJSON("/options/api/token", map[string]string{"action": "clear"})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("環境変数設定時の無効化のステータス = %d, want 403", resp.StatusCode)
	}
}

// TestOptionsProviderSaveWithNoModelsDeletesModels は、モデルを1つも選ばずに
// 保存したときにエラーページへ飛ばず、そのプロファイルのモデル一覧を削除することを固定する。
func TestOptionsProviderSaveWithNoModelsDeletesModels(t *testing.T) {
	cfg := newTestConfig(t)
	store := newDBModelsStore(t, cfg)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				DefaultModel: "alpha/model",
				Models:       []provider.Model{{ID: "alpha/model"}, {ID: "beta/model"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	resp, body := b.postJSON("/options/providers/openrouter/models", map[string]any{"models": []string{}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("モデル未選択のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	for _, want := range []string{`"name":"openrouter"`, `"kind":"notice"`, "モデルの利用設定を保存しました。", `"has_models":false`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("0件保存応答 JSON に %q がありません: %s", want, body)
		}
	}
	if _, ok := store.Entry("openrouter"); ok {
		t.Error("models ストアに openrouter が残っています")
	}
}

// TestOptionsProviderSaveShowsInlineNotice は、保存成功の通知が対象プロファイルの JSON に返ることを固定する。
func TestOptionsProviderSaveShowsInlineNotice(t *testing.T) {
	cfg := newTestConfig(t)
	store := newDBModelsStore(t, cfg)
	if err := store.Save(t.Context(), &provider.ModelsFile{
		Version: 1,
		Providers: map[string]provider.ProviderModels{
			"openrouter": {
				DefaultModel: "alpha/model",
				Models:       []provider.Model{{ID: "alpha/model"}, {ID: "beta/model"}},
			},
		},
	}); err != nil {
		t.Fatalf("models.json の保存に失敗しました: %v", err)
	}

	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	resp, body := b.postJSON("/options/providers/openrouter/models", map[string]any{"models": []string{"beta/model"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("モデル保存のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	for _, want := range []string{`"name":"openrouter"`, `"kind":"notice"`, "モデルの利用設定を保存しました。"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("保存応答 JSON に %q がありません: %s", want, body)
		}
	}
	status, jsonBody := b.getJSON("/options/providers")
	if status != http.StatusOK || !strings.Contains(jsonBody, `"name":"openrouter"`) {
		t.Errorf("GET JSON /options/providers = %d %s", status, jsonBody)
	}
}

// TestOptionsProviderClearsAPIKey は API キーの action=clear で DB と画面状態がクリアされることを固定する。
func TestOptionsProviderClearsAPIKey(t *testing.T) {
	cfg := newTestConfig(t)
	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()

	b := newBrowser(t, server, "")
	b.load()

	resp, body := b.postJSON("/options/providers/openrouter/api-key", map[string]string{"api_key": "sk-to-clear"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("API キー保存のステータス = %d, want 200: %s", resp.StatusCode, body)
	}

	resp, body = b.postJSON("/options/providers/openrouter/api-key", map[string]string{"action": "clear"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("API キー削除のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	for _, want := range []string{`"api_key_configured":false`, "APIキーを削除しました。"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("削除応答 JSON に %q がありません: %s", want, body)
		}
	}
	if strings.Contains(string(body), "sk-to-clear") {
		t.Error("削除応答 JSON に API キーの平文が含まれています")
	}
	if got := reloadConfigWithDB(t, cfg).Providers["openrouter"].APIKey; got != "" {
		t.Errorf("再起動相当の api_key = %q, want 空", got)
	}
}

// TestOptionsProviderSync は /options/providers/:name/sync の成功・上流失敗(502)・未知プロファイル(422)を固定する。
func TestOptionsProviderSync(t *testing.T) {
	failUpstream := false
	modelsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failUpstream {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"sync/model","name":"Synced Model"}]}`))
	}))
	defer modelsServer.Close()

	cfg := newTestConfig(t)
	profile := cfg.Providers["openrouter"]
	profile.ModelsURL = modelsServer.URL + "/models"
	profile.BaseURL = modelsServer.URL
	cfg.Providers["openrouter"] = profile
	if err := cfg.Save(); err != nil {
		t.Fatalf("config.json の保存に失敗しました: %v", err)
	}

	server := httptest.NewServer(newTestServer(t, cfg).Handler())
	defer server.Close()
	b := newBrowser(t, server, "")
	b.load()

	// 成功パス
	resp, body := b.postJSON("/options/providers/openrouter/sync", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync 成功のステータス = %d, want 200: %s", resp.StatusCode, body)
	}
	for _, want := range []string{`"id":"sync/model"`, `"has_models":true`, "モデル一覧を更新しました。"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("sync 応答 JSON に %q がありません: %s", want, body)
		}
	}

	// 上流失敗（502）
	failUpstream = true
	resp, errBody := b.postJSON("/options/providers/openrouter/sync", nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("sync 上流失敗のステータス = %d, want 502: %s", resp.StatusCode, errBody)
	}
	if !strings.Contains(string(errBody), `"error":`) {
		t.Errorf("502 JSON 応答に error がありません: %s", errBody)
	}

	// 未知プロファイル（422）
	resp, errBody = b.postJSON("/options/providers/unknown/sync", nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("未知プロファイル sync のステータス = %d, want 422: %s", resp.StatusCode, errBody)
	}
}
