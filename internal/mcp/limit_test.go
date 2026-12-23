package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	sdkjsonrpc "github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"freeman/internal/config"
	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// このファイルは P1（計測と再現テスト）〜P5（予算・ログの間引き）の記録である。
//
// P1 で固定した「現状の挙動」のうち、P2〜P5 で変わったものは新しい挙動に更新している
// （各テストのコメントに反転したフェーズを書く）。
// 計測値は docs/old/MCP実行改善計画書.md §7 に転記する。

// limitOversizeBytes は受信上限（16MiB）を確実に超える応答のサイズ。
const limitOversizeBytes = 32 << 20

// TestLimitOversizeResponseStdio は stdio のフレーム超過を固定する（R-MCP-14 / D-MCP-7）。
//
// 32MiB の応答は受信フレームの上限（既定 16MiB）で切られ、SDK がストリームを終了して
// mcp.ErrConnectionClosed になる。呼び出しは ERROR: の結果になり、壊れた接続は破棄して
// サーバを unavailable にする（D-MCP-7 の 3 行目）。ターンは継続し、次の呼び出しは
// 新しい接続で再試行する。
func TestLimitOversizeResponseStdio(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:         "1",
				helperOversizeEnv: strconv.Itoa(limitOversizeBytes),
			},
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, manager := newAdapterKillingProcessGroup(t, cfg)

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
		t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
	}
	if want := strconv.Itoa(config.DefaultMCPMaxMessageBytes); !strings.Contains(outcome.Text, want) {
		t.Errorf("ERROR: の文面に上限値 %s がありません: %s", want, outcome.Text)
	}
	t.Logf("32MiB 応答（stdio）: %s", shorten(outcome.Text, 160))

	// 壊れた接続は破棄され、サーバは unavailable になる。
	if _, ok := manager.session("helper"); ok {
		t.Fatal("壊れた接続が保持されています")
	}
	status := manager.Statuses()[0]
	if status.State != StateUnavailable {
		t.Fatalf("状態 = %s, want %s", status.State, StateUnavailable)
	}
	if status.LastError == "" {
		t.Error("LastError が空です（破棄の理由が残っていません）")
	}

	// 2 回目の呼び出しは新しい接続で同じ失敗になる（ターンは継続する）。
	if _, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{}); err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
	if _, ok := manager.session("helper"); ok {
		t.Fatal("2 回目の接続が保持されています")
	}
}

// TestLimitOversizeResponseHTTPSSE は HTTP SSE のイベント超過を固定する（R-MCP-14 / D-MCP-7）。
//
// 32MiB のイベントは受信上限（既定 16MiB）で切られ、当該呼び出しだけが失敗する
// （接続自体は壊れない）。エラーは ErrConnectionClosed でも *jsonrpc.Error でもないため、
// D-MCP-7 の表では「上記以外」＝破棄になる。ターンは ERROR: で継続し、次の呼び出しは
// 新しい接続で再試行する。
func TestLimitOversizeResponseHTTPSSE(t *testing.T) {
	server := newOversizeSSETestServer(t, limitOversizeBytes)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, manager := newAdapter(t, cfg)

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
		t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
	}
	t.Logf("32MiB 応答（HTTP SSE）: %s", shorten(outcome.Text, 160))

	// エラーは接続断ではない（当該呼び出しの失敗）が、表の 4 行目で破棄になる。
	if _, ok := manager.session("docs"); ok {
		t.Fatal("接続が保持されています（上記以外は破棄する）")
	}
	if status := manager.Statuses()[0]; status.State != StateUnavailable {
		t.Fatalf("状態 = %s, want %s", status.State, StateUnavailable)
	}

	// 2 回目の呼び出しは新しい接続で同じ失敗になる（ターンは継続する）。
	if _, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{}); err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
}

// TestLimitOversizeResponseHTTPJSON は HTTP の JSON 応答本文の上限を固定する（R-MCP-14 / D-MCP-14）。
//
// SDK の handleJSON は io.ReadAll で無制限に読むため、上限は tripper の trackedBody で掛ける。
// 超過は当該呼び出しの ERROR: になり、ターンは継続する。交渉したプロトコル版にかかわらず
// 接続は破棄して unavailable にする（D-MCP-7 / R-MCP-14）。
func TestLimitOversizeResponseHTTPJSON(t *testing.T) {
	server := newOversizeJSONTestServer(t, limitOversizeBytes)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, manager := newAdapter(t, cfg)

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
		t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
	}
	if want := strconv.Itoa(config.DefaultMCPMaxMessageBytes); !strings.Contains(outcome.Text, want) {
		t.Errorf("ERROR: の文面に上限値 %s がありません: %s", want, outcome.Text)
	}
	t.Logf("32MiB 応答（HTTP JSON）: %s", shorten(outcome.Text, 160))

	if _, ok := manager.session("docs"); ok {
		t.Fatal("接続が保持されています（本文超過は破棄する）")
	}
	if status := manager.Statuses()[0]; status.State != StateUnavailable {
		t.Fatalf("状態 = %s, want %s", status.State, StateUnavailable)
	}

	// 2 回目の呼び出しは新しい接続で同じ失敗になる（ターンは継続する）。
	if _, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{}); err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
}

// TestLimitResponseWithinLimit は上限内の応答が従来どおり動くことを固定する（R-MCP-14）。
func TestLimitResponseWithinLimit(t *testing.T) {
	const (
		limit = config.MinMCPMaxMessageBytes
		size  = 32 << 10
	)
	t.Run("stdio", func(t *testing.T) {
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"helper": {
				Transport: "stdio",
				Command:   os.Args[0],
				Env: map[string]string{
					helperEnv:         "1",
					helperOversizeEnv: strconv.Itoa(size),
				},
			},
		})
		cfg.MCP.MaxMessageBytes = limit
		writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
		item, _ := newAdapter(t, cfg)

		outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if outcome.Failed {
			t.Fatalf("Outcome = %+v, want 成功（上限内）", outcome)
		}
		if len(outcome.Text) != size {
			t.Fatalf("Text の長さ = %d, want %d", len(outcome.Text), size)
		}
	})

	t.Run("http json", func(t *testing.T) {
		server := newOversizeJSONTestServer(t, size)
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: server.URL},
		})
		cfg.MCP.MaxMessageBytes = limit
		writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
		item, manager := newAdapter(t, cfg)

		outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if outcome.Failed {
			t.Fatalf("Outcome = %+v, want 成功（上限内）", outcome)
		}
		if len(outcome.Text) != size {
			t.Fatalf("Text の長さ = %d, want %d", len(outcome.Text), size)
		}
		if _, ok := manager.session("docs"); !ok {
			t.Fatal("上限内の応答で接続が破棄されました")
		}
	})

	t.Run("http sse", func(t *testing.T) {
		server := newOversizeSSETestServer(t, size)
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: server.URL},
		})
		cfg.MCP.MaxMessageBytes = limit
		writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
		item, manager := newAdapter(t, cfg)

		outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if outcome.Failed {
			t.Fatalf("Outcome = %+v, want 成功（上限内）", outcome)
		}
		if len(outcome.Text) != size {
			t.Fatalf("Text の長さ = %d, want %d", len(outcome.Text), size)
		}
		if _, ok := manager.session("docs"); !ok {
			t.Fatal("上限内の応答で接続が破棄されました")
		}
	})
}

// TestLimitConnectOversizeMarksUnavailable は接続ハンドシェイクの応答が上限を超えたとき、
// そのサーバが unavailable になり、ターンは ERROR: で続くことを固定する（B11）。
func TestLimitConnectOversizeMarksUnavailable(t *testing.T) {
	server := newOversizeConnectTestServer(t, 128<<10)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	cfg.MCP.MaxMessageBytes = config.MinMCPMaxMessageBytes
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	item, manager := newAdapter(t, cfg)

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed {
		t.Fatalf("Outcome = %+v, want ERROR:（ターンは継続）", outcome)
	}
	statuses := manager.Statuses()
	if len(statuses) != 1 || statuses[0].State != StateUnavailable {
		t.Fatalf("Statuses = %+v, want unavailable", statuses)
	}
	if statuses[0].LastError == "" {
		t.Error("LastError が空です")
	}
}

// TestLimitToolsListOversizeKeepsCache は tools/list の応答が上限を超えたとき、
// 更新結果に理由が残り、キャッシュが変わらないことを固定する（B11）。
func TestLimitToolsListOversizeKeepsCache(t *testing.T) {
	server := newOversizeToolsListTestServer(t, 128<<10)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	cfg.MCP.MaxMessageBytes = config.MinMCPMaxMessageBytes
	writeConfigFile(t, cfg)
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})

	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	result, ok := manager.LastRefresh()
	if !ok || !result.Failed() {
		t.Fatalf("LastRefresh = %+v, want 失敗の記録", result)
	}
	if result.Servers[0].Err == "" {
		t.Error("更新結果に理由が残っていません")
	}
	if got := definitionNames(manager); len(got) != 1 || got[0] != "mcp__docs__search_code" {
		t.Errorf("ツール定義 = %v, want キャッシュのまま", got)
	}
}

// TestFlattenResultTruncatesAtLimit は連結後のテキストの打ち切りを固定する（D-MCP-12）。
//
// 打ち切りはルーン境界に丸め、ERROR: にはせず末尾に注記を付ける。
func TestFlattenResultTruncatesAtLimit(t *testing.T) {
	// "あ" は 3 バイト。7 バイトで切ると 3 文字目の途中になるため、6 バイトまで戻る。
	text := strings.Repeat("あ", 4)
	outcome := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: text}},
	}, 7)
	if outcome.Failed {
		t.Fatalf("Outcome = %+v, want 打ち切りは ERROR: にしない", outcome)
	}
	if want := strings.Repeat("あ", 2) + "\n[truncated at 6 bytes]"; outcome.Text != want {
		t.Fatalf("Text = %q, want %q", outcome.Text, want)
	}
	if !utf8.ValidString(outcome.Text) {
		t.Fatalf("打ち切りで壊れた UTF-8 が混ざっています: %q", outcome.Text)
	}

	// 上限内は注記を付けない。
	within := flattenResult("mcp__docs__read", &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "短い応答"}},
	}, len("短い応答"))
	if within.Text != "短い応答" {
		t.Fatalf("Text = %q, want 注記なし", within.Text)
	}
}

// TestHeaderRoundTripperRecordsBodyLimitPerCall は本文上限の記録が呼び出し単位で
// 分かれることを固定する（D-MCP-14）。
//
// 1 接続はターンごとに複数セッションで共有されるため、接続に 1 個の記録だと別の呼び出しの
// 超過を誤帰属する。記録は callCtx の context 値で渡し、tripper が request.Context() から
// 取り出す。
func TestHeaderRoundTripperRecordsBodyLimitPerCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// 本文は `{"text":"…"}` の 11 バイト + size。
		size := 16
		switch r.URL.Path {
		case "/big":
			size = 4096
		case "/exact":
			size = 53 // ちょうど上限の 64 バイト
		case "/over":
			size = 54 // 上限 + 1
		}
		_, _ = w.Write([]byte(`{"text":"` + strings.Repeat("x", size) + `"}`))
	}))
	t.Cleanup(server.Close)

	tripper := newHeaderRoundTripper(nil, nil, 64)
	client := &http.Client{Transport: tripper}
	fetch := func(path string, record *callRecord) error {
		ctx := context.WithValue(t.Context(), callRecordKey{}, record)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		defer func() { _ = response.Body.Close() }()
		_, err = io.ReadAll(response.Body)
		return err
	}

	oversize, normal := &callRecord{}, &callRecord{}
	var wg sync.WaitGroup
	var oversizeErr, normalErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		oversizeErr = fetch("/big", oversize)
	}()
	go func() {
		defer wg.Done()
		normalErr = fetch("/small", normal)
	}()
	wg.Wait()

	if oversizeErr == nil {
		t.Fatal("上限を超えた本文が読めてしまいました")
	}
	if !oversize.bodyTooLargeExceeded() {
		t.Error("上限超過が記録されていません")
	}
	if normalErr != nil {
		t.Fatalf("上限内の本文が読めませんでした: %v", normalErr)
	}
	if normal.bodyTooLargeExceeded() {
		t.Error("別の呼び出しの超過が記録に混ざっています")
	}

	// 境界: ちょうど上限は通り、上限 + 1 はエラーになって記録される。
	for _, tc := range []struct {
		name   string
		path   string
		record bool
	}{
		{name: "exact", path: "/exact"},
		{name: "over", path: "/over", record: true},
	} {
		record := &callRecord{}
		err := fetch(tc.path, record)
		if tc.record {
			if err == nil || !record.bodyTooLargeExceeded() {
				t.Errorf("%s: err = %v, record = %v, want 上限超過", tc.name, err, record.bodyTooLargeExceeded())
			}
			continue
		}
		if err != nil || record.bodyTooLargeExceeded() {
			t.Errorf("%s: err = %v, record = %v, want 上限内", tc.name, err, record.bodyTooLargeExceeded())
		}
	}
}

// TestLimitCallTimeoutKillsStdioChild は、call_timeout_ms の期限切れで接続を破棄し、
// キャンセルを無視する stdio サーバのプロセスをプロセスグループごと止めることを固定する
// （R-MCP-15 / D-MCP-8 / B3）。
//
// P1 では「打ち切った後も子プロセスが生きている」ことを記録した。P3 で期待値を反転している。
func TestLimitCallTimeoutKillsStdioChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:                "1",
				helperIgnoreCancelEnv:    "1",
				helperIgnoreCancelPIDEnv: pidFile,
			},
			CallTimeoutMS: 100,
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, manager := newAdapterKillingProcessGroup(t, cfg)
	// 接続（initialize）を済ませてから測る。接続の時間を混ぜない。
	if _, err := manager.connect(t.Context(), "helper", ""); err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	started := time.Now()
	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	elapsed := time.Since(started)
	if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
		t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
	}
	// キャンセルを無視するサーバの応答（helperIgnoreCancelDelay）を待っていないこと。
	if elapsed > time.Second {
		t.Fatalf("期限切れの後始末で呼び出しが止まっています: %s", elapsed)
	}

	// 子プロセスはプロセスグループごと消え、Close の回収でゾンビも残らない。
	pid := readPIDFile(t, pidFile)
	if !waitProcessGone(t, pid) {
		t.Fatalf("子プロセスが残っています: pid=%d", pid)
	}
	if _, ok := manager.session("helper"); ok {
		t.Fatal("破棄した接続が保持されています")
	}
	status := manager.Statuses()[0]
	if status.State != StateUnavailable {
		t.Fatalf("状態 = %s, want %s", status.State, StateUnavailable)
	}
	if status.LastError == "" {
		t.Error("LastError が空です（破棄の理由が残っていません）")
	}
	t.Logf("call_timeout_ms=100 の打ち切り: %s、子プロセス pid=%d は消滅", elapsed, pid)
}

// TestLimitCallTimeoutReconnects は、期限切れで破棄した後の次の呼び出しが新しい接続で
// 成功することを固定する（R-MCP-15 / B4）。
//
// 最初の呼び出しだけキャンセルを無視して待つサーバを使う（2 回目以降は即応答する）。
func TestLimitCallTimeoutReconnects(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "server.pid")
	marker := filepath.Join(dir, "first-call")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:                "1",
				helperIgnoreCancelEnv:    "1",
				helperIgnoreCancelPIDEnv: pidFile,
				helperFirstCallFileEnv:   marker,
			},
			CallTimeoutMS: 100,
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, manager := newAdapterKillingProcessGroup(t, cfg)

	firstConn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}
	first, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("1 回目の Execute が失敗しました: %v", err)
	}
	if !first.Failed {
		t.Fatalf("1 回目の Outcome = %+v, want ERROR: 接頭辞の失敗", first)
	}
	firstPID := readPIDFile(t, pidFile)
	if !waitProcessGone(t, firstPID) {
		t.Fatalf("子プロセスが残っています: pid=%d", firstPID)
	}

	second, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
	if second.Failed {
		t.Fatalf("2 回目の Outcome = %+v, want 成功（再接続）", second)
	}
	if !strings.Contains(second.Text, "2 回目の結果") {
		t.Fatalf("2 回目の Text = %q, want 再接続先の応答", shorten(second.Text, 80))
	}
	conn, ok := manager.session("helper")
	if !ok {
		t.Fatal("再接続した接続が保持されていません")
	}
	if conn == firstConn {
		t.Fatal("同じ接続が使われています（再接続していません）")
	}
	if status := manager.Statuses()[0]; status.State != StateConnected {
		t.Fatalf("状態 = %s, want %s", status.State, StateConnected)
	}
	t.Logf("期限切れ後の再接続: 旧 pid=%d は消滅し、新しい接続で成功", firstPID)
}

// TestLimitCallTimeoutDoesNotWaitForInFlight は、同じ接続で他の呼び出しが in-flight の
// まま片方がタイムアウトしても、タイムアウトした側がその完了を待たないことを固定する
// （D-MCP-15 / B12）。stdio で測る（HTTP は DELETE の最大 5 秒が残るため、待ち時間の
// 判定には使わない）。
func TestLimitCallTimeoutDoesNotWaitForInFlight(t *testing.T) {
	// connectHelper はキャンセルを無視する stdio サーバへ接続したアダプタと接続を返す。
	connectHelper := func(t *testing.T, callTimeoutMS int) (tool.Tool, *Manager, *connection, string) {
		t.Helper()
		pidFile := filepath.Join(t.TempDir(), "server.pid")
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"helper": {
				Transport: "stdio",
				Command:   os.Args[0],
				Env: map[string]string{
					helperEnv:                "1",
					helperIgnoreCancelEnv:    "1",
					helperIgnoreCancelPIDEnv: pidFile,
				},
				CallTimeoutMS: callTimeoutMS,
			},
		})
		writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
		item, manager := newAdapter(t, cfg)
		conn, err := manager.connect(t.Context(), "helper", "")
		if err != nil {
			t.Fatalf("接続に失敗しました: %v", err)
		}
		t.Cleanup(func() {
			// 応答を返さない子プロセスを先に止める（Close の猶予を待たない）。
			_ = killProcessGroup(conn.command)
		})
		return item, manager, conn, pidFile
	}

	t.Run("call_timeout_ms の期限切れは他の in-flight を待たない", func(t *testing.T) {
		item, manager, conn, pidFile := connectHelper(t, 100)

		// 長い期限の呼び出しを同じ接続で in-flight にしておく。
		longDone := make(chan error, 1)
		go func() {
			callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := conn.callTool(callCtx, "echo", json.RawMessage(`{}`))
			longDone <- err
		}()
		_ = readPIDFile(t, pidFile)

		started := time.Now()
		outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if !outcome.Failed {
			t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
		}
		// Discard が先に session.Close を呼ぶと、他方の応答（helperIgnoreCancelDelay）を待つ。
		if elapsed > time.Second {
			t.Fatalf("タイムアウトした側が他の in-flight の完了を待っています: %s", elapsed)
		}
		if _, ok := manager.session("helper"); ok {
			t.Fatal("破棄した接続が保持されています")
		}
		// 他方の呼び出しも破棄に巻き込まれて戻る（プロセスグループを止めるため）。
		select {
		case err := <-longDone:
			if err == nil {
				t.Fatal("破棄した接続の呼び出しが成功しました")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("他の in-flight の呼び出しが戻りません")
		}
		t.Logf("期限切れ側の後始末: %s（他方の in-flight を待たない）", elapsed)
	})

	t.Run("親 ctx の期限切れは接続を保持する", func(t *testing.T) {
		item, manager, conn, pidFile := connectHelper(t, 0)

		longDone := make(chan error, 1)
		go func() {
			_, err := conn.callTool(t.Context(), "echo", json.RawMessage(`{}`))
			longDone <- err
		}()
		_ = readPIDFile(t, pidFile)

		parent, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		started := time.Now()
		outcome, err := item.Execute(parent, json.RawMessage(`{}`), tool.ExecContext{})
		elapsed := time.Since(started)
		if err != nil {
			t.Fatalf("Execute が失敗しました: %v", err)
		}
		if !outcome.Failed {
			t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗", outcome)
		}
		if elapsed > time.Second {
			t.Fatalf("期限切れの呼び出しが他の in-flight を待っています: %s", elapsed)
		}
		// 親 ctx の期限切れは破棄に該当しない（D-MCP-13）ため、他方は最後まで走って成功する。
		select {
		case err := <-longDone:
			if err != nil {
				t.Fatalf("他の in-flight の呼び出しが失敗しました: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("他の in-flight の呼び出しが完了しません")
		}
		if current, ok := manager.session("helper"); !ok || current != conn {
			t.Fatal("親の期限切れで接続が破棄されました")
		}
		t.Logf("親 ctx の期限切れで戻った時間: %s（接続は保持）", elapsed)
	})
}

// TestDiscardKeepsReconnectedConnection は、遅れて返った旧接続の破棄が、再接続済みの
// 新しい接続を巻き込まないことを固定する（compare-and-remove。R-MCP-15 / B4）。
func TestDiscardKeepsReconnectedConnection(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {Transport: "stdio", Command: os.Args[0], Env: map[string]string{helperEnv: "1"}},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, manager := newAdapter(t, cfg)

	oldConn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}
	manager.Discard("helper", oldConn, "テスト用の破棄")
	if _, ok := manager.session("helper"); ok {
		t.Fatal("破棄した接続が残っています")
	}

	newConn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("再接続に失敗しました: %v", err)
	}
	if newConn == oldConn {
		t.Fatal("再接続で同じ接続が返りました")
	}

	// 旧接続の破棄が遅れて届いても、新しい接続は取り出されない。
	manager.Discard("helper", oldConn, "遅れて返った旧接続の破棄")
	if conn, ok := manager.session("helper"); !ok || conn != newConn {
		t.Fatal("再接続済みの接続が破棄されました")
	}
	if status := manager.Statuses()[0]; status.State != StateConnected {
		t.Fatalf("状態 = %s, want %s", status.State, StateConnected)
	}

	// 新しい接続はそのまま使える。
	if _, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{}); err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if conn, ok := manager.session("helper"); !ok || conn != newConn {
		t.Fatal("呼び出しで接続が差し替わりました")
	}
}

// TestCancelKeepsConnection は、ユーザーの停止（親 ctx のキャンセル）では接続を破棄せず、
// 次の呼び出しが同じ接続で成功することを固定する（D-MCP-13 / B13）。
func TestCancelKeepsConnection(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "server.pid")
	marker := filepath.Join(dir, "first-call")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:                "1",
				helperIgnoreCancelPIDEnv: pidFile,
				helperFirstCallFileEnv:   marker,
			},
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, manager := newAdapter(t, cfg)
	conn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct {
		outcome tool.Outcome
		err     error
	}, 1)
	go func() {
		outcome, err := item.Execute(ctx, json.RawMessage(`{}`), tool.ExecContext{})
		// テスト本体が先に終わっても安全なように、goroutine は送信だけを行う。
		done <- struct {
			outcome tool.Outcome
			err     error
		}{outcome: outcome, err: err}
	}()
	// 呼び出しが in-flight になってから（ハンドラが動き始めてから）止める。
	_ = readPIDFile(t, pidFile)
	cancel()

	select {
	case result := <-done:
		if result.err != nil {
			t.Fatalf("Execute が失敗しました: %v", result.err)
		}
		if !result.outcome.Failed || !strings.HasPrefix(result.outcome.Text, "ERROR: ") {
			t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗（キャンセル）", result.outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("キャンセルで呼び出しが止まりませんでした")
	}

	// 接続は保持され、状態も connected のまま。
	if current, ok := manager.session("helper"); !ok || current != conn {
		t.Fatal("親のキャンセルで接続が破棄されました")
	}
	if status := manager.Statuses()[0]; status.State != StateConnected {
		t.Fatalf("状態 = %s, want %s", status.State, StateConnected)
	}

	// 次の呼び出しは同じ接続で成功する（2 回目以降は即応答するヘルパー）。
	second, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
	if second.Failed {
		t.Fatalf("2 回目の Outcome = %+v, want 成功（同じ接続）", second)
	}
	if !strings.Contains(second.Text, "2 回目の結果") {
		t.Fatalf("2 回目の Text = %q, want 同じ接続の応答", shorten(second.Text, 80))
	}
	if current, ok := manager.session("helper"); !ok || current != conn {
		t.Fatal("2 回目の呼び出しで接続が差し替わりました")
	}
}

// TestLimitHTTPCallTimeoutReturnsAtDeadline は、応答を返さない HTTP サーバへの
// tools/call が call_timeout_ms の期限で戻ることを記録する（§1.3 #4）。
//
// 現状: 期限で戻るのは callCtx による。取り消しはサーバのハンドラまで届く。
// P4 で応答ヘッダの期限（ResponseHeaderTimeout）を足したが、期限は
// max(call_timeout_ms, timeout_ms) = この設定では 10 秒（testConfig の timeout_ms）で、
// callCtx の 300ms より後に来る。戻りは callCtx による（ヘッダ期限は二重の保険。§8）。
func TestLimitHTTPCallTimeoutReturnsAtDeadline(t *testing.T) {
	cancelled := make(chan struct{}, 4)
	server := newUnresponsiveToolServer(t, cancelled)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL, CallTimeoutMS: 300},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	callCtx, cancel := manager.callContext(t.Context(), "docs")
	defer cancel()
	started := time.Now()
	if _, err := conn.callTool(callCtx, "search_code", json.RawMessage(`{}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("呼び出しのエラー = %v, want context.DeadlineExceeded", err)
	}
	elapsed := time.Since(started)
	if elapsed < 200*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("call_timeout_ms（300ms）で戻っていません: %s", elapsed)
	}
	// 取り消しがサーバまで届く（ハンドラが解放される）。
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("期限の後もサーバのハンドラが動いています")
	}
	t.Logf("無応答 HTTP の tools/call: %s で期限切れ", elapsed)
}

// TestLimitCallErrorClassification は D-MCP-7 の 4 分類が成立するかを記録する。
//
// フレーム超過（stdio）は TestLimitOversizeResponseStdio で記録している（32MiB の転送を
// 1 回にまとめるため）。ここでは残りの 3 経路を確かめる。
// 分類の探索はしない（P1 で決めるのは「表がそのまま使えるか」の裏取りだけ）。
func TestLimitCallErrorClassification(t *testing.T) {
	t.Run("JSON-RPC のエラー応答は破棄しない", func(t *testing.T) {
		handler := newToolServerHandler(t, noopToolHandler)
		server := httptest.NewServer(overrideToolCalls(handler,
			func(w http.ResponseWriter, _ *http.Request, call toolCall) {
				writeJSONRPCError(w, call.id, -32601, "method not found")
			}))
		t.Cleanup(server.Close)
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: server.URL},
		})
		writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
		manager := New(cfg, discardLogger())
		if err := manager.Load(); err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		t.Cleanup(manager.Close)
		conn, err := manager.connect(t.Context(), "docs", "")
		if err != nil {
			t.Fatalf("接続に失敗しました: %v", err)
		}

		parent := t.Context()
		_, err = conn.callTool(parent, "search_code", json.RawMessage(`{}`))
		if err == nil {
			t.Fatal("エラー応答が成功として扱われました")
		}
		var wireErr *sdkjsonrpc.Error
		if !errors.As(err, &wireErr) {
			t.Fatalf("エラー = %v, want *jsonrpc.Error", err)
		}
		if errors.Is(err, sdkmcp.ErrConnectionClosed) {
			t.Fatalf("エラー応答が接続断として扱われました: %v", err)
		}
		if kind := classifyCallError(err, parent, parent); kind != "jsonrpc.Error" {
			t.Fatalf("分類 = %s, want jsonrpc.Error", kind)
		}
		// 接続は残る（2 回目も同じ分類になる）。
		_, err = conn.callTool(parent, "search_code", json.RawMessage(`{}`))
		if !errors.As(err, &wireErr) {
			t.Fatalf("2 回目のエラー = %v, want *jsonrpc.Error（接続は保持）", err)
		}
		t.Logf("エラー応答の分類: %s（code=%d）", classifyCallError(err, parent, parent), wireErr.Code)
	})

	t.Run("call_timeout_ms の期限切れは callCtx の期限で判定できる", func(t *testing.T) {
		server := newSlowTestServer(t, nil)
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: server.URL, CallTimeoutMS: 200},
		})
		writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
		manager := New(cfg, discardLogger())
		if err := manager.Load(); err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		t.Cleanup(manager.Close)
		conn, err := manager.connect(t.Context(), "docs", "")
		if err != nil {
			t.Fatalf("接続に失敗しました: %v", err)
		}

		parent := t.Context()
		callCtx, cancel := manager.callContext(parent, "docs")
		defer cancel()
		_, err = conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("エラー = %v, want context.DeadlineExceeded", err)
		}
		if parent.Err() != nil {
			t.Fatalf("親 ctx が終わっています: %v", parent.Err())
		}
		if kind := classifyCallError(err, callCtx, parent); kind != "callCtx 期限切れ" {
			t.Fatalf("分類 = %s, want callCtx 期限切れ", kind)
		}
		t.Logf("期限切れの分類: %s", classifyCallError(err, callCtx, parent))
	})

	t.Run("親キャンセルは表のどの行にも当たらない", func(t *testing.T) {
		server := newSlowTestServer(t, nil)
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: server.URL},
		})
		writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
		manager := New(cfg, discardLogger())
		if err := manager.Load(); err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		t.Cleanup(manager.Close)
		conn, err := manager.connect(t.Context(), "docs", "")
		if err != nil {
			t.Fatalf("接続に失敗しました: %v", err)
		}

		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		// 呼び出しが in-flight になってから親を止める（Stop 相当）。
		timer := time.AfterFunc(100*time.Millisecond, cancel)
		defer timer.Stop()
		callCtx, cancelCall := manager.callContext(parent, "docs")
		defer cancelCall()
		_, err = conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("エラー = %v, want context.Canceled", err)
		}
		// 期限切れではないため、表の 2 行目には当たらない。
		if kind := classifyCallError(err, callCtx, parent); kind != "上記以外" {
			t.Fatalf("分類 = %s, want 上記以外", kind)
		}
		// D-MCP-13 の「親キャンセルでは破棄しない」は表に無いため、toolAdapter.Execute は
		// 表の評価より前に親 ctx の終了を判定し、破棄しない（P2 で実装した）。
		t.Logf("親キャンセルの分類: %s（表だけでは破棄に倒れるため、実装は親 ctx を先に見る）", classifyCallError(err, callCtx, parent))
	})
}

// TestLimitHTTPJSONBodyFailureByProtocolVersion は、HTTP の JSON 応答本文の読み取りが
// 途中で失敗したときの扱いが交渉したプロトコル版で変わることを記録する（D-MCP-14 の前提）。
//
// P2 の本文上限（trackedBody）とは別の経路を確かめるため、ここでは Content-Length を
// 実際より大きく書いて「本文の読み取りが途中で失敗する」経路を再現する。
func TestLimitHTTPJSONBodyFailureByProtocolVersion(t *testing.T) {
	// newServer は tools/call の 1 回目だけ本文を途中で切るサーバを立てる。
	newServer := func(t *testing.T, legacy bool) *httptest.Server {
		t.Helper()
		options := &sdkmcp.ServerOptions{}
		if legacy {
			options.SupportedProtocolVersions = []string{"2025-11-25"}
		}
		server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "test-server", Version: "9.9.9"}, options)
		server.AddTool(testTool("search_code"),
			func(context.Context, *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
				return &sdkmcp.CallToolResult{
					Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "2 回目の結果"}},
				}, nil
			})
		handler := sdkmcp.NewStreamableHTTPHandler(
			func(*http.Request) *sdkmcp.Server { return server },
			&sdkmcp.StreamableHTTPOptions{Stateless: true},
		)
		var calls atomic.Int32
		httpServer := httptest.NewServer(overrideToolCalls(handler,
			func(w http.ResponseWriter, r *http.Request, call toolCall) {
				if calls.Add(1) > 1 {
					// 2 回目以降は SDK のサーバに任せる（接続が生きていることの確認）。
					call.delegate(w, r, handler)
					return
				}
				writeTruncatedJSON(w, call.id, "巨大な結果")
			}))
		t.Cleanup(httpServer.Close)
		return httpServer
	}

	// connect は 1 台分のアダプタと接続を作る。
	connect := func(t *testing.T, server *httptest.Server) (*connection, *Manager) {
		t.Helper()
		cfg := testConfig(t, map[string]config.MCPServerConfig{
			"docs": {Transport: "http", URL: server.URL},
		})
		writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
		manager := New(cfg, discardLogger())
		if err := manager.Load(); err != nil {
			t.Fatalf("Load が失敗しました: %v", err)
		}
		t.Cleanup(manager.Close)
		conn, err := manager.connect(t.Context(), "docs", "")
		if err != nil {
			t.Fatalf("接続に失敗しました: %v", err)
		}
		return conn, manager
	}

	t.Run("2026-07-28 以上は当該呼び出しだけの失敗", func(t *testing.T) {
		conn, _ := connect(t, newServer(t, false))
		if got := conn.protocolVersion(); got != "2026-07-28" {
			t.Fatalf("交渉版 = %q, want 2026-07-28", got)
		}
		if _, err := conn.callTool(t.Context(), "search_code", json.RawMessage(`{}`)); err == nil {
			t.Fatal("本文が途中で切れたのに成功しました")
		} else if errors.Is(err, sdkmcp.ErrConnectionClosed) {
			t.Fatalf("エラー = %v, want 接続断ではない（当該呼び出しの失敗）", err)
		} else {
			t.Logf("本文超過（2026-07-28）: 当該呼び出しの失敗（%s）", shorten(err.Error(), 160))
		}
		// 接続は壊れない（2 回目は成功する）。
		result, err := conn.callTool(t.Context(), "search_code", json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("2 回目の呼び出しが失敗しました（接続が壊れています）: %v", err)
		}
		if len(result.Content) != 1 {
			t.Fatalf("2 回目の content = %d, want 1", len(result.Content))
		}
	})

	t.Run("2025-11-25 以下は接続断", func(t *testing.T) {
		conn, _ := connect(t, newServer(t, true))
		if got := conn.protocolVersion(); got != "2025-11-25" {
			t.Fatalf("交渉版 = %q, want 2025-11-25", got)
		}
		if _, err := conn.callTool(t.Context(), "search_code", json.RawMessage(`{}`)); err == nil {
			t.Fatal("本文が途中で切れたのに成功しました")
		} else if !errors.Is(err, sdkmcp.ErrConnectionClosed) {
			t.Fatalf("エラー = %v, want mcp.ErrConnectionClosed（接続断）", err)
		} else {
			t.Logf("本文超過（2025-11-25）: 接続断（%s）", shorten(err.Error(), 160))
		}
		// 接続は壊れたまま（2 回目も接続断になる）。
		if _, err := conn.callTool(t.Context(), "search_code", json.RawMessage(`{}`)); !errors.Is(err, sdkmcp.ErrConnectionClosed) {
			t.Fatalf("2 回目のエラー = %v, want mcp.ErrConnectionClosed", err)
		}
	})
}

// TestLimitStdioSessionCloseWaitsForInFlight は、応答を返さない stdio サーバでは
// session.Close() が in-flight の呼び出しの完了を待つことを固定する（D-MCP-15 の根拠）。
//
// jsonrpc2.Connection.Close は in-flight の outgoing call が 0 になるまで待つ。P3 でも
// 通常の Close() はこの順序のままで、待つ側に残る（先に壊すのは Discard の abort() だけ）。
// Discard が待たないことは TestLimitCallTimeoutDoesNotWaitForInFlight で固定する。
func TestLimitStdioSessionCloseWaitsForInFlight(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "server.pid")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:                "1",
				helperIgnoreCancelEnv:    "1",
				helperIgnoreCancelPIDEnv: pidFile,
			},
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	conn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}
	t.Cleanup(func() {
		_ = killProcessGroup(conn.command)
		manager.Close()
	})

	callDone := make(chan error, 1)
	go func() {
		callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := conn.callTool(callCtx, "echo", json.RawMessage(`{}`))
		callDone <- err
	}()
	// ハンドラが動き始めた（＝呼び出しが in-flight になった）ことを確かめる。
	_ = readPIDFile(t, pidFile)

	started := time.Now()
	if err := conn.session.Close(); err != nil {
		t.Logf("session.Close() のエラー: %v", err)
	}
	elapsed := time.Since(started)
	select {
	case err := <-callDone:
		if err != nil {
			t.Fatalf("in-flight の呼び出しが失敗しました: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight の呼び出しが完了していません")
	}
	// 応答までの待ち（helperIgnoreCancelDelay）より短ければ、待っていない。
	if elapsed < time.Second {
		t.Fatalf("session.Close() が in-flight の呼び出しを待っていません: %s", elapsed)
	}
	t.Logf("in-flight 中の session.Close()（stdio）: %s", elapsed)
}

// TestLimitHTTPAbortThenCloseKeepsDeleteWait は、abort() の後でも session.Close() が
// DELETE の 5 秒（closeDeleteTimeout）を残すことを固定する（D-MCP-15）。
//
// abort() は in-flight を取り消すが、Close の DELETE はサーバが応答しないと 5 秒で
// 打ち切られる。P3 の Discard は abort() → session.Close() の順にし、abort 後も DELETE は
// tripper が通す（サーバ側のセッションを消すことを優先）ため、この 5 秒は変わらない。
func TestLimitHTTPAbortThenCloseKeepsDeleteWait(t *testing.T) {
	counter := &methodCounter{}
	server := newStatefulSlowTestServer(t, counter)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}
	if conn.session.ID() == "" {
		t.Fatal("セッション ID が発行されていません（DELETE を送る条件）")
	}

	callDone := make(chan error, 1)
	go func() {
		callCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
		callDone <- err
	}()
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		return counter.snapshot()["tools/call"] > 0
	}) {
		t.Fatal("tools/call が届いていません")
	}

	started := time.Now()
	conn.abort()
	abortElapsed := time.Since(started)
	if abortElapsed > time.Second {
		t.Fatalf("abort() が in-flight の取り消しで待っています: %s", abortElapsed)
	}
	select {
	case err := <-callDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("取り消した呼び出しのエラー = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取り消した呼び出しが戻りません")
	}

	started = time.Now()
	closeErr := conn.Close()
	closeElapsed := time.Since(started)
	if closeElapsed < 4*time.Second {
		t.Fatalf("Close が DELETE の 5 秒を残していません: %s（err=%v）", closeElapsed, closeErr)
	}
	if got := counter.snapshot()["http:DELETE"]; got != 1 {
		t.Errorf("DELETE の回数 = %d, want 1", got)
	}
	t.Logf("abort() → conn.Close()（HTTP）: abort %s、Close %s（DELETE は closeDeleteTimeout で打ち切り）",
		abortElapsed, closeElapsed)
}

// TestLimitHTTPAbortRejectsSSEReconnect は、abort の後で SDK が SSE を再開しても、
// tripper が新しい送信を拒否するためサーバへ届かないことを固定する（P3 手順 4 / D-MCP-15）。
//
// P1 では release() 相当の後で Last-Event-ID 付きの GET が届くことを記録した（§7）。
// P3 で期待値を反転している（abort は tripper も閉じる）。
func TestLimitHTTPAbortRejectsSSEReconnect(t *testing.T) {
	var calls, reconnects atomic.Int32
	server := newSSEReconnectTestServer(t, &calls, &reconnects)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "docs", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	callDone := make(chan error, 1)
	callCtx, cancelCall := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelCall()
	go func() {
		_, err := conn.callTool(callCtx, "search_code", json.RawMessage(`{}`))
		callDone <- err
	}()
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		return calls.Load() > 0
	}) {
		t.Fatal("tools/call が届いていません")
	}

	conn.abort()
	// SDK の最初の再開待ちは 1〜2 秒（1 秒 + フルジッタ）。その間に GET が届かないことを見る。
	time.Sleep(3 * time.Second)
	if got := reconnects.Load(); got != 0 {
		t.Fatalf("abort 後も SSE の再開がサーバへ届いています: %d 件", got)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("tools/call の POST 回数 = %d, want 1", got)
	}

	// 本番の Discard は呼び出しの期限切れの後なので、呼び出しの ctx は既に終わっている。
	// ここでも同じ状態にしてからセッションを閉じる（再開の待ちを残さない）。
	cancelCall()
	select {
	case err := <-callDone:
		if err == nil {
			t.Fatal("abort した呼び出しが成功しました")
		}
		t.Logf("abort 後の呼び出し: %s（再開の GET は 0 件）", shorten(err.Error(), 160))
	case <-time.After(5 * time.Second):
		t.Fatal("abort した呼び出しが戻りません")
	}
	manager.Close()
}

// TestHeaderRoundTripperRejectsAfterAbort は、abort 後の新しい送信を net.ErrClosed で
// 拒否し、session.Close が送る DELETE だけは通すことを固定する（P3 手順 4 / D-MCP-15）。
func TestHeaderRoundTripperRejectsAfterAbort(t *testing.T) {
	var methods []string
	tripper := newHeaderRoundTripper(roundTripFunc(func(request *http.Request) (*http.Response, error) {
		methods = append(methods, request.Method)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
	}), nil, 0)

	if _, err := tripper.RoundTrip(httptest.NewRequest(http.MethodGet, "http://example.com/mcp", nil)); err != nil {
		t.Fatalf("abort 前の GET が失敗しました: %v", err)
	}
	tripper.abort()
	if _, err := tripper.RoundTrip(httptest.NewRequest(http.MethodGet, "http://example.com/mcp", nil)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("abort 後の GET のエラー = %v, want net.ErrClosed", err)
	}
	if _, err := tripper.RoundTrip(httptest.NewRequest(http.MethodPost, "http://example.com/mcp", nil)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("abort 後の POST のエラー = %v, want net.ErrClosed", err)
	}
	// session.Close がサーバ側のセッションを消すために送る DELETE は通す。
	if _, err := tripper.RoundTrip(httptest.NewRequest(http.MethodDelete, "http://example.com/mcp", nil)); err != nil {
		t.Fatalf("abort 後の DELETE が拒否されました: %v", err)
	}
	if want := []string{http.MethodGet, http.MethodDelete}; !slices.Equal(methods, want) {
		t.Fatalf("base に届いたメソッド = %v, want %v", methods, want)
	}
}

// roundTripFunc は関数を http.RoundTripper にする（tripper の単体テスト用）。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

// TestLimitMaxCallsPerTurnFollowsRefresh は、1 ターンあたりの上限が起動時のスナップショットと
// 「接続して更新」の両方で更新されることを固定する（D-MCP-6 / R-MCP-17）。
func TestLimitMaxCallsPerTurnFollowsRefresh(t *testing.T) {
	cfg := testConfig(t, nil)
	cfg.MCP.MaxCallsPerTurn = 3
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	if got := manager.MaxCallsPerTurn(); got != 3 {
		t.Fatalf("起動時の上限 = %d, want 3", got)
	}

	cfg.MCP.MaxCallsPerTurn = 7
	writeConfigFile(t, cfg)
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	if got := manager.MaxCallsPerTurn(); got != 7 {
		t.Errorf("Refresh 後の上限 = %d, want 7（次のターンから効く）", got)
	}

	// Manager が無い構成（MCP 未設定）は無制限として扱う。
	var none *Manager
	if got := none.MaxCallsPerTurn(); got != 0 {
		t.Errorf("nil の上限 = %d, want 0（無制限）", got)
	}
}

// TestLimitChattyStderrIsThrottled は、debug_log の stderr が間引かれ、
// 捨てた件数が 1 行にまとめて記録されることを固定する（R-MCP-19 / B9）。
//
// P1 では「1 秒あたりの行数上限が無く、2,000 行すべてが記録される」ことを記録した。
// P5 で期待値を反転している。バーストの後に間隔をまたいだ 1 行を書くため、捨てた
// 件数の記録が現れる（writeChattyStderr）。
func TestLimitChattyStderrIsThrottled(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env:       map[string]string{helperEnv: "1", helperChattyEnv: "1"},
			DebugLog:  true,
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	conn, err := manager.connect(t.Context(), "helper", "")
	if err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}
	if _, err := conn.callTool(t.Context(), "echo", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("呼び出しに失敗しました: %v", err)
	}
	// stderr の取り込みは応答と独立に進むため、期限付きで待つ。
	if !testutil.EventuallyWithin(10*time.Second, func() bool {
		return strings.Contains(logs.String(), "mcp stderr dropped")
	}) {
		t.Fatalf("捨てた件数の記録がありません: %s", shorten(logs.String(), 400))
	}

	// msg="mcp stderr" は行の記録だけに一致する（件数の記録は msg="mcp stderr dropped"）。
	logged := strings.Count(logs.String(), `msg="mcp stderr"`)
	if logged == 0 {
		t.Fatal("debug ログに 1 行も記録されていません")
	}
	if logged >= helperChattyLines {
		t.Fatalf("debug ログの行数 = %d, want %d 未満（間引かれていない）", logged, helperChattyLines)
	}
	dropped := droppedLineCount(t, logs.String())
	if logged+dropped < helperChattyLines {
		t.Fatalf("記録 %d 行 + 捨てた %d 行 = %d, want %d 以上（取りこぼしがある）",
			logged, dropped, logged+dropped, helperChattyLines)
	}
	t.Logf("chatty サーバの stderr: 2,000 行のうち %d 行を記録し、%d 行を捨てた", logged, dropped)
}

// droppedLineCount は「捨てた件数」の記録から合計を求める。
//
// 記録は slog の text ハンドラで `lines=<n>` の形になる。
func droppedLineCount(t *testing.T, logs string) int {
	t.Helper()
	total := 0
	for line := range strings.SplitSeq(logs, "\n") {
		if !strings.Contains(line, "mcp stderr dropped") {
			continue
		}
		field := line[strings.Index(line, "lines="):]
		value, _, _ := strings.Cut(strings.TrimPrefix(field, "lines="), " ")
		count, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("捨てた件数を読めませんでした: %q", line)
		}
		total += count
	}
	return total
}

// TestLimitDebugWriterThrottlesLines は、debugWriter が間隔あたりの行数を抑え、
// 捨てた件数を次の間隔の先頭で 1 行だけ記録することを固定する（R-MCP-19）。
//
// 時刻を差し替えて間隔を決定的に進める。
func TestLimitDebugWriterThrottlesLines(t *testing.T) {
	logger, logs := testLogger(t)
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	writer := &debugWriter{logger: logger, server: "helper", now: func() time.Time { return now }}

	droppedLines := 5
	for i := 0; i < debugLogMaxLinesPerInterval+droppedLines; i++ {
		if _, err := writer.Write([]byte("line " + strconv.Itoa(i) + "\n")); err != nil {
			t.Fatalf("Write が失敗しました: %v", err)
		}
	}
	if got := strings.Count(logs.String(), `msg="mcp stderr"`); got != debugLogMaxLinesPerInterval {
		t.Fatalf("記録した行数 = %d, want %d", got, debugLogMaxLinesPerInterval)
	}
	if strings.Contains(logs.String(), "mcp stderr dropped") {
		t.Fatal("間隔が変わる前に捨てた件数が記録されています")
	}

	// 次の間隔の最初の行で、前の間隔の捨てた件数が 1 行だけ記録される。
	now = now.Add(debugLogLineInterval)
	if _, err := writer.Write([]byte("next window\n")); err != nil {
		t.Fatalf("Write が失敗しました: %v", err)
	}
	if got := strings.Count(logs.String(), "mcp stderr dropped"); got != 1 {
		t.Fatalf("捨てた件数の記録 = %d 行, want 1 行", got)
	}
	if got := strings.Count(logs.String(), `msg="mcp stderr"`); got != debugLogMaxLinesPerInterval+1 {
		t.Errorf("記録した行数 = %d, want %d", got, debugLogMaxLinesPerInterval+1)
	}
	if got := droppedLineCount(t, logs.String()); got != droppedLines {
		t.Errorf("捨てた件数 = %d, want %d", got, droppedLines)
	}
}

// TestLimitDebugWriterTruncatesLongLine は 1 行の長さの上限を固定する（R-MCP-19）。
func TestLimitDebugWriterTruncatesLongLine(t *testing.T) {
	// 「あ」は 3 バイト。上限を超える行はルーン境界に丸め、注記を含めて上限に収める。
	long := strings.Repeat("あ", debugLogMaxLineBytes)
	got := truncateDebugLine(long)
	if len(got) > debugLogMaxLineBytes {
		t.Fatalf("切り詰めた行 = %d バイト, want %d バイト以下", len(got), debugLogMaxLineBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("切り詰めた行が壊れた UTF-8 です")
	}
	if !strings.Contains(got, "[truncated at ") || !strings.HasSuffix(got, "bytes]") {
		t.Errorf("切り詰めの注記がありません: %q", shorten(got, 200))
	}
	if got := truncateDebugLine("short"); got != "short" {
		t.Errorf("上限内の行 = %q, want そのまま", got)
	}
}

// TestLimitCallBudgetExceeded は、予算を超えた呼び出しが ERROR: になり、
// サーバへ接続も tools/call も送らないことを固定する（R-MCP-17 / B7）。
func TestLimitCallBudgetExceeded(t *testing.T) {
	counter := &methodCounter{}
	server := newContentTestServer(t, counter, &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "検索結果"}},
	})
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	item := manager.Tools()[0]
	exec := tool.ExecContext{Budget: tool.NewCallBudget(1)}

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), exec)
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if outcome.Failed || outcome.Text != "検索結果" {
		t.Fatalf("1 回目の Outcome = %+v, want 検索結果", outcome)
	}
	before := counter.snapshot()

	outcome, err = item.Execute(t.Context(), json.RawMessage(`{}`), exec)
	if err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
	want := "ERROR: mcp call budget exceeded (limit 1)"
	if !outcome.Failed || outcome.Text != want {
		t.Fatalf("2 回目の Outcome = %+v, want %q", outcome, want)
	}
	// 予算切れは接続より前に判定するため、新しい送信は起きない（R-MCP-17）。
	if after := counter.snapshot(); after["tools/call"] != before["tools/call"] ||
		after["initialize"] != before["initialize"] {
		t.Errorf("予算切れの呼び出しでサーバへ送信しました: before=%v after=%v", before, after)
	}
	if !strings.Contains(logs.String(), "mcp call budget exceeded") {
		t.Errorf("予算超過の警告ログがありません: %s", shorten(logs.String(), 300))
	}
	// 引数・結果本文はログに出さない（R-MCP-18）。
	if strings.Contains(logs.String(), "検索結果") {
		t.Error("ログに結果本文が出ています")
	}
}

// TestLimitCallBudgetCountsConnectFailures は、接続に失敗した呼び出しも予算を消費し、
// 予算切れのターンで毎回 connect し直さないことを固定する（R-MCP-17）。
func TestLimitCallBudgetCountsConnectFailures(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   filepath.Join(t.TempDir(), "no-such-command"),
			DebugLog:  true,
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	item := manager.Tools()[0]
	exec := tool.ExecContext{Budget: tool.NewCallBudget(1)}

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), exec)
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !strings.Contains(outcome.Text, "is not connected") {
		t.Fatalf("1 回目の Outcome = %+v, want 接続失敗", outcome)
	}

	outcome, err = item.Execute(t.Context(), json.RawMessage(`{}`), exec)
	if err != nil {
		t.Fatalf("2 回目の Execute が失敗しました: %v", err)
	}
	if want := "ERROR: mcp call budget exceeded (limit 1)"; outcome.Text != want {
		t.Fatalf("2 回目の Outcome = %+v, want %q（接続失敗も数える）", outcome, want)
	}
	if got := strings.Count(logs.String(), "mcp connect"); got != 1 {
		t.Errorf("接続の試行 = %d 回, want 1 回（予算切れで再接続しない）", got)
	}
}

// TestLimitResponseTooLargeLogsWarn は、受信上限の超過が Warn ログに理由と数値だけで
// 残ることを固定する（R-MCP-18 / B8）。応答の本文はログに出さない。
func TestLimitResponseTooLargeLogsWarn(t *testing.T) {
	limit := config.MinMCPMaxMessageBytes
	server := newOversizeJSONTestServer(t, 2*limit)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	cfg.MCP.MaxMessageBytes = limit
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "search_code")})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	item := manager.Tools()[0]

	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed {
		t.Fatalf("Outcome = %+v, want 失敗", outcome)
	}
	text := logs.String()
	if !strings.Contains(text, "mcp response too large") {
		t.Fatalf("上限超過の警告ログがありません: %s", shorten(text, 400))
	}
	if want := "limit=" + strconv.Itoa(limit); !strings.Contains(text, want) {
		t.Errorf("ログに上限値 %q がありません: %s", want, shorten(text, 400))
	}
	if strings.Contains(text, strings.Repeat("x", 64)) {
		t.Error("ログに応答本文が出ています")
	}
}

// TestLimitCallTimeoutLogsWarn は、期限切れと接続破棄のログにサーバ名・理由・数値だけが
// 残ることを固定する（R-MCP-18 / B8）。
func TestLimitCallTimeoutLogsWarn(t *testing.T) {
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:             "1",
				helperIgnoreCancelEnv: "1",
			},
			CallTimeoutMS: 100,
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	logger, logs := testLogger(t)
	manager := New(cfg, logger)
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(func() {
		for _, state := range manager.states {
			if state.session != nil {
				_ = killProcessGroup(state.session.command)
			}
		}
		manager.Close()
	})
	item := manager.Tools()[0]
	// 接続（initialize）を済ませ、期限切れの経過に接続の時間を混ぜない。
	if _, err := manager.connect(t.Context(), "helper", ""); err != nil {
		t.Fatalf("接続に失敗しました: %v", err)
	}

	// 引数に秘密情報を模した値を置き、ログに出ないことを見る。
	secret := "s3cr3t-token"
	args, err := json.Marshal(map[string]string{"q": secret})
	if err != nil {
		t.Fatalf("引数の変換に失敗しました: %v", err)
	}
	outcome, err := item.Execute(t.Context(), args, tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed {
		t.Fatalf("Outcome = %+v, want 失敗", outcome)
	}
	text := logs.String()
	for _, want := range []string{"mcp call timeout", "timeout_ms=100", "mcp connection discarded", "server=helper"} {
		if !strings.Contains(text, want) {
			t.Errorf("ログに %q がありません: %s", want, shorten(text, 400))
		}
	}
	if strings.Contains(text, secret) {
		t.Error("ログに引数の値が出ています")
	}
}

// newAdapterKillingProcessGroup は newAdapter と同じだが、後始末でプロセスグループを先に止める。
//
// 受信上限で読むのを止めたテストでは子プロセスが書き込みで止まり、通常の Close が
// SDK の TerminateDuration（5 秒）を待つため。
func newAdapterKillingProcessGroup(t *testing.T, cfg *config.Config) (tool.Tool, *Manager) {
	t.Helper()
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(func() {
		for _, state := range manager.states {
			if state.session != nil {
				_ = killProcessGroup(state.session.command)
			}
		}
		manager.Close()
	})
	tools := manager.Tools()
	if len(tools) != 1 {
		t.Fatalf("ツール数 = %d, want 1", len(tools))
	}
	return tools[0], manager
}

// classifyCallError は D-MCP-7 の表をそのまま当てはめ、一致した行の名前を返す。
//
// 本番の分類（toolAdapter.Execute の failureOutcome）ではなく、実測したエラーが表の
// どこに当たるかを記録するためだけのもの。上から順に評価する。
func classifyCallError(err error, callCtx, parentCtx context.Context) string {
	if _, ok := errors.AsType[*sdkjsonrpc.Error](err); ok {
		return "jsonrpc.Error"
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) && parentCtx.Err() == nil {
		return "callCtx 期限切れ"
	}
	if errors.Is(err, sdkmcp.ErrConnectionClosed) {
		return "ErrConnectionClosed"
	}
	return "上記以外"
}

// shorten はログ用に文字列を短くする。
func shorten(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "..."
}
