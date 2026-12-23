package app_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/repository"
)

func initHTTPActionRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-b", "main"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}} {
		if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "README.md"}, {"commit", "-m", "initial"}} {
		if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	return dir
}

func TestActionRunHTTPFlow(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer := chatProvider(t)
	useFakeProvider(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	browser := newBrowser(t, server, "")
	cwd := initHTTPActionRepo(t)
	parentID := createSession(t, browser, cwd)

	resp, body := browser.postJSON("/sessions/"+parentID+"/action-runs", map[string]any{
		"action": "git.status", "params": map[string]string{"cwd": cwd},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("アクション開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		RunID     string `json:"run_id"`
		SessionID string `json:"session_id"`
		TurnID    string `json:"turn_id"`
		Token     string `json:"token"`
		Seq       int    `json:"seq"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("開始応答の JSON が不正です: %v", err)
	}
	if !strings.HasPrefix(started.RunID, "act_") || len(started.RunID) != len("act_")+32 ||
		started.SessionID == "" || started.TurnID == "" || started.Token == "" || started.Seq != 1 {
		t.Fatalf("開始応答 = %+v", started)
	}

	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Freeman-Turn-Token", started.Token)
	req.Header.Set("Accept", "text/event-stream")
	eventsResp, err := browser.http.Do(req)
	if err != nil {
		t.Fatalf("SSE 購読に失敗しました: %v", err)
	}
	events := readSSE(t, eventsResp)
	if len(events) == 0 || (events[len(events)-1].Name != "done" && events[len(events)-1].Name != "error") {
		t.Fatalf("SSE の終端がありません: %+v", events)
	}

	var finished struct {
		Status     string `json:"status"`
		ResultText string `json:"result_text"`
		ResultHTML string `json:"result_html"`
		SessionID  string `json:"session_id"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, responseBody := browser.get("/sessions/" + parentID + "/action-runs/" + started.RunID)
		if status != http.StatusOK {
			t.Fatalf("結果取得のステータス = %d: %s", status, responseBody)
		}
		if err := json.Unmarshal([]byte(responseBody), &finished); err != nil {
			t.Fatalf("結果の JSON が不正です: %v", err)
		}
		if finished.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("アクション結果の確定を待てませんでした")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finished.Status != "completed" || !strings.Contains(finished.ResultText, "完了しました") {
		t.Errorf("実行結果 = %+v", finished)
	}
	if strings.Contains(finished.ResultHTML, "<script>") || !strings.Contains(finished.ResultHTML, "<strong>強調</strong>") {
		t.Errorf("結果 HTML がサニタイズされていません: %q", finished.ResultHTML)
	}
	// 一時セッションは通常画面にも公開 API にも出さない。
	if status, _ := browser.get("/sessions/" + started.SessionID); status != http.StatusNotFound {
		t.Errorf("一時セッション画面のステータス = %d, want 404", status)
	}
	apiReq, _ := http.NewRequest(http.MethodGet, server.URL+"/api/v1/sessions/"+started.SessionID, nil)
	apiReq.Header.Set("Authorization", "Bearer "+apiTokenForTest)
	apiResp, err := browser.http.Do(apiReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = apiResp.Body.Close()
	if apiResp.StatusCode != http.StatusNotFound {
		t.Errorf("公開 API の一時セッション取得 = %d, want 404", apiResp.StatusCode)
	}
	for _, test := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/v1/sessions/" + started.SessionID + "/messages"},
		{method: http.MethodGet, path: "/api/v1/turns/" + started.TurnID},
		{method: http.MethodPost, path: "/api/v1/turns/" + started.TurnID + "/cancel"},
	} {
		status, _, responseBody := apiDo(t, test.method, server.URL+test.path, apiTokenForTest, "", nil)
		if status != http.StatusNotFound {
			t.Errorf("%s %s = %d (%s), want 404", test.method, test.path, status, responseBody)
		}
	}
	// 他の親からは実行レコードも読めない。
	otherID := createSession(t, browser, cwd)
	if status, _ := browser.get("/sessions/" + otherID + "/action-runs/" + started.RunID); status != http.StatusNotFound {
		t.Errorf("他親からの結果取得 = %d, want 404", status)
	}
	// 親セッション付きの実行は TOP ページ用の経路からは読めない。
	if status, _ := browser.get("/action-runs/" + started.RunID); status != http.StatusNotFound {
		t.Errorf("親付き実行の TOP 経路からの結果取得 = %d, want 404", status)
	}
}

func TestActionRunHTTPCreateSessionReturnsPersistentLink(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := newChatTestServer(t, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	browser := newBrowser(t, server, "")
	parentID := createSession(t, browser, t.TempDir())
	resp, body := browser.postJSON("/sessions/"+parentID+"/action-runs", map[string]any{
		"action": "session.create", "params": map[string]string{"title": "作成したセッション"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("セッション作成のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		RunID     string `json:"run_id"`
		SessionID string `json:"session_id"`
		TurnID    string `json:"turn_id"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatal(err)
	}
	if started.SessionID == "" || started.SessionID == parentID || started.TurnID != "" {
		t.Fatalf("セッション作成応答 = %+v", started)
	}
	status, responseBody := browser.get("/sessions/" + parentID + "/action-runs/" + started.RunID)
	if status != http.StatusOK {
		t.Fatalf("作成結果のステータス = %d: %s", status, responseBody)
	}
	var result struct {
		Status    string `json:"status"`
		Action    string `json:"action"`
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(responseBody), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != repository.ActionRunCompleted || result.Action != "session.create" || result.SessionID != started.SessionID {
		t.Errorf("作成結果 = %+v", result)
	}
	if status, _ := browser.get("/sessions/" + started.SessionID); status != http.StatusOK {
		t.Errorf("作成した通常セッションのステータス = %d, want 200", status)
	}
}

func TestActionRunHTTPValidatesBeforeCreatingSession(t *testing.T) {
	cfg := newTestConfig(t)
	useFakeProvider(cfg, "http://127.0.0.1:1")
	server := newChatTestServer(t, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	browser := newBrowser(t, server, "")
	parentID := createSession(t, browser, t.TempDir())
	resp, body := browser.postJSON("/sessions/"+parentID+"/action-runs", map[string]any{
		"action": "git.worktree", "params": map[string]string{"repo_dir": t.TempDir(), "dest_dir": "existing", "description": "作業用"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("不正なアクションのステータス = %d: %s", resp.StatusCode, body)
	}
	status, listBody := browser.get("/session-list")
	if status != http.StatusOK {
		t.Fatalf("GET /session-list = %d, want 200: %s", status, listBody)
	}
	// P1-2: /session-list は JSON。検証失敗後にセッションが増えていないことを行数で固定する。
	var list struct {
		Groups []struct {
			Rows []struct {
				ID string `json:"id"`
			} `json:"rows"`
		} `json:"groups"`
	}
	if err := json.Unmarshal([]byte(listBody), &list); err != nil {
		t.Fatalf("/session-list の JSON 復号に失敗しました: %v: %s", err, listBody)
	}
	total := 0
	for _, g := range list.Groups {
		total += len(g.Rows)
	}
	if total != 1 {
		t.Errorf("検証失敗後にセッションが増えています（行数 = %d, want 1）: %s", total, listBody)
	}
}

func TestActionRunHTTPStop(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, once := blockedProvider(t, "実行中")
	useFakeProvider(cfg, providerServer.URL)
	server := newChatTestServer(t, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	browser := newBrowser(t, server, "")
	cwd := initHTTPActionRepo(t)
	parentID := createSession(t, browser, cwd)
	resp, body := browser.postJSON("/sessions/"+parentID+"/action-runs", map[string]any{
		"action": "git.status", "params": map[string]string{"cwd": cwd},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("アクション開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		RunID  string `json:"run_id"`
		TurnID string `json:"turn_id"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatal(err)
	}
	stopResp, stopBody := browser.postJSON("/turns/"+started.TurnID+"/stop", map[string]any{})
	if stopResp.StatusCode != http.StatusNoContent {
		t.Fatalf("停止のステータス = %d: %s", stopResp.StatusCode, stopBody)
	}
	once.Do(func() { close(gate) })
	var result struct {
		Status string `json:"status"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, responseBody := browser.get("/sessions/" + parentID + "/action-runs/" + started.RunID)
		if err := json.Unmarshal([]byte(responseBody), &result); err != nil {
			t.Fatal(err)
		}
		if result.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("停止結果の確定を待てませんでした")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if result.Status != repository.ActionRunStopped {
		t.Errorf("停止後の状態 = %q, want stopped", result.Status)
	}
}

func TestTopActionRunHTTPFlow(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer := chatProvider(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	server := newChatTestServer(t, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	browser := newBrowser(t, server, "")
	browser.load()
	cwd := initHTTPActionRepo(t)

	resp, body := browser.postJSON("/action-runs", map[string]any{
		"action": "git.status", "params": map[string]string{"cwd": cwd},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("TOP からのアクション開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		RunID     string `json:"run_id"`
		SessionID string `json:"session_id"`
		TurnID    string `json:"turn_id"`
		Token     string `json:"token"`
		Seq       int    `json:"seq"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("開始応答の JSON が不正です: %v", err)
	}
	if !strings.HasPrefix(started.RunID, "act_") || len(started.RunID) != len("act_")+32 ||
		started.SessionID == "" || started.TurnID == "" || started.Token == "" || started.Seq != 1 {
		t.Fatalf("開始応答 = %+v", started)
	}

	var finished struct {
		Status     string `json:"status"`
		ResultText string `json:"result_text"`
		SessionID  string `json:"session_id"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, responseBody := browser.get("/action-runs/" + started.RunID)
		if status != http.StatusOK {
			t.Fatalf("TOP アクション結果取得のステータス = %d: %s", status, responseBody)
		}
		if err := json.Unmarshal([]byte(responseBody), &finished); err != nil {
			t.Fatalf("結果の JSON が不正です: %v", err)
		}
		if finished.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("TOP アクション結果の確定を待てませんでした")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finished.Status != "completed" || !strings.Contains(finished.ResultText, "完了しました") || finished.SessionID != started.SessionID {
		t.Errorf("TOP アクションの実行結果 = %+v", finished)
	}

	// TOP 経路ではセッション作成タブ相当のアクションを受け付けない。
	resp, body = browser.postJSON("/action-runs", map[string]any{"action": "session.create", "params": map[string]string{}})
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("TOP 経路で session.create が受理されました: %s", body)
	}
}
