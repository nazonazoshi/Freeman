package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/goleak"

	"freeman/internal/config"
)

// helperEnv はテストバイナリ自身を stdio の MCP サーバとして起動する環境変数。
const helperEnv = "GO_WANT_MCP_HELPER"

// ヘルパーが残す孫プロセスの制御に使う環境変数。
const (
	// helperGrandchildEnv はテストバイナリを「何もしない孫プロセス」として起動する。
	helperGrandchildEnv = "GO_WANT_MCP_HELPER_GRANDCHILD"
	// helperGrandchildPIDEnv は孫プロセスの PID を書き出すファイルのパス。
	helperGrandchildPIDEnv = "GO_WANT_MCP_HELPER_GRANDCHILD_PID_FILE"
	// helperSlowCallEnv は tools/call を ctx のキャンセルまで待たせる（A44 の確認用）。
	helperSlowCallEnv = "GO_WANT_MCP_HELPER_SLOW_CALL"
	// helperCancelledFileEnv は呼び出しの取り消しを観測したときに印を書くファイル。
	helperCancelledFileEnv = "GO_WANT_MCP_HELPER_CANCELLED_FILE"
)

// 計測（P1）用のヘルパーのモード。
const (
	// helperOversizeEnv は tools/call で指定バイト数のテキストを返す（受信上限の計測用）。
	helperOversizeEnv = "GO_WANT_MCP_HELPER_OVERSIZE_BYTES"
	// helperIgnoreCancelEnv は tools/call で ctx のキャンセルを無視して待つ（P3 で使う）。
	helperIgnoreCancelEnv = "GO_WANT_MCP_HELPER_IGNORE_CANCEL"
	// helperIgnoreCancelPIDEnv はキャンセル無視モード（と最初の 1 回だけ遅いモード）で
	// 自分の PID を書くファイル。
	helperIgnoreCancelPIDEnv = "GO_WANT_MCP_HELPER_IGNORE_CANCEL_PID_FILE"
	// helperFirstCallFileEnv は「最初の tools/call だけ遅くし、2 回目以降は即応答する」
	// モードのマーカーファイルのパス（P3 で使う）。接続を作り直しても（新しいプロセスでも）
	// 2 回目以降が即応答になるよう、状態はファイルで持つ。helperIgnoreCancelEnv と併用すると
	// 1 回目はキャンセルを無視して待ち、併用しなければ 1 回目は ctx のキャンセルまで待つ。
	helperFirstCallFileEnv = "GO_WANT_MCP_HELPER_FIRST_CALL_FILE"
	// helperChattyEnv は stderr へ大量に書く（P5 の間引きの確認用）。
	helperChattyEnv = "GO_WANT_MCP_HELPER_CHATTY"
)

const (
	// helperIgnoreCancelDelay はキャンセル無視モードが応答するまでの待ち時間。
	// call_timeout_ms（100ms 程度）より十分に長く、テストの待ち時間としては短い値にする。
	helperIgnoreCancelDelay = 2 * time.Second
	// helperChattyLines は chatty モードが stderr へ書く行数。
	helperChattyLines = 2000
	// helperChattyResumeDelay は chatty モードがバーストの後に 1 行だけ書くまでの待ち。
	// ログの間引きの間隔（debugLogLineInterval）をまたぐため、捨てた件数の記録が促される。
	helperChattyResumeDelay = 1200 * time.Millisecond
)

// helperToolNames はヘルパーサーバが公開するツール名。
var helperToolNames = []string{"echo", "search.code"}

// TestMain はヘルパー・孫プロセスのモードのときだけテストを実行せずに動く。
func TestMain(m *testing.M) {
	switch {
	case os.Getenv(helperGrandchildEnv) == "1":
		// 孫プロセス: 親がプロセスグループごと止めるまで待つ。
		time.Sleep(time.Minute)
		os.Exit(0)
	case os.Getenv(helperEnv) == "1":
		runHelperServer()
	default:
		goleak.VerifyTestMain(m)
	}
}

// runHelperServer はテストバイナリ自身を stdio の MCP サーバとして動かす。
func runHelperServer() {
	startGrandchild()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "helper-server", Version: "1.0.0"}, nil)
	for _, name := range helperToolNames {
		server.AddTool(testTool(name), noopToolHandler)
	}
	if err := server.Run(context.Background(), &sdkmcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
}

// startGrandchild は孫プロセスを 1 つ起動し、PID を環境変数のファイルへ書く。
//
// プロセスグループの後始末（R-MCP-6）を、孫プロセスを残すサーバでも確かめられるようにする。
func startGrandchild() {
	pidFile := os.Getenv(helperGrandchildPIDEnv)
	if pidFile == "" {
		return
	}
	grandchild := exec.Command(os.Args[0])
	grandchild.Env = append(os.Environ(), helperGrandchildEnv+"=1")
	if err := grandchild.Start(); err != nil {
		os.Exit(1)
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(grandchild.Process.Pid)), 0o600); err != nil {
		os.Exit(1)
	}
}

// testTool は入力スキーマだけを持つテスト用のツールを作る。
func testTool(name string) *sdkmcp.Tool {
	return &sdkmcp.Tool{
		Name:        name,
		Description: "テスト用ツール " + name,
		InputSchema: map[string]any{"type": "object"},
	}
}

// noopToolHandler は何も返さないツールハンドラ。tools/list だけを試す。
//
// 計測用のモード（環境変数）が立っているときは、その振る舞いに切り替える。
// helperSlowCallEnv が立っているときは、ctx のキャンセル（notifications/cancelled）まで待つ。
func noopToolHandler(ctx context.Context, _ *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
	switch {
	case os.Getenv(helperOversizeEnv) != "":
		return oversizeToolResult(), nil
	case os.Getenv(helperFirstCallFileEnv) != "":
		return firstCallToolResult(ctx, os.Getenv(helperIgnoreCancelEnv) == "1")
	case os.Getenv(helperIgnoreCancelEnv) == "1":
		return ignoreCancelToolResult(), nil
	case os.Getenv(helperChattyEnv) == "1":
		writeChattyStderr()
		return &sdkmcp.CallToolResult{}, nil
	}
	if os.Getenv(helperSlowCallEnv) != "1" {
		return &sdkmcp.CallToolResult{}, nil
	}
	<-ctx.Done()
	// notifications/cancelled が届いたことを、テスト側がファイルで観測できるようにする。
	if path := os.Getenv(helperCancelledFileEnv); path != "" {
		_ = os.WriteFile(path, []byte("cancelled"), 0o600)
	}
	return nil, ctx.Err()
}

// oversizeToolResult は helperOversizeEnv のバイト数だけ 'x' を並べたテキストを返す。
func oversizeToolResult() *sdkmcp.CallToolResult {
	size, err := strconv.Atoi(os.Getenv(helperOversizeEnv))
	if err != nil || size <= 0 {
		return &sdkmcp.CallToolResult{}
	}
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: strings.Repeat("x", size)}},
	}
}

// ignoreCancelToolResult は ctx のキャンセルを無視して待ち、自分の PID を書いてから応答する。
//
// P3 で「タイムアウト後にプロセスが消えること」を pidFile で確かめるために使う。
// ctx は意図的に見ない（notifications/cancelled を無視するサーバの再現）。
func ignoreCancelToolResult() *sdkmcp.CallToolResult {
	writeHelperPID()
	time.Sleep(helperIgnoreCancelDelay)
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "遅い結果"}},
	}
}

// firstCallToolResult は最初の tools/call だけ遅くし、2 回目以降は即応答する。
//
// ignoreCancel が立っているときは 1 回目でキャンセルを無視して眠り、立っていなければ
// ctx のキャンセルまで待つ（サーバが取り消しを尊重する場合の再現）。2 回目以降は
// マーカーファイルの有無で判定するため、破棄して接続を作り直しても即応答になる。
func firstCallToolResult(ctx context.Context, ignoreCancel bool) (*sdkmcp.CallToolResult, error) {
	path := os.Getenv(helperFirstCallFileEnv)
	if _, err := os.Stat(path); err == nil {
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "2 回目の結果"}},
		}, nil
	}
	writeHelperPID()
	if err := os.WriteFile(path, []byte("started"), 0o600); err != nil {
		return nil, err
	}
	if ignoreCancel {
		time.Sleep(helperIgnoreCancelDelay)
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "遅い結果"}},
		}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// writeHelperPID は自分の PID を helperIgnoreCancelPIDEnv のファイルへ書く。
func writeHelperPID() {
	if path := os.Getenv(helperIgnoreCancelPIDEnv); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
}

// writeChattyStderr は stderr へ 1 行ずつ大量に書く（P5 の間引きの確認用）。
//
// バーストの後に間隔をまたいで 1 行だけ書く。間引いた件数は次の間隔の先頭で
// 1 行にまとめて記録されるため（R-MCP-19）、書き込みを止めると記録されない。
func writeChattyStderr() {
	for i := range helperChattyLines {
		fmt.Fprintf(os.Stderr, "chatty %05d %s\n", i, strings.Repeat("y", 24))
	}
	time.Sleep(helperChattyResumeDelay)
	fmt.Fprintln(os.Stderr, "chatty resumed")
}

// newHTTPTestServer は SDK の server 側を使った streamable HTTP の MCP サーバを立てる。
//
// requests が非 nil なら、届いた HTTP リクエスト数を数える（起動時に通信しないことの確認用）。
func newHTTPTestServer(t *testing.T, requests *atomic.Int32, toolNames ...string) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(countRequests(newHTTPHandler(t, toolNames...), requests))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newHTTPHandler は streamable HTTP の MCP ハンドラを返す。
func newHTTPHandler(t *testing.T, toolNames ...string) http.Handler {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "test-server", Version: "9.9.9"}, nil)
	for _, name := range toolNames {
		server.AddTool(testTool(name), noopToolHandler)
	}
	return sdkmcp.NewStreamableHTTPHandler(
		func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Stateless: true},
	)
}

// countRequests はリクエスト数を数えるラッパを返す。
func countRequests(handler http.Handler, requests *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			requests.Add(1)
		}
		handler.ServeHTTP(w, r)
	})
}

// methodCounter は JSON-RPC の method ごとに届いたリクエスト数を数える。
type methodCounter struct {
	mu     sync.Mutex
	counts map[string]int
}

// count は method の件数を 1 増やす。
func (c *methodCounter) count(method string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[method]++
}

// snapshot は現時点の件数を複製して返す。
func (c *methodCounter) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := make(map[string]int, len(c.counts))
	maps.Copy(counts, c.counts)
	return counts
}

// countMethods は JSON-RPC の method ごとにリクエスト数を数えるラッパを返す。
func countMethods(handler http.Handler, counter *methodCounter) http.Handler {
	if counter == nil {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Body != nil {
			if body, err := io.ReadAll(r.Body); err == nil {
				r.Body = io.NopCloser(bytes.NewReader(body))
				var message struct {
					Method string `json:"method"`
				}
				if json.Unmarshal(body, &message) == nil && message.Method != "" {
					counter.count(message.Method)
				}
			}
		}
		handler.ServeHTTP(w, r)
	})
}

// newPagedTestServer は tools/list を pageSize 件ずつ返す streamable HTTP サーバを立てる。
func newPagedTestServer(t *testing.T, pageSize int, toolNames ...string) *httptest.Server {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "test-server", Version: "9.9.9"},
		&sdkmcp.ServerOptions{PageSize: pageSize})
	for _, name := range toolNames {
		server.AddTool(testTool(name), noopToolHandler)
	}
	handler := sdkmcp.NewStreamableHTTPHandler(
		func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Stateless: true},
	)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newEchoToolServer は受け取った引数をそのまま本文で返すツール（echo）を持つサーバを立てる。
func newEchoToolServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "echo-server", Version: "1.0.0"}, nil)
	server.AddTool(testTool("echo"), func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
		// 受け取った引数をそのまま返し、伝播を観測できるようにする。
		return &sdkmcp.CallToolResult{
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: string(req.Params.Arguments)}},
		}, nil
	})
	handler := sdkmcp.NewStreamableHTTPHandler(
		func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Stateless: true},
	)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newContentTestServer は tools/call で固定の結果を返す streamable HTTP サーバを立てる。
//
// counter が非 nil なら JSON-RPC の method ごとにリクエスト数を数える（A47 の確認用）。
func newContentTestServer(t *testing.T, counter *methodCounter, result *sdkmcp.CallToolResult) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(countMethods(newToolServerHandler(t,
		func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			return result, nil
		}), counter))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newSlowTestServer は tools/call を応答せずに待つ streamable HTTP サーバを立てる。
//
// 呼び出しの取り消し（call_timeout_ms / Stop）を試すために使う。
// counter が非 nil なら JSON-RPC の method ごとにリクエスト数を数える
// （notifications/cancelled が届いたことの確認に使う）。
func newSlowTestServer(t *testing.T, counter *methodCounter) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	httpServer := httptest.NewServer(countMethods(newToolServerHandler(t,
		func(ctx context.Context, _ *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "遅い結果"}}}, nil
			}
		}), counter))
	t.Cleanup(httpServer.Close)
	// 呼び出しが取り消されなくてもサーバを閉じられるようにする（後勝ちで先に実行）。
	t.Cleanup(func() { close(release) })
	return httpServer
}

// newToolServerHandler は search_code だけを持つ streamable HTTP のハンドラを返す。
func newToolServerHandler(t *testing.T, handler sdkmcp.ToolHandler) http.Handler {
	t.Helper()
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "test-server", Version: "9.9.9"}, nil)
	server.AddTool(testTool("search_code"), handler)
	return sdkmcp.NewStreamableHTTPHandler(
		func(*http.Request) *sdkmcp.Server { return server },
		&sdkmcp.StreamableHTTPOptions{Stateless: true},
	)
}

// toolCall は POST の本文から取り出した tools/call の情報。
type toolCall struct {
	// id は JSON-RPC の id。応答を組み立てるのに使う。
	id json.RawMessage
	// body はリクエスト本文（SDK のサーバへ渡し直すときに使う）。
	body []byte
}

// delegate は本文を戻して SDK のサーバへそのまま処理させる。
func (c toolCall) delegate(w http.ResponseWriter, r *http.Request, handler http.Handler) {
	r.Body = io.NopCloser(bytes.NewReader(c.body))
	handler.ServeHTTP(w, r)
}

// overrideToolCalls は tools/call の応答だけを差し替えるハンドラを返す。
//
// initialize / tools/list などは SDK のサーバに任せる。tools/call を自前で書くことで、
// SSE 経路（Content-Type: text/event-stream）や、応答しない経路を決定的に再現できる。
func overrideToolCalls(handler http.Handler, override func(w http.ResponseWriter, r *http.Request, call toolCall)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil {
			handler.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var message struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		if json.Unmarshal(body, &message) != nil || message.Method != "tools/call" {
			r.Body = io.NopCloser(bytes.NewReader(body))
			handler.ServeHTTP(w, r)
			return
		}
		override(w, r, toolCall{id: message.ID, body: body})
	})
}

// toolCallResponse は tools/call の結果 1 件を JSON-RPC の応答にする。
//
// id はクライアントが送った JSON をそのまま埋め込む（パース済みなので妥当な JSON）。
func toolCallResponse(id json.RawMessage, text string) []byte {
	// json.Marshal(string) は失敗しない。
	encoded, _ := json.Marshal(text)
	return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":%s}]}}`, id, encoded))
}

// writeJSONToolResult は tools/call の結果を application/json で返す。
func writeJSONToolResult(w http.ResponseWriter, id json.RawMessage, text string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(toolCallResponse(id, text))
}

// writeSSEToolResult は tools/call の結果を text/event-stream の data 1 件で返して閉じる。
//
// SDK のサーバに任せると JSON で返ることがあるため、SSE 経路は自前で書く。
func writeSSEToolResult(w http.ResponseWriter, id json.RawMessage, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", toolCallResponse(id, text))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

// writeTruncatedJSON は Content-Length を実際より大きく書いて本文を途中で切る。
//
// P2 で入れる本文上限（trackedBody が読み取り中にエラーを返す経路）を、上限が無くても
// 再現するために使う。
func writeTruncatedJSON(w http.ResponseWriter, id json.RawMessage, text string) {
	body := toolCallResponse(id, text)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)+512))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// writeJSONRPCError は code 付きの JSON-RPC エラー応答を返す。
func writeJSONRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	quoted, err := json.Marshal(message)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%s}}`, id, code, quoted)
}

// countHTTPMethods は HTTP のメソッド（DELETE / GET など）を数えるラッパを返す。
//
// countMethods は JSON-RPC の method を数えるため、セッション終了の DELETE は
// こちらで数える（キーは "http:DELETE" の形になる）。
func countHTTPMethods(handler http.Handler, counter *methodCounter) http.Handler {
	if counter == nil {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counter.count("http:" + r.Method)
		handler.ServeHTTP(w, r)
	})
}

// newOversizeJSONTestServer は tools/call で size バイトのテキストを application/json で返す。
func newOversizeJSONTestServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(overrideToolCalls(newToolServerHandler(t, noopToolHandler),
		func(w http.ResponseWriter, _ *http.Request, call toolCall) {
			writeJSONToolResult(w, call.id, strings.Repeat("x", size))
		}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newOversizeSSETestServer は tools/call で size バイトのテキストを SSE の 1 イベントで返す。
func newOversizeSSETestServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(overrideToolCalls(newToolServerHandler(t, noopToolHandler),
		func(w http.ResponseWriter, _ *http.Request, call toolCall) {
			writeSSEToolResult(w, call.id, strings.Repeat("x", size))
		}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// overrideJSONRPCMethod は指定した JSON-RPC メソッドの応答だけを差し替えるハンドラを返す。
//
// initialize / tools/list など、tools/call 以外の応答を決定的に再現するために使う。
// それ以外のメソッドは SDK のサーバへそのまま渡す。
func overrideJSONRPCMethod(handler http.Handler, method string, override func(w http.ResponseWriter, id json.RawMessage)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil {
			handler.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var message struct {
			Method string          `json:"method"`
			ID     json.RawMessage `json:"id"`
		}
		if json.Unmarshal(body, &message) != nil || message.Method != method {
			r.Body = io.NopCloser(bytes.NewReader(body))
			handler.ServeHTTP(w, r)
			return
		}
		override(w, message.ID)
	})
}

// newOversizeConnectTestServer は接続ハンドシェイクの応答を size バイトの文字列で膨らませる。
//
// SDK v1.9.1 のクライアントは最新のプロトコルでは server/discover を送り、失敗すると
// initialize へフォールバックするため、両方を膨らませる。応答はどちらも有効な形にして、
// 上限が効かないときは接続が成功してテストが落ちるようにする。
func newOversizeConnectTestServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	payload := strings.Repeat("x", size)
	handler := newToolServerHandler(t, noopToolHandler)
	handler = overrideJSONRPCMethod(handler, "server/discover", func(w http.ResponseWriter, id json.RawMessage) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"supportedVersions":["2025-11-25"],"instructions":%q}}`, id, payload)
	})
	handler = overrideJSONRPCMethod(handler, "initialize", func(w http.ResponseWriter, id json.RawMessage) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w,
			`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":%q,"version":"1"}}}`,
			id, payload)
	})
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newOversizeToolsListTestServer は tools/list の応答を size バイトの説明で膨らませる。
func newOversizeToolsListTestServer(t *testing.T, size int) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(overrideJSONRPCMethod(newToolServerHandler(t, noopToolHandler), "tools/list",
		func(w http.ResponseWriter, id json.RawMessage) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"search_code","description":%q,"inputSchema":{"type":"object"}}]}}`,
				id, strings.Repeat("x", size))
		}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newUnresponsiveToolServer は initialize には応答し、tools/call には応答しないサーバを立てる。
//
// tools/call のリクエストが取り消されたら cancelled へ 1 件送る。
func newUnresponsiveToolServer(t *testing.T, cancelled chan<- struct{}) *httptest.Server {
	t.Helper()
	httpServer := httptest.NewServer(overrideToolCalls(newToolServerHandler(t, noopToolHandler),
		func(_ http.ResponseWriter, r *http.Request, _ toolCall) {
			<-r.Context().Done()
			select {
			case cancelled <- struct{}{}:
			default:
			}
		}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// newStatefulSlowTestServer はセッション ID を発行し、tools/call を応答せずに待つサーバを立てる。
//
// DELETE には応答しない（SDK の Close が closeDeleteTimeout（5 秒）まで待つことを再現する）。
// counter が非 nil なら JSON-RPC の method と HTTP のメソッドを数える。
func newStatefulSlowTestServer(t *testing.T, counter *methodCounter) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "slow-server", Version: "1.0.0"}, nil)
	server.AddTool(testTool("search_code"),
		func(ctx context.Context, _ *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "遅い結果"}}}, nil
			}
		})
	handler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server { return server }, nil)
	// DELETE はクライアントの closeDeleteTimeout（5秒）まで応答を止める。
	// テスト終了時は unblockDelete を閉じてハンドラを解放し、SDK の
	// serveStatefulDELETE がサーバセッションを閉じられるようにする（goleak 対策）。
	unblockDelete := make(chan struct{})
	blocking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			// クライアントは closeDeleteTimeout（5秒）で切断するが、
			// ここではテスト終了時の解放まで待ち、SDK ハンドラへ通して
			// サーバセッションを閉じさせる（goleak 対策）。
			<-unblockDelete
			handler.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	httpServer := httptest.NewServer(countHTTPMethods(countMethods(blocking, counter), counter))
	// DELETE ハンドラは応答しないため、テスト終了時は接続を強制的に断って
	// サーバ側セッションの読み取り goroutine を収束させる（goleak 対策）。
	t.Cleanup(func() {
		httpServer.CloseClientConnections()
		httpServer.Close()
	})
	// 呼び出しが取り消されなくてもサーバを閉じられるようにする（後勝ちで先に実行）。
	t.Cleanup(func() { close(release) })
	var unblockOnce sync.Once
	t.Cleanup(func() { unblockOnce.Do(func() { close(unblockDelete) }) })
	return httpServer
}

// newSSEReconnectTestServer は tools/call を SSE で受け、event ID だけを書いて待つサーバを立てる。
//
// abort 相当の取り消しの後で SDK が per-call の SSE を再開すると、Last-Event-ID 付きの
// リクエスト（SDK は GET を使う）が届く。calls は tools/call の POST 数、reconnects は
// Last-Event-ID 付きのリクエスト数。
func newSSEReconnectTestServer(t *testing.T, calls, reconnects *atomic.Int32) *httptest.Server {
	t.Helper()
	handler := overrideToolCalls(newToolServerHandler(t, noopToolHandler),
		func(w http.ResponseWriter, r *http.Request, _ toolCall) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			// 応答本文は書かず、再開点になる event ID だけを書く（SEP-1699 の priming event）。
			_, _ = io.WriteString(w, "id: 1\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			<-r.Context().Done()
		})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Last-Event-ID") != "" {
			reconnects.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(httpServer.Close)
	return httpServer
}

// recordAuthorization は Authorization ヘッダの値を記録するラッパを返す。
func recordAuthorization(handler http.Handler, got *atomic.Value) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if value := r.Header.Get("Authorization"); value != "" {
			got.Store(value)
		}
		handler.ServeHTTP(w, r)
	})
}

// testConfig は home を保存先にした設定を、指定の MCP サーバで組み立てる。
func testConfig(t *testing.T, servers map[string]config.MCPServerConfig) *config.Config {
	t.Helper()
	home := t.TempDir()
	cfg := config.Defaults(home)
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
	cfg.MCP.Servers = servers
	// テストが固まらないように、接続のタイムアウトを短くする。
	cfg.MCP.TimeoutMS = 10000
	// Refresh は config.json を読み直すため、保存先をこのテストの home に向ける。
	t.Setenv(config.EnvHome, home)
	return &cfg
}

// writeConfigFile は設定を config.json へ書く（「接続して更新」の再読み込み用）。
func writeConfigFile(t *testing.T, cfg *config.Config) {
	t.Helper()
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("設定の JSON 変換に失敗しました: %v", err)
	}
	writeRawConfigFile(t, cfg, string(data))
}

// writeRawConfigFile は生の JSON を config.json へ書く。
func writeRawConfigFile(t *testing.T, cfg *config.Config, body string) {
	t.Helper()
	if err := os.WriteFile(cfg.ConfigPath, []byte(body), 0o600); err != nil {
		t.Fatalf("config.json の書き込みに失敗しました: %v", err)
	}
}

// testLogger はログをバッファへ集めるロガーと、そのバッファを返す。
func testLogger(t *testing.T) (*slog.Logger, *safeBuffer) {
	t.Helper()
	buffer := &safeBuffer{}
	return slog.New(slog.NewTextHandler(buffer, &slog.HandlerOptions{Level: slog.LevelDebug})), buffer
}

// safeBuffer はテスト内で複数の goroutine から書かれても壊れないログの受け皿。
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write はバッファへ追記する。
func (b *safeBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(data)
}

// String は溜まったログを返す。
func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// discardLogger は何も残さないロガーを返す。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
