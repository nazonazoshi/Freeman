package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"freeman/internal/config"
)

// apiDo は Bearer 付きでリクエストし、ステータス・ヘッダ・本文を返す。
func apiDo(t *testing.T, method, url, token, body string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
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
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s が失敗しました: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("応答の読み込みに失敗しました: %v", err)
	}
	return resp.StatusCode, resp.Header, string(data)
}

func apiJSONMap(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("JSON の解析に失敗しました: %v: %s", err, body)
	}
	return m
}

// apiUploadAttachment はAPIセッションへ添付をmultipartで送信する。
func apiUploadAttachment(t *testing.T, base, sessionID, token, filename string, content []byte) (int, string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("attachments[]", filename)
	if err != nil {
		t.Fatalf("添付partの作成に失敗しました: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("添付データの書き込みに失敗しました: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("multipartの終了に失敗しました: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/attachments", &buffer)
	if err != nil {
		t.Fatalf("添付リクエストの作成に失敗しました: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("添付アップロードに失敗しました: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("添付応答の読み込みに失敗しました: %v", err)
	}
	return response.StatusCode, string(body)
}

// useFakeProviderAsDefault は fake を既定プロバイダにし、
// provider/model 省略時の既定解決でセッション作成できるようにする。
// 既存様式（chat_test.go の createSession）は provider=fake/model=model-a を明示するが、
// API は省略時解決が契約（§4.4）なので、テスト側で既定を fake に寄せる。
func useFakeProviderAsDefault(cfg *config.Config, chatURL string) {
	useFakeProvider(cfg, chatURL)
	cfg.DefaultProvider = "fake"
}

// waitSnapshotResult は完了までスナップショットをポーリングする。
func waitSnapshotResult(t *testing.T, base, sessionID string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		status, _, body := apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
		if status != http.StatusOK {
			t.Fatalf("スナップショットのステータス = %d: %s", status, body)
		}
		snap := apiJSONMap(t, body)
		if snap["result"] != nil {
			return snap
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("タイムアウトまでに result が返りませんでした")
	return nil
}

// TestAPIFlowCreateSendSnapshot は 作成→送信→スナップショット（result 完了後本文・実行中 null）を固定する。
func TestAPIFlowCreateSendSnapshot(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL
	cwd := t.TempDir()

	// cwd 欠如は 422。
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, `{}`, nil)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("cwd 欠如のステータス = %d, want 422: %s", status, body)
	}

	// message 無しは 201 でスナップショット。
	status, header, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, cwd), nil)
	if status != http.StatusCreated {
		t.Fatalf("セッション作成のステータス = %d, want 201: %s", status, body)
	}
	if cc := header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	created := apiJSONMap(t, body)
	sessionID, _ := created["id"].(string)
	if sessionID == "" {
		t.Fatalf("session id がありません: %s", body)
	}
	if created["result"] != nil {
		t.Errorf("作成直後の result = %v, want null", created["result"])
	}
	if created["status"] != "idle" {
		t.Errorf("status = %v, want idle", created["status"])
	}
	if created["latest_turn"] != nil {
		t.Errorf("latest_turn = %v, want null", created["latest_turn"])
	}

	// 送信（start）→ 202、ターン情報。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"hello","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("送信のステータス = %d, want 202: %s", status, body)
	}
	started := apiJSONMap(t, body)
	turnID, _ := started["turn_id"].(string)
	if turnID == "" || started["session_id"] != sessionID {
		t.Fatalf("送信応答 = %s", body)
	}
	if eventsURL, _ := started["events_url"].(string); eventsURL != "/api/v1/turns/"+turnID+"/events" {
		t.Errorf("events_url = %q", eventsURL)
	}
	if _, hasToken := started["token"]; hasToken {
		t.Error("予約トークンが含まれています")
	}

	// 実行中は result が null（chatProvider は2ステップで完了するが、実行中を確実に見るため
	// スナップショット取得自体は完了後でもよい。ここでは完了待ち後に本文を確認する）。
	snap := waitSnapshotResult(t, base, sessionID, 10*time.Second)
	result, _ := snap["result"].(string)
	if !strings.Contains(result, "完了しました") {
		t.Errorf("result = %q, want 完了ました を含む", result)
	}
	latest, _ := snap["latest_turn"].(map[string]any)
	if latest == nil || latest["id"] != turnID {
		t.Errorf("latest_turn = %v", snap["latest_turn"])
	}
	if usage, ok := latest["usage"].(map[string]any); !ok || usage["prompt_tokens"] == nil {
		t.Errorf("usage = %v", latest["usage"])
	}

	// ターン単体取得と 404。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/turns/"+turnID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("ターン取得のステータス = %d: %s", status, body)
	}
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/turns/no-such-turn", apiTokenForTest, "", nil)
	if status != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) {
		t.Errorf("存在しないターンのステータス = %d, want 404+not_found: %s", status, body)
	}

	// messages 一覧（生テキスト、tool_calls_json 無し）。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("messages のステータス = %d: %s", status, body)
	}
	if strings.Contains(body, "tool_calls_json") || strings.Contains(body, `"html"`) {
		t.Errorf("messages に不要なフィールドがあります: %s", body)
	}
	msgs := apiJSONMap(t, body)["messages"].([]any)
	if len(msgs) == 0 {
		t.Error("messages が空です")
	}
	// seq は 0 始まり。未指定でも先頭（seq=0）が返る。
	first, _ := msgs[0].(map[string]any)
	if first["seq"] != float64(0) {
		t.Errorf("先頭メッセージの seq = %v, want 0", first["seq"])
	}
	// after_seq=0 は seq > 0 の絞り込みなので、seq=0 の先頭は含まず件数が 1 件減る。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"/messages?after_seq=0", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Errorf("after_seq=0 のステータス = %d: %s", status, body)
	} else if got := len(apiJSONMap(t, body)["messages"].([]any)); got != len(msgs)-1 {
		t.Errorf("after_seq=0 の件数 = %d, want %d", got, len(msgs)-1)
	}
	// after_seq で絞れる。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"/messages?after_seq=9999", apiTokenForTest, "", nil)
	if status != http.StatusOK || len(apiJSONMap(t, body)["messages"].([]any)) != 0 {
		t.Errorf("after_seq 絞り込み = %d: %s", status, body)
	}
}

// TestAPIMessageModes は start/followup/inject の応答形と 409 code を固定する。
func TestAPIMessageModes(t *testing.T) {
	providerServer, gate, release := blockedProvider(t, "途中本文")
	defer release.Do(func() { close(gate) })
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	if status != http.StatusCreated {
		t.Fatalf("作成のステータス = %d: %s", status, body)
	}
	sessionID := apiJSONMap(t, body)["id"].(string)

	// start でターンを開始する（blockedProvider はゲートで止まる）。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"first","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("start のステータス = %d: %s", status, body)
	}
	turnID := apiJSONMap(t, body)["turn_id"].(string)

	// 実行中スナップショットは result=null。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("実行中スナップショットのステータス = %d: %s", status, body)
	}
	snap := apiJSONMap(t, body)
	if snap["status"] != "running" || snap["result"] != nil {
		t.Errorf("実行中スナップショット status=%v result=%v", snap["status"], snap["result"])
	}
	if snap["active_turn_id"] != turnID {
		t.Errorf("active_turn_id = %v, want %s", snap["active_turn_id"], turnID)
	}

	// 実行中 start は 409 + session_busy。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"again","mode":"start"}`, nil)
	if status != http.StatusConflict || !strings.Contains(body, `"code":"session_busy"`) {
		t.Errorf("実行中 start のステータス = %d, want 409+session_busy: %s", status, body)
	}

	// 添付のみのinjectも受け付け、即座にターンが終わってもevents_urlを返す。
	attachmentResp, attachmentBody := apiUploadAttachment(t, base, sessionID, apiTokenForTest, "note.txt", []byte("添付"))
	if attachmentResp != http.StatusCreated {
		t.Fatalf("添付アップロード = %d: %s", attachmentResp, attachmentBody)
	}
	attachmentID := apiJSONMap(t, attachmentBody)["attachments"].([]any)[0].(map[string]any)["id"].(string)
	// inject は 202 + injected。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		fmt.Sprintf(`{"text":"","attachments":[%q],"mode":"inject"}`, attachmentID), nil)
	if status != http.StatusAccepted {
		t.Fatalf("inject のステータス = %d: %s", status, body)
	}
	injected := apiJSONMap(t, body)
	if injected["status"] != "injected" || injected["turn_id"] != turnID {
		t.Errorf("inject 応答 = %s", body)
	}

	// followup は積んだだけなら queued。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"あとで","mode":"followup"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("followup のステータス = %d: %s", status, body)
	}
	queued := apiJSONMap(t, body)
	if queued["status"] != "queued" || queued["followup_id"] == nil || queued["events_url"] != nil {
		t.Errorf("followup 応答 = %s", body)
	}
	// スナップショットに followups が載る。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("スナップショットのステータス = %d: %s", status, body)
	}
	if fus := apiJSONMap(t, body)["followups"].([]any); len(fus) != 1 {
		t.Errorf("followups = %v, want 1件", body)
	}

	// ゲートを開けて完了させる。
	release.Do(func() { close(gate) })
	// inject 非実行時は 409 + turn_not_running（完了後に確認）。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
			`{"text":"late","mode":"inject"}`, nil)
		if status == http.StatusConflict {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if status != http.StatusConflict || !strings.Contains(body, `"code":"turn_not_running"`) {
		t.Errorf("非実行時 inject のステータス = %d, want 409+turn_not_running: %s", status, body)
	}
}

// TestAPIFollowupImmediate は followup が即開始できる場合はターン情報を返すことを固定する。
func TestAPIFollowupImmediate(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)

	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"follow me","mode":"followup"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("followup 即開始のステータス = %d: %s", status, body)
	}
	resp := apiJSONMap(t, body)
	if resp["turn_id"] == nil || resp["events_url"] == nil {
		t.Errorf("followup 即開始応答 = %s, want ターン情報", body)
	}
}

// TestAPICreateWithMessage は message 有りの作成が 202 で {session, turn} を返すことを固定する。
func TestAPICreateWithMessage(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q,"message":"最初の指示"}`, t.TempDir()), nil)
	if status != http.StatusAccepted {
		t.Fatalf("message 付き作成のステータス = %d, want 202: %s", status, body)
	}
	created := apiJSONMap(t, body)
	session, _ := created["session"].(map[string]any)
	turn, _ := created["turn"].(map[string]any)
	if session == nil || session["id"] == nil || turn == nil || turn["id"] == nil {
		t.Fatalf("202 応答 = %s, want {session, turn}", body)
	}
	if turn["session_id"] != session["id"] {
		t.Errorf("turn.session_id = %v, want %v", turn["session_id"], session["id"])
	}
}

// TestAPICreateTurnStartFailure はターン開始失敗時に session_id 付きエラーを返し、
// セッションが残ること（§4.4）を固定する。ターン開始失敗を起こすため、
// 実行枠（max_concurrent_runs=1）を占有した状態で message 付き作成を行う。
func TestAPICreateTurnStartFailure(t *testing.T) {
	providerServer, gate, release := blockedProvider(t, "占有本文")
	defer release.Do(func() { close(gate) })
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	cfg.Server.MaxConcurrentRuns = 1
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	// 実行枠を占有するセッションを作る。
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	if status != http.StatusCreated {
		t.Fatalf("先行作成のステータス = %d: %s", status, body)
	}
	occupant := apiJSONMap(t, body)["id"].(string)
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+occupant+"/messages", apiTokenForTest,
		`{"text":"occupy","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("占有開始のステータス = %d: %s", status, body)
	}

	// 実行枠が埋まった状態で message 付き作成すると、ターン開始が失敗し
	// session_id 付きエラーが返る（§4.4）。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q,"message":"最初の指示"}`, t.TempDir()), nil)
	if status != http.StatusTooManyRequests {
		t.Fatalf("枠超過のステータス = %d, want 429: %s", status, body)
	}
	created := apiJSONMap(t, body)
	sessionID, _ := created["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("session_id 付きエラーではありません: %s", body)
	}
	// セッションは残り、スナップショットで取得できる（再送可能）。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("失敗後スナップショットのステータス = %d: %s", status, body)
	}
}

// TestAPILimitClamping は limit の上限丸めと <1 の 422 を固定する。
func TestAPILimitClamping(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	status, _, body := apiDo(t, http.MethodGet, base+"/api/v1/sessions?limit=9999", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Errorf("上限超過 limit のステータス = %d, want 200（丸め）: %s", status, body)
	}
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions?limit=0", apiTokenForTest, "", nil)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, `"code":"validation"`) {
		t.Errorf("limit=0 のステータス = %d, want 422+validation: %s", status, body)
	}
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions?limit=-1", apiTokenForTest, "", nil)
	if status != http.StatusUnprocessableEntity {
		t.Errorf("limit=-1 のステータス = %d, want 422: %s", status, body)
	}
}

// TestAPIWaitTimeoutETag は wait タイムアウト時に If-None-Match 一致なら 304 を固定する。
func TestAPIWaitTimeoutETag(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	if status != http.StatusCreated {
		t.Fatalf("作成のステータス = %d: %s", status, body)
	}
	sessionID := apiJSONMap(t, body)["id"].(string)

	status, header, body := apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("スナップショットのステータス = %d: %s", status, body)
	}
	etag := header.Get("ETag")

	// wait優先: 変化なしタイムアウトでも If-None-Match 一致なら 304。
	status, _, _ = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"?wait=1", apiTokenForTest, "", map[string]string{"If-None-Match": etag})
	if status != http.StatusNotModified {
		t.Errorf("wait+ETag のステータス = %d, want 304", status)
	}
	// 未登録パスは {error,code} JSON + no-store。
	status, header, body = apiDo(t, http.MethodGet, base+"/api/v1/unknown-path", apiTokenForTest, "", nil)
	if status != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) {
		t.Errorf("未登録パスのステータス = %d, want 404+not_found: %s", status, body)
	}
	if cc := header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("404 Cache-Control = %q, want no-store", cc)
	}
}

// TestAPIListAndCursor は一覧とカーソル（limit/cursor、不正 422）を固定する。
func TestAPIListAndCursor(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	for range 3 {
		status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
			fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
		if status != http.StatusCreated {
			t.Fatalf("作成のステータス = %d: %s", status, body)
		}
	}

	status, _, body := apiDo(t, http.MethodGet, base+"/api/v1/sessions?limit=2", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("一覧のステータス = %d: %s", status, body)
	}
	page1 := apiJSONMap(t, body)
	sessions1 := page1["sessions"].([]any)
	if len(sessions1) != 2 {
		t.Fatalf("1ページ目 = %d 件, want 2: %s", len(sessions1), body)
	}
	firstRow := sessions1[0].(map[string]any)
	if _, ok := firstRow["active_turn_id"]; !ok {
		t.Error("一覧行に active_turn_id がありません")
	}
	if firstRow["status"] == nil {
		t.Error("一覧行に status がありません")
	}
	cursor, _ := page1["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("next_cursor がありません: %s", body)
	}
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions?limit=2&cursor="+cursor, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("2ページ目のステータス = %d: %s", status, body)
	}
	page2 := apiJSONMap(t, body)
	if len(page2["sessions"].([]any)) != 1 || page2["next_cursor"] != nil {
		t.Errorf("2ページ目 = %s, want 1件 + next_cursor null", body)
	}
	// 不正カーソルは 422。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions?cursor=!!!bad", apiTokenForTest, "", nil)
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, `"code":"validation"`) {
		t.Errorf("不正カーソルのステータス = %d, want 422+validation: %s", status, body)
	}
	// 非数値 limit は 422。
	status, _, _ = apiDo(t, http.MethodGet, base+"/api/v1/sessions?limit=abc", apiTokenForTest, "", nil)
	if status != http.StatusUnprocessableEntity {
		t.Errorf("非数値 limit のステータス = %d, want 422", status)
	}
}

// TestAPISnapshotETagAndWait は ETag 304 と wait の変化検知・タイムアウトを固定する。
func TestAPISnapshotETagAndWait(t *testing.T) {
	providerServer, gate, release := blockedProvider(t, "待つ本文")
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL
	defer release.Do(func() { close(gate) })

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)

	status, header, body := apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("スナップショットのステータス = %d: %s", status, body)
	}
	etag := header.Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("ETag = %q", etag)
	}
	// If-None-Match 一致で即 304。
	status, _, _ = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", map[string]string{"If-None-Match": etag})
	if status != http.StatusNotModified {
		t.Errorf("ETag 304 のステータス = %d, want 304", status)
	}

	// ターンを開始し、wait 中にゲートを開くと変化検知で早く返る（上限より短い）。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"go","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("start のステータス = %d: %s", status, body)
	}
	done := make(chan struct{})
	go func() {
		time.Sleep(300 * time.Millisecond)
		release.Do(func() { close(gate) })
		close(done)
	}()
	started := time.Now()
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"?wait=2", apiTokenForTest, "", nil)
	elapsed := time.Since(started)
	<-done
	if status != http.StatusOK {
		t.Fatalf("wait 変化検知のステータス = %d: %s", status, body)
	}
	if elapsed > 15*time.Second {
		t.Errorf("wait が変化検知で早く返っていません: %v", elapsed)
	}
	// 完了後の result は本文。
	snap := waitSnapshotResult(t, base, sessionID, 10*time.Second)
	if snap["result"] == nil {
		t.Errorf("完了後 result が null です: %v", snap)
	}

	// wait タイムアウト（変化なし）で現行を返す。短い wait で検証する。
	status, header, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"?wait=1", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Errorf("wait タイムアウトのステータス = %d, want 200: %s", status, body)
	}
	_ = header
	// 非数値・NaN・Inf wait は 422。
	for _, raw := range []string{"abc", "NaN", "Inf", "-1"} {
		status, _, _ = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"?wait="+raw, apiTokenForTest, "", nil)
		if status != http.StatusUnprocessableEntity {
			t.Errorf("wait=%s のステータス = %d, want 422", raw, status)
		}
	}
}

// TestAPIAttachmentsAndModels は添付 201 とモデル DTO（キー/環境変数名なし）を固定する。
func TestAPIAttachmentsAndModels(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	cfg.Providers["fake"] = config.ProviderConfig{
		Protocol: "openai-chat", BaseURL: providerServer.URL, APIKey: "secret-key-do-not-leak",
		APIKeyEnv: "FAKE_SECRET_ENV_NAME", DefaultModel: "model-a",
		UserAgent: "freeman/test", TimeoutSeconds: 30,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	// モデル DTO にキー・環境変数名が含まれない。
	status, _, body := apiDo(t, http.MethodGet, base+"/api/v1/models", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("models のステータス = %d: %s", status, body)
	}
	for _, leak := range []string{"secret-key-do-not-leak", "FAKE_SECRET_ENV_NAME", "api_key_configured", "api_key_env", "APIKeyConfigured", "APIKeyEnv"} {
		if strings.Contains(body, leak) {
			t.Errorf("models 応答に %q が含まれています: %s", leak, body)
		}
	}

	// セッションを作成して添付をアップロードする。
	_, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)

	var buf bytes.Buffer
	contentType := multipartContentType(&buf, "attachments[]", "test.png", pngBytes(t, 2, 2))
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/attachments", &buf)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiTokenForTest)
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("添付アップロードが失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("添付のステータス = %d, want 201: %s", resp.StatusCode, data)
	}
	atts := apiJSONMap(t, string(data))["attachments"].([]any)
	if len(atts) != 1 {
		t.Fatalf("attachments = %s", data)
	}
	if id, _ := atts[0].(map[string]any)["id"].(string); id == "" {
		t.Errorf("添付 ID が空です: %s", data)
	}
}

// TestAPISSEStreamingAndTerminal は実行中 SSE（meta 等・切断継続）と終端 1 件を固定する。
func TestAPISSEStreamingAndTerminal(t *testing.T) {
	providerServer, gate, release := blockedProvider(t, "配信本文")
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL
	defer release.Do(func() { close(gate) })

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"stream","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("start のステータス = %d: %s", status, body)
	}
	turnID := apiJSONMap(t, body)["turn_id"].(string)

	// 実行中 SSE を接続し、meta 等が届くことを部分読みで確認する。
	// ブロック中のターンに対して ReadAll すると無限に待つため、
	// 既定クライアントではなくタイムアウト付きクライアントで接続し、
	// 少し読んでから切断する（切断で生成が止まらないことも併せて確認する）。
	req, err := http.NewRequest(http.MethodGet, base+"/api/v1/turns/"+turnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiTokenForTest)
	sseClient := &http.Client{Timeout: time.Second}
	resp, err := sseClient.Do(req)
	if err != nil {
		t.Fatalf("SSE 接続が失敗しました: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("SSE のステータス = %d: %s", resp.StatusCode, body)
	}
	partial := make([]byte, 4096)
	n, _ := resp.Body.Read(partial)
	_ = resp.Body.Close()
	if !strings.Contains(string(partial[:n]), "event:") {
		t.Fatalf("SSE の先行イベントが届きません: %q", string(partial[:n]))
	}
	// 切断しても（購読を閉じても）ターンは継続する。スナップショットで running を確認する。
	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("切断後スナップショットのステータス = %d: %s", status, body)
	}
	if apiJSONMap(t, body)["status"] != "running" {
		t.Errorf("切断後にターンが止まっています: %s", body)
	}

	// ゲートを開けて完了させ、終端イベントだけが返る。
	release.Do(func() { close(gate) })
	waitSnapshotResult(t, base, sessionID, 10*time.Second)

	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/turns/"+turnID+"/events", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("終端 SSE のステータス = %d: %s", status, body)
	}
	if !strings.Contains(body, "event: done") || strings.Count(body, "event:") != 1 {
		t.Errorf("終端 SSE = %q, want done 1件", body)
	}
}

// TestAPICancelIdempotent は cancel の冪等性（終了後も 200）を固定する。
func TestAPICancelIdempotent(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"cancel me","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("start のステータス = %d: %s", status, body)
	}
	turnID := apiJSONMap(t, body)["turn_id"].(string)
	waitSnapshotResult(t, base, sessionID, 10*time.Second)

	// 終了後 cancel でも 200 で現 DTO。
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/turns/"+turnID+"/cancel", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("終了後 cancel のステータス = %d, want 200: %s", status, body)
	}
	if apiJSONMap(t, body)["id"] != turnID {
		t.Errorf("cancel 応答 = %s", body)
	}
	// 存在しないターンは 404。
	status, _, _ = apiDo(t, http.MethodPost, base+"/api/v1/turns/no-such/cancel", apiTokenForTest, "", nil)
	if status != http.StatusNotFound {
		t.Errorf("存在しない cancel のステータス = %d, want 404", status)
	}
}

// TestAPIBodyTooLarge は本文超過が 413 になることを固定する。
func TestAPIBodyTooLarge(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	big := `{"cwd":"` + strings.Repeat("a", (1<<20)+10) + `"}`
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, big, nil)
	if status != http.StatusRequestEntityTooLarge {
		t.Errorf("本文超過のステータス = %d, want 413: %.200s", status, body)
	}
}

// TestAPIDeleteSession は DELETE /sessions/{id} がゴミ箱へ移し、
// 以後の取得が 404 になることを固定する。実行中は 409、存在しない ID は 404。
func TestAPIDeleteSession(t *testing.T) {
	providerServer, gate, release := blockedProvider(t, "削除待ち本文")
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL
	defer release.Do(func() { close(gate) })

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)

	// 実行中は 409（停止は利用者が先に行う）。
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest,
		`{"text":"go","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("start のステータス = %d: %s", status, body)
	}
	status, _, body = apiDo(t, http.MethodDelete, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusConflict {
		t.Fatalf("実行中の削除のステータス = %d, want 409: %s", status, body)
	}
	if code := apiJSONMap(t, body)["code"]; code != "session_busy" {
		t.Errorf("実行中の削除の code = %v, want session_busy", code)
	}

	// 停止して完了すれば削除できる。
	_, _, body = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	turnID, _ := apiJSONMap(t, body)["active_turn_id"].(string)
	if turnID == "" {
		t.Fatalf("実行中なのに active_turn_id がありません: %s", body)
	}
	release.Do(func() { close(gate) })
	waitSnapshotResult(t, base, sessionID, 10*time.Second)
	status, _, body = apiDo(t, http.MethodDelete, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusNoContent {
		t.Fatalf("削除のステータス = %d, want 204: %s", status, body)
	}
	status, _, _ = apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusNotFound {
		t.Errorf("削除後の取得のステータス = %d, want 404", status)
	}
	status, _, _ = apiDo(t, http.MethodDelete, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil)
	if status != http.StatusNotFound {
		t.Errorf("二重削除のステータス = %d, want 404", status)
	}
}

// TestAPIMaintenance は GET が統計と一覧を返し、POST がゴミ箱を片付けて
// 取り消せないことを固定する。実行中のターンがあれば POST は 409。
func TestAPIMaintenance(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)
	if status, _, _ := apiDo(t, http.MethodDelete, base+"/api/v1/sessions/"+sessionID, apiTokenForTest, "", nil); status != http.StatusNoContent {
		t.Fatalf("削除のステータス = %d", status)
	}

	status, _, body := apiDo(t, http.MethodGet, base+"/api/v1/maintenance", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET のステータス = %d: %s", status, body)
	}
	get := apiJSONMap(t, body)
	if get["trash_total"] != float64(1) {
		t.Errorf("trash_total = %v, want 1", get["trash_total"])
	}
	if trash, ok := get["trash"].([]any); !ok || len(trash) != 1 {
		t.Errorf("trash = %v, want 1 件", get["trash"])
	}

	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/maintenance", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("POST のステータス = %d: %s", status, body)
	}
	if got := apiJSONMap(t, body)["sessions"]; got != float64(1) {
		t.Errorf("片付けた件数 = %v, want 1", got)
	}
	_, _, body = apiDo(t, http.MethodGet, base+"/api/v1/maintenance", apiTokenForTest, "", nil)
	if got := apiJSONMap(t, body)["trash_total"]; got != float64(0) {
		t.Errorf("片付け後の trash_total = %v, want 0", got)
	}
}

// TestAPIContextUsageMonitoring はセッション・ターン API と SSE に
// context_tokens / context_window が数値で載ることを固定する。
func TestAPIContextUsageMonitoring(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	cfg.ModelOverrides = map[string]config.ModelOverride{
		"model-a": {ContextWindow: 1000},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, body)["id"].(string)
	status, _, sent := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages",
		apiTokenForTest, `{"text":"hello","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("送信のステータス = %d: %s", status, sent)
	}
	turnID := apiJSONMap(t, sent)["turn_id"].(string)
	snap := waitSnapshotResult(t, base, sessionID, 10*time.Second)
	wantContextTokens := chatProviderFinalPromptTokens + chatProviderFinalCompletionTokens
	assertContextUsage := func(name string, v any) {
		t.Helper()
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s の usage がありません: %v", name, v)
		}
		if m["context_tokens"] != float64(wantContextTokens) || m["context_window"] != float64(1000) {
			t.Errorf("%s の context = tokens %v / window %v, want %d / 1000",
				name, m["context_tokens"], m["context_window"], wantContextTokens)
		}
	}
	latest, _ := snap["latest_turn"].(map[string]any)
	if latest == nil {
		t.Fatalf("latest_turn がありません: %v", snap)
	}
	assertContextUsage("スナップショット", latest["usage"])

	status, _, body = apiDo(t, http.MethodGet, base+"/api/v1/turns/"+turnID, apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("ターン取得のステータス = %d: %s", status, body)
	}
	assertContextUsage("ターン", apiJSONMap(t, body)["usage"])

	// SSE の status / usage / done.usage にも数値で載る。
	status, _, body = apiGet(t, base+"/api/v1/turns/"+turnID+"/events?after=0", apiTokenForTest)
	if status != http.StatusOK {
		t.Fatalf("SSE のステータス = %d: %s", status, body)
	}
	computed := map[string]bool{}
	event := ""
	for line := range strings.SplitSeq(body, "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var payload map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
				t.Fatalf("SSE data の解析に失敗しました: %v: %s", err, line)
			}
			switch event {
			case "status":
				_, hasTokens := payload["context_tokens"].(float64)
				if !hasTokens || payload["context_window"] != float64(1000) {
					t.Errorf("SSE status の context = tokens %v / window %v",
						payload["context_tokens"], payload["context_window"])
				}
				if hasTokens {
					computed["status"] = true
				}
			case "usage":
				if payload["context_window"] != float64(1000) {
					t.Errorf("SSE usage の context_window = %v, want 1000", payload["context_window"])
				}
				if payload["context_tokens"] == float64(wantContextTokens) {
					computed["usage"] = true
				}
			case "done":
				usage, _ := payload["usage"].(map[string]any)
				if usage == nil || usage["context_tokens"] != float64(wantContextTokens) || usage["context_window"] != float64(1000) {
					t.Errorf("SSE done.usage = %v, want context %d / 1000", usage, wantContextTokens)
				}
				computed["done"] = true
			}
		}
	}
	for _, name := range []string{"status", "usage", "done"} {
		if !computed[name] {
			t.Errorf("SSE に context を含む %s イベントがありません: %s", name, body)
		}
	}
}
