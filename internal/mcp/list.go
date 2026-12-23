package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxToolPages は tools/list のページ数の上限。壊れたサーバが同じカーソルを
// 返し続けたときに無限ループしないための歯止め。
const maxToolPages = 1000

// toolInfo は tools/list が返したツール 1 件。
type toolInfo struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// listTools は tools/list のカーソルを辿って全件を取得する（§12.9）。
//
// 取得した全件をキャッシュへ保存し、max_tools の打ち切りは起動時のツール定義の
// 生成側で行う。上限の引き上げは再起動だけで反映される（再取得は不要）。
func listTools(ctx context.Context, conn *connection) ([]toolInfo, error) {
	tools := make([]toolInfo, 0, 16)
	cursor := ""
	seen := map[string]struct{}{}
	for range maxToolPages {
		result, err := conn.session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("tools/list に失敗しました: %w", err)
		}
		for _, item := range result.Tools {
			schema, err := json.Marshal(item.InputSchema)
			if err != nil {
				return nil, fmt.Errorf("ツール %q の inputSchema を変換できませんでした: %w", item.Name, err)
			}
			tools = append(tools, toolInfo{
				Name:        item.Name,
				Description: item.Description,
				InputSchema: schema,
			})
		}
		if result.NextCursor == "" {
			return tools, nil
		}
		if _, exists := seen[result.NextCursor]; exists {
			return nil, fmt.Errorf("tools/list のカーソルが繰り返されています: %s", result.NextCursor)
		}
		seen[result.NextCursor] = struct{}{}
		cursor = result.NextCursor
	}
	return nil, fmt.Errorf("tools/list のページ数が上限を超えました: %d", maxToolPages)
}
