package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// TestLoadDoesNotStartStdioChild は起動時に stdio サーバの子プロセスを起動しないことを固定する（A41 前半）。
//
// ヘルパーは起動すると孫プロセスの PID ファイルを書くため、ファイルの有無で起動を判定できる。
func TestLoadDoesNotStartStdioChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env:       map[string]string{helperEnv: "1", helperGrandchildPIDEnv: pidFile},
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	writeConfigFile(t, cfg)

	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	t.Cleanup(manager.Close)
	if _, err := os.Stat(pidFile); !os.IsNotExist(err) {
		t.Fatal("起動時に stdio サーバの子プロセスが起動しました")
	}
	if len(manager.Tools()) != 1 {
		t.Fatalf("ツール数 = %d, want 1（キャッシュから公開）", len(manager.Tools()))
	}

	// 陽性対照: 「接続して更新」では実際に起動する（判定の仕組みが効いていることの確認）。
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatalf("Refresh で stdio サーバが起動していません: %v", err)
	}
}

// TestToolsListFollowsCursor は tools/list のカーソルを辿って全件を取得することを固定する（§12.9）。
func TestToolsListFollowsCursor(t *testing.T) {
	// 5 件を 2 件ずつ返す（3 ページ）。
	server := newPagedTestServer(t, 2, "t1", "t2", "t3", "t4", "t5")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	cache, err := readCache(cfg.MCP.CacheFile)
	if err != nil {
		t.Fatalf("キャッシュの読み込みに失敗しました: %v", err)
	}
	names := make([]string, 0, 5)
	for _, item := range cache.Servers["docs"].Tools {
		names = append(names, item.Name)
	}
	if got := strings.Join(names, ","); got != "t1,t2,t3,t4,t5" {
		t.Fatalf("キャッシュのツール = %s, want t1..t5（カーソル全取得）", got)
	}
}

// TestAdapterInitializeTimeout は initialize に応答しないサーバの呼び出しを固定する（§12.7 / A41）。
func TestAdapterInitializeTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// 応答せず、クライアントが接続を切るまで待つ。
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	// 軽減策が壊れてもハンドラを解放してサーバを閉じられるようにする（後勝ちで先に実行）。
	t.Cleanup(func() { close(release) })

	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"silent": {Transport: "http", URL: server.URL},
	})
	cfg.MCP.TimeoutMS = 200
	writeTestCache(t, cfg, map[string]cacheServer{"silent": cachedServer(cfg, "silent", "search_code")})
	item, manager := newAdapter(t, cfg)

	started := time.Now()
	outcome, err := item.Execute(t.Context(), json.RawMessage(`{}`), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if want := `ERROR: mcp server "silent" is not connected`; outcome.Text != want || !outcome.Failed {
		t.Fatalf("Outcome = %+v, want %q", outcome, want)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("初期化のタイムアウトが効いていません: %s", elapsed)
	}
	// 失敗は unavailable として記録し、次回の呼び出しで再試行する（R-MCP-13）。
	status := manager.states["silent"]
	if status.state != StateUnavailable || status.lastErr == "" {
		t.Fatalf("状態 = %s / lastErr = %q, want unavailable と理由", status.state, status.lastErr)
	}
}

// TestAdapterPassesArgumentsThrough は引数がそのまま MCP サーバへ渡ることを固定する（§12.6）。
func TestAdapterPassesArgumentsThrough(t *testing.T) {
	server := newEchoToolServer(t)
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"docs": {Transport: "http", URL: server.URL},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"docs": cachedServer(cfg, "docs", "echo")})
	item, _ := newAdapter(t, cfg)

	arguments := `{"q":"hello","n":2,"nested":{"a":[1,2]}}`
	outcome, err := item.Execute(t.Context(), json.RawMessage(arguments), tool.ExecContext{})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if outcome.Text != arguments {
		t.Fatalf("サーバが受け取った引数 = %q, want %q", outcome.Text, arguments)
	}
	if outcome.Failed {
		t.Error("Failed = true, want false")
	}
}

// TestAcceptanceRefreshThenRestart は A49 を通しで固定する。
//
// 稼働中に config.json へサーバを追加 → 「接続して更新」でキャッシュ生成 → 再起動相当の
// Load でツールが公開される、を 1 本で確かめる。
func TestAcceptanceRefreshThenRestart(t *testing.T) {
	// 起動時の設定には MCP サーバが無い（後から足す）。
	cfg := testConfig(t, nil)
	writeConfigFile(t, cfg)
	manager := New(cfg, discardLogger())
	if err := manager.Load(); err != nil {
		t.Fatalf("Load が失敗しました: %v", err)
	}
	if len(manager.Tools()) != 0 {
		t.Fatalf("起動時のツール数 = %d, want 0", len(manager.Tools()))
	}

	// 稼働中に config.json へ stdio サーバを追加する。
	added := *cfg
	added.MCP.Servers = map[string]config.MCPServerConfig{
		"helper": {Transport: "stdio", Command: os.Args[0], Env: map[string]string{helperEnv: "1"}},
	}
	writeConfigFile(t, &added)

	// 「接続して更新」でキャッシュが作られ、実行中の定義にもその場で反映される。
	if err := manager.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh が失敗しました: %v", err)
	}
	want := []string{"mcp__helper__echo", "mcp__helper__search_code"}
	if got := definitionNames(manager); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Refresh 後のツール = %v, want %v", got, want)
	}
	result, ok := manager.LastRefresh()
	if !ok || result.Failed() || len(result.Servers) != 1 || result.Servers[0].Tools != len(helperToolNames) {
		t.Fatalf("更新結果 = %+v, want helper の成功", result)
	}

	// 再起動相当でも同じツールが公開される（キャッシュが正しい）。
	restarted := New(&added, discardLogger())
	if err := restarted.Load(); err != nil {
		t.Fatalf("再起動相当の Load が失敗しました: %v", err)
	}
	t.Cleanup(restarted.Close)
	if got := definitionNames(restarted); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("再起動後のツール = %v, want %v", got, want)
	}
}

// TestAcceptanceCancelStdioCallAndClose は A44 を通しで固定する。
//
// ctx キャンセル（Stop 相当）→ notifications/cancelled でサーバ側の呼び出しが終わる →
// Manager.Close() で stdio の子プロセスと孫プロセス（プロセスグループ）が消える、を 1 本で確かめる。
func TestAcceptanceCancelStdioCallAndClose(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	cancelledFile := filepath.Join(t.TempDir(), "cancelled")
	cfg := testConfig(t, map[string]config.MCPServerConfig{
		"helper": {
			Transport: "stdio",
			Command:   os.Args[0],
			Env: map[string]string{
				helperEnv:              "1",
				helperSlowCallEnv:      "1",
				helperGrandchildPIDEnv: pidFile,
				helperCancelledFileEnv: cancelledFile,
			},
		},
	})
	writeTestCache(t, cfg, map[string]cacheServer{"helper": cachedServer(cfg, "helper", "echo")})
	item, manager := newAdapter(t, cfg)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan tool.Outcome, 1)
	go func() {
		outcome, err := item.Execute(ctx, json.RawMessage(`{}`), tool.ExecContext{})
		if err != nil {
			t.Errorf("Execute が失敗しました: %v", err)
		}
		done <- outcome
	}()

	// ヘルパーの起動（孫プロセス）と接続の確立を待ってからキャンセルする。
	grandchildPID := readPIDFile(t, pidFile)
	var pgid int
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		conn, ok := manager.session("helper")
		if !ok || conn.command == nil || conn.command.Process == nil {
			return false
		}
		pgid = conn.command.Process.Pid
		return true
	}) {
		t.Fatal("stdio の接続が保持されていません")
	}
	cancel()

	select {
	case outcome := <-done:
		if !outcome.Failed || !strings.HasPrefix(outcome.Text, "ERROR: ") {
			t.Fatalf("Outcome = %+v, want ERROR: 接頭辞の失敗（キャンセル）", outcome)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("キャンセルで呼び出しが止まりませんでした")
	}
	// サーバ側でも取り消しを観測している（notifications/cancelled が届いた）。
	if !testutil.EventuallyWithin(5*time.Second, func() bool {
		_, err := os.Stat(cancelledFile)
		return err == nil
	}) {
		t.Fatal("サーバ側に取り消しが伝わっていません（notifications/cancelled）")
	}

	// Close で子プロセスグループと孫プロセスが消える（R-MCP-6）。
	manager.Close()
	if !waitProcessGroupGone(t, pgid) {
		t.Fatalf("子プロセスのグループが残っています: pgid=%d", pgid)
	}
	if !waitProcessGone(t, grandchildPID) {
		t.Fatalf("孫プロセスが残っています: pid=%d", grandchildPID)
	}
	if _, ok := manager.session("helper"); ok {
		t.Error("Close してもセッションが残っています")
	}
}
