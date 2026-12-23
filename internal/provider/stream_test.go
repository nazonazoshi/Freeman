package provider

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"freeman/internal/transcript"
)

// TestSSEParserAccumulatesDeltasToolCallsAndUsage は 1 バイトずつの Push でも
// delta / tool_calls / usage を蓄積できることを確認する（A20 のパーサ部分）。
func TestSSEParserAccumulatesDeltasToolCallsAndUsage(t *testing.T) {
	var deltas []string
	var usages []Usage
	parser := newSSEParser(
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
		": keep-alive",
		"",
		`data: {"choices":[{"delta":{"role":"assistant","content":"Hel"}}]}`,
		"",
		`data: {"choices":[{"delta":{"content":"lo"}}]}`,
		"",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash","arguments":"{\"command\":"}}]}}]}`,
		"",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]}}]}`,
		"",
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		"",
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12,"prompt_tokens_details":{"cached_tokens":4}}}`,
		"",
		"data: [DONE]",
		"",
	}, "\n")

	for index := 0; index < len(stream); index++ {
		if _, err := parser.Push(stream[index : index+1]); err != nil {
			t.Fatalf("Push(%d) に失敗しました: %v", index, err)
		}
		if parser.IsFinished() && index < len(stream)-1 {
			t.Fatalf("最後のチャンクより前に [DONE] を検出しました: index=%d", index)
		}
	}
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	if !parser.IsFinished() {
		t.Error("[DONE] を検出できていません")
	}

	if got := strings.Join(deltas, "|"); got != "Hel|lo" {
		t.Errorf("delta = %q, want %q", got, "Hel|lo")
	}
	if got := parser.Text(); got != "Hello" {
		t.Errorf("Text() = %q, want %q", got, "Hello")
	}
	if got := parser.FinishReason(); got != "tool_calls" {
		t.Errorf("FinishReason() = %q, want tool_calls", got)
	}

	calls := parser.ToolCalls()
	if len(calls) != 1 {
		t.Fatalf("ToolCalls の件数 = %d, want 1", len(calls))
	}
	if calls[0].ID != "call_1" || calls[0].Type != "function" ||
		calls[0].Function.Name != "bash" || calls[0].Function.Arguments != `{"command":"ls"}` {
		t.Errorf("ToolCalls[0] = %+v", calls[0])
	}

	if len(usages) != 1 {
		t.Fatalf("usage の通知回数 = %d, want 1", len(usages))
	}
	usage := usages[0]
	if usage.PromptTokens != 10 || usage.CompletionTokens != 2 || usage.TotalTokens != 12 {
		t.Errorf("usage = %+v", usage)
	}
	if usage.CachedTokens != 4 {
		t.Errorf("CachedTokens = %d, want 4", usage.CachedTokens)
	}
	if usage.CostKnown {
		t.Error("cost が無いのに CostKnown が true です")
	}
}

// TestSSEParserIgnoresCommentsForData はコメント行だけのチャンクを無データとして扱う（R-PRV-4）。
func TestSSEParserIgnoresCommentsForData(t *testing.T) {
	parser := newSSEParser(nil, nil)
	dataReceived, err := parser.Push(": heartbeat\n\n")
	if err != nil {
		t.Fatalf("Push に失敗しました: %v", err)
	}
	if dataReceived {
		t.Error("コメント行をデータとして扱っています")
	}

	dataReceived, err = parser.Push("data: {\"choices\":[]}\n\n")
	if err != nil {
		t.Fatalf("Push に失敗しました: %v", err)
	}
	if !dataReceived {
		t.Error("data 行をデータとして扱っていません")
	}
}

// TestSSEParserHandlesCRLFAndSplitEvents は CRLF とチャンク境界の分割を扱えることを確認する。
func TestSSEParserHandlesCRLFAndSplitEvents(t *testing.T) {
	var deltas []string
	parser := newSSEParser(func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	}, nil)

	chunks := []string{
		"data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\r",
		"\n\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"b\"}}]}\r",
		"\n\r\n",
	}
	for _, chunk := range chunks {
		if _, err := parser.Push(chunk); err != nil {
			t.Fatalf("Push に失敗しました: %v", err)
		}
	}
	if got := strings.Join(deltas, ""); got != "ab" {
		t.Errorf("delta = %q, want ab", got)
	}
}

// TestSSEParserRejectsUpstreamErrorEvent はストリーム内のエラーイベントを失敗にする。
func TestSSEParserRejectsUpstreamErrorEvent(t *testing.T) {
	parser := newSSEParser(nil, nil)
	parser.sanitize = func(value string) string { return strings.ReplaceAll(value, "oc_sk_secret", "[REDACTED]") }
	_, err := parser.Push("data: {\"error\":{\"message\":\"bad key oc_sk_secret\",\"code\":\"invalid_api_key\"}}\n\n")
	if err == nil {
		t.Fatal("エラーイベントを受理しています")
	}
	if strings.Contains(err.Error(), "oc_sk_secret") {
		t.Errorf("エラーに API キーが残っています: %v", err)
	}
}

// TestSSEParserRejectsInvalidJSON は JSON でないイベントを失敗にする。
func TestSSEParserRejectsInvalidJSON(t *testing.T) {
	parser := newSSEParser(nil, nil)
	if _, err := parser.Push("data: {not json}\n\n"); err == nil {
		t.Fatal("不正な JSON を受理しています")
	}
}

// TestBuildMessagesAddsCacheControlToFirstAndLast は A28 の 2 箇所だけに付くことを確認する。
func TestBuildMessagesAddsCacheControlToFirstAndLast(t *testing.T) {
	messages := []transcript.Message{
		{Role: "user", Content: transcript.TextContent("hello")},
		{
			Role:    "assistant",
			Content: transcript.TextContent(""),
			ToolCalls: []transcript.ToolCall{{
				ID: "call_1", Function: transcript.ToolFunction{Name: "bash", Arguments: `{}`},
			}},
		},
	}

	built := buildMessages("system prompt", messages, true, replayTarget{})
	encoded, err := encodeJSON(built)
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}
	if count := strings.Count(string(encoded), `"cache_control"`); count != 2 {
		t.Fatalf("cache_control の数 = %d, want 2: %s", count, encoded)
	}
	// 先頭は system メッセージで、そこに cache_control が付く。
	if built[0].Role != "system" {
		t.Fatalf("先頭メッセージの role = %q, want system", built[0].Role)
	}
	firstParts, ok := built[0].Content.([]wirePart)
	if !ok || len(firstParts) != 1 || firstParts[0].CacheControl == nil ||
		firstParts[0].CacheControl.Type != cacheControlType {
		t.Errorf("system メッセージに cache_control がありません: %#v", built[0].Content)
	}
	if _, ok := built[1].Content.([]wirePart); !ok {
		t.Error("末尾メッセージが part 配列になっていません")
	}
	// tool_calls だけの assistant は content を null にし、cache_control を付けない。
	if built[2].Content != nil {
		t.Errorf("空 content の assistant に content が入っています: %#v", built[2].Content)
	}

	withoutCache := buildMessages("system prompt", messages, false, replayTarget{})
	encodedWithout, err := encodeJSON(withoutCache)
	if err != nil {
		t.Fatalf("JSON 変換に失敗しました: %v", err)
	}
	if strings.Contains(string(encodedWithout), "cache_control") {
		t.Error("cacheControl=false なのに cache_control が付いています")
	}
	if text, ok := withoutCache[0].Content.(string); !ok || text != "system prompt" {
		t.Errorf("cacheControl=false の system content = %#v", withoutCache[0].Content)
	}

	// system が空なら system メッセージを送らず、先頭のブレークポイントは最初のメッセージになる。
	withoutSystem := buildMessages("", messages, true, replayTarget{})
	if len(withoutSystem) != len(messages) || withoutSystem[0].Role != "user" {
		t.Fatalf("system 無しのメッセージ列が不正です: %#v", withoutSystem)
	}
	firstUser, ok := withoutSystem[0].Content.([]wirePart)
	if !ok || firstUser[0].CacheControl == nil {
		t.Errorf("system 無しで先頭メッセージに cache_control がありません: %#v", withoutSystem[0].Content)
	}
}

// TestSSEParserToolCallsLimit は 9 件目以降も上限（32 件）までは受け付けることと、
// 上限を超える 33 件目がエラーになることを確認する。
func TestSSEParserToolCallsLimit(t *testing.T) {
	parser := newSSEParser(nil, nil)
	var b strings.Builder
	for i := range maxToolCallsPerResponse {
		fmt.Fprintf(&b, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":\"call_%d\",\"function\":{\"name\":\"bash\",\"arguments\":\"{}\"}}]}}]}\n\n", i, i)
	}
	b.WriteString(`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n")
	b.WriteString("data: [DONE]\n\n")
	if _, err := parser.Push(b.String()); err != nil {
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

	over := newSSEParser(nil, nil)
	var ob strings.Builder
	for i := range maxToolCallsPerResponse + 1 {
		fmt.Fprintf(&ob, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":\"call_%d\",\"function\":{\"name\":\"bash\",\"arguments\":\"{}\"}}]}}]}\n\n", i, i)
	}
	if _, err := over.Push(ob.String()); err == nil {
		t.Fatal("上限を超えるツール呼び出しが受理されています")
	} else if !strings.Contains(err.Error(), "多すぎます") {
		t.Errorf("エラー = %q, want ツール呼び出しが多すぎます を含む", err)
	}
}

// TestBuildMessagesKeepsPartsAndToolResult は画像 part と tool 結果の対応を保つことを確認する。
func TestBuildMessagesKeepsPartsAndToolResult(t *testing.T) {
	messages := []transcript.Message{
		{
			Role: "user",
			Content: transcript.PartsContent(
				transcript.Part{Type: "text", Text: "見て"},
				transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: "data:image/png;base64,QQ=="}},
			),
		},
		{Role: "tool", Content: transcript.TextContent("ok"), ToolCallID: "call_1"},
	}
	built := buildMessages("", messages, false, replayTarget{})
	if len(built) != 2 {
		t.Fatalf("メッセージ数 = %d, want 2", len(built))
	}
	parts, ok := built[0].Content.([]wirePart)
	if !ok || len(parts) != 2 || parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,QQ==" {
		t.Errorf("画像 part が保持されていません: %#v", built[0].Content)
	}
	if built[1].ToolCallID != "call_1" || built[1].Role != "tool" {
		t.Errorf("tool 結果の対応が壊れています: %+v", built[1])
	}
}

// pushSSE は data 行を 1 つずつ Push してパーサへ流す。
func pushSSE(t *testing.T, parser *sseParser, payloads ...string) {
	t.Helper()
	for _, payload := range payloads {
		if _, err := parser.Push("data: " + payload + "\n\n"); err != nil {
			t.Fatalf("Push に失敗しました: %v", err)
		}
	}
}

// TestSSEParserReasoningContent は delta.reasoning_content を蓄積し、
// 本文（Text / onDelta）に混ぜないことを確認する。
func TestSSEParserReasoningContent(t *testing.T) {
	var deltas []string
	parser := newSSEParser(func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	}, nil)
	pushSSE(t, parser,
		`{"choices":[{"delta":{"reasoning_content":"考えて"}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"います"}}]}`,
		`{"choices":[{"delta":{"content":"回答"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		"[DONE]",
	)
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	text, field := parser.Reasoning()
	if text != "考えています" {
		t.Errorf("Reasoning = %q, want 考えています", text)
	}
	if field != "reasoning_content" {
		t.Errorf("ReasoningField = %q, want reasoning_content", field)
	}
	if parser.Text() != "回答" {
		t.Errorf("Text = %q, want 回答（推論内容が混ざっています）", parser.Text())
	}
	if strings.Join(deltas, "") != "回答" {
		t.Errorf("onDelta の合計 = %q, want 回答", strings.Join(deltas, ""))
	}
}

// TestSSEParserReasoningFieldPriority は reasoning / reasoning_text も受け取り、
// 複数フィールドで同じ内容が届いた場合は最初のフィールドだけを使うことを確認する。
func TestSSEParserReasoningFieldPriority(t *testing.T) {
	// reasoning_content が最初に来た場合は reasoning は無視する。
	first := newSSEParser(nil, nil)
	pushSSE(t, first,
		`{"choices":[{"delta":{"reasoning_content":"A","reasoning":"B"}}]}`,
		`{"choices":[{"delta":{"reasoning":"C"}}]}`,
		"[DONE]",
	)
	if err := first.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	text, field := first.Reasoning()
	if text != "A" || field != "reasoning_content" {
		t.Errorf("最初のフィールドが固定されていません: text=%q field=%q, want A / reasoning_content", text, field)
	}

	// reasoning_content が無ければ reasoning を使う。
	second := newSSEParser(nil, nil)
	pushSSE(t, second, `{"choices":[{"delta":{"reasoning":"B"}}]}`, "[DONE]")
	if err := second.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	text, field = second.Reasoning()
	if text != "B" || field != "reasoning" {
		t.Errorf("reasoning が蓄積されていません: text=%q field=%q, want B / reasoning", text, field)
	}

	// reasoning_text も受け取る。
	third := newSSEParser(nil, nil)
	pushSSE(t, third, `{"choices":[{"delta":{"reasoning_text":"C"}}]}`, "[DONE]")
	if err := third.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	text, field = third.Reasoning()
	if text != "C" || field != "reasoning_text" {
		t.Errorf("reasoning_text が蓄積されていません: text=%q field=%q, want C / reasoning_text", text, field)
	}
}

// TestSSEParserReasoningIgnoresNonStringAndBlank は文字列以外の値と空白だけの値を
// 無視してエラーにしないことを確認する。
func TestSSEParserReasoningIgnoresNonStringAndBlank(t *testing.T) {
	parser := newSSEParser(nil, nil)
	pushSSE(t, parser,
		`{"choices":[{"delta":{"reasoning_content":{"text":"obj"}}}]}`,
		`{"choices":[{"delta":{"reasoning_content":123}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"   \t"}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"実"}}]}`,
		"[DONE]",
	)
	if err := parser.Finish(); err != nil {
		t.Fatalf("文字列以外の値でエラーになりました: %v", err)
	}
	// 空白だけの delta も蓄積されるが、Reasoning() では空白だけなら空として返す。
	// 実データが空白+「実」でも、TrimSpace で非空なら全文が返る。
	text, field := parser.Reasoning()
	if text != "   \t実" || field != "reasoning_content" {
		t.Errorf("Reasoning = %q / %q, want \"   \\t実\" / reasoning_content", text, field)
	}
}

// TestSSEParserReasoningOverflow は上限超過で推論内容を破棄し、以降も蓄積しないことを確認する。
func TestSSEParserReasoningOverflow(t *testing.T) {
	overflows := 0
	parser := newSSEParser(nil, nil)
	parser.onReasoningOverflow = func() { overflows++ }
	// maxReasoningBytes は 8 MiB。3 MiB（"あ" は 3 バイト）ずつ 3 回で超える。
	chunk := strings.Repeat("あ", 1<<20)
	pushSSE(t, parser, `{"choices":[{"delta":{"reasoning_content":"手前"}}]}`)
	pushSSE(t, parser, `{"choices":[{"delta":{"reasoning_content":"`+chunk+`"}}]}`)
	pushSSE(t, parser, `{"choices":[{"delta":{"reasoning_content":"`+chunk+`"}}]}`)
	pushSSE(t, parser, `{"choices":[{"delta":{"reasoning_content":"`+chunk+`"}}]}`)
	pushSSE(t, parser, `{"choices":[{"delta":{"reasoning_content":"後"}}]}`, "[DONE]")
	if err := parser.Finish(); err != nil {
		t.Fatalf("Finish に失敗しました: %v", err)
	}
	text, _ := parser.Reasoning()
	if text != "" {
		t.Errorf("上限超過後に推論内容が残っています: %d 文字", len(text))
	}
	if overflows != 1 {
		t.Errorf("onReasoningOverflow の呼び出し = %d, want 1", overflows)
	}
}

// TestSSEParserUpstreamErrorRetryable は Chat Completions SSE のエラーイベントで
// 一時エラー（502 等）のみ ErrStreamRetryable が付くことを確認する。
func TestSSEParserUpstreamErrorRetryable(t *testing.T) {
	tests := []struct {
		name         string
		payload      string
		retryable    []string
		nonRetryable []string
		wantRetry    bool
		wantOverflow bool
	}{
		{
			name:      "502 は再試行可能",
			payload:   `{"error":{"message":"The model provider failed while generating this response.","code":502}}`,
			wantRetry: true,
		},
		{
			name:      "400 は非再試行",
			payload:   `{"error":{"message":"invalid request","code":"400"}}`,
			wantRetry: false,
		},
		{
			name:         "コンテキスト超過は常に非再試行",
			payload:      `{"error":{"message":"maximum context length exceeded","code":"502"}}`,
			wantRetry:    false,
			wantOverflow: true,
		},
		{
			name:      "既定の再試行パターンに一致",
			payload:   `{"error":{"message":"The service is temporarily unavailable"}}`,
			wantRetry: true,
		},
		{
			name:      "カスタム再試行パターンで置き換え",
			payload:   `{"error":{"message":"overloaded right now"}}`,
			retryable: []string{"overloaded"},
			wantRetry: true,
		},
		{
			name:      "カスタム再試行パターン外は非再試行",
			payload:   `{"error":{"message":"upstream hiccup"}}`,
			retryable: []string{"overloaded"},
			wantRetry: false,
		},
		{
			name:         "除外パターンが数値 code 502 より優先",
			payload:      `{"error":{"message":"billing account disabled","code":502}}`,
			nonRetryable: []string{"billing"},
			wantRetry:    false,
		},
		{
			name:      "既定の除外パターンが 429 より優先",
			payload:   `{"error":{"message":"quota exceeded","code":"429"}}`,
			wantRetry: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var parser *sseParser
			if tc.retryable != nil || tc.nonRetryable != nil {
				retryable, nonRetryable := resolveStreamRetryPatterns(tc.retryable, tc.nonRetryable)
				parser = newSSEParserWithPatterns(nil, nil, retryable, nonRetryable)
			} else {
				parser = newSSEParser(nil, nil)
			}
			_, err := parser.Push("data: " + tc.payload + "\n\n")
			if err == nil {
				t.Fatal("エラーが返りませんでした")
			}
			if got := errors.Is(err, ErrStreamRetryable); got != tc.wantRetry {
				t.Errorf("errors.Is(ErrStreamRetryable) = %v, want %v (err=%v)", got, tc.wantRetry, err)
			}
			if got := errors.Is(err, ErrContextOverflow); got != tc.wantOverflow {
				t.Errorf("errors.Is(ErrContextOverflow) = %v, want %v (err=%v)", got, tc.wantOverflow, err)
			}
		})
	}
}

// TestResponsesParserErrorRetryable は Responses SSE の response.failed / error イベントに
// 同じ再試行判定が効くことを確認する。
func TestResponsesParserErrorRetryable(t *testing.T) {
	tests := []struct {
		name      string
		payload   string
		wantRetry bool
	}{
		{
			name:      "response.failed 502 は再試行可能",
			payload:   `{"type":"response.failed","response":{"error":{"message":"bad gateway","code":502}}}`,
			wantRetry: true,
		},
		{
			name:      "error イベント 503 は再試行可能",
			payload:   `{"type":"error","message":"service unavailable","code":"503"}`,
			wantRetry: true,
		},
		{
			name:      "response.failed 400 は非再試行",
			payload:   `{"type":"response.failed","response":{"error":{"message":"invalid input","code":"400"}}}`,
			wantRetry: false,
		},
		{
			name:      "error イベントの quota exceeded は非再試行",
			payload:   `{"type":"error","message":"quota exceeded","code":"429"}`,
			wantRetry: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parser := newResponsesParser(nil, nil)
			_, err := parser.Push("data: " + tc.payload + "\n\n")
			if err == nil {
				t.Fatal("エラーが返りませんでした")
			}
			if got := errors.Is(err, ErrStreamRetryable); got != tc.wantRetry {
				t.Errorf("errors.Is(ErrStreamRetryable) = %v, want %v (err=%v)", got, tc.wantRetry, err)
			}
		})
	}
}

// TestResolveStreamRetryPatterns は既定値・置き換え・追記の規則を確認する。
func TestResolveStreamRetryPatterns(t *testing.T) {
	retryDefault, nonRetryDefault := resolveStreamRetryPatterns(nil, nil)
	if len(retryDefault) != len(defaultStreamRetryablePatterns) {
		t.Errorf("空スライスの再試行パターン数 = %d, want %d", len(retryDefault), len(defaultStreamRetryablePatterns))
	}
	if len(nonRetryDefault) != len(defaultStreamNonRetryablePatterns) {
		t.Errorf("空スライスの除外パターン数 = %d, want %d", len(nonRetryDefault), len(defaultStreamNonRetryablePatterns))
	}

	retryCustom, nonRetryCustom := resolveStreamRetryPatterns([]string{"  OverLoaded  "}, []string{"Custom Block"})
	if len(retryCustom) != 1 || retryCustom[0] != "overloaded" {
		t.Errorf("置き換え後の再試行パターン = %v, want [overloaded]", retryCustom)
	}
	if len(nonRetryCustom) != len(defaultStreamNonRetryablePatterns)+1 {
		t.Errorf("追記後の除外パターン数 = %d, want %d", len(nonRetryCustom), len(defaultStreamNonRetryablePatterns)+1)
	}
	if nonRetryCustom[len(nonRetryCustom)-1] != "custom block" {
		t.Errorf("追記された除外パターン = %q, want %q", nonRetryCustom[len(nonRetryCustom)-1], "custom block")
	}
}
