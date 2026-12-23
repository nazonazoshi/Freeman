package subagent_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/subagent"
	"freeman/internal/tool"
)

// TestNoAgentDefinitions は agent / action を未知キーとして拒否する（A51）。
func TestNoAgentDefinitions(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()
	for _, arguments := range []string{
		`{"task":"調査","agent":"researcher"}`,
		`{"task":"調査","thinking":"high"}`,
	} {
		result := f.executeTool(t, item, arguments)
		if !result.Failed {
			t.Fatalf("%s が失敗していません: %+v", arguments, result)
		}
		if !strings.Contains(result.Text, "unknown field") {
			t.Fatalf("%s の結果 = %q, want 未知キー", arguments, result.Text)
		}
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
}

// TestTaskTasksExclusivity は task と tasks の排他を確認する（A68）。
func TestTaskTasksExclusivity(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()
	for _, arguments := range []string{
		`{"task":"単一","tasks":[{"task":"並列"}]}`,
		`{"task":"単一","tasks":[]}`,
		`{}`,
		`{"label":"見出し"}`,
		`{"tasks":[]}`,
		`{"task":"   "}`,
	} {
		result := f.executeTool(t, item, arguments)
		if !result.Failed {
			t.Fatalf("%s が失敗していません: %+v", arguments, result)
		}
		if !strings.HasPrefix(result.Text, "ERROR: ") {
			t.Fatalf("%s の結果 = %q, want ERROR:", arguments, result.Text)
		}
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("subagent_runs = %d 件, want 0", len(runs))
	}
}

// TestPresetExclusivity は preset と model / provider の排他を確認する（§4.2.2）。
func TestPresetExclusivity(t *testing.T) {
	f := newFixture(t)
	f.setPresets(config.SubagentPreset{
		Name: "上位サブ", Provider: "openrouter", Model: "preset-model", Description: "高性能",
	})
	hash := presetHashForTest(config.SubagentPreset{Name: "上位サブ", Description: "高性能"})
	item := f.newTool()
	for _, arguments := range []string{
		`{"task":"調査","preset":"` + hash + `","model":"other"}`,
		`{"task":"調査","preset":"` + hash + `","provider":"openrouter"}`,
		`{"tasks":[{"task":"調査"}],"preset":"` + hash + `"}`,
		`{"tasks":[{"task":"調査"}],"label":"見出し"}`,
		`{"tasks":[{"task":"調査","preset":"` + hash + `","model":"other"}]}`,
	} {
		result := f.executeTool(t, item, arguments)
		if !result.Failed {
			t.Fatalf("%s が失敗していません: %+v", arguments, result)
		}
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
}

// TestUnknownPreset は未知のプリセットハッシュを有効ハッシュ一覧付きで拒否する（A70a）。
func TestUnknownPreset(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()

	// 名前を指定しても受け付けず、有効ハッシュ一覧を返す。
	result := f.executeTool(t, item, `{"task":"調査","preset":"上位サブ"}`)
	if !strings.Contains(result.Text, `unknown preset "上位サブ"`) || !strings.Contains(result.Text, `Available:`) || !strings.Contains(result.Text, defaultPresetHash()) {
		t.Fatalf("結果 = %q, want 未知プリセットと有効ハッシュ一覧", result.Text)
	}
	if strings.Contains(result.Text, "既定サブ") {
		t.Fatalf("結果にプリセット名が露出しています: %q", result.Text)
	}

	f.setPresets(
		config.SubagentPreset{Name: "上位サブ", Provider: "openrouter", Model: "m1", Description: "高性能"},
		config.SubagentPreset{Name: "下位サブ", Provider: "opencode-go", Model: "m2", Description: "安い"},
	)
	result = f.executeTool(t, item, `{"task":"調査","preset":"中位サブ"}`)
	if !strings.Contains(result.Text, `Available:`) || !strings.Contains(result.Text, presetHashForTest(config.SubagentPreset{Name: "上位サブ", Description: "高性能"})) || !strings.Contains(result.Text, presetHashForTest(config.SubagentPreset{Name: "下位サブ", Description: "安い"})) {
		t.Fatalf("結果 = %q, want 有効ハッシュ一覧", result.Text)
	}
	if strings.Contains(result.Text, "上位サブ") || strings.Contains(result.Text, "下位サブ") {
		t.Fatalf("結果にプリセット名が露出しています: %q", result.Text)
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
}

// TestAsyncAccepted は async を第2期で受け付ける（D-SUB-7 の解除）。
func TestAsyncAccepted(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "調査結果"})
	result := f.executeTool(t, f.newTool(), `{"task":"調査","async":true}`)
	if result.Failed || !strings.Contains(result.Text, "[subagent] started") {
		t.Fatalf("結果 = %+v", result)
	}
	// 非同期実行がセッションディレクトリへ書き込み続けたまま t.TempDir を片付けると
	// Windows で RemoveAll が失敗するため、テスト終了前に実行の完了を待つ。
	if err := f.runMgr.Wait(t.Context()); err != nil {
		t.Fatalf("非同期実行の完了待ちに失敗しました: %v", err)
	}
}

// TestTimeoutSRejectedAsUnknownField は廃止済みの timeout_s を未知キーとして拒否することを確認する。
func TestTimeoutSRejectedAsUnknownField(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()
	result := f.executeTool(t, item, `{"task":"調査","timeout_s":60}`)
	if !result.Failed || !strings.Contains(result.Text, "unknown field") {
		t.Fatalf("timeout_s が未知キーとして拒否されませんでした: %q", result.Text)
	}
}

// TestLabelSanitized は label の改行・制御文字・先頭の # を整えることを確認する（§4.2.2）。
func TestLabelSanitized(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "完了"})
	f.executeTool(t, f.newTool(), `{"task":"調査してください","label":"## 見出し\n1 行目"}`)
	f.chat.requireDrained(t)

	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(runs))
	}
	if runs[0].Label == nil || *runs[0].Label != "見出し 1 行目" {
		t.Fatalf("label = %v, want 見出し 1 行目", runs[0].Label)
	}
}

// jsonArguments は引数の値を JSON 文字列へ安全に埋め込んでオブジェクトを作る。
//
// パスを `{"cwd":"...` と連結すると Windows のバックスラッシュが JSON のエスケープとして
// 解釈されてしまうため、必ず json.Marshal を通す。
func jsonArguments(t *testing.T, pairs ...string) string {
	t.Helper()
	if len(pairs)%2 != 0 {
		t.Fatalf("引数の数が奇数です: %v", pairs)
	}
	fields := make(map[string]string, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		fields[pairs[i]] = pairs[i+1]
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("引数の JSON 化に失敗しました: %v", err)
	}
	return string(encoded)
}

// TestCWDInvalid は存在しない・ディレクトリでない cwd を拒否する（§4.2.4）。
func TestCWDInvalid(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()
	missing := filepath.Join(t.TempDir(), "missing")
	result := f.executeTool(t, item, jsonArguments(t, "task", "調査", "cwd", missing))
	if result.Text != "ERROR: cwd is not a directory: "+missing {
		t.Fatalf("結果 = %q", result.Text)
	}

	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("ファイルの作成に失敗しました: %v", err)
	}
	result = f.executeTool(t, item, jsonArguments(t, "task", "調査", "cwd", file))
	if result.Text != "ERROR: cwd is not a directory: "+file {
		t.Fatalf("結果 = %q", result.Text)
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
}

// TestCWDAbsoluteOutsideParent は親の外の絶対パスも制限しないことを確認する（R-SUB-24）。
func TestCWDAbsoluteOutsideParent(t *testing.T) {
	f := newFixture(t)
	other := t.TempDir()
	f.chat.push(step{text: "完了"})
	f.executeTool(t, f.newTool(), jsonArguments(t, "task", "調査", "cwd", other))
	f.chat.requireDrained(t)

	children := f.childSessions(t)
	if len(children) != 1 {
		t.Fatalf("子セッション = %d 件, want 1", len(children))
	}
	if children[0].CWD != other {
		t.Fatalf("cwd = %q, want %q", children[0].CWD, other)
	}
}

// TestUnknownProviderOrModel はプリセット未指定を拒否することを確認する（preset 必須化）。
func TestUnknownProviderOrModel(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()

	// preset も model も無い実行は親継承できないため拒否し、子を作らない。
	// 直接実行で preset 必須を確認する。
	outcome, err := item.Execute(t.Context(), json.RawMessage(`{"task":"調査"}`), tool.ExecContext{
		CWD: f.parent.CWD(), SessionDir: f.parent.Dir(), TurnID: f.turnID, OutputMaxChars: 8000,
	})
	if err != nil {
		t.Fatalf("Execute が失敗しました: %v", err)
	}
	if !outcome.Failed || !strings.Contains(outcome.Text, "preset is required") {
		t.Fatalf("preset 必須の結果 = %+v", outcome)
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("subagent_runs = %d 件, want 0", len(runs))
	}
}

// TestTasksValidatedBeforeCreatingChild は 1 件でも不正なら子を作らないことを確認する（§4.2.4）。
func TestTasksValidatedBeforeCreatingChild(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()
	result := f.executeTool(t, item, `{"tasks":[{"task":"1 件目"},{"task":"  "}]}`)
	if !result.Failed || result.Text != "ERROR: task is required" {
		t.Fatalf("結果 = %+v", result)
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("子セッション = %d 件, want 0", len(children))
	}
	if runs := f.runs(t); len(runs) != 0 {
		t.Fatalf("subagent_runs = %d 件, want 0", len(runs))
	}
}

// TestTaskLengthUsesSnapshotLimit は min(起動時, スナップショット) で検証することを確認する（R-SUB-22）。
func TestTaskLengthUsesSnapshotLimit(t *testing.T) {
	f := newFixture(t)
	f.cfg.Subagent.TaskMaxChars = 10
	item := f.newTool()
	result := f.executeTool(t, item, `{"task":"`+strings.Repeat("あ", 11)+`"}`)
	if result.Text != "ERROR: task exceeds 10 characters" {
		t.Fatalf("結果 = %q", result.Text)
	}
}

// TestDefinitionEmbedsPresets はツール説明にプリセットを埋め込むことを確認する（A70e）。
func TestDefinitionEmbedsPresets(t *testing.T) {
	f := newFixture(t)
	item := f.newTool()

	// 既定プリセットのハッシュが一覧に出ることを確認する（名前は出さない）。
	description := item.Definition().Description
	if !strings.Contains(description, "Available presets:") || !strings.Contains(description, defaultPresetHash()) {
		t.Fatalf("既定プリセットのハッシュが一覧にありません: %q", description)
	}
	if strings.Contains(description, "既定サブ") {
		t.Fatalf("ツール説明にプリセット名が露出しています: %q", description)
	}

	f.setPresets(
		config.SubagentPreset{Name: "上位サブ", Provider: "openrouter", Model: "preset-model",
			Description: "高性能だが高コスト。難しい実装判断やレビュー用"},
		config.SubagentPreset{Name: "下位サブ", Provider: "opencode-go", Model: "cheap-model",
			Description: "安くて速い。単純な調査・要約用"},
	)
	description = item.Definition().Description
	for _, want := range []string{
		`Available presets: ` + presetHashForTest(config.SubagentPreset{Name: "上位サブ", Description: "高性能だが高コスト。難しい実装判断やレビュー用"}) + ` (openrouter/preset-model) — 高性能だが高コスト。難しい実装判断やレビュー用`,
		presetHashForTest(config.SubagentPreset{Name: "下位サブ", Description: "安くて速い。単純な調査・要約用"}) + ` (opencode-go/cheap-model) — 安くて速い。単純な調査・要約用`,
		`"preset" is required on every task and is specified by hash.`,
		"parallel writes to the same cwd can conflict",
		"Split multi-aspect work",
		"Keep each task small. Split large work",
		"done criteria, scope bounds",
		"run writes sequentially",
	} {
		if !strings.Contains(description, want) {
			t.Fatalf("ツール説明に %q がありません:\n%s", want, description)
		}
	}
}

// TestDefinitionUsesStartupLimits はスキーマの上限を起動時の値で作ることを確認する（R-SUB-22）。
func TestDefinitionUsesStartupLimits(t *testing.T) {
	f := newFixture(t)
	manager, err := subagent.NewManager(subagent.Options{
		Startup:  subagent.StartupLimits{MaxTasks: 3, TaskMaxChars: 1000, MaxConcurrent: 2},
		Sessions: f.sessions,
		Repos:    f.repos,
		Models:   f.models,
		Logger:   f.logger,
	})
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	definition := subagent.NewTool(manager, f.parent, f.cfg).Definition()
	parameters := string(definition.Parameters)
	if !strings.Contains(parameters, `"maxItems": 3`) {
		t.Fatalf("maxItems が起動時の値ではありません: %s", parameters)
	}
	if !strings.Contains(parameters, `"maxLength": 1000`) {
		t.Fatalf("maxLength が起動時の値ではありません: %s", parameters)
	}
	// 起動後の値を小さくしてもスキーマで弾かれない範囲ではセッション側が優先される。
	f.cfg.Subagent.MaxTasks = 2
	f.cfg.Subagent.TaskMaxChars = 500
	definition = subagent.NewTool(manager, f.parent, f.cfg).Definition()
	parameters = string(definition.Parameters)
	if !strings.Contains(parameters, `"maxItems": 2`) || !strings.Contains(parameters, `"maxLength": 500`) {
		t.Fatalf("スナップショット側の上限が使われていません: %s", parameters)
	}
}

// TestSubagentNotPublishedButSearchable は subagent が tools へ公開されず、
// 検索対象でのみ発見でき、直接実行は invoke-only として拒否されることを確認する（A50 / A54 / A70d）。
func TestSubagentNotPublishedButSearchable(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "完了"})
	subagentTool := f.newTool()
	alpha := newFakeMCPTool("mcp__docs__alpha", "docs", "Alpha tool", "ok")

	built, err := tool.Build(tool.BuildInput{
		MCP:        []tool.Tool{alpha, subagentTool},
		InvokeOnly: []string{subagent.Name},
	})
	if err != nil {
		t.Fatalf("tool.Build が失敗しました: %v", err)
	}
	// 登録順は MCP → subagent（公開順を決めるのは Publish の指定）。
	if got, want := built.Registry.Names(), []string{
		"bash", "edit", "write", "tool_search", "tool_invoke", "mcp__docs__alpha", subagent.Name,
	}; !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	// subagent は tools へ公開しない（MCP と同じく検索経由でのみ発見させる）。
	if got, want := definitionNames(built.Registry.Definitions()), []string{
		"bash", "edit", "write", "tool_search", "tool_invoke",
	}; !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}

	execCtx := tool.ExecContext{CWD: f.cwd, SessionDir: f.parent.Dir(), TurnID: f.turnID}
	search, err := built.Registry.Execute(t.Context(), "tool_search", `{"query":"subagent"}`, execCtx)
	if err != nil {
		t.Fatalf("tool_search の実行に失敗しました: %v", err)
	}
	if search.Failed || !strings.Contains(search.Text, "subagent  (builtin)") {
		t.Fatalf("検索結果 = %q, want builtin として subagent", search.Text)
	}
	// 直接実行は invoke-only として拒否される（子は作られない）。
	direct, err := built.Registry.Execute(t.Context(), subagent.Name, `{"task":"入れ子"}`, execCtx)
	if err != nil {
		t.Fatalf("直接実行に失敗しました: %v", err)
	}
	if !direct.Failed || !strings.Contains(direct.Text, "must be invoked via tool_invoke") {
		t.Fatalf("直接実行 = %q, want invoke-only の拒否", direct.Text)
	}
	if children := f.childSessions(t); len(children) != 0 {
		t.Fatalf("直接実行で子が作られました: %d 件", len(children))
	}
	// tool_invoke 経由では実行でき、メタデータが対象名で残ること。
	invoke, err := built.Registry.Execute(t.Context(), "tool_invoke",
		`{"name":"subagent","arguments":{"task":"入れ子","preset":"`+defaultPresetHash()+`"}}`, execCtx)
	if err != nil {
		t.Fatalf("tool_invoke の実行に失敗しました: %v", err)
	}
	if invoke.Failed || invoke.Target != subagent.Name || invoke.Via != "tool_invoke" {
		t.Fatalf("invoke 結果 = %+v, want subagent の成功とメタデータ", invoke)
	}
	if children := f.childSessions(t); len(children) != 1 {
		t.Fatalf("invoke 経由の子セッション = %d 件, want 1", len(children))
	}

	// InvokeOnly を渡さなければ subagent は公開されない（子のレジストリ）。
	childBuilt, err := tool.Build(tool.BuildInput{
		MCP: []tool.Tool{alpha, subagentTool},
	})
	if err != nil {
		t.Fatalf("tool.Build が失敗しました: %v", err)
	}
	if got, want := definitionNames(childBuilt.Registry.Definitions()), []string{
		"bash", "edit", "write", "tool_search", "tool_invoke",
	}; !slices.Equal(got, want) {
		t.Fatalf("Definitions() = %v, want %v", got, want)
	}
}

// TestLabelTruncatedTo20Runes は label が 20 ルーンで切り詰められることを確認する（§4.2.2）。
func TestLabelTruncatedTo20Runes(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "完了"})
	label := strings.Repeat("あ", 25)
	args, err := json.Marshal(map[string]string{"task": "調査してください", "label": label})
	if err != nil {
		t.Fatalf("引数の作成に失敗しました: %v", err)
	}
	f.executeTool(t, f.newTool(), string(args))
	f.chat.requireDrained(t)
	runs := f.runs(t)
	if len(runs) != 1 {
		t.Fatalf("subagent_runs = %d 件, want 1", len(runs))
	}
	want := strings.Repeat("あ", 20)
	if runs[0].Label == nil || *runs[0].Label != want {
		t.Fatalf("label = %v, want %q", runs[0].Label, want)
	}
}
