package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/app"
	"freeman/internal/config"
	"freeman/internal/mcp"
	"freeman/internal/provider"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/testutil"
	"freeman/internal/web/chat"
)

// safeBuffer は複数 goroutine から書かれるログを保持する。
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newChatTestServer は DB・会話サービス・HTTP サーバを組み立てる。
func newChatTestServer(t *testing.T, cfg *config.Config, logger *slog.Logger) *httptest.Server {
	t.Helper()
	return newChatTestServerWithMCP(t, cfg, logger, nil)
}

// newChatTestServerWithMCP は MCP の Manager を配線したサーバを組み立てる。
//
// manager が nil なら MCP ツールを公開しない。
func newChatTestServerWithMCP(
	t *testing.T, cfg *config.Config, logger *slog.Logger, manager *mcp.Manager,
) *httptest.Server {
	t.Helper()
	store, err := app.OpenStore(t.Context(), cfg, logger)
	if err != nil {
		t.Fatalf("永続化基盤の準備に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runs := run.New(run.Options{
		// Base はアプリ寿命 context。テスト終了時は Finalize の Cleanup で終端確定まで
		// 待つため、t.Context() にはしない（t.Context は Cleanup より先にキャンセルされ、
		// CancelAll が 0 を返して待機もしなくなる）。
		Base:          context.Background(),
		MaxConcurrent: cfg.Server.MaxConcurrentRuns,
		Logger:        logger,
	})
	service, err := chat.New(chat.Options{
		Config:   cfg,
		Sessions: store.Sessions,
		Repos:    store.Repos,
		Models:   provider.NewModelsStoreDB(store.DB),
		Runs:     runs,
		MCP:      manager,
		Logger:   logger,
		APIToken: apiTokenForTest,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	// ターン終了時に追記キューを起動する（R-AGT-10）。
	runs.SetOnFinish(service.OnRunFinish())
	t.Cleanup(func() {
		// 終端確定待ちは Cleanup の中で行うため、t.Context() ではなく
		// context.Background() を期限付きで使う（t.Context は Cleanup より先に
		// キャンセルされ、待たずに戻ってしまう）。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Finalize(ctx)
	})
	server, err := app.New(cfg, logger, app.Options{
		Store:        store,
		Chat:         service,
		MCP:          manager,
		FinalizeRuns: service.Finalize,
		OpenBrowser:  func(string) error { return nil },
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatalf("サーバの構築に失敗しました: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	return httpServer
}

// browser はクッキーと CSRF トークンを保持するテスト用クライアント。
type browser struct {
	t      *testing.T
	base   string
	prefix string
	http   *http.Client
	csrf   string
}

// newBrowser はクッキーを有効にしたクライアントを作る。prefix はサーバのベースパス。
func newBrowser(t *testing.T, server *httptest.Server, prefix string) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("クッキージャーの作成に失敗しました: %v", err)
	}
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &browser{t: t, base: server.URL + prefix, prefix: prefix, http: client}
}

// load は GET / で CSRF トークンを取り込む。
func (b *browser) load() string {
	b.t.Helper()
	resp, err := b.http.Get(b.base + "/")
	if err != nil {
		b.t.Fatalf("GET / が失敗しました: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b.t.Fatalf("GET / のステータス = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	match := regexp.MustCompile(`<meta name="csrf-token" content="([0-9a-f]+)">`).FindStringSubmatch(string(body))
	if match == nil {
		b.t.Fatalf("CSRF トークンがありません: %s", body)
	}
	b.csrf = match[1]
	return string(body)
}

// postForm は CSRF トークン付きでフォームを送る。
func (b *browser) postForm(path string, form url.Values) *http.Response {
	b.t.Helper()
	form.Set("_csrf_token", b.csrf)
	resp, err := b.http.PostForm(b.base+path, form)
	if err != nil {
		b.t.Fatalf("POST %s が失敗しました: %v", path, err)
	}
	return resp
}

// postJSON は JSON を送る。
func (b *browser) postJSON(path string, payload any) (*http.Response, []byte) {
	b.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		b.t.Fatalf("JSON の変換に失敗しました: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, b.base+path, bytes.NewReader(body))
	if err != nil {
		b.t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", b.csrf)
	resp, err := b.http.Do(req)
	if err != nil {
		b.t.Fatalf("POST %s が失敗しました: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	return resp, responseBody
}

// get は GET して本文を返す。
func (b *browser) get(path string) (int, string) {
	b.t.Helper()
	resp, err := b.http.Get(b.base + path)
	if err != nil {
		b.t.Fatalf("GET %s が失敗しました: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	return resp.StatusCode, string(body)
}

// sseEvent は受信した SSE イベント。
type sseEvent struct {
	Name string
	Data map[string]any
}

// readSSE はストリームを done / error まで読む。
func readSSE(t *testing.T, resp *http.Response) []sseEvent {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	reader := newStreamReader(resp.Body)
	events := []sseEvent{}
	for {
		event, ok := reader.next(t)
		if !ok {
			return events
		}
		events = append(events, event)
		if event.Name == "done" || event.Name == "error" {
			return events
		}
	}
}

// streamReader は SSE を 1 イベントずつ読む。
type streamReader struct {
	body []byte
}

func newStreamReader(body io.Reader) *streamReader {
	data, _ := io.ReadAll(body)
	return &streamReader{body: data}
}

// next は次のイベントを返す。
func (r *streamReader) next(t *testing.T) (sseEvent, bool) {
	t.Helper()
	index := bytes.Index(r.body, []byte("\n\n"))
	if index < 0 {
		return sseEvent{}, false
	}
	chunk := string(r.body[:index])
	r.body = r.body[index+2:]
	event := sseEvent{Name: "message", Data: map[string]any{}}
	var dataLines []string
	for line := range strings.SplitSeq(chunk, "\n") {
		if after, ok := strings.CutPrefix(line, "event:"); ok {
			event.Name = strings.TrimSpace(after)
		} else if after, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(after))
		}
	}
	if len(dataLines) == 0 {
		// heartbeat などのコメント行は読み飛ばす。
		return r.next(t)
	}
	if err := json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &event.Data); err != nil {
		t.Fatalf("SSE の JSON が不正です: %v: %s", err, strings.Join(dataLines, "\n"))
	}
	return event, true
}

// chatProvider は 1 回目に bash 呼び出し、2 回目に本文を返す SSE スタブ。
const (
	chatProviderFirstPromptTokens     = 5
	chatProviderFirstCompletionTokens = 1
	chatProviderFinalPromptTokens     = 9
	chatProviderFinalCompletionTokens = 4
)

func chatProvider(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	step := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		index := step
		step++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		write := func(payload string) {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		}
		if index == 0 {
			write(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"echo hi\",\"description\":\"hi を表示\"}"}}]}}]}`)
			write(fmt.Sprintf(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":%d,"completion_tokens":%d}}`, chatProviderFirstPromptTokens, chatProviderFirstCompletionTokens))
			write("[DONE]")
			return
		}
		write(`{"choices":[{"index":0,"delta":{"content":"完了しました <script>alert(1)</script> **強調**"}}]}`)
		write(fmt.Sprintf(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":%d}}`, chatProviderFinalPromptTokens, chatProviderFinalCompletionTokens))
		write("[DONE]")
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server
}

// blockedProvider は 1 つ目の delta の後で待つ SSE スタブ。gate を閉じると再開する。
func blockedProvider(t *testing.T, delta string) (*httptest.Server, chan struct{}, *sync.Once) {
	t.Helper()
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		payload, err := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": delta}}},
		})
		if err != nil {
			t.Errorf("delta の JSON 変換に失敗しました: %v", err)
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			return
		}
		flusher.Flush()
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", `{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`); err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	var once sync.Once
	t.Cleanup(func() {
		once.Do(func() { close(gate) })
		server.CloseClientConnections()
		server.Close()
	})
	return server, gate, &once
}

// useFakeProvider はテスト用プロファイルを設定する。
func useFakeProvider(cfg *config.Config, chatURL string) {
	cfg.Providers["fake"] = config.ProviderConfig{
		Protocol: "openai-chat", BaseURL: chatURL, APIKey: "secret-key", DefaultModel: "model-a",
		UserAgent: "freeman/test", TimeoutSeconds: 30,
	}
}

// createSession はセッションを作成し、その ID を返す。
func createSession(t *testing.T, b *browser, cwd string) string {
	t.Helper()
	b.load()
	resp := b.postForm("/sessions", url.Values{
		"cwd": {cwd}, "provider": {"fake"}, "model": {"model-a"},
	})
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusSeeOther {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("セッション作成のステータス = %d, want 303: %s", resp.StatusCode, body)
	}
	location := resp.Header.Get("Location")
	index := strings.LastIndex(location, "/sessions/")
	if index < 0 {
		t.Fatalf("Location が不正です: %q", location)
	}
	return location[index+len("/sessions/"):]
}

// TestChatFlowOverHTTP は作成→送信→SSE→再読込の一連を固定する（A12/A13/A14/A31）。
func TestChatFlowOverHTTP(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer := chatProvider(t)
	useFakeProvider(cfg, providerServer.URL)

	var logs safeBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)

	sessionID := createSession(t, b, t.TempDir())
	status, page := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("セッション画面のステータス = %d, want 200", status)
	}
	if !strings.Contains(page, "model-a") {
		t.Fatalf("セッション画面にモデルがありません: %s", page)
	}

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
	if started.TurnID == "" || started.Token == "" {
		t.Fatalf("turn_id / token が空です: %s", body)
	}

	// SSE はヘッダのトークンだけで購読し、クエリ文字列には置かない（A35）。
	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	streamResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	if contentType := streamResp.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		t.Fatalf("SSE の Content-Type = %q", contentType)
	}
	events := readSSE(t, streamResp)
	names := map[string]int{}
	for _, event := range events {
		names[event.Name]++
	}
	for _, want := range []string{"meta", "snapshot", "delta", "tool", "status", "usage", "done"} {
		if names[want] == 0 {
			t.Fatalf("%s イベントがありません: %v", want, names)
		}
	}
	last := events[len(events)-1]
	if last.Data["status"] != "replied" {
		t.Fatalf("done のステータス = %v", last.Data["status"])
	}
	// meta にはターン・モデル・プロバイダが載る。
	if events[0].Data["turn_id"] != started.TurnID || events[0].Data["model"] != "model-a" {
		t.Fatalf("meta の内容 = %+v", events[0].Data)
	}
	// 最初のメッセージで自動付与したタイトルは meta で届き、ヘッダーが「(無題)」の
	// ままにならない（R-SES-9）。会話欄だけを再描画する画面は、この値で更新する。
	if title, _ := events[0].Data["title"].(string); title != "テストして" {
		t.Fatalf("meta のタイトル = %q, want テストして", title)
	}

	// 再読込すると会話・ツール結果・利用量が復元される（A12）。
	status, page = b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("再読込のステータス = %d", status)
	}
	if !strings.Contains(page, "テストして") || !strings.Contains(page, "完了しました") {
		t.Fatalf("再読込で会話が復元されていません: %s", page)
	}
	// ヘッダーのタイトルは会話本文ではなく `id="session-title"` の要素で確かめる。
	// 会話欄だけの再描画ではヘッダーが描き直されないため、初回表示の時点で
	// 自動タイトルが入っている必要がある。
	if !strings.Contains(page, `<h1 id="session-title" class="truncate text-base font-bold" title="テストして">テストして</h1>`) {
		t.Fatalf("ヘッダーが自動タイトルになっていません: %s", page)
	}
	// タブのタイトルも同じ値で、アプリ名が先頭に来る（chat.js の更新と同順）。
	if !strings.Contains(page, "<title>Freeman - テストして</title>") {
		t.Fatalf("タブのタイトルが不正です: %s", page)
	}
	// タイトル変更の入力欄は既定で閉じている（ヘッダーを埋めない）。
	if !strings.Contains(page, `<form id="rename-form" method="post" action="`) ||
		!regexp.MustCompile(`<form id="rename-form"[^>]*hidden`).MatchString(page) {
		t.Fatalf("rename-form が常時表示されています: %s", page)
	}
	if !strings.Contains(page, "hi を表示") {
		t.Fatalf("ツール実行の要約がありません: %s", page)
	}
	// S1-3: フッターは Svelte アイランドが描く。HTML には初期データ JSON が入る。
	initial := extractInitialData(t, page)
	if initial.Conversation.Footer.TurnCount != 1 {
		t.Fatalf("再読込のターン数が 1 ではありません: %+v", initial.Conversation.Footer)
	}
	secondResp, secondBody := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "2 回目"})
	if secondResp.StatusCode != http.StatusOK {
		t.Fatalf("2 ターン目の開始 = %d: %s", secondResp.StatusCode, secondBody)
	}
	var secondStarted struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(secondBody, &secondStarted); err != nil {
		t.Fatalf("2 ターン目の応答が不正です: %v: %s", err, secondBody)
	}
	secondReq, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+secondStarted.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	secondReq.Header.Set(chat.TurnTokenHeader, secondStarted.Token)
	secondStream, err := b.http.Do(secondReq)
	if err != nil {
		t.Fatalf("2 ターン目の購読に失敗しました: %v", err)
	}
	readSSE(t, secondStream)
	if _, page = b.get("/sessions/" + sessionID); extractInitialData(t, page).Conversation.Footer.TurnCount != 2 {
		t.Fatalf("2 ターン目のターン数が 2 ではありません: %s", page)
	}
	// Markdown の script はサニタイズされる（A31）。
	// S1-3 では本文 HTML は初期データ JSON 内に \u003cstrong\u003e として埋め込まれる。
	initial = extractInitialData(t, page)
	if strings.Contains(strings.ToLower(page), "<script>alert") {
		t.Fatalf("script が残っています: %s", page)
	}
	foundStrong := false
	for _, m := range initial.Conversation.Messages {
		if strings.Contains(m.HTML, "<strong>強調</strong>") {
			foundStrong = true
		}
	}
	if !foundStrong {
		t.Fatalf("Markdown が描画されていません: %+v", initial.Conversation.Messages)
	}

	// API キーは画面にもログにも出ない（R-CFG-3）。
	if strings.Contains(page, "secret-key") || strings.Contains(logs.String(), "secret-key") {
		t.Fatal("API キーが画面またはログに出ています")
	}
	// トークンは URL にもアクセスログにも残らない（A35）。
	if strings.Contains(logs.String(), started.Token) {
		t.Fatal("アクセスログに予約トークンが記録されています")
	}
	if strings.Contains(logs.String(), secondStarted.Token) {
		t.Fatal("アクセスログに 2 ターン目の予約トークンが記録されています")
	}
	if !strings.Contains(logs.String(), "/turns/"+started.TurnID+"/events") {
		t.Fatalf("アクセスログに SSE のパスがありません: %s", logs.String())
	}
	if strings.Contains(logs.String(), "token=") {
		t.Fatal("アクセスログにクエリ文字列が記録されています")
	}
}

// TestChatCSRFHostAndDoubleSend は CSRF・Host・二重送信・トークン再利用を固定する（A16/A17）。
func TestChatCSRFHostAndDoubleSend(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer, gate, release := blockedProvider(t, strings.Repeat("あ", 3000))
	useFakeProvider(cfg, providerServer.URL)

	var debugLogs safeBuffer
	logger := slog.New(slog.NewTextHandler(&debugLogs, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	// CSRF トークン無しの POST は 403。
	noCSRF, err := http.PostForm(server.URL+"/sessions/"+sessionID+"/turns", url.Values{"text": {"x"}})
	if err != nil {
		t.Fatalf("CSRF 無しの POST が失敗しました: %v", err)
	}
	_ = noCSRF.Body.Close()
	if noCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("CSRF 無しのステータス = %d, want 403", noCSRF.StatusCode)
	}

	// Host 検証（A16）。
	evil, err := http.NewRequest(http.MethodGet, server.URL+"/sessions/"+sessionID, nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	evil.Host = "evil.example"
	evilResp, err := http.DefaultClient.Do(evil)
	if err != nil {
		t.Fatalf("Host 検証のリクエストが失敗しました: %v", err)
	}
	_ = evilResp.Body.Close()
	if evilResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("Host 検証のステータス = %d, want 400", evilResp.StatusCode)
	}

	// CSRF トークンが正しくても、Host が不正な POST は 400 で拒否する。
	evilPost, err := http.NewRequest(http.MethodPost, server.URL+"/sessions/"+sessionID+"/turns",
		strings.NewReader(`{"text":"x"}`))
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	evilPost.Host = "evil.example"
	evilPost.Header.Set("Content-Type", "application/json")
	evilPost.Header.Set("X-CSRF-Token", b.csrf)
	evilPostResp, err := http.DefaultClient.Do(evilPost)
	if err != nil {
		t.Fatalf("Host 検証の POST が失敗しました: %v", err)
	}
	_ = evilPostResp.Body.Close()
	if evilPostResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("Host 不正の POST のステータス = %d, want 400", evilPostResp.StatusCode)
	}

	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "1 回目"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("1 回目のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v", err)
	}

	// 同一セッションの二重送信は 409（A17）。
	second, secondBody := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "2 回目"})
	if second.StatusCode != http.StatusConflict {
		t.Fatalf("二重送信のステータス = %d, want 409: %s", second.StatusCode, secondBody)
	}
	if !strings.Contains(string(secondBody), "実行中") {
		t.Fatalf("二重送信のメッセージが日本語ではありません: %s\n%s", secondBody, debugLogs.String())
	}

	// 購読してからトークンを再利用すると 403。
	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	streamResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	reuse, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	reuse.Header.Set(chat.TurnTokenHeader, started.Token)
	reuseResp, err := http.DefaultClient.Do(reuse)
	if err != nil {
		t.Fatalf("再利用のリクエストが失敗しました: %v", err)
	}
	_ = reuseResp.Body.Close()
	if reuseResp.StatusCode != http.StatusForbidden {
		t.Fatalf("トークン再利用のステータス = %d, want 403", reuseResp.StatusCode)
	}

	// 停止して終端イベントを受け取る。
	stopReq, err := http.NewRequest(http.MethodPost, server.URL+"/turns/"+started.TurnID+"/stop", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	stopReq.Header.Set("X-CSRF-Token", b.csrf)
	stopResp, err := b.http.Do(stopReq)
	if err != nil {
		t.Fatalf("停止のリクエストが失敗しました: %v", err)
	}
	_ = stopResp.Body.Close()
	if stopResp.StatusCode != http.StatusNoContent {
		t.Fatalf("停止のステータス = %d, want 204", stopResp.StatusCode)
	}
	events := readSSE(t, streamResp)
	if events[len(events)-1].Name != "error" {
		t.Fatalf("停止後の終端 = %q, want error", events[len(events)-1].Name)
	}
	release.Do(func() { close(gate) })
}

// 部分保存の反映待ちの条件。期限は「部分保存が DB に書かれ、再読込の投影に現れる」
// ことが分かるだけの長さにする。実装側のタイマー（R-SES-4 の 2 秒 / 2KB）は変えない。
const partialSaveWait = 5 * time.Second

// TestChatPartialSaveSurvivesReload はストリーミング中の部分保存が再読込で見えることを固定する（A12/R-SES-4）。
func TestChatPartialSaveSurvivesReload(t *testing.T) {
	cfg := newTestConfig(t)
	partial := strings.Repeat("部分", 1200) // 2400 バイト > 2KB
	providerServer, gate, release := blockedProvider(t, partial)
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	resp, body := b.postJSON("/sessions/"+sessionID+"/turns", map[string]string{"text": "部分保存"})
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
	req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set(chat.TurnTokenHeader, started.Token)
	streamResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		readSSE(t, streamResp)
	}()

	// 2KB を超えた時点で部分保存される（R-SES-4）。
	// S1-4 案A: 部分保存行は初期データ JSON／JSON DTO から除外されるため、
	// 再読込時の復元は snapshot イベントで行う。条件は「再購読した snapshot の
	// 本文に部分本文が含まれること」であり、部分保存前は真にならない。
	// snapshot は購読直後に先頭で届くため、本文全体を読まず先頭だけを非同期で読む。
	saved := testutil.EventuallyWithin(partialSaveWait, func() bool {
		// 案A: ページHTMLの初期データに部分本文が混ざっていないこと。
		status, page := b.get("/sessions/" + sessionID)
		if status != http.StatusOK || strings.Contains(page, "部分部分部分") {
			return false
		}
		req, err := http.NewRequest(http.MethodGet, server.URL+"/turns/"+started.TurnID+"/events", nil)
		if err != nil {
			return false
		}
		resp, err := b.http.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			if resp != nil {
				_ = resp.Body.Close()
			}
			return false
		}
		defer func() { _ = resp.Body.Close() }()
		// 先頭の snapshot イベントだけを読む（ストリームはゲートが閉じるまで終わらない）。
		// 1 回の Read では meta だけ返る・イベントが分割される場合があるため、
		// 条件を満たすまで読み続ける（見つからなければ呼び出し側の期限で打ち切る）。
		found := make(chan bool, 1)
		go func() {
			defer func() { _ = resp.Body.Close() }()
			var buf []byte
			tmp := make([]byte, 8192)
			for {
				n, readErr := resp.Body.Read(tmp)
				if n > 0 {
					buf = append(buf, tmp[:n]...)
					if strings.Contains(string(buf), "snapshot") && strings.Contains(string(buf), "部分部分部分") {
						found <- true
						return
					}
				}
				if readErr != nil {
					found <- false
					return
				}
			}
		}()
		select {
		case ok := <-found:
			return ok
		case <-time.After(time.Second):
			return false
		}
	})
	release.Do(func() { close(gate) })
	<-streamDone
	if !saved {
		t.Fatalf("部分保存された本文が再読込で見えません（部分保存の DB 反映を %s 待ちました）", partialSaveWait)
	}
}

// TestChatRoutesUnderBasePath は base_path 配下の登録を固定する（R-WEB-1）。
func TestChatRoutesUnderBasePath(t *testing.T) {
	cfg := newTestConfig(t)
	cfg.Server.BasePath = "/sub"
	providerServer := chatProvider(t)
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	outside, err := http.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("ベースパス外の GET が失敗しました: %v", err)
	}
	_ = outside.Body.Close()
	if outside.StatusCode != http.StatusNotFound {
		t.Fatalf("ベースパス外の / = %d, want 404", outside.StatusCode)
	}
	b := newBrowser(t, server, "/sub")
	b.load()
	if status, body := b.get("/options/providers"); status != http.StatusOK {
		t.Fatalf("GET /sub/options/providers = %d", status)
	} else if !strings.Contains(body, "opencode-go") {
		t.Fatalf("プロバイダ初期データにプロファイルがありません: %s", body)
	}

	sessionID := createSession(t, b, t.TempDir())
	status, body := b.get("/sessions/" + sessionID)
	if status != http.StatusOK {
		t.Fatalf("GET /sub/sessions/:id = %d", status)
	}
	if !strings.Contains(body, `href="/sub/assets/`) {
		t.Fatalf("アセット URL にベースパスがありません: %s", body)
	}
	// 会話本文に [turn N] / [harness] は出さない（§4.13.4）。
	if strings.Contains(body, "[harness]") || strings.Contains(body, "[turn ") {
		t.Fatalf("ハーネスノートが表示されています: %s", body)
	}
}

// TestChatRenameAndDelete はタイトル変更と削除を固定する（R-SES-8 / R-SES-9）。
func TestChatRenameAndDelete(t *testing.T) {
	cfg := newTestConfig(t)
	providerServer := chatProvider(t)
	useFakeProvider(cfg, providerServer.URL)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := newChatTestServer(t, cfg, logger)
	b := newBrowser(t, server, cfg.Server.BasePath)
	sessionID := createSession(t, b, t.TempDir())

	rename := b.postForm("/sessions/"+sessionID+"/rename", url.Values{"title": {"新しいタイトル"}})
	_ = rename.Body.Close()
	if rename.StatusCode != http.StatusSeeOther {
		t.Fatalf("rename のステータス = %d, want 303", rename.StatusCode)
	}
	if _, page := b.get("/sessions/" + sessionID); !strings.Contains(page, "新しいタイトル") {
		t.Fatal("タイトルが変更されていません")
	}

	// 手動のリネームで上限を超えた分は自動で切り詰める（R-SES-9）。
	// エラーにするとフォーム送信が汎用エラーページへ遷移し、チャット画面から離れてしまう。
	tooLong := strings.Repeat("あ", session.TitleMaxRunes+1)
	truncate := b.postForm("/sessions/"+sessionID+"/rename", url.Values{"title": {tooLong}})
	_ = truncate.Body.Close()
	if truncate.StatusCode != http.StatusSeeOther {
		t.Fatalf("上限超過の rename のステータス = %d, want 303", truncate.StatusCode)
	}
	truncated := strings.Repeat("あ", session.TitleMaxRunes)
	if _, page := b.get("/sessions/" + sessionID); !strings.Contains(page, truncated) {
		t.Fatal("上限で切り詰められたタイトルが保存されていません")
	}
	if _, page := b.get("/sessions/" + sessionID); strings.Contains(page, tooLong) {
		t.Fatal("上限を超えたタイトルが保存されています")
	}

	// 上限ちょうどは通る。
	atLimit := strings.Repeat("い", session.TitleMaxRunes)
	accept := b.postForm("/sessions/"+sessionID+"/rename", url.Values{"title": {atLimit}})
	_ = accept.Body.Close()
	if accept.StatusCode != http.StatusSeeOther {
		t.Fatalf("上限ちょうどの rename のステータス = %d, want 303", accept.StatusCode)
	}

	remove := b.postForm("/sessions/"+sessionID+"/delete", url.Values{})
	_ = remove.Body.Close()
	if remove.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete のステータス = %d, want 303", remove.StatusCode)
	}
	if status, _ := b.get("/sessions/" + sessionID); status != http.StatusNotFound {
		t.Fatalf("削除後のセッション画面 = %d, want 404", status)
	}
}
