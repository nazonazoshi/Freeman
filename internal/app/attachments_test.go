package app_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"freeman/internal/web/chat"
)

// uuidPattern は添付 ID の形式（推測困難な UUID v4）。
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// pngBytes は指定サイズの PNG を返す。
func pngBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, width, height))
	picture.Set(0, 0, color.RGBA{R: 0x11, G: 0x22, B: 0x33, A: 0xFF})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, picture); err != nil {
		t.Fatalf("PNG の生成に失敗しました: %v", err)
	}
	return buffer.Bytes()
}

// uploadAttachment は multipart の attachments[] で添付を送る。
func (b *browser) uploadAttachment(path, filename string, content []byte) (*http.Response, []byte) {
	b.t.Helper()
	var body bytes.Buffer
	contentType := multipartContentType(&body, "attachments[]", filename, content)
	request, err := http.NewRequest(http.MethodPost, b.base+path, &body)
	if err != nil {
		b.t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("X-CSRF-Token", b.csrf)
	request.Header.Set("Accept", "application/json")
	response, err := b.http.Do(request)
	if err != nil {
		b.t.Fatalf("POST %s が失敗しました: %v", path, err)
	}
	defer func() { _ = response.Body.Close() }()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		b.t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	return response, responseBody
}

// multipartContentType は 1 ファイルの multipart を buffer へ書き、Content-Type を返す。
func multipartContentType(buffer *bytes.Buffer, field, filename string, content []byte) string {
	writer := multipart.NewWriter(buffer)
	part, err := writer.CreateFormFile(field, filename)
	if err != nil {
		panic(err)
	}
	if _, err := part.Write(content); err != nil {
		panic(err)
	}
	if err := writer.Close(); err != nil {
		panic(err)
	}
	return writer.FormDataContentType()
}

// captureProvider はリクエスト本文を記録し、本文だけを返す SSE スタブ。
func captureProvider(t *testing.T) (*httptest.Server, func() string) {
	t.Helper()
	var mu sync.Mutex
	lastBody := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastBody = string(body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		if _, err := fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"説明しました"}}]}`+"\n\n"); err != nil {
			return
		}
		flusher.Flush()
		if _, err := fmt.Fprint(w,
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4}}`+"\n\n"); err != nil {
			return
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	t.Cleanup(server.Close)
	return server, func() string {
		mu.Lock()
		defer mu.Unlock()
		return lastBody
	}
}

// TestAttachmentUploadShowAndTurn は添付の受け付け・表示・送信を固定する（A15/A18/A36）。
func TestAttachmentUploadShowAndTurn(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, lastRequest := captureProvider(t)
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())
	image := pngBytes(t, 3, 2)

	var attachmentID string
	t.Run("アップロードと表示", func(t *testing.T) {
		response, body := b.uploadAttachment("/sessions/"+sessionID+"/attachments", "picture.png", image)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("アップロードのステータス = %d: %s", response.StatusCode, body)
		}
		var payload struct {
			Attachments []struct {
				ID        string `json:"id"`
				Kind      string `json:"kind"`
				Filename  string `json:"filename"`
				MIME      string `json:"mime"`
				SizeBytes int64  `json:"size_bytes"`
				Width     *int   `json:"width"`
				Height    *int   `json:"height"`
			} `json:"attachments"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
		}
		if len(payload.Attachments) != 1 {
			t.Fatalf("添付数 = %d, want 1: %s", len(payload.Attachments), body)
		}
		uploaded := payload.Attachments[0]
		attachmentID = uploaded.ID
		if !uuidPattern.MatchString(attachmentID) {
			t.Fatalf("添付 ID が UUID v4 ではありません: %q", attachmentID)
		}
		if uploaded.Kind != "image" || uploaded.MIME != "image/png" ||
			uploaded.Filename != "picture.png" || uploaded.SizeBytes != int64(len(image)) {
			t.Fatalf("添付メタが不正です: %+v", uploaded)
		}
		if uploaded.Width == nil || *uploaded.Width != 3 || uploaded.Height == nil || *uploaded.Height != 2 {
			t.Fatalf("寸法が不正です: %+v", uploaded)
		}

		// GET は検証済み MIME と nosniff を返す（A36 / R-WEB-16）。
		request, err := http.NewRequest(http.MethodGet, b.base+"/attachments/"+attachmentID, nil)
		if err != nil {
			t.Fatalf("リクエストの作成に失敗しました: %v", err)
		}
		got, err := b.http.Do(request)
		if err != nil {
			t.Fatalf("添付の取得に失敗しました: %v", err)
		}
		defer func() { _ = got.Body.Close() }()
		if got.StatusCode != http.StatusOK {
			t.Fatalf("添付のステータス = %d, want 200", got.StatusCode)
		}
		if mime := got.Header.Get("Content-Type"); mime != "image/png" {
			t.Fatalf("Content-Type = %q, want image/png", mime)
		}
		if sniff := got.Header.Get("X-Content-Type-Options"); sniff != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", sniff)
		}
		served, err := io.ReadAll(got.Body)
		if err != nil {
			t.Fatalf("添付の読み込みに失敗しました: %v", err)
		}
		if !bytes.Equal(served, image) {
			t.Fatal("添付の原本がアップロード内容と一致しません")
		}
	})

	t.Run("存在しない添付は 404", func(t *testing.T) {
		status, body := b.get("/attachments/00000000-0000-4000-8000-000000000000")
		if status != http.StatusNotFound {
			t.Fatalf("ステータス = %d, want 404: %s", status, body)
		}
		if !strings.Contains(body, "添付が見つかりません") {
			t.Fatalf("日本語のエラーではありません: %s", body)
		}
		// 不正な形式の ID も 404（存在の有無を漏らさない）。
		if status, _ := b.get("/attachments/not-a-uuid"); status != http.StatusNotFound {
			t.Fatalf("不正な ID のステータス = %d, want 404", status)
		}
	})

	t.Run("3 MiB は 422", func(t *testing.T) {
		big := append(pngBytes(t, 2, 2), bytes.Repeat([]byte{0}, 3*1024*1024)...)
		response, body := b.uploadAttachment(
			"/sessions/"+sessionID+"/attachments", "big.png", big)
		if response.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("ステータス = %d, want 422: %s", response.StatusCode, body)
		}
		if !strings.Contains(string(body), "ファイルサイズは") {
			t.Fatalf("日本語のエラーではありません: %s", body)
		}
		// サーバは落ちない。
		if status, _ := b.get("/"); status != http.StatusOK {
			t.Fatalf("拒否後の GET / = %d, want 200", status)
		}
	})

	t.Run("拡張子と内容の不一致は 422", func(t *testing.T) {
		response, body := b.uploadAttachment(
			"/sessions/"+sessionID+"/attachments", "picture.gif", image)
		if response.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("ステータス = %d, want 422: %s", response.StatusCode, body)
		}
		if !strings.Contains(string(body), "内容と拡張子が一致しません") {
			t.Fatalf("日本語のエラーではありません: %s", body)
		}
	})

	t.Run("4 MiB を超える本文は 422", func(t *testing.T) {
		huge := bytes.Repeat([]byte("a"), 5*1024*1024)
		response, body := b.uploadAttachment(
			"/sessions/"+sessionID+"/attachments", "huge.txt", huge)
		if response.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("ステータス = %d, want 422: %s", response.StatusCode, body)
		}
		if !strings.Contains(string(body), "大きすぎます") {
			t.Fatalf("日本語のエラーではありません: %s", body)
		}
	})

	t.Run("添付付きターン送信", func(t *testing.T) {
		response, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]any{
			"text":        "この画像を説明して",
			"attachments": []string{attachmentID},
		})
		if response.StatusCode != http.StatusOK {
			t.Fatalf("ターン開始のステータス = %d: %s", response.StatusCode, body)
		}
		var started struct {
			TurnID string `json:"turn_id"`
			Token  string `json:"token"`
		}
		if err := json.Unmarshal(body, &started); err != nil {
			t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
		}
		request, err := http.NewRequest(http.MethodGet,
			server.URL+"/turns/"+started.TurnID+"/events", nil)
		if err != nil {
			t.Fatalf("リクエストの作成に失敗しました: %v", err)
		}
		request.Header.Set(chat.TurnTokenHeader, started.Token)
		streamResponse, err := b.http.Do(request)
		if err != nil {
			t.Fatalf("SSE の購読に失敗しました: %v", err)
		}
		events := readSSE(t, streamResponse)
		if last := events[len(events)-1]; last.Name != "done" {
			t.Fatalf("最後のイベント = %q, want done", last.Name)
		}

		// 送信時だけ data URL へ展開する（A15 / R-WEB-13）。
		sent := lastRequest()
		if !strings.Contains(sent, "data:image/png;base64,") {
			t.Fatalf("プロバイダへ画像が data URL で送られていません: %s", sent)
		}
		if !strings.Contains(sent, `"type":"image_url"`) {
			t.Fatalf("image_url content part がありません: %s", sent)
		}

		// transcript と DB には base64 を残さない。
		transcriptPath := filepath.Join(cfg.Home, "sessions", sessionID, "transcript.json")
		transcriptData, err := os.ReadFile(transcriptPath)
		if err != nil {
			t.Fatalf("transcript の読み込みに失敗しました: %v", err)
		}
		if strings.Contains(string(transcriptData), "base64") {
			t.Fatalf("transcript に base64 が残っています: %s", transcriptData)
		}
		if !strings.Contains(string(transcriptData), "attachment://"+attachmentID) {
			t.Fatalf("transcript に添付参照がありません: %s", transcriptData)
		}
		// SQLite は WAL へ書くため、本体と WAL の両方を確認する。
		for _, path := range []string{cfg.DB.Path, cfg.DB.Path + "-wal"} {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				continue
			}
			if strings.Contains(string(data), "base64") {
				t.Fatalf("DB (%s) に base64 が残っています", path)
			}
		}

		// 再読込するとユーザーメッセージにサムネイルが表示される（S1-3: 初期データ JSON で確認）。
		status, page := b.get("/sessions/" + sessionID)
		if status != http.StatusOK {
			t.Fatalf("セッション画面のステータス = %d", status)
		}
		initial := extractInitialData(t, page)
		found := false
		for _, m := range initial.Conversation.Messages {
			for _, a := range m.Attachments {
				if a.ID == attachmentID && a.Filename == "picture.png" {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("会話に添付のサムネイル情報がありません: %+v", initial.Conversation.Messages)
		}
	})

	t.Run("添付だけで本文が空でも送信できる", func(t *testing.T) {
		response, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]any{
			"text":        "",
			"attachments": []string{attachmentID},
		})
		if response.StatusCode != http.StatusOK {
			t.Fatalf("ターン開始のステータス = %d: %s", response.StatusCode, body)
		}
		var started struct {
			TurnID string `json:"turn_id"`
			Token  string `json:"token"`
		}
		if err := json.Unmarshal(body, &started); err != nil {
			t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
		}
		request, err := http.NewRequest(http.MethodGet,
			server.URL+"/turns/"+started.TurnID+"/events", nil)
		if err != nil {
			t.Fatalf("リクエストの作成に失敗しました: %v", err)
		}
		request.Header.Set(chat.TurnTokenHeader, started.Token)
		streamResponse, err := b.http.Do(request)
		if err != nil {
			t.Fatalf("SSE の購読に失敗しました: %v", err)
		}
		events := readSSE(t, streamResponse)
		if last := events[len(events)-1]; last.Name != "done" {
			t.Fatalf("最後のイベント = %q, want done", last.Name)
		}
	})

	t.Run("本文も添付も無い送信は 422", func(t *testing.T) {
		response, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]any{"text": "  "})
		if response.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("ステータス = %d, want 422: %s", response.StatusCode, body)
		}
		if !strings.Contains(string(body), "メッセージを入力してください") {
			t.Fatalf("日本語のエラーではありません: %s", body)
		}
	})

	t.Run("他セッションの添付は使えない", func(t *testing.T) {
		other := createSession(t, b, t.TempDir())
		response, body := b.postJSON("/sessions/"+other+"/turns", map[string]any{
			"text":        "この画像を説明して",
			"attachments": []string{attachmentID},
		})
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("ステータス = %d, want 404: %s", response.StatusCode, body)
		}
		if !strings.Contains(string(body), "添付が見つかりません") {
			t.Fatalf("日本語のエラーではありません: %s", body)
		}
	})

	t.Run("削除済みセッションの添付は 404", func(t *testing.T) {
		remove := b.postForm("/sessions/"+sessionID+"/delete", url.Values{})
		_ = remove.Body.Close()
		if remove.StatusCode != http.StatusSeeOther {
			t.Fatalf("delete のステータス = %d, want 303", remove.StatusCode)
		}
		if status, _ := b.get("/attachments/" + attachmentID); status != http.StatusNotFound {
			t.Fatalf("削除後の添付 = %d, want 404", status)
		}
	})
}

// uploadPart は multipart に含める 1 ファイル。
type uploadPart struct {
	filename string
	content  []byte
}

// multipartPartsContentType は複数ファイルの multipart を buffer へ書き、Content-Type を返す。
func multipartPartsContentType(buffer *bytes.Buffer, parts []uploadPart) string {
	writer := multipart.NewWriter(buffer)
	for _, part := range parts {
		field, err := writer.CreateFormFile("attachments[]", part.filename)
		if err != nil {
			panic(err)
		}
		if _, err := field.Write(part.content); err != nil {
			panic(err)
		}
	}
	if err := writer.Close(); err != nil {
		panic(err)
	}
	return writer.FormDataContentType()
}

// TestAttachmentMultiFilePartialFailure は複数ファイルの途中失敗で、それまでの添付を
// 巻き戻して孤児を残さないことを固定する。
func TestAttachmentMultiFilePartialFailure(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, _ := captureProvider(t)
	useFakeProvider(cfg, providerServer.URL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	var body bytes.Buffer
	contentType := multipartPartsContentType(&body, []uploadPart{
		{filename: "picture.png", content: pngBytes(t, 2, 2)},
		// 拡張子と内容が一致しないため 2 件目は拒否される。
		{filename: "memo.gif", content: pngBytes(t, 2, 2)},
	})
	request, err := http.NewRequest(http.MethodPost,
		b.base+"/sessions/"+sessionID+"/attachments", &body)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("X-CSRF-Token", b.csrf)
	request.Header.Set("Accept", "application/json")
	response, err := b.http.Do(request)
	if err != nil {
		t.Fatalf("アップロードが失敗しました: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("応答の読み込みに失敗しました: %v", err)
	}
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("ステータス = %d, want 422: %s", response.StatusCode, responseBody)
	}
	if !strings.Contains(string(responseBody), "内容と拡張子が一致しません") {
		t.Fatalf("日本語のエラーではありません: %s", responseBody)
	}

	// 1 件目の原本も残っていない（メタと原本を巻き戻す）。
	directory := filepath.Join(cfg.Home, "sessions", sessionID, "attachments")
	entries, err := os.ReadDir(directory)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("添付ディレクトリの読み込みに失敗しました: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("孤児の原本が残っています: %v", entries)
	}
	// 拒否後もセッション画面は開ける。
	if status, page := b.get("/sessions/" + sessionID); status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d: %s", status, page)
	}
}
