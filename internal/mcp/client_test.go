package mcp

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestFileURL は roots に渡す file:// URL の組み立てを固定する。
func TestFileURL(t *testing.T) {
	tests := []struct{ path, want string }{
		{"/home/ore/go_work/Freeman", "file:///home/ore/go_work/Freeman"},
		{"/home/ore/マイ プロジェクト", "file:///home/ore/%E3%83%9E%E3%82%A4%20%E3%83%97%E3%83%AD%E3%82%B8%E3%82%A7%E3%82%AF%E3%83%88"},
		{"/tmp/a#b", "file:///tmp/a%23b"},
	}
	if runtime.GOOS == "windows" {
		tests = []struct{ path, want string }{
			{`C:\Users\ore\Freeman`, "file:///C:/Users/ore/Freeman"},
			{`C:\tmp\a#b`, "file:///C:/tmp/a%23b"},
		}
	}
	for _, tc := range tests {
		if got := fileURL(tc.path); got != tc.want {
			t.Errorf("fileURL(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// TestConnectionSetRoot は cwd を roots としてサーバへ申告することを固定する。
//
// サーバは SEP-2322 の多段ラウンドトリップで roots/list を要求し、クライアントが
// cwd の file:// URL を返すことを確かめる。
func TestConnectionSetRoot(t *testing.T) {
	ctx := t.Context()

	var got []string
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "roots"}, func(
		_ context.Context, req *mcp.CallToolRequest, _ struct{},
	) (*mcp.CallToolResult, any, error) {
		if len(req.Params.InputResponses) == 0 {
			//nolint:staticcheck // SA1019: MCP Roots は SEP-2577 で非推奨。移行課題として保持（期限: 2027-06-30 まで、代替はツール引数化 or 設定化）
			return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"roots": &mcp.ListRootsParams{}}}, nil, nil
		}
		//nolint:staticcheck // SA1019: MCP Roots は SEP-2577 で非推奨。移行課題として保持（期限: 2027-06-30 まで、代替はツール引数化 or 設定化）
		list := req.Params.InputResponses["roots"].(*mcp.ListRootsResult)
		for _, root := range list.Roots {
			got = append(got, root.URI)
		}
		return &mcp.CallToolResult{}, nil, nil
	})

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("サーバ接続に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
		//nolint:staticcheck // SA1019: MCP Roots は SEP-2577 で非推奨。移行課題として保持（期限: 2027-06-30 まで、代替はツール引数化 or 設定化）
		Capabilities: &mcp.ClientCapabilities{RootsV2: &mcp.RootCapabilities{}},
	})
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("クライアント接続に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })

	conn := &connection{client: client, session: clientSession}
	rootPath := t.TempDir()
	conn.setRoot(rootPath)
	if _, err := clientSession.CallTool(ctx, &mcp.CallToolParams{Name: "roots"}); err != nil {
		t.Fatalf("ツール呼び出しに失敗しました: %v", err)
	}
	want := []string{fileURL(rootPath)}
	if !slices.Equal(got, want) {
		t.Errorf("サーバが受け取った roots = %v, want %v", got, want)
	}

	// cwd が空なら何もしない（panic しない）。
	conn.setRoot("")
	(&connection{}).setRoot(filepath.Join(t.TempDir(), "x"))
}
