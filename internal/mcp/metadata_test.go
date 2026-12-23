package mcp

import (
	"encoding/json"
	"reflect"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"freeman/internal/tool"
)

// TestFlattenResultLeavesInvocationMetadataZero は A-TS-16 の契約を確認する。
//
// flattenResult は実行メタデータ（Target / Via / Origin / SearchHits）を埋めない。
// 埋めないため、MCP ツールの結果・トレース・SSE は従来と完全に一致する。
func TestFlattenResultLeavesInvocationMetadataZero(t *testing.T) {
	tests := []struct {
		name   string
		result *sdkmcp.CallToolResult
		want   tool.Outcome
	}{
		{
			name:   "成功",
			result: &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "検索結果"}}},
			want:   tool.Outcome{Text: "検索結果"},
		},
		{
			name:   "失敗",
			result: &sdkmcp.CallToolResult{IsError: true, Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "失敗"}}},
			want:   tool.Outcome{Text: "ERROR: 失敗", Failed: true},
		},
		{
			name:   "内容なし",
			result: nil,
			want:   tool.Outcome{Text: "OK: mcp__docs__read (no content)"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := flattenResult("mcp__docs__read", test.result, 0); !reflect.DeepEqual(got, test.want) {
				t.Errorf("Outcome = %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestValidateArgumentsLeavesInvocationMetadataZero は引数不正の結果にも
// 実行メタデータが入らないことを確認する（A-TS-16）。
func TestValidateArgumentsLeavesInvocationMetadataZero(t *testing.T) {
	want := tool.Outcome{
		Text:   "ERROR: mcp__docs__read: arguments は JSON オブジェクトである必要があります",
		Failed: true,
	}
	outcome, ok := validateArguments("mcp__docs__read", json.RawMessage(`[1]`))
	if ok {
		t.Fatal("配列の引数が受け付けられました")
	}
	if !reflect.DeepEqual(outcome, want) {
		t.Errorf("Outcome = %+v, want %+v", outcome, want)
	}
}
