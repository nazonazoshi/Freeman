package transcript_test

import (
	"strings"
	"testing"

	"freeman/internal/transcript"
)

// TestValidateToolCalls は同一応答内のツール呼び出し検証を確認する（R-PRV-14）。
func TestValidateToolCalls(t *testing.T) {
	valid := []transcript.ToolCall{
		{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"ls"}`}},
		{ID: "call_2", Type: "function", Function: transcript.ToolFunction{Name: "ping", Arguments: `{}`}},
	}
	if err := transcript.ValidateToolCalls(valid); err != nil {
		t.Fatalf("有効な呼び出しで失敗しました: %v", err)
	}

	tests := []struct {
		name  string
		calls []transcript.ToolCall
		want  string
	}{
		{
			name:  "id が空",
			calls: []transcript.ToolCall{{Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}}},
			want:  "id が空",
		},
		{
			name:  "type が function 以外",
			calls: []transcript.ToolCall{{ID: "call_1", Type: "other", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}}},
			want:  "type が function",
		},
		{
			name:  "name が空",
			calls: []transcript.ToolCall{{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Arguments: "{}"}}},
			want:  "function.name が空",
		},
		{
			name:  "arguments が JSON ではない",
			calls: []transcript.ToolCall{{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{broken"}}},
			want:  "function.arguments が JSON ではありません",
		},
		{
			name: "同一応答内で id が重複",
			calls: []transcript.ToolCall{
				{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}},
				{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}},
			},
			want: "id が重複",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := transcript.ValidateToolCalls(tt.calls)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ValidateToolCalls error = %v, want contains %q", err, tt.want)
			}
		})
	}
}
