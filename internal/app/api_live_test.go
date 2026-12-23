//go:build freeman_live

package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAPILiveExternalToken は実サーバ＋実トークンで API を検証する手動専用テスト。
//
// 通常の自動テスト（go test ./...）には組み込まない。理由は、実サーバの
// 起動状態と発行済みトークンに依存し、自動実行すると失敗するため。
// ビルドタグ freeman_live 付きでのみコンパイルされ、トークンも環境変数で
// 渡す（リポジトリへは埋め込まない）。
//
// 実行例:
//
//	FREEMAN_LIVE_API_TOKEN='<発行済みトークン>' \
//	  go test -tags freeman_live ./internal/app/ -run TestAPILiveExternalToken -count=1 -v
//
// 任意の環境変数:
//   - FREEMAN_LIVE_API_BASE_URL  既定 http://127.0.0.1:8787
//   - FREEMAN_LIVE_CWD           作成するセッションの cwd。既定はこのテストの実行ディレクトリ
//   - FREEMAN_LIVE_MESSAGE       送信する指示文。既定はスキル一覧の返却を求める文
func TestAPILiveExternalToken(t *testing.T) {
	token := strings.TrimSpace(os.Getenv("FREEMAN_LIVE_API_TOKEN"))
	if token == "" {
		t.Skip("FREEMAN_LIVE_API_TOKEN が未設定のためライブテストをスキップします（自動テストでは常にスキップされます）")
	}
	base := strings.TrimRight(envOr("FREEMAN_LIVE_API_BASE_URL", "http://127.0.0.1:8787"), "/")
	cwd := envOr("FREEMAN_LIVE_CWD", "")
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatalf("cwd の取得に失敗しました: %v", err)
		}
		// go test の作業ディレクトリはパッケージ内（internal/app）のため、
		// go.mod を探してリポジトリルートへ寄せる。
		cwd = findRepoRoot(wd)
	} else if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	message := envOr("FREEMAN_LIVE_MESSAGE", "APIのテストです。スキル一覧を返してください")

	client := &http.Client{}
	// keep-alive 接続を残すと goleak 検知で失敗するため、終了時に必ず閉じる。
	t.Cleanup(client.CloseIdleConnections)

	// healthz は認証なしで 200。
	status, _, body := liveDo(t, client, http.MethodGet, base+"/healthz", "", "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200: %s", status, body)
	}

	// 認証なしは 401、誤ったトークンも 401。
	status, _, _ = liveDo(t, client, http.MethodGet, base+"/api/v1/", "", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/（認証なし） = %d, want 401", status)
	}
	status, _, _ = liveDo(t, client, http.MethodGet, base+"/api/v1/sessions", "invalid-token-value-0123456789ab", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/sessions（誤トークン） = %d, want 401", status)
	}

	// ディスカバリー。
	status, _, body = liveDo(t, client, http.MethodGet, base+"/api/v1/", token, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/（Bearer） = %d, want 200: %s", status, body)
	}
	discovery := liveJSONMap(t, body)
	if discovery["name"] != "freeman" || discovery["api_version"] != "1" {
		t.Fatalf("ディスカバリー応答が想定外です: %s", body)
	}

	// models / sessions の一覧。
	status, _, body = liveDo(t, client, http.MethodGet, base+"/api/v1/models", token, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/models = %d, want 200: %s", status, body)
	}
	providers, _ := liveJSONMap(t, body)["providers"].([]any)
	if len(providers) == 0 {
		t.Errorf("providers が空です: %s", body[:min(len(body), 200)])
	}

	status, _, body = liveDo(t, client, http.MethodGet, base+"/api/v1/sessions", token, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/sessions = %d, want 200: %s", status, body)
	}

	// 不正な Host は 400。
	status, _, _ = liveDo(t, client, http.MethodGet, base+"/api/v1/", token, "", map[string]string{"Host": "invalid.example"})
	if status != http.StatusBadRequest {
		t.Errorf("不正 Host のステータス = %d, want 400", status)
	}

	// セッション作成（201）。
	createBody, _ := json.Marshal(map[string]string{"cwd": cwd})
	status, _, body = liveDo(t, client, http.MethodPost, base+"/api/v1/sessions", token, string(createBody), nil)
	if status != http.StatusCreated {
		t.Fatalf("POST /api/v1/sessions = %d, want 201: %s", status, body)
	}
	sessionID, _ := liveJSONMap(t, body)["id"].(string)
	if sessionID == "" {
		t.Fatalf("session id がありません: %s", body)
	}
	t.Logf("作成セッション: %s (cwd=%s)", sessionID, cwd)

	// 指示送信（202）。
	sendBody, _ := json.Marshal(map[string]string{"text": message, "mode": "start"})
	status, _, body = liveDo(t, client, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", token, string(sendBody), nil)
	if status != http.StatusAccepted {
		t.Fatalf("POST .../messages = %d, want 202: %s", status, body)
	}
	started := liveJSONMap(t, body)
	turnID, _ := started["turn_id"].(string)
	if turnID == "" {
		t.Fatalf("turn_id がありません: %s", body)
	}
	if want := "/api/v1/turns/" + turnID + "/events"; started["events_url"] != want {
		t.Errorf("events_url = %v, want %s", started["events_url"], want)
	}
	if _, hasToken := started["token"]; hasToken {
		t.Error("予約トークンが含まれています")
	}
	t.Logf("送信ターン: %s", turnID)

	// ?wait=55 のロングポーリングで完了を待つ（最大3分）。
	deadline := time.Now().Add(3 * time.Minute)
	var snap map[string]any
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
		status, _, body = liveDoCtx(t, client, ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/sessions/%s?wait=55", base, sessionID), token, "", nil)
		cancel()
		if status != http.StatusOK {
			t.Fatalf("スナップショット取得 = %d: %s", status, body)
		}
		snap = liveJSONMap(t, body)
		if snap["result"] != nil {
			break
		}
		if snap["status"] == "idle" {
			break
		}
	}
	if snap == nil || snap["result"] == nil {
		t.Fatalf("完了結果が返りませんでした。最終スナップショット: %v", snap)
	}
	result, _ := snap["result"].(string)
	if strings.TrimSpace(result) == "" {
		t.Fatalf("result が空です: %v", snap)
	}
	t.Logf("結果 (%d 文字):\n%s", len(result), result)
}

// findRepoRoot は go.mod があるディレクトリまで遡る。
func findRepoRoot(start string) string {
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start
		}
		dir = parent
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// liveDo は Bearer（空なら無し）付きでリクエストする手動テスト用ヘルパー。
func liveDo(t *testing.T, client *http.Client, method, url, token, body string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	return liveDoCtx(t, client, context.Background(), method, url, token, body, headers)
}

func liveDoCtx(t *testing.T, client *http.Client, ctx context.Context, method, url, token, body string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		// Go のクライアントでは Header の Host は無視されるため Request.Host を書き換える。
		if strings.EqualFold(k, "Host") {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s が失敗しました: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, resp.Body); err != nil {
		t.Fatalf("応答の読み込みに失敗しました: %v", err)
	}
	return resp.StatusCode, resp.Header, buf.String()
}

func liveJSONMap(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("JSON の解析に失敗しました: %v: %s", err, body)
	}
	return m
}
