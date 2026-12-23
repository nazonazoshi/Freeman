package app_test

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestAPIIdempotencyCreateSession は同じ Idempotency-Key の再送でセッションが増えないことを固定する。
func TestAPIIdempotencyCreateSession(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL
	body := fmt.Sprintf(`{"cwd":%q}`, t.TempDir())
	headers := map[string]string{"Idempotency-Key": "create-1"}

	status, _, first := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, body, headers)
	if status != http.StatusCreated {
		t.Fatalf("作成のステータス = %d, want 201: %s", status, first)
	}
	firstID := apiJSONMap(t, first)["id"]
	status, _, second := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, body, headers)
	if status != http.StatusCreated {
		t.Fatalf("再送のステータス = %d, want 201: %s", status, second)
	}
	if secondID := apiJSONMap(t, second)["id"]; secondID != firstID {
		t.Errorf("再送のセッション = %v, want %v", secondID, firstID)
	}
	// 一覧でも 1 件だけ。
	status, _, list := apiDo(t, http.MethodGet, base+"/api/v1/sessions", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("一覧のステータス = %d: %s", status, list)
	}
	if sessions := apiJSONMap(t, list)["sessions"].([]any); len(sessions) != 1 {
		t.Errorf("セッション数 = %d, want 1", len(sessions))
	}

	// 同じキーで本文が違えば 409 + idempotency_conflict。
	status, _, conflict := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), headers)
	if status != http.StatusConflict || !strings.Contains(conflict, `"code":"idempotency_conflict"`) {
		t.Errorf("本文違い再送 = %d, want 409+idempotency_conflict: %s", status, conflict)
	}
}

// TestAPIIdempotencySendMessage は同じ Idempotency-Key の再送でターンが増えないことを固定する。
func TestAPIIdempotencySendMessage(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, created := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, created)["id"].(string)
	headers := map[string]string{"Idempotency-Key": "send-1"}

	status, _, first := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages",
		apiTokenForTest, `{"text":"hello","mode":"start"}`, headers)
	if status != http.StatusAccepted {
		t.Fatalf("送信のステータス = %d, want 202: %s", status, first)
	}
	firstTurn := apiJSONMap(t, first)["turn_id"]
	// 完了を待ってから再送する。
	waitSnapshotResult(t, base, sessionID, 10*time.Second)
	status, _, second := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages",
		apiTokenForTest, `{"text":"hello","mode":"start"}`, headers)
	if status != http.StatusAccepted {
		t.Fatalf("再送のステータス = %d, want 202: %s", status, second)
	}
	if secondTurn := apiJSONMap(t, second)["turn_id"]; secondTurn != firstTurn {
		t.Errorf("再送のターン = %v, want %v", secondTurn, firstTurn)
	}
	// ターンは 1 つだけ（user メッセージも増えていない）。
	status, _, messages := apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("messages のステータス = %d: %s", status, messages)
	}
	// 再送でターンが増えていれば、そのターンの user 発言が projected として増える。
	duplicated := 0
	for _, m := range apiJSONMap(t, messages)["messages"].([]any) {
		row := m.(map[string]any)
		if text, _ := row["content"].(string); strings.Contains(text, "hello") {
			duplicated++
		}
	}
	if duplicated != 1 {
		t.Errorf("hello を含むメッセージ数 = %d, want 1: %s", duplicated, messages)
	}
}

// TestAPISSEEventIDsAndReplay は SSE の id: 行と Last-Event-ID による replay を固定する。
func TestAPISSEEventIDsAndReplay(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, created := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, created)["id"].(string)
	status, _, sent := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages",
		apiTokenForTest, `{"text":"hello","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("送信のステータス = %d: %s", status, sent)
	}
	turnID := apiJSONMap(t, sent)["turn_id"].(string)
	waitSnapshotResult(t, base, sessionID, 10*time.Second)

	// 終了後も保持期間内なら replay でき、id: 行が付く。
	status, header, body := apiGet(t, base+"/api/v1/turns/"+turnID+"/events?after=0", apiTokenForTest)
	if status != http.StatusOK {
		t.Fatalf("events のステータス = %d: %s", status, body)
	}
	if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(body, "id: ") {
		t.Errorf("id: 行がありません: %s", body)
	}
	// after=1 で先頭イベントを飛ばすと、id: 1 は出ない。
	status, _, body = apiGet(t, base+"/api/v1/turns/"+turnID+"/events?after=1", apiTokenForTest)
	if status != http.StatusOK {
		t.Fatalf("events のステータス = %d: %s", status, body)
	}
	if strings.Contains(body, "id: 1\n") {
		t.Errorf("after=1 で id: 1 が replay されています: %s", body)
	}
	// 非数値 after は 422。
	status, _, body = apiGet(t, base+"/api/v1/turns/"+turnID+"/events?after=abc", apiTokenForTest)
	if status != http.StatusUnprocessableEntity {
		t.Errorf("after=abc のステータス = %d, want 422: %s", status, body)
	}
}

// TestAPISSEEventIDHeaderReplays は Last-Event-ID ヘッダが ?after より優先されることを固定する。
func TestAPISSEEventIDHeaderReplays(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, created := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, created)["id"].(string)
	_, _, sent := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages",
		apiTokenForTest, `{"text":"hello","mode":"start"}`, nil)
	turnID := apiJSONMap(t, sent)["turn_id"].(string)
	waitSnapshotResult(t, base, sessionID, 10*time.Second)

	// ヘッダに巨大な ID を渡すと ring 範囲外なので snapshot へ落ちる（id: 1 は出ない）。
	req, err := http.NewRequest(http.MethodGet, base+"/api/v1/turns/"+turnID+"/events?after=0", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiTokenForTest)
	req.Header.Set("Last-Event-ID", "9999")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("events が失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("応答の読み込みに失敗しました: %v", err)
	}
	if strings.Contains(string(data), "id: 1\n") {
		t.Errorf("Last-Event-ID が優先されていません: %s", data)
	}
}

// TestAPIIdempotencyCreateWithMessageReplay は message 付き作成の再送が同じターンを返し、
// ターンを増やさないことを固定する（§4.9）。
func TestAPIIdempotencyCreateWithMessageReplay(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL
	body := fmt.Sprintf(`{"cwd":%q,"message":"最初の指示"}`, t.TempDir())
	headers := map[string]string{"Idempotency-Key": "create-with-message"}

	status, _, first := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, body, headers)
	if status != http.StatusAccepted {
		t.Fatalf("作成のステータス = %d, want 202: %s", status, first)
	}
	firstMap := apiJSONMap(t, first)
	firstTurn := firstMap["turn"].(map[string]any)["id"]
	sessionID := firstMap["session"].(map[string]any)["id"].(string)
	waitSnapshotResult(t, base, sessionID, 10*time.Second)

	status, _, second := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, body, headers)
	if status != http.StatusAccepted {
		t.Fatalf("再送のステータス = %d, want 202: %s", status, second)
	}
	secondMap := apiJSONMap(t, second)
	if got := secondMap["session"].(map[string]any)["id"]; got != sessionID {
		t.Errorf("再送のセッション = %v, want %v", got, sessionID)
	}
	if got := secondMap["turn"].(map[string]any)["id"]; got != firstTurn {
		t.Errorf("再送のターン = %v, want %v", got, firstTurn)
	}
	// セッションは 1 つだけ。
	status, _, list := apiDo(t, http.MethodGet, base+"/api/v1/sessions", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("一覧のステータス = %d: %s", status, list)
	}
	if sessions := apiJSONMap(t, list)["sessions"].([]any); len(sessions) != 1 {
		t.Errorf("セッション数 = %d, want 1", len(sessions))
	}
}

// TestAPIIdempotencyResendAfterStartFailure はセッション作成成功・ターン開始失敗の後、
// 同じキーで再送するとセッションを作り直さずターン開始だけを再試行することを固定する
// （§4.4 / §5.5 / §8.1）。
func TestAPIIdempotencyResendAfterStartFailure(t *testing.T) {
	providerServer, gate, release := blockedProvider(t, "占有本文")
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	cfg.Server.MaxConcurrentRuns = 1
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	// 実行枠を 1 つ占有する。
	_, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	occupant := apiJSONMap(t, body)["id"].(string)
	status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+occupant+"/messages", apiTokenForTest,
		`{"text":"occupy","mode":"start"}`, nil)
	if status != http.StatusAccepted {
		t.Fatalf("占有開始のステータス = %d: %s", status, body)
	}

	headers := map[string]string{"Idempotency-Key": "create-then-fail"}
	payload := fmt.Sprintf(`{"cwd":%q,"message":"最初の指示"}`, t.TempDir())
	status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, payload, headers)
	if status == http.StatusAccepted {
		t.Fatalf("枠超過時はターン開始失敗のはずです: %s", body)
	}
	sessionID, _ := apiJSONMap(t, body)["session_id"].(string)
	if sessionID == "" {
		t.Fatalf("session_id 付きエラーではありません: %s", body)
	}

	// 枠を解放して同じキーで再送すると、セッションを作り直さずターンが開始される。
	release.Do(func() { close(gate) })
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, _, body = apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest, payload, headers)
		if status == http.StatusAccepted || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if status != http.StatusAccepted {
		t.Fatalf("再送のステータス = %d, want 202: %s", status, body)
	}
	if got := apiJSONMap(t, body)["session"].(map[string]any)["id"]; got != sessionID {
		t.Errorf("再送のセッション = %v, want %v（作り直している）", got, sessionID)
	}
	status, _, list := apiDo(t, http.MethodGet, base+"/api/v1/sessions", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("一覧のステータス = %d: %s", status, list)
	}
	if sessions := apiJSONMap(t, list)["sessions"].([]any); len(sessions) != 2 {
		t.Errorf("セッション数 = %d, want 2（占有 + 再送分）", len(sessions))
	}
}

// TestAPIIdempotencyConcurrentSend は同じキーの同時再送でターンが 1 つだけ作られることを
// 固定する（§8.1）。
func TestAPIIdempotencyConcurrentSend(t *testing.T) {
	providerServer := chatProvider(t)
	cfg := newTestConfig(t)
	useFakeProviderAsDefault(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	base := server.URL

	_, _, created := apiDo(t, http.MethodPost, base+"/api/v1/sessions", apiTokenForTest,
		fmt.Sprintf(`{"cwd":%q}`, t.TempDir()), nil)
	sessionID := apiJSONMap(t, created)["id"].(string)
	headers := map[string]string{"Idempotency-Key": "concurrent-send"}

	const clients = 2
	statuses := make([]int, clients)
	turnIDs := make([]string, clients)
	var wg sync.WaitGroup
	for i := range clients {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status, _, body := apiDo(t, http.MethodPost, base+"/api/v1/sessions/"+sessionID+"/messages",
				apiTokenForTest, `{"text":"hello","mode":"start"}`, headers)
			statuses[i] = status
			if m := apiJSONMap(t, body); m["turn_id"] != nil {
				turnIDs[i] = m["turn_id"].(string)
			}
		}(i)
	}
	wg.Wait()
	// 少なくとも 1 件は 202 で、202 の応答は同じ turn_id を返す
	// （もう片方は 409 session_busy でもよいが、ターンは 1 つだけ作られる）。
	accepted := 0
	firstTurn := ""
	for i, status := range statuses {
		switch status {
		case http.StatusAccepted:
			accepted++
			if turnIDs[i] == "" {
				t.Errorf("同時再送[%d] の 202 に turn_id がありません", i)
			}
			if firstTurn == "" {
				firstTurn = turnIDs[i]
			} else if turnIDs[i] != firstTurn {
				t.Errorf("同時再送[%d] のターン = %q, want %q", i, turnIDs[i], firstTurn)
			}
		case http.StatusConflict:
			// 同時実行の衝突は 409 session_busy として返る。
		default:
			t.Errorf("同時再送[%d] のステータス = %d: want 202/409", i, status)
		}
	}
	if accepted == 0 {
		t.Errorf("同時再送で 202 が 1 件も返りません: %v", statuses)
	}
	waitSnapshotResult(t, base, sessionID, 10*time.Second)
	status, _, messages := apiDo(t, http.MethodGet, base+"/api/v1/sessions/"+sessionID+"/messages", apiTokenForTest, "", nil)
	if status != http.StatusOK {
		t.Fatalf("messages のステータス = %d: %s", status, messages)
	}
	duplicated := 0
	for _, m := range apiJSONMap(t, messages)["messages"].([]any) {
		if text, _ := m.(map[string]any)["content"].(string); strings.Contains(text, "hello") {
			duplicated++
		}
	}
	if duplicated != 1 {
		t.Errorf("hello を含むメッセージ数 = %d, want 1（ターンが二重作成されている）: %s", duplicated, messages)
	}
}
