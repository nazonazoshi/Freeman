package tool_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"freeman/internal/shell"
	"freeman/internal/tool"
)

// newInvokeFixture は bash / edit / write / 偽 MCP ツールとメタ 2 ツールを登録した
// Registry と、その Registry を使う tool_invoke を作る。
//
// Registry には tool_invoke 自身も登録するため、先にメタ 2 を含まない Registry で
// ツールを作り、それを登録し直す（M15 の配線と同じ二段構え）。
func newInvokeFixture(t *testing.T) (*tool.Registry, *tool.Invoke) {
	t.Helper()
	echo := newFakeMCPTool("mcp__fake__echo", "fake", "Echo the arguments", `{"type":"object","properties":{"q":{"type":"string"}}}`)
	echo.outcome = tool.Outcome{Text: "echoed"}
	big := newFakeMCPTool("mcp__fake__big", "fake", "Return a lot of text", `{"type":"object"}`)
	big.outcome = tool.Outcome{Text: strings.Repeat("y", 5000)}
	fail := newFakeMCPTool("mcp__fake__fail", "fake", "Always fails", `{"type":"object"}`)
	fail.outcome = tool.Outcome{Text: "ERROR: mcp__fake__fail: boom", Failed: true, ExitCode: 2}

	base := []tool.Tool{tool.NewBash(0, shell.Spec{}), tool.NewEdit(), tool.NewWrite(), echo, big, fail}
	inner, err := tool.NewRegistry(base...)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	tools := append(slices.Clone(base),
		tool.NewSearch(inner, tool.SearchOptions{}),
		tool.NewInvoke(inner),
	)
	registry, err := tool.NewRegistry(tools...)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	return registry, tool.NewInvoke(registry)
}

// TestInvokePreservesImages は内側ツールの画像が tool_invoke と Registry を素通しすることを確認する。
func TestInvokePreservesImages(t *testing.T) {
	registry, invoke := newInvokeFixture(t)
	item, ok := registry.Lookup("mcp__fake__echo")
	if !ok {
		t.Fatal("mcp__fake__echo が登録されていません")
	}
	fake, ok := item.(*fakeMCPTool)
	if !ok {
		t.Fatalf("ツールの型 = %T", item)
	}
	want := []tool.Image{{MIMEType: "image/png", Data: []byte{1, 2, 3}}}
	fake.outcome = tool.Outcome{Text: "with image", Images: want}

	outcome := executeOutcome(t, invoke, bashExec(t), `{"name":"mcp__fake__echo","arguments":{}}`)
	if len(outcome.Images) != 1 || outcome.Images[0].MIMEType != "image/png" || string(outcome.Images[0].Data) != string(want[0].Data) {
		t.Fatalf("tool_invoke の画像 = %+v, want %+v", outcome.Images, want)
	}
	result, err := registry.Execute(t.Context(), "mcp__fake__echo", `{}`, bashExec(t))
	if err != nil {
		t.Fatalf("Registry 実行に失敗しました: %v", err)
	}
	if len(result.Images) != 1 {
		t.Fatalf("Registry の画像 = %+v, want 1 件", result.Images)
	}
}

// TestInvokeDefinition は tool_invoke の定義が §13.3.2 と一致することを確認する。
func TestInvokeDefinition(t *testing.T) {
	_, invoke := newInvokeFixture(t)
	definition := invoke.Definition()
	if definition.Name != "tool_invoke" {
		t.Fatalf("名前 = %q, want tool_invoke", definition.Name)
	}
	if !strings.Contains(definition.Description, "tool_search first") {
		t.Errorf("説明が検索を促していません: %s", definition.Description)
	}
	if !strings.Contains(string(definition.Parameters), `"required": ["name"]`) &&
		!strings.Contains(string(definition.Parameters), `"required":["name"]`) {
		t.Errorf("required が name ではありません: %s", definition.Parameters)
	}
}

// TestInvokeObjectArguments は arguments のオブジェクトをそのまま渡すことを確認する。
func TestInvokeObjectArguments(t *testing.T) {
	registry, invoke := newInvokeFixture(t)
	outcome := executeOutcome(t, invoke, bashExec(t),
		`{"name":"mcp__fake__echo","arguments":{"q":"hello"}}`)
	if outcome.Failed {
		t.Fatalf("失敗しました: %s", outcome.Text)
	}
	if outcome.Text != "echoed" {
		t.Fatalf("本文 = %q, want echoed", outcome.Text)
	}
	if outcome.Target != "mcp__fake__echo" || outcome.Via != "tool_invoke" {
		t.Fatalf("メタデータ = %+v", outcome)
	}
	if outcome.Origin.MCP == nil || outcome.Origin.MCP.Server != "fake" {
		t.Fatalf("Origin = %+v", outcome.Origin)
	}
	if len(outcome.SearchHits) != 0 {
		t.Errorf("SearchHits を引き継いでいます: %v", outcome.SearchHits)
	}

	item, ok := registry.Lookup("mcp__fake__echo")
	if !ok {
		t.Fatal("mcp__fake__echo が登録されていません")
	}
	fake, ok := item.(*fakeMCPTool)
	if !ok {
		t.Fatalf("ツールの型 = %T", item)
	}
	if string(fake.lastArgs) != `{"q":"hello"}` {
		t.Errorf("対象が受け取った引数 = %s", fake.lastArgs)
	}
}

// TestInvokeStringArguments はオブジェクトを表す文字列も受け付けることを確認する（R-TS-20）。
func TestInvokeStringArguments(t *testing.T) {
	registry, invoke := newInvokeFixture(t)
	outcome := executeOutcome(t, invoke, bashExec(t),
		`{"name":"mcp__fake__echo","arguments":"{\"q\":\"hello\"}"}`)
	if outcome.Failed {
		t.Fatalf("失敗しました: %s", outcome.Text)
	}
	item, _ := registry.Lookup("mcp__fake__echo")
	if fake, ok := item.(*fakeMCPTool); ok {
		if string(fake.lastArgs) != `{"q":"hello"}` {
			t.Errorf("対象が受け取った引数 = %s", fake.lastArgs)
		}
	}
}

// TestInvokeOmitsArguments は arguments 省略時に {} を渡すことを確認する（R-TS-5）。
func TestInvokeOmitsArguments(t *testing.T) {
	registry, invoke := newInvokeFixture(t)
	outcome := executeOutcome(t, invoke, bashExec(t), `{"name":"mcp__fake__echo"}`)
	if outcome.Failed {
		t.Fatalf("失敗しました: %s", outcome.Text)
	}
	item, _ := registry.Lookup("mcp__fake__echo")
	if fake, ok := item.(*fakeMCPTool); ok {
		if string(fake.lastArgs) != `{}` {
			t.Errorf("対象が受け取った引数 = %s, want {}", fake.lastArgs)
		}
	}
}

// TestInvokeRejectsNonObjectArguments は非オブジェクトの arguments を実行せずに拒否することを
// 確認する（R-TS-5）。
func TestInvokeRejectsNonObjectArguments(t *testing.T) {
	registry, invoke := newInvokeFixture(t)
	tests := []struct {
		name      string
		arguments string
	}{
		{name: "配列", arguments: `{"name":"mcp__fake__echo","arguments":[1,2]}`},
		{name: "数値", arguments: `{"name":"mcp__fake__echo","arguments":42}`},
		{name: "オブジェクトでない文字列", arguments: `{"name":"mcp__fake__echo","arguments":"[\"a\"]"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outcome := executeOutcome(t, invoke, bashExec(t), test.arguments)
			if !outcome.Failed {
				t.Fatalf("失敗していません: %+v", outcome)
			}
			want := "ERROR: tool_invoke: arguments は JSON オブジェクトである必要があります"
			if outcome.Text != want {
				t.Fatalf("本文 = %q, want %q", outcome.Text, want)
			}
		})
	}
	// 拒否された呼び出しが対象へ届いていないこと。
	item, _ := registry.Lookup("mcp__fake__echo")
	if fake, ok := item.(*fakeMCPTool); ok && fake.lastArgs != nil {
		t.Errorf("拒否したのに実行されています: %s", fake.lastArgs)
	}
}

// TestInvokeUnknownToolShowsCandidates は未知名の候補提示を確認する（R-TS-6）。
func TestInvokeUnknownToolShowsCandidates(t *testing.T) {
	_, invoke := newInvokeFixture(t)
	outcome := executeOutcome(t, invoke, bashExec(t), `{"name":"mcp__fake__missing"}`)
	if !outcome.Failed {
		t.Fatalf("失敗していません: %+v", outcome)
	}
	if !strings.HasPrefix(outcome.Text, `ERROR: tool_invoke: unknown tool "mcp__fake__missing"`) {
		t.Fatalf("本文 = %q", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "Candidates:") {
		t.Fatalf("候補がありません: %s", outcome.Text)
	}
	for _, want := range []string{"mcp__fake__echo", "mcp__fake__big", "mcp__fake__fail"} {
		if !strings.Contains(outcome.Text, want) {
			t.Errorf("候補に %s がありません: %s", want, outcome.Text)
		}
	}
	if strings.Contains(outcome.Text, "4. ") {
		t.Errorf("候補が 3 件を超えています: %s", outcome.Text)
	}
	// tool_invoke の候補表示に要約注記は付けない（R-TS-3a）。
	if strings.Contains(outcome.Text, "[Summary only:") {
		t.Errorf("候補に要約注記が付いています: %s", outcome.Text)
	}
	if len(outcome.SearchHits) != 0 {
		t.Errorf("SearchHits が入っています: %v", outcome.SearchHits)
	}
}

// TestInvokeRejectsNonTargetTools はメタ 2 だけを実行しないことを確認する（R-TS-6a / A-TS-12）。
func TestInvokeRejectsNonTargetTools(t *testing.T) {
	_, invoke := newInvokeFixture(t)
	for _, name := range []string{"tool_search", "tool_invoke"} {
		outcome := executeOutcome(t, invoke, bashExec(t), `{"name":"`+name+`"}`)
		want := `ERROR: tool_invoke: "` + name + `" cannot be invoked via tool_invoke`
		if !outcome.Failed || outcome.Text != want {
			t.Errorf("%s の結果 = %+v, want %q", name, outcome, want)
		}
	}
}

// TestInvokeExecutesBuiltinTools は組み込みツールが tool_invoke から
// 実行でき、メタデータがターゲット名で残ることを確認する。
func TestInvokeExecutesBuiltinTools(t *testing.T) {
	_, invoke := newInvokeFixture(t)
	execCtx := bashExec(t)
	outcome := executeOutcome(t, invoke, execCtx,
		`{"name":"edit","arguments":{"path":"nope.txt","old_text":"a","new_text":"b"}}`)
	if !outcome.Failed || !strings.Contains(outcome.Text, "file not found") {
		t.Fatalf("組み込み実行の結果 = %+v, want edit の失敗結果", outcome)
	}
	if outcome.Target != "edit" || outcome.Via != "tool_invoke" {
		t.Fatalf("メタデータ = %+v, want Target=edit Via=tool_invoke", outcome)
	}
	if outcome.Origin.MCP != nil {
		t.Fatalf("組み込みの Origin = %+v, want MCP nil", outcome.Origin)
	}
}

// TestInvokeInheritsResultMetadata は内側の結果を引き継ぎ、Registry 経由でも
// 全文保存が対象ツール名で行われることを確認する（R-TS-7 / R-TS-9 / R-TS-21 / A-TS-7）。
func TestInvokeInheritsResultMetadata(t *testing.T) {
	registry, _ := newInvokeFixture(t)
	execCtx := bashExec(t)
	execCtx.OutputMaxChars = 200

	result, err := registry.Execute(t.Context(), "tool_invoke",
		`{"name":"mcp__fake__big","arguments":{}}`, execCtx)
	if err != nil {
		t.Fatalf("実行に失敗しました: %v", err)
	}
	if result.Failed {
		t.Fatalf("失敗しました: %s", result.Text)
	}
	if !result.Truncated {
		t.Fatalf("切り詰められていません: %+v", result)
	}
	wantPath := filepath.Join(execCtx.SessionDir, "outputs", "1-1-mcp__fake__big.txt")
	if result.FullOutputPath != wantPath {
		t.Fatalf("全文パス = %q, want %q", result.FullOutputPath, wantPath)
	}
	if result.Target != "mcp__fake__big" || result.Via != "tool_invoke" {
		t.Fatalf("メタデータ = %+v", result)
	}
	if result.Origin.MCP == nil || result.Origin.MCP.Server != "fake" {
		t.Fatalf("Origin = %+v", result.Origin)
	}
	if len([]rune(result.Text)) > execCtx.OutputMaxChars {
		t.Errorf("返却文字数 = %d, want <= %d", len([]rune(result.Text)), execCtx.OutputMaxChars)
	}
	if !strings.Contains(result.Text, "…[truncated; full output: "+wantPath) {
		t.Errorf("本文に全文パスがありません: %s", result.Text)
	}
	data, readErr := os.ReadFile(wantPath)
	if readErr != nil {
		t.Fatalf("全文を読めませんでした: %v", readErr)
	}
	if len(data) != 5000 {
		t.Errorf("全文の長さ = %d, want 5000", len(data))
	}
}

// TestInvokeKeepsInnerFailure は内側の ERROR: 接頭辞・Failed・ExitCode が残ることを確認する。
func TestInvokeKeepsInnerFailure(t *testing.T) {
	registry, _ := newInvokeFixture(t)
	result, err := registry.Execute(t.Context(), "tool_invoke", `{"name":"mcp__fake__fail"}`, bashExec(t))
	if err != nil {
		t.Fatalf("実行に失敗しました: %v", err)
	}
	if !result.Failed || result.ExitCode != 2 {
		t.Fatalf("結果 = %+v, want 失敗 exit 2", result)
	}
	if result.Text != "ERROR: mcp__fake__fail: boom" {
		t.Fatalf("本文 = %q", result.Text)
	}
	if result.Target != "mcp__fake__fail" || result.Via != "tool_invoke" {
		t.Fatalf("メタデータ = %+v", result)
	}
}

// TestInvokeWrapsInnerError は内側の実装上のエラーを ERROR 結果にしてターンを継続することを
// 確認する（R-TS-22）。
func TestInvokeWrapsInnerError(t *testing.T) {
	registry, invoke := newInvokeFixture(t)
	// SessionDir をファイルにして全文保存を失敗させる。
	dir := t.TempDir()
	notDir := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatalf("ファイルの作成に失敗しました: %v", err)
	}
	execCtx := tool.ExecContext{CWD: dir, SessionDir: notDir, Turn: 1, Seq: 1, OutputMaxChars: 2000}

	outcome := executeOutcome(t, invoke, execCtx, `{"name":"mcp__fake__big"}`)
	if !outcome.Failed {
		t.Fatalf("失敗していません: %+v", outcome)
	}
	if !strings.HasPrefix(outcome.Text, "ERROR: mcp__fake__big: ") {
		t.Fatalf("本文 = %q", outcome.Text)
	}

	// Registry 経由でもターンを継続できる（error を返さない）。
	result, err := registry.Execute(t.Context(), "tool_invoke", `{"name":"mcp__fake__big"}`, execCtx)
	if err != nil {
		t.Fatalf("外へ error が漏れています: %v", err)
	}
	if !result.Failed || !strings.HasPrefix(result.Text, "ERROR: mcp__fake__big: ") {
		t.Fatalf("結果 = %+v", result)
	}
}

// TestInvokeArgumentsRequiredName は name の検証を確認する。
func TestInvokeArgumentsRequiredName(t *testing.T) {
	_, invoke := newInvokeFixture(t)
	outcome := executeOutcome(t, invoke, bashExec(t), `{"arguments":{}}`)
	if !outcome.Failed || !strings.Contains(outcome.Text, "name is required") {
		t.Fatalf("結果 = %+v", outcome)
	}
	unknown := executeOutcome(t, invoke, bashExec(t), `{"name":"mcp__fake__echo","bogus":1}`)
	if !unknown.Failed || !strings.Contains(unknown.Text, "引数が不正です") {
		t.Fatalf("未知キーの結果 = %+v", unknown)
	}
}

// TestRegistrySavesFullOutputUnderTargetName は、外側の truncate で全文を保存するときの
// 名前が Result.Target になることを確認する（R-TS-21 / P2-2）。
//
// tool_invoke 自身の名前は使わない。Target が空なら従来どおり呼び出し名を使う。
func TestRegistrySavesFullOutputUnderTargetName(t *testing.T) {
	tests := []struct {
		name      string
		toolName  string
		target    string
		wantSaved string
	}{
		{
			name:      "Target ありは対象名",
			toolName:  "mcp__meta__relay",
			target:    "mcp__fake__big",
			wantSaved: "mcp__fake__big",
		},
		{
			name:      "Target なしは呼び出し名",
			toolName:  "mcp__meta__plain",
			target:    "",
			wantSaved: "mcp__meta__plain",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := newFakeMCPTool(test.toolName, "meta", "Relay another tool", `{"type":"object"}`)
			item.outcome = tool.Outcome{
				Text:   strings.Repeat("z", 500),
				Target: test.target,
				Via:    "tool_invoke",
			}
			registry, err := tool.NewRegistry(item)
			if err != nil {
				t.Fatalf("Registry の作成に失敗しました: %v", err)
			}
			execCtx := bashExec(t)
			execCtx.OutputMaxChars = 200

			result, err := registry.Execute(t.Context(), test.toolName, `{}`, execCtx)
			if err != nil {
				t.Fatalf("実行に失敗しました: %v", err)
			}
			if !result.Truncated {
				t.Fatalf("切り詰められていません: %+v", result)
			}
			wantPath := filepath.Join(execCtx.SessionDir, "outputs",
				"1-1-"+test.wantSaved+".txt")
			if result.FullOutputPath != wantPath {
				t.Fatalf("全文パス = %q, want %q", result.FullOutputPath, wantPath)
			}
			if result.Target != test.target {
				t.Errorf("Target = %q, want %q", result.Target, test.target)
			}
			data, readErr := os.ReadFile(wantPath)
			if readErr != nil {
				t.Fatalf("全文を読めませんでした: %v", readErr)
			}
			if len(data) != 500 {
				t.Errorf("全文の長さ = %d, want 500", len(data))
			}
		})
	}
}
