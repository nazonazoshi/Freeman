package app_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"freeman/internal/testutil"
	"freeman/internal/web/chat"
)

// TestChatInjectOverHTTP は実行中のターンへ HTTP で差し込めることを固定する（R-AGT-9）。
//
// 差し込みはターンを止めずに受け付けられ、実行中でないセッションへの差し込みは 409、
// 空の本文は 422 になる。
func TestChatInjectOverHTTP(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, release := blockedProvider(t, "最初の応答")
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "テスト"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v", err)
	}
	uploadResp, uploadBody := b.uploadAttachment("/sessions/"+sessionID+"/attachments", "note.txt", []byte("添付内容"))
	if uploadResp.StatusCode != http.StatusOK {
		t.Fatalf("添付アップロードのステータス = %d: %s", uploadResp.StatusCode, uploadBody)
	}
	var uploaded struct {
		Attachments []struct {
			ID string `json:"id"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal(uploadBody, &uploaded); err != nil || len(uploaded.Attachments) != 1 {
		t.Fatalf("添付応答が不正です: %v: %s", err, uploadBody)
	}
	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("SSE リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	streamResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	injectID := "test-inject-1"
	injectResp, injectBody := b.postJSON("/sessions/"+sessionID+"/inject", map[string]any{
		"text": "追加の指示", "attachments": []string{uploaded.Attachments[0].ID}, "inject_id": injectID,
	})
	if injectResp.StatusCode != http.StatusNoContent {
		t.Fatalf("差し込みのステータス = %d, want 204: %s", injectResp.StatusCode, injectBody)
	}
	empty, _ := b.postJSON("/sessions/"+sessionID+"/inject", map[string]string{"text": "  "})
	if empty.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("空の差し込み = %d, want 422", empty.StatusCode)
	}
	missing, _ := b.postJSON("/sessions/missing/inject", map[string]string{"text": "追加"})
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("存在しないセッションへの差し込み = %d, want 404", missing.StatusCode)
	}

	release.Do(func() { close(gate) })
	events := readSSE(t, streamResp)
	if len(events) == 0 {
		t.Fatal("SSE のイベントがありません")
	}
	if last := events[len(events)-1]; last.Name != "done" {
		t.Fatalf("終端イベント = %q, want done", last.Name)
	}
	foundInject := false
	for _, event := range events {
		if event.Name != "inject" {
			continue
		}
		attachments, _ := event.Data["attachments"].([]any)
		var attachment map[string]any
		if len(attachments) == 1 {
			attachment, _ = attachments[0].(map[string]any)
		}
		foundInject = event.Data["inject_id"] == injectID && event.Data["text"] == "追加の指示" &&
			attachment["id"] == uploaded.Attachments[0].ID && attachment["filename"] == "note.txt"
	}
	if !foundInject {
		t.Fatalf("添付メタデータ付きinjectイベントがありません: %+v", events)
	}
}

// TestChatFollowupOverHTTP は実行中に積んだ追記が終了直後に実行されることを固定する（R-AGT-10）。
func TestChatFollowupOverHTTP(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, release := blockedProvider(t, "最初の応答")
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "テスト"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v", err)
	}

	// 実行中の追記は 202 で受け付けられる。
	queued, queuedBody := b.postJSON("/sessions/"+sessionID+"/followup", map[string]string{"text": "次の指示"})
	if queued.StatusCode != http.StatusAccepted {
		t.Fatalf("追記のステータス = %d, want 202: %s", queued.StatusCode, queuedBody)
	}
	var queuedPayload struct {
		Queued     bool   `json:"queued"`
		FollowupID string `json:"followup_id"`
	}
	if err := json.Unmarshal(queuedBody, &queuedPayload); err != nil || !queuedPayload.Queued || queuedPayload.FollowupID == "" {
		t.Fatalf("追記の応答 = %s", queuedBody)
	}
	// 追加で積んだ 1 件は DELETE で取り消せる。無い ID は 409。
	extra, extraBody := b.postJSON("/sessions/"+sessionID+"/followup", map[string]string{"text": "取り消す追記"})
	if extra.StatusCode != http.StatusAccepted {
		t.Fatalf("追加の追記のステータス = %d, want 202: %s", extra.StatusCode, extraBody)
	}
	var extraPayload struct {
		FollowupID string `json:"followup_id"`
	}
	if err := json.Unmarshal(extraBody, &extraPayload); err != nil || extraPayload.FollowupID == "" {
		t.Fatalf("追加の追記の応答 = %s", extraBody)
	}
	cancelReq, err := http.NewRequest(http.MethodDelete, b.base+"/sessions/"+sessionID+"/followup/"+extraPayload.FollowupID, nil)
	if err != nil {
		t.Fatalf("取消リクエストの作成に失敗しました: %v", err)
	}
	cancelReq.Header.Set("X-CSRF-Token", b.csrf)
	cancelResp, err := b.http.Do(cancelReq)
	if err != nil {
		t.Fatalf("追記の取消が失敗しました: %v", err)
	}
	_ = cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusNoContent {
		t.Fatalf("追記取消のステータス = %d, want 204", cancelResp.StatusCode)
	}
	missingReq, _ := http.NewRequest(http.MethodDelete, b.base+"/sessions/"+sessionID+"/followup/no-such-id", nil)
	missingReq.Header.Set("X-CSRF-Token", b.csrf)
	missingResp, err := b.http.Do(missingReq)
	if err != nil {
		t.Fatalf("無い追記の取消が失敗しました: %v", err)
	}
	_ = missingResp.Body.Close()
	if missingResp.StatusCode != http.StatusConflict {
		t.Fatalf("無い追記の取消ステータス = %d, want 409", missingResp.StatusCode)
	}
	// 空の本文は 422。
	empty, _ := b.postJSON("/sessions/"+sessionID+"/followup", map[string]string{"text": "  "})
	if empty.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("空の追記 = %d, want 422", empty.StatusCode)
	}

	// 最初のターンを終わらせると、キューが次のターンとして実行される。
	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	streamResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	release.Do(func() { close(gate) })
	readSSE(t, streamResp)

	if !testutil.EventuallyWithin(10*time.Second, func() bool {
		status, page := b.get("/sessions/" + sessionID)
		return status == http.StatusOK && strings.Contains(page, "次の指示") &&
			!strings.Contains(page, "終了後に実行する追記")
	}) {
		t.Fatal("追記キューのターンが実行されませんでした")
	}
}
