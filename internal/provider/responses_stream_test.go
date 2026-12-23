package provider

import (
	"fmt"
	"strings"
	"testing"
)

// TestResponsesStreamTextAndToolCalls はテキストとツール呼び出しの集約を確認する（A83）。
func TestResponsesStreamTextAndToolCalls(t *testing.T) {
	var deltas []string
	var usages []Usage
	parser := newResponsesParser(
		func(delta string) error {
			deltas = append(deltas, delta)
			return nil
		},
		func(usage Usage) error {
			usages = append(usages, usage)
			return nil
		},
	)

	stream := strings.Join([]string{
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":"","status":"in_progress"}}`,
		"",
		`data: {"type":"response.output_text.delta","delta":"Hel"}`,
		"",
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"{\"command\":"}`,
		"",
		`data: {"type":"response.output_text.delta","delta":"lo"}`,
		"",
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_1","delta":"\"ls\"}"}`,
		"",
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"bash","arguments":"{\"command\":\"ls\"}","status":"completed"}}`,
		"",
		`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12,"input_tokens_details":{"cached_tokens":4},"output_tokens_details":{"reasoning_tokens":1}}}}`,
		"",
	}, "\n")

	// 1 バイトずつ投入して境界に依存しないことを確認する。
	for i := 0; i < len(stream); i++ {
		if _, err := parser.Push(stream[i : i+1]); err != nil {
			t.Fatalf("Push(%d) に失敗しました: %v", i, err)
		}
		if parser.IsFinished() && i < len(stream)-1 {
			// 終端イベントの途中で finished になるのは終端バイト以降だけのはず。
			t.Fatalf("終端バイト前に finished になりました: byte %d / %d", i, len(stream))
		}
	}
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	if !parser.IsFinished() {
		t.Fatal("IsFinished = false, want true")
	}
	if got := strings.Join(deltas, ""); got != "Hello" {
		t.Errorf("deltas = %q, want Hello", got)
	}
	if got := parser.Text(); got != "Hello" {
		t.Errorf("Text() = %q, want Hello", got)
	}
	if got := parser.FinishReason(); got != "tool_calls" {
		t.Errorf("FinishReason() = %q, want tool_calls", got)
	}
	calls := parser.ToolCalls()
	if len(calls) != 1 {
		t.Fatalf("ToolCalls 件数 = %d, want 1: %+v", len(calls), calls)
	}
	if calls[0].ID != "call_1" || calls[0].Function.Name != "bash" || calls[0].Function.Arguments != `{"command":"ls"}` {
		t.Errorf("ToolCalls[0] = %+v", calls[0])
	}
	if len(usages) != 1 {
		t.Fatalf("onUsage 呼び出し回数 = %d, want 1", len(usages))
	}
	usage := parser.Usage()
	if usage == nil {
		t.Fatal("Usage() = nil")
	}
	if usage.PromptTokens != 10 || usage.CompletionTokens != 2 || usage.TotalTokens != 12 || usage.CachedTokens != 4 || usage.ReasoningTokens != 1 {
		t.Errorf("Usage() = %+v, want 10/2/12 cached4 reasoning1", usage)
	}
}

// TestResponsesUsage は response.usage の正規化を確認する（A84）。
func TestResponsesUsage(t *testing.T) {
	raw := map[string]any{
		"input_tokens":  float64(100),
		"output_tokens": float64(30),
		"total_tokens":  float64(130),
		"input_tokens_details": map[string]any{
			"cached_tokens":      float64(40),
			"cache_write_tokens": float64(5),
		},
		"output_tokens_details": map[string]any{
			"reasoning_tokens": float64(7),
		},
	}
	usage, ok := NormalizeUsage(raw)
	if !ok {
		t.Fatal("NormalizeUsage が ok=false を返しました")
	}
	if usage.PromptTokens != 100 || usage.CompletionTokens != 30 || usage.TotalTokens != 130 {
		t.Errorf("tokens = %d/%d/%d, want 100/30/130", usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens)
	}
	if usage.CachedTokens != 40 || usage.CacheWriteTokens != 5 || usage.ReasoningTokens != 7 {
		t.Errorf("cached=%d write=%d reasoning=%d, want 40/5/7", usage.CachedTokens, usage.CacheWriteTokens, usage.ReasoningTokens)
	}
}

// TestResponsesFinishReason は終了理由の確定を確認する（A85）。
func TestResponsesFinishReason(t *testing.T) {
	tests := []struct {
		name   string
		stream string
		want   string
	}{
		{
			name:   "ツール無し完了は stop",
			stream: "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n",
			want:   "stop",
		},
		{
			name:   "max_output_tokens は length",
			stream: "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n",
			want:   "length",
		},
		{
			name:   "incomplete content_filter は content_filter",
			stream: "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"content_filter\"}}}\n\n",
			want:   "content_filter",
		},
		{
			name:   "incomplete その他は stop",
			stream: "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"unknown\"}}}\n\n",
			want:   "stop",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser := newResponsesParser(nil, nil)
			if _, err := parser.Push(tt.stream); err != nil {
				t.Fatalf("Push に失敗しました: %v", err)
			}
			if err := parser.Finish(); err != nil {
				t.Fatalf("Finish に失敗しました: %v", err)
			}
			if got := parser.FinishReason(); got != tt.want {
				t.Errorf("FinishReason() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestResponsesStreamErrors は failed / error イベントがエラーになることを確認する（A86 前半）。
func TestResponsesStreamErrors(t *testing.T) {
	t.Run("response.failed", func(t *testing.T) {
		parser := newResponsesParser(nil, nil)
		_, err := parser.Push("data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"boom secret\"}}}\n\n")
		if err == nil {
			t.Fatal("response.failed がエラーになっていません")
		}
		if !strings.Contains(err.Error(), "boom secret") {
			t.Errorf("エラーに message が含まれていません: %s", err)
		}
	})
	t.Run("error イベント", func(t *testing.T) {
		parser := newResponsesParser(nil, nil)
		_, err := parser.Push("data: {\"type\":\"error\",\"message\":\"bad thing\",\"code\":\"invalid_request\"}\n\n")
		if err == nil {
			t.Fatal("error イベントがエラーになっていません")
		}
		if !strings.Contains(err.Error(), "bad thing") {
			t.Errorf("エラーに message が含まれていません: %s", err)
		}
	})
}

// TestResponsesStreamIgnoresReasoningAndRefusal は reasoning / refusal を本文に混ぜないことを確認する。
func TestResponsesStreamIgnoresReasoningAndRefusal(t *testing.T) {
	parser := newResponsesParser(nil, nil)
	stream := strings.Join([]string{
		`data: {"type":"response.reasoning_summary_text.delta","delta":"thinking..."}`,
		"",
		`data: {"type":"response.refusal.delta","delta":"no"}`,
		"",
		`data: {"type":"response.output_text.delta","delta":"answer"}`,
		"",
		`data: {"type":"response.completed","response":{"status":"completed"}}`,
		"",
	}, "\n")
	if _, err := parser.Push(stream); err != nil {
		t.Fatalf("Push に失敗しました: %v", err)
	}
	if got := parser.Text(); got != "answer" {
		t.Errorf("Text() = %q, want answer", got)
	}
}

// TestResponsesStreamToolCallsLimit は上限（32 件）までは受け付けることと、
// 超える呼び出しがエラーになることを確認する（Chat と同じ上限）。
func TestResponsesStreamToolCallsLimit(t *testing.T) {
	build := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "data: {\"type\":\"response.output_item.added\",\"output_index\":%d,\"item\":{\"type\":\"function_call\",\"id\":\"fc_%d\",\"call_id\":\"call_%d\",\"name\":\"bash\",\"arguments\":\"{}\",\"status\":\"in_progress\"}}\n\n", i, i, i)
		}
		b.WriteString(`data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n")
		return b.String()
	}

	parser := newResponsesParser(nil, nil)
	if _, err := parser.Push(build(maxToolCallsPerResponse)); err != nil {
		t.Fatalf("%d 件のツール呼び出しは受理されるはずです: %v", maxToolCallsPerResponse, err)
	}
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	calls := parser.ToolCalls()
	if len(calls) != maxToolCallsPerResponse {
		t.Fatalf("ToolCalls 件数 = %d, want %d", len(calls), maxToolCallsPerResponse)
	}
	if calls[0].ID != "call_0" || calls[len(calls)-1].ID != "call_31" {
		t.Errorf("ToolCalls の順序が保持されていません: %+v ... %+v", calls[0], calls[len(calls)-1])
	}

	over := newResponsesParser(nil, nil)
	if _, err := over.Push(build(maxToolCallsPerResponse + 1)); err == nil {
		t.Fatal("上限を超えるツール呼び出しが受理されています")
	} else if !strings.Contains(err.Error(), "多すぎます") {
		t.Errorf("エラー = %q, want ツール呼び出しが多すぎます を含む", err)
	}
}

// TestResponsesStreamRejectsOversizedArguments は大きすぎる arguments を拒否することを確認する。
func TestResponsesStreamRejectsOversizedArguments(t *testing.T) {
	parser := newResponsesParser(nil, nil)
	big := strings.Repeat("x", maxToolArgumentBytes+1)
	stream := "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":\"" + big + "\"}\n\n"
	if _, err := parser.Push(stream); err == nil {
		t.Fatal("大きすぎる arguments が受理されています")
	}
}
