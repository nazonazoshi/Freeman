package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"freeman/internal/proc"
)

// クライアントの名乗り。
const (
	clientName    = "freeman"
	clientVersion = "0.1"
)

// commandTerminateDuration は stdio サーバの正常終了を待つ猶予（D-MCP-8）。
//
// SDK の既定は 5 秒で、終了処理と Refresh の切断のたびに親ターンがその分だけ余分に
// 止まる。異常系の破棄（Discard）は abort() で先にプロセスグループを止めるため、この
// 猶予は使わない。正常終了の猶予が 1 秒に短くなる点は受け入れる（サーバは stdin の EOF で
// 終了する実装が一般的）。
const commandTerminateDuration = time.Second

// connection は接続済みの MCP セッション。SDK の型はこのファイルに閉じ込める。
type connection struct {
	session *mcp.ClientSession
	// client は接続を作ったクライアント。roots を差し替えるために保持する。
	client *mcp.Client
	// command は stdio の子プロセス。http では nil。
	command *exec.Cmd
	// release は通信資源の後始末（http のみ非 nil）。
	release func()
	// abortTransport は異常系の打ち切り（http のみ非 nil）。release と違い、以降の
	// 新しい送信を tripper で拒否する。abort()（= Discard の経路）だけが使う。
	abortTransport func()
}

// setRoot はクライアントの roots を作業ディレクトリ 1 件にする。
//
// MCP の roots はサーバがファイルを書ける場所を決める（chrome-devtools-mcp の
// screenshot の保存先など）。クライアントが roots を申告しないと、サーバは既定の
// 一時ディレクトリだけを許可する。cwd が空なら何もしない（サーバの既定に任せる）。
func (c *connection) setRoot(cwd string) {
	if c == nil || c.client == nil || cwd == "" {
		return
	}
	//nolint:staticcheck // SA1019: MCP Roots は SEP-2577 で非推奨。移行課題として保持（期限: 2027-06-30 まで、代替はツール引数化 or 設定化）
	c.client.AddRoots(&mcp.Root{URI: fileURL(cwd), Name: filepath.Base(cwd)})
}

// fileURL は絶対パスを file:// の URL にする。
//
// URL は path をスラッシュ区切りのまま percent-encode する。空白や日本語を含む
// ディレクトリでもサーバ側で復元できる。Windows のドライブパス（C:\...）は
// file:///C:/... になる。
func fileURL(path string) string {
	slashed := filepath.ToSlash(path)
	escaped := (&url.URL{Path: slashed}).EscapedPath()
	if strings.HasPrefix(escaped, "/") {
		return "file://" + escaped
	}
	return "file:///" + escaped
}

// Close はセッションを閉じ、通信資源を後始末する。
//
// stdio は SDK が直接の子を終了させたあと、プロセスグループ（Windows はツリー）ごと
// 停止して孫プロセスを残さない（R-MCP-6）。http は送信中のリクエストを取り消す。
func (c *connection) Close() error {
	if c == nil {
		return nil
	}
	var errs []error
	if c.session != nil {
		if err := c.session.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if err := killProcessGroup(c.command); err != nil {
		errs = append(errs, err)
	}
	if c.release != nil {
		c.release()
	}
	return errors.Join(errs...)
}

// abort は通信だけを壊す（トランスポートの停止）。セッションの終了処理は呼ばない。
//
// stdio は子プロセスのプロセスグループ（Windows はツリー）を停止し、http は送信中のリクエストを取り消して
// アイドル接続を閉じる。Discard（異常系）だけが使い、通常の Close では使わない。
// 先に壊すと stdio の子プロセスを無条件に SIGKILL して正常終了の猶予（TerminateDuration）を
// 奪うためである（D-MCP-15）。
func (c *connection) abort() {
	if c == nil {
		return
	}
	// 既に終了していれば成功として扱われる。残りの失敗（権限エラー等）は無視する。
	_ = killProcessGroup(c.command)
	if c.abortTransport != nil {
		c.abortTransport()
	}
}

// killProcessGroup は stdio の子プロセスのプロセスグループ（Windows はツリー）を止める。
//
// SDK は直接の子にしか SIGTERM / SIGKILL を送らないため、SetProcessGroup で分けた
// プロセスグループごと止める（§12.3.2 / R-MCP-6）。既に終了していれば成功として扱う。
func killProcessGroup(command *exec.Cmd) error {
	if command == nil || command.Process == nil {
		return nil
	}
	if err := proc.KillTree(command); err != nil {
		return fmt.Errorf("MCP サーバのプロセスグループを停止できませんでした: %w", err)
	}
	return nil
}

// callTool は tools/call を実行する（§12.13）。
//
// ctx のキャンセルは SDK が notifications/cancelled としてサーバへ伝える（§12.7）。
func (c *connection) callTool(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	if c == nil || c.session == nil {
		return nil, errors.New("MCP セッションがありません")
	}
	return c.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
}

// protocolVersion は initialize で合意した MCP の版を返す。
func (c *connection) protocolVersion() string {
	if c.session == nil {
		return ""
	}
	result := c.session.InitializeResult()
	if result == nil {
		return ""
	}
	return result.ProtocolVersion
}

// serverInfo は initialize で返ったサーバ名と版を返す。
func (c *connection) serverInfo() cacheServerInfo {
	if c.session == nil {
		return cacheServerInfo{}
	}
	result := c.session.InitializeResult()
	if result == nil || result.ServerInfo == nil {
		return cacheServerInfo{}
	}
	return cacheServerInfo{Name: result.ServerInfo.Name, Version: result.ServerInfo.Version}
}

// dial はサーバへ接続して initialize まで済ませる（§12.7）。
//
// クライアント機能はツールだけを使うため、capability は空で申告する
// （sampling / roots / elicitation は出さない）。
// 接続のタイムアウトは mcp.timeout_ms、受信上限は mcp.max_message_bytes（st で受け取る）。
// 失敗してもプロセスは落とさず、呼び出し側が状態を unavailable にして次の機会に再試行する
// （R-MCP-3 / R-MCP-13）。
func (m *Manager) dial(ctx context.Context, server Server, st settings) (*connection, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: clientVersion}, &mcp.ClientOptions{
		// roots だけを申告する（sampling / elicitation は出さない）。
		Capabilities: &mcp.ClientCapabilities{
			// roots はサーバがファイルを書ける場所の申告に使う（fileURL を参照）。
			//nolint:staticcheck // SA1019: MCP Roots は SEP-2577 で非推奨。移行課題として保持（期限: 2027-06-30 まで、代替はツール引数化 or 設定化）
			RootsV2: &mcp.RootCapabilities{},
		},
		Logger: m.logger,
	})
	connectCtx, cancel := context.WithTimeout(ctx, st.timeout)
	defer cancel()

	switch server.Transport {
	case "stdio":
		command := m.command(server)
		session, err := client.Connect(connectCtx, &commandTransport{
			command: command,
			// 受信フレームの上限（R-MCP-14）。0 なら SDK の既定（16MiB）になる。
			maxLineLength: st.maxMessageBytes,
			// 正常終了の猶予（D-MCP-8）。既定の 5 秒では終了処理が余分に待つ。
			terminateDuration: commandTerminateDuration,
		}, nil)
		if err != nil {
			// 起動しかけた子プロセスを残さない（プロセスグループごと止める）。
			if killErr := killProcessGroup(command); killErr != nil {
				m.logger.Warn("MCP サーバのプロセスグループを停止できませんでした",
					"server", server.Name, "error", killErr)
			}
			proc.Release(command)
			return nil, connectError(err)
		}
		return &connection{
			session: session,
			client:  client,
			command: command,
			release: func() { proc.Release(command) },
		}, nil
	case "http":
		httpClient, tripper := m.httpClient(server, st)
		session, err := client.Connect(connectCtx,
			&mcp.StreamableClientTransport{
				Endpoint:     server.URL,
				HTTPClient:   httpClient,
				MaxEventSize: st.maxMessageBytes,
				// Freeman はサーバ起点のメッセージを解釈しないため、単独 SSE は張らない
				// （D-MCP-10）。無効にしても event ID を持つ per-call SSE は SDK が再開する。
				DisableStandaloneSSE: st.disableStandaloneSSE,
			}, nil)
		if err != nil {
			// SDK v1.9.1 は initialize に失敗したとき HTTP の接続を閉じないため、
			// 送信中のリクエストを取り消して TCP 接続を解放する（上流修正待ちの軽減策）。
			tripper.closeInFlight()
			httpClient.CloseIdleConnections()
			return nil, connectError(err)
		}
		release := func() {
			tripper.closeInFlight()
			httpClient.CloseIdleConnections()
		}
		return &connection{session: session, client: client, release: release, abortTransport: func() {
			// 以降の新しい送信（SSE の再接続など）を拒否する（P3 手順 4）。
			// session.Close が送る DELETE は tripper が通す（D-MCP-15）。
			tripper.abort()
			httpClient.CloseIdleConnections()
		}}, nil
	default:
		return nil, fmt.Errorf("MCP サーバの transport が未対応です: %s: %s", server.Name, server.Transport)
	}
}

// connectError は接続失敗の理由を利用者向けの文言に包む。
func connectError(err error) error {
	return fmt.Errorf("MCP サーバに接続できませんでした: %w", err)
}

// command は stdio の実行コマンドを組み立てる。
func (m *Manager) command(server Server) *exec.Cmd {
	command := exec.Command(server.Command, server.Args...)
	command.Env = childEnv(m.expandValues(server.Name, server.Env))
	// cwd が空なら Freeman の起動 cwd で動く（D-MCP-4）。セッションの cwd には追従しない。
	command.Dir = server.Cwd
	// Windows の .bat / .cmd（npx など）は cmd.exe 経由でしか起動できない。
	proc.WrapBatch(command)
	// 子プロセスはプロセスグループ（Windows はツリー）ごと止められるようにする（§12.7）。
	proc.SetProcessGroup(command)
	if server.DebugLog {
		// debug_log のときだけ stderr を debug ログへ流す。値は加工しないが、
		// env / headers の値は Freeman が書かないため秘密情報は混ざらない。
		command.Stderr = &debugWriter{logger: m.logger, server: server.Name}
	}
	return command
}

// httpClient は headers を足す HTTP クライアントと、送信中のリクエストの追跡を返す。
//
// 応答ヘッダの期限（R-MCP-16）は max(call_timeout_ms, timeout_ms) にする。JSON モードでは
// 応答ヘッダはツールの完了後に返るため、timeout_ms（initialize 用の短い値）にすると
// 正当な長い呼び出しが "timeout awaiting response headers" で落ちる。この期限が先に発火する
// のは期限の無いリクエスト（単独 SSE）だけで、tools/call と initialize は ctx の期限が先に
// 来るため二重の保険に留まる（§8）。アイドル接続と TLS の期限は Go の既定のままにする
// （st.timeout にすると既存の防御が緩むだけで意味がない）。
func (m *Manager) httpClient(server Server, st settings) (*http.Client, *headerRoundTripper) {
	headers := m.expandValues(server.Name, server.Headers)
	base := baseTransport()
	// baseTransport は http.RoundTripper を返すため、型アサートは ok 付きで受ける。
	transport, ok := base.(*http.Transport)
	if !ok {
		// *http.Transport でない実装（テストの差し替えなど）では期限だけ諦める。
		tripper := newHeaderRoundTripper(base, headers, st.maxMessageBytes)
		return &http.Client{Transport: tripper}, tripper
	}
	transport.ResponseHeaderTimeout = max(server.CallTimeout, st.timeout)
	tripper := newHeaderRoundTripper(transport, headers, st.maxMessageBytes)
	return &http.Client{Transport: tripper}, tripper
}

// baseTransport はプロキシ環境変数を尊重する既定のトランスポートの複製を返す。
func baseTransport() http.RoundTripper {
	if transport, ok := http.DefaultTransport.(*http.Transport); ok {
		return transport.Clone()
	}
	return http.DefaultTransport
}

// headerRoundTripper は http のリクエストへ設定の headers を足し、送信中のリクエストを追跡する。
//
// 追跡は SDK v1.9.1 の失敗経路の軽減策である。SDK は initialize に失敗しても HTTP の接続を
// 閉じないため（実測: 失敗を 3 回繰り返すと応答待ちの接続が残る）、Freeman 側でリクエストを
// 取り消して TCP 接続を解放できるようにする。上流で修正されたら不要になる。
//
// これに加えて、application/json の応答本文のサイズを数え、maxBodyBytes を超えたら
// 読み取りをエラーにする（R-MCP-14）。SDK の handleJSON は io.ReadAll で無制限に読むため、
// ここで上限を掛けないと応答の大きさがそのままメモリになる。
//
// abort() の後は新しい送信を拒否する（closed）。SDK の handleSSE は接続が切れると
// Last-Event-ID 付きの GET で再開するため（P1 の実測）、拒否しないと破棄したはずの
// 呼び出しがサーバ側で生き残る。session.Close が送る DELETE だけは通す（D-MCP-15）。
//
// 限界: サーバがリクエスト本文を読み切る前に接続が切れた場合、net/http は本文を読み終える
// まで切断の監視を始めないため、サーバ側のハンドラは解放を検知できない。Freeman 側から
// 制御できるのはここまでで、最終的な確認は M11 の受入テストで行う。
type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
	// maxBodyBytes は application/json の応答本文の上限。0 以下なら上限なし。
	// SSE は長寿命ストリームなので本文全体の上限は付けず、SDK のイベント単位上限に任せる。
	maxBodyBytes int

	mu sync.Mutex
	// inFlight は応答を待っている（または本文を読んでいる）リクエスト。
	inFlight map[*trackedRequest]struct{}
	// closed は abort() 済み（＝新しい送信を拒否する）ことを表す。
	// DELETE だけは session.Close の後始末のために通す。
	closed bool
}

// newHeaderRoundTripper は headers を足し、application/json の本文を maxBodyBytes で
// 制限するトランスポートを作る。base が nil なら既定のトランスポートを使う。
func newHeaderRoundTripper(base http.RoundTripper, headers map[string]string, maxBodyBytes int) *headerRoundTripper {
	if base == nil {
		base = baseTransport()
	}
	return &headerRoundTripper{
		base:         base,
		headers:      headers,
		maxBodyBytes: maxBodyBytes,
		inFlight:     map[*trackedRequest]struct{}{},
	}
}

// RoundTrip はヘッダを足してリクエストを送る。abort() 済みなら **すべての新しい送信**を
// `net.ErrClosed` で拒否する（session.Close の DELETE だけは通す）。
func (t *headerRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	// 接続失敗時に確実に取り消せるよう、リクエストごとに cancel を持たせる。
	// SDK が渡す context を親にするため、SDK 側の取り消しはそのまま伝わる。
	ctx, cancel := context.WithCancel(request.Context())
	// リクエストは SDK が作り直すため、ここで複製してから書き換える。
	cloned := request.Clone(ctx)
	for name, value := range t.headers {
		cloned.Header.Set(name, value)
	}
	tracked, ok := t.track(cloned.Method, cancel)
	if !ok {
		cancel()
		return nil, net.ErrClosed
	}
	response, err := t.base.RoundTrip(cloned)
	if err != nil {
		t.untrack(tracked)
		return nil, err
	}
	if response.Body == nil {
		t.untrack(tracked)
		return response, nil
	}
	response.Body = &trackedBody{
		ReadCloser: response.Body,
		tripper:    t,
		request:    tracked,
		record:     callRecordFrom(cloned.Context()),
		limit:      t.jsonBodyLimit(response.Header),
	}
	return response, nil
}

// jsonBodyLimit は応答が application/json のときだけ本文の上限を返す（D-MCP-14）。
func (t *headerRoundTripper) jsonBodyLimit(header http.Header) int {
	if t.maxBodyBytes <= 0 {
		return 0
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return 0
	}
	return t.maxBodyBytes
}

// closeInFlight は送信中のリクエストをすべて取り消す。応答待ちの接続もここで切れる。
func (t *headerRoundTripper) closeInFlight() {
	t.mu.Lock()
	pending := make([]*trackedRequest, 0, len(t.inFlight))
	for tracked := range t.inFlight {
		pending = append(pending, tracked)
	}
	t.inFlight = map[*trackedRequest]struct{}{}
	t.mu.Unlock()
	for _, tracked := range pending {
		tracked.cancel()
	}
}

// abort は以降の新しい送信を拒否し、送信中のリクエストを取り消す。
//
// abort 済みでも DELETE は通す。SDK の streamableClientConn.Close がサーバ側の
// セッションを消すために送るもので、止めるとサーバにセッションが残る。
func (t *headerRoundTripper) abort() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.closeInFlight()
}

// track はリクエストを追跡対象に加える。abort 済みなら加えず false を返す。
// 判定と登録を同じロックで行い、abort と競合しても取りこぼさない。
func (t *headerRoundTripper) track(method string, cancel context.CancelFunc) (*trackedRequest, bool) {
	tracked := &trackedRequest{cancel: cancel}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed && method != http.MethodDelete {
		return nil, false
	}
	t.inFlight[tracked] = struct{}{}
	return tracked, true
}

// untrack はリクエストを追跡対象から外し、取り消す。
func (t *headerRoundTripper) untrack(tracked *trackedRequest) {
	t.mu.Lock()
	delete(t.inFlight, tracked)
	t.mu.Unlock()
	tracked.cancel()
}

// trackedRequest は送信中のリクエスト 1 件。
type trackedRequest struct {
	cancel context.CancelFunc
}

// trackedBody は応答本文を閉じたときにリクエストの追跡を終える。
//
// limit は application/json の本文の上限（0 以下なら上限なし）。超えたら読み取りを
// エラーにし、呼び出し単位の記録に印を付ける（D-MCP-14）。
type trackedBody struct {
	io.ReadCloser
	tripper *headerRoundTripper
	request *trackedRequest
	// record はこの呼び出しの記録。tools/call 以外（initialize など）では nil。
	record *callRecord
	// limit は application/json の本文の上限。0 以下なら上限なし。
	limit int
	// read はこれまでに読んだバイト数。
	read int
}

// Read は本文を読み、上限を超えたらエラーを返す。
func (b *trackedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n == 0 || b.limit <= 0 {
		return n, err
	}
	b.read += n
	if b.read <= b.limit {
		return n, err
	}
	b.record.markBodyTooLarge()
	return n, fmt.Errorf("MCP の応答本文が受信上限（%d バイト）を超えました", b.limit)
}

// Close は本文を閉じてから追跡を終える。
//
// 本文を読み終えてから取り消すため、keep-alive の接続再利用は妨げない。
func (b *trackedBody) Close() error {
	err := b.ReadCloser.Close()
	b.tripper.untrack(b.request)
	return err
}

// callRecord は tools/call 1 回分の受信記録（D-MCP-14）。
//
// HTTP の JSON 応答本文の上限超過は SDK のエラーにサイズとして残らないため、tripper が
// ここに印を付け、アダプタが ERROR: の文面と破棄の理由に上限値を出す。破棄するかどうかは
// エラーだけで決める（記録は根拠にしない）。
//
// 接続はターンごとに複数セッションで共有される（server.max_concurrent_runs）ため、記録は
// 接続ではなく呼び出し単位に持ち、callCtx の context 値で受け渡す（tripper は
// request.Context() から取り出す）。アダプタは呼び出しごとに新しい記録を作るため、
// 読み取り後の消去（consume）は不要。
type callRecord struct {
	// bodyTooLarge は application/json の応答本文が上限を超えたことを表す。
	bodyTooLarge atomic.Bool
}

// callRecordKey は callRecord を context に載せるためのキー。
type callRecordKey struct{}

// callRecordFrom は ctx に載っている記録を返す。無ければ nil を返す。
func callRecordFrom(ctx context.Context) *callRecord {
	record, _ := ctx.Value(callRecordKey{}).(*callRecord)
	return record
}

// markBodyTooLarge は本文が上限を超えたことを記録する。
func (r *callRecord) markBodyTooLarge() {
	if r != nil {
		r.bodyTooLarge.Store(true)
	}
}

// bodyTooLargeExceeded は本文が上限を超えたかを返す。
func (r *callRecord) bodyTooLargeExceeded() bool {
	return r != nil && r.bodyTooLarge.Load()
}

// childEnv は Freeman の環境変数へ設定の env を重ねたものを返す。
// stdio サーバは npx など PATH を必要とするため、環境は置き換えずに追加する。
func childEnv(extra map[string]string) []string {
	env := os.Environ()
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		env = append(env, name+"="+extra[name])
	}
	return env
}

// expandValues は値の "${VAR}" を環境変数で置き換える。
//
// 未設定の変数は空文字にして警告を出すだけで、起動は止めない（§12.12）。
// 展開後の値はログ・エラー・HTML へ出さない（R-MCP-8）。
func (m *Manager) expandValues(server string, values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	expanded := make(map[string]string, len(values))
	for _, key := range slices.Sorted(maps.Keys(values)) {
		expanded[key] = expandVars(values[key], func(name string) {
			m.logger.Warn("MCP の設定値が参照する環境変数が未設定です。空文字として扱います",
				"server", server, "key", key, "env", name)
		})
	}
	return expanded
}

// expandVars は "${VAR}" を環境変数の値へ置き換える。閉じない "${" はそのまま残す。
func expandVars(value string, warn func(name string)) string {
	var builder strings.Builder
	for {
		head, tail, found := strings.Cut(value, "${")
		if !found {
			builder.WriteString(value)
			return builder.String()
		}
		name, rest, found := strings.Cut(tail, "}")
		if !found {
			builder.WriteString(value)
			return builder.String()
		}
		expanded, ok := os.LookupEnv(name)
		if !ok {
			warn(name)
		}
		builder.WriteString(head)
		builder.WriteString(expanded)
		value = rest
	}
}

// debugWriter はサーバの stderr を 1 行ずつ debug ログへ流す。
//
// 大量に stderr を書くサーバでログが埋まらないよう、間隔あたりの行数と 1 行の長さに
// 上限を置く（R-MCP-19）。上限を超えた行は捨て、捨てた件数だけを次の間隔の先頭で
// 1 行にまとめて記録する。並行して書くサーバがあるため、状態は mu の下で更新する。
type debugWriter struct {
	logger *slog.Logger
	server string
	// now は現在時刻。nil なら time.Now。テストで時刻を進めるために差し替える。
	now func() time.Time

	mu sync.Mutex
	// window は現在の間隔の開始時刻。ゼロなら未開始。
	window time.Time
	// lines は現在の間隔で書いた行数。
	lines int
	// dropped は現在の間隔で捨てた行数。
	dropped int
}

// 間引きの上限（R-MCP-19）。
const (
	// debugLogLineInterval は行数を数える間隔。
	debugLogLineInterval = time.Second
	// debugLogMaxLinesPerInterval は 1 間隔あたりに debug ログへ書く行数の上限。
	debugLogMaxLinesPerInterval = 100
	// debugLogMaxLineBytes は 1 行に残す長さの上限。
	debugLogMaxLineBytes = 4 << 10
)

// clock は現在時刻を返す。now が未設定なら time.Now を使う。
func (w *debugWriter) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// Write は受け取った行を debug ログへ書く。常に全量を書き込んだ扱いで返す。
func (w *debugWriter) Write(data []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(data), "\n"), "\n") {
		if line != "" {
			w.writeLine(line)
		}
	}
	return len(data), nil
}

// writeLine は 1 行を間引きながら debug ログへ書く。
//
// 間隔が変わる最初の行で、前の間隔で捨てた件数を 1 行だけ記録する。サーバが
// 書き込みを止めると記録する契機が無くなるが、それは間引きが終わったことを意味する。
func (w *debugWriter) writeLine(line string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.clock()
	if w.window.IsZero() || now.Sub(w.window) >= debugLogLineInterval {
		if w.dropped > 0 {
			w.logger.Debug("mcp stderr dropped", "server", w.server, "lines", w.dropped,
				"interval_ms", debugLogLineInterval.Milliseconds())
		}
		w.window = now
		w.lines = 0
		w.dropped = 0
	}
	if w.lines >= debugLogMaxLinesPerInterval {
		w.dropped++
		return
	}
	w.lines++
	w.logger.Debug("mcp stderr", "server", w.server, "line", truncateDebugLine(line))
}

// truncateDebugLine は 1 行の長さを上限までにし、切ったことを末尾に示す。
//
// 行はサーバが書いた任意のテキストなので、UTF-8 の境界に丸めて切る。
func truncateDebugLine(line string) string {
	if len(line) <= debugLogMaxLineBytes {
		return line
	}
	// 注記を含めて上限に収める。注記の数字は cut に依存するため、収まるまで詰める。
	cut := debugLogMaxLineBytes
	for {
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		if cut+len(fmt.Sprintf("... [truncated at %d bytes]", cut)) <= debugLogMaxLineBytes {
			break
		}
		cut--
	}
	return line[:cut] + fmt.Sprintf("... [truncated at %d bytes]", cut)
}

// commandTransport は proc.Start で子プロセスを起動する stdio 用 Transport。
//
// SDK の CommandTransport は内部で cmd.Start を直接呼ぶため、Windows で
// proc.Start の「CREATE_SUSPENDED で起動 → ジョブ登録 → 再開」を差し込めない。
// プロセス起動と終了待機だけを自前で行い、JSON-RPC のフレーミングと Connection は
// SDK の IOTransport へ委譲する。
type commandTransport struct {
	command           *exec.Cmd
	terminateDuration time.Duration
	maxLineLength     int
}

func (t *commandTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	stdout, err := t.command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := t.command.StdinPipe()
	if err != nil {
		_ = stdout.Close()
		return nil, err
	}
	if err := proc.Start(t.command); err != nil {
		_ = stdout.Close()
		_ = stdin.Close()
		return nil, err
	}
	td := t.terminateDuration
	if td <= 0 {
		td = 5 * time.Second
	}
	return (&mcp.IOTransport{
		// stdout の Close は stdin 側の Close でプロセス終了させるため NopCloser にする（SDK の CommandTransport と同じ）。
		Reader:        io.NopCloser(stdout),
		Writer:        &commandStdinCloser{cmd: t.command, stdin: stdin, terminateDuration: td},
		MaxLineLength: t.maxLineLength,
	}).Connect(ctx)
}

// commandStdinCloser は stdin の Write と、SDK の pipeRWC.Close 相当の終了手順を担う。
type commandStdinCloser struct {
	cmd               *exec.Cmd
	stdin             io.WriteCloser
	terminateDuration time.Duration
}

func (w *commandStdinCloser) Write(p []byte) (int, error) {
	return w.stdin.Write(p)
}

func (w *commandStdinCloser) Close() error {
	if err := w.stdin.Close(); err != nil {
		return fmt.Errorf("closing stdin: %w", err)
	}
	resChan := make(chan error, 1)
	go func() {
		resChan <- w.cmd.Wait()
	}()
	wait := func() (error, bool) {
		select {
		case err := <-resChan:
			return err, true
		case <-time.After(w.terminateDuration):
			return nil, false
		}
	}
	if err, ok := wait(); ok {
		return err
	}
	if err := w.cmd.Process.Signal(syscall.SIGTERM); err == nil {
		if err, ok := wait(); ok {
			return err
		}
	}
	if err := proc.KillTree(w.cmd); err != nil {
		_ = w.cmd.Process.Kill()
	}
	if err, ok := wait(); ok {
		return err
	}
	return errors.New("unresponsive subprocess")
}
