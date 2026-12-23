package agent

import "testing"

// TestStatusInfoLabels はステータス情報のラベルが render の整形関数を通ることを確認する。
//
// 文脈長が分かれば使用率を併記し、不明なら空にして表示しない。
func TestStatusInfoLabels(t *testing.T) {
	tests := []struct {
		name          string
		usage         turnUsage
		contextWindow int
		wantPercent   string
	}{
		{name: "文脈長あり", usage: turnUsage{lastPrompt: 42000}, contextWindow: 200000, wantPercent: "21%"},
		{name: "10% 未満", usage: turnUsage{lastPrompt: 5000}, contextWindow: 200000, wantPercent: "2.5%"},
		{name: "文脈長不明", usage: turnUsage{lastPrompt: 42000}, contextWindow: 0, wantPercent: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			info := statusInfo(7, test.usage, 0, test.contextWindow)
			if info.ContextLabel != "42.0k" && test.usage.lastPrompt == 42000 {
				t.Errorf("ContextLabel = %q, want 42.0k", info.ContextLabel)
			}
			if info.ContextPercentLabel != test.wantPercent {
				t.Errorf("ContextPercentLabel = %q, want %q", info.ContextPercentLabel, test.wantPercent)
			}
		})
	}
}

// TestStatusContext は移行前のターン向けに、ステータス行から context を読めることを確認する。
func TestStatusContext(t *testing.T) {
	tests := []struct {
		name       string
		text       string
		wantTurn   int
		wantTokens int
		wantCached int
		wantOK     bool
	}{
		{
			name:       "k 表記",
			text:       "[turn 7] context 239.7k tokens (cached 239.4k) | total in 1431.4k out 1.4k | $0.00 | 45s",
			wantTurn:   7,
			wantTokens: 239700,
			wantCached: 239400,
			wantOK:     true,
		},
		{
			name:       "1 万未満",
			text:       "[turn 2] context 421 tokens (cached 0) | total in 421 out 8 | $? | 1s",
			wantTurn:   2,
			wantTokens: 421,
			wantOK:     true,
		},
		{
			name:       "新形式（ヒット率付き）",
			text:       "[turn 7] context 42.1k tokens (cached 38.4k 91%) | total in 120.3k out 8.1k | $0.42 | 3m12s",
			wantTurn:   7,
			wantTokens: 42100,
			wantCached: 38400,
			wantOK:     true,
		},
		{name: "ステータス行ではない", text: "テストして"},
		{name: "途切れている", text: "[turn 2] context 12"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			turn, tokens, cached, ok := StatusContextAndCached(test.text)
			if ok != test.wantOK {
				t.Fatalf("ok = %v, want %v", ok, test.wantOK)
			}
			if turn != test.wantTurn || tokens != test.wantTokens || cached != test.wantCached {
				t.Errorf("StatusContextAndCached() = %d, %d, %d, want %d, %d, %d", turn, tokens, cached, test.wantTurn, test.wantTokens, test.wantCached)
			}
		})
	}
}

// TestToolKind は、ツール名と引数から表示用の種別を決めることを確認する。
func TestToolKind(t *testing.T) {
	tests := []struct {
		name      string
		arguments string
		want      string
	}{
		{"bash", `{"command":"rg -n foo ."}`, ToolKindSearch},
		{"bash", `{"command":"cd /repo && sed -n 1,10p a.go"}`, ToolKindRead},
		{"bash", `{"command":"cat a.go | head -5"}`, ToolKindRead},
		{"bash", `{"command":"go test ./..."}`, ToolKindRun},
		{"bash", `{"command":"VAR=1 rg foo"}`, ToolKindSearch},
		{"bash", `{"command":"sudo rg foo"}`, ToolKindSearch},
		{"bash", `{"command":"time go test ./..."}`, ToolKindRun},
		{"bash", `{"command":"mkdir -p tmp"}`, ToolKindEdit},
		{"edit", `{"path":"a.go"}`, ToolKindEdit},
		{"write", `{"path":"a.go"}`, ToolKindWrite},
		{"bash", `{}`, ToolKindRun},
	}
	for _, test := range tests {
		if got := ToolKind(test.name, test.arguments); got != test.want {
			t.Errorf("ToolKind(%q, %q) = %q, want %q", test.name, test.arguments, got, test.want)
		}
	}
}

// TestToolSummary はツール 1 行要約の整形を確認する。
//
// MCP ツールは引数をそのまま見せる（ツール名は見出し側が出す）。
func TestToolSummary(t *testing.T) {
	tests := []struct {
		name      string
		toolName  string
		arguments string
		want      string
	}{
		{name: "bash は description", toolName: "bash", arguments: `{"command":"ls","description":"一覧"}`, want: "一覧"},
		{name: "bash は path へ落ちる", toolName: "bash", arguments: `{"path":"a.go"}`, want: "a.go"},
		{name: "edit は path", toolName: "edit", arguments: `{"path":"a.go","old":"x"}`, want: "a.go"},
		{name: "subagent は label", toolName: "subagent", arguments: `{"task":"調べる","label":"調査"}`, want: "subagent: 調査"},
		{name: "subagent は label 無しで【無題】", toolName: "subagent", arguments: `{"task":"調べる"}`, want: "subagent: 【無題】"},
		{name: "subagent は tasks の件数", toolName: "subagent", arguments: `{"tasks":[{"task":"a"},{"task":"b"}]}`, want: "subagent: 2 tasks"},
		{name: "MCP は引数全体", toolName: "mcp__github__search_code", arguments: `{"q":"hello"}`, want: `{"q":"hello"}`},
		{name: "MCP は path より引数を優先", toolName: "mcp__docs__read", arguments: `{"path":"a.go"}`, want: `{"path":"a.go"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ToolSummary(test.toolName, test.arguments); got != test.want {
				t.Fatalf("ToolSummary(%q, %q) = %q, want %q", test.toolName, test.arguments, got, test.want)
			}
		})
	}
}

// TestToolSummaryInvoke は tool_invoke を対象ツールの要約規則で表示し、対象名を重ねないことを確認する（R-TS-9）。
func TestToolSummaryInvoke(t *testing.T) {
	tests := []struct {
		name      string
		arguments string
		want      string
	}{
		{
			name:      "オブジェクトの引数",
			arguments: `{"name":"mcp__chrome__click","arguments":{"uid":"node-1"}}`,
			want:      `{"uid":"node-1"}`,
		},
		{
			name:      "文字列の引数",
			arguments: `{"name":"mcp__chrome__click","arguments":"{\"uid\":\"node-1\"}"}`,
			want:      `{"uid":"node-1"}`,
		},
		{
			name:      "edit は直接呼び出しと同じく path",
			arguments: `{"name":"edit","arguments":{"path":"a.go","old_text":"x"}}`,
			want:      "a.go",
		},
		{
			name:      "bash は直接呼び出しと同じく description",
			arguments: `{"name":"bash","arguments":{"command":"ls","description":"一覧"}}`,
			want:      "一覧",
		},
		{
			name:      "引数の省略",
			arguments: `{"name":"mcp__chrome__take_snapshot"}`,
			want:      "",
		},
		{
			name:      "壊れた引数は全体",
			arguments: `{"name":`,
			want:      `{"name":`,
		},
		{
			name:      "subagent 対象は subagent: 要約",
			arguments: `{"name":"subagent","arguments":{"task":"調査して","label":"調査タスク"}}`,
			want:      "subagent: 調査タスク",
		},
		{
			name:      "subagent の tasks 件数",
			arguments: `{"name":"subagent","arguments":{"tasks":[{"task":"a"},{"task":"b"}]}}`,
			want:      "subagent: 2 tasks",
		},
		{
			name:      "対象名が無い",
			arguments: `{"arguments":{"a":1}}`,
			want:      `{"arguments":{"a":1}}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ToolSummary("tool_invoke", test.arguments); got != test.want {
				t.Fatalf("ToolSummary(tool_invoke, %q) = %q, want %q", test.arguments, got, test.want)
			}
		})
	}
}

// TestToolKindInvoke は tool_invoke を対象ツール名で判定することを確認する（R-TS-9）。
func TestToolKindInvoke(t *testing.T) {
	tests := []struct {
		name      string
		arguments string
		want      string
	}{
		{"MCP は実行", `{"name":"mcp__chrome__click","arguments":{}}`, ToolKindRun},
		{"bash の検索", `{"name":"bash","arguments":{"command":"rg -n foo ."}}`, ToolKindSearch},
		{"bash の文字列引数", `{"name":"bash","arguments":"{\"command\":\"cat a.go\"}"}`, ToolKindRead},
		{"edit", `{"name":"edit","arguments":{"path":"a.go"}}`, ToolKindEdit},
		{"write", `{"name":"write","arguments":{"path":"a.go"}}`, ToolKindWrite},
		{"壊れた引数", `{"name":`, ToolKindRun},
		{"入れ子の tool_invoke", `{"name":"tool_invoke","arguments":{"name":"mcp__a__b"}}`, ToolKindRun},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ToolKind("tool_invoke", test.arguments); got != test.want {
				t.Fatalf("ToolKind(tool_invoke, %q) = %q, want %q", test.arguments, got, test.want)
			}
		})
	}
}
