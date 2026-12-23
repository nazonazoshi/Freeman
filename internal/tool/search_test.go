package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"freeman/internal/shell"
	"freeman/internal/tool"
)

// fakeMCPTool は MCP ツールの代役。Origin を返すので検索対象になる。
type fakeMCPTool struct {
	name        string
	description string
	parameters  string
	origin      tool.Origin
	// outcome は Execute の戻り値。err は実装上の異常の再現に使う。
	outcome tool.Outcome
	err     error
	// lastArgs は最後に受け取った引数。
	lastArgs json.RawMessage
}

// newFakeMCPTool は MCP 由来の偽ツールを作る。
func newFakeMCPTool(name, server, description, parameters string) *fakeMCPTool {
	original := name
	if parts := strings.Split(name, "__"); len(parts) >= 3 {
		original = parts[len(parts)-1]
	}
	return &fakeMCPTool{
		name:        name,
		description: description,
		parameters:  parameters,
		origin: tool.Origin{MCP: &tool.MCPOrigin{
			Server: server, Transport: "stdio", Tool: original,
		}},
	}
}

// Definition はツール定義を返す。
func (f *fakeMCPTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        f.name,
		Description: f.description,
		Parameters:  json.RawMessage(f.parameters),
	}
}

// Origin は MCP の由来を返す。
func (f *fakeMCPTool) Origin() tool.Origin { return f.origin }

// Execute は記録した結果を返す。
func (f *fakeMCPTool) Execute(_ context.Context, args json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	f.lastArgs = args
	if f.err != nil {
		return tool.Outcome{}, f.err
	}
	return f.outcome, nil
}

// executeOutcome はツールを 1 回実行し、Outcome をそのまま返す。
func executeOutcome(t *testing.T, item tool.Tool, execCtx tool.ExecContext, arguments string) tool.Outcome {
	t.Helper()
	outcome, err := item.Execute(t.Context(), json.RawMessage(arguments), execCtx)
	if err != nil {
		t.Fatalf("%s の実行に失敗しました: %v", item.Definition().Name, err)
	}
	return outcome
}

// clickSchema は引数名の並びと省略を確認できるスキーマ。
const clickSchema = `{
  "type": "object",
  "properties": {
    "dblClick": {"type": "boolean"},
    "includeSnapshot": {"type": "boolean"},
    "pageId": {"type": "string"},
    "uid": {"type": "string"},
    "modal": {"type": "boolean"},
    "offsetX": {"type": "number"},
    "offsetY": {"type": "number"}
  },
  "required": ["pageId", "uid"]
}`

// newSearchFixture は検索対象の MCP ツールと組み込み 3 を含む Registry と
// tool_search を作る。
func newSearchFixture(t *testing.T, opts tool.SearchOptions) (*tool.Registry, *tool.Search) {
	t.Helper()
	registry, err := tool.NewRegistry(
		tool.NewBash(0, shell.Spec{}),
		tool.NewEdit(),
		tool.NewWrite(),
		newFakeMCPTool("mcp__chrome__click", "chrome-devtools", "Clicks on the provided element", clickSchema),
		newFakeMCPTool("mcp__chrome__take_snapshot", "chrome-devtools", "Take a snapshot of the page", `{"type":"object","properties":{"pageId":{"type":"string"}}}`),
		newFakeMCPTool("mcp__github__search_code", "github", "Search code in a repository", `{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`),
		newFakeMCPTool("mcp__docs__read_page", "docs-server", "Read a page from the docs server", `{"type":"object"}`),
	)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	return registry, tool.NewSearch(registry, opts)
}

// TestSearchDefinition は tool_search の定義が §13.3.1 と一致することを確認する。
func TestSearchDefinition(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	definition := search.Definition()
	if definition.Name != "tool_search" {
		t.Fatalf("名前 = %q, want tool_search", definition.Name)
	}
	if !strings.Contains(definition.Description, "Use detail=\"full\"") ||
		!strings.Contains(definition.Description, "tool_invoke") {
		t.Errorf("説明が手順を示していません: %s", definition.Description)
	}
	var schema struct {
		Properties map[string]struct {
			Type    string   `json:"type"`
			Enum    []string `json:"enum"`
			Minimum *int     `json:"minimum"`
			Maximum *int     `json:"maximum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(definition.Parameters, &schema); err != nil {
		t.Fatalf("スキーマを解析できません: %v", err)
	}
	if !slices.Equal(schema.Required, []string{"query"}) {
		t.Errorf("required = %v, want [query]", schema.Required)
	}
	var wantKeys []string
	for key := range schema.Properties {
		wantKeys = append(wantKeys, key)
	}
	slices.Sort(wantKeys)
	if !slices.Equal(wantKeys, []string{"detail", "limit", "query", "server"}) {
		t.Fatalf("properties = %v", wantKeys)
	}
	if !slices.Equal(schema.Properties["detail"].Enum, []string{"names", "full"}) {
		t.Errorf("detail の enum = %v", schema.Properties["detail"].Enum)
	}
	limit := schema.Properties["limit"]
	if limit.Minimum == nil || *limit.Minimum != 1 || limit.Maximum == nil || *limit.Maximum != 20 {
		t.Errorf("limit の範囲 = %v / %v", limit.Minimum, limit.Maximum)
	}
}

// TestSearchIncludesBuiltinTools は組み込みツールが検索対象に入り、
// server="builtin" と表示サーバ名 "builtin" で返ることを確認する。
func TestSearchIncludesBuiltinTools(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	for _, query := range []string{"bash", "edit", "write"} {
		outcome := executeOutcome(t, search, bashExec(t), `{"query":"`+query+`"}`)
		if outcome.Failed {
			t.Fatalf("%s の検索に失敗しました: %s", query, outcome.Text)
		}
		if len(outcome.SearchHits) == 0 || outcome.SearchHits[0] != query ||
			!strings.Contains(outcome.Text, query+"  (builtin)") {
			t.Errorf("%s の結果 = %+v, want 先頭 %s と (builtin)", query, outcome, query)
		}
	}

	// server 絞り込みでも組み込みだけが返る。
	filtered := executeOutcome(t, search, bashExec(t), `{"query":"","server":"builtin"}`)
	if got, want := filtered.SearchHits, []string{"bash", "edit", "write"}; !slices.Equal(got, want) {
		t.Fatalf("builtin 絞り込み = %v, want %v", got, want)
	}
}

// TestSearchExcludesMetaTools はメタ 2（tool_search / tool_invoke）が
// 検索対象に入らないことを確認する。
func TestSearchExcludesMetaTools(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	for _, query := range []string{"tool_search", "tool_invoke"} {
		outcome := executeOutcome(t, search, bashExec(t), `{"query":"`+query+`"}`)
		if !outcome.Failed || !strings.Contains(outcome.Text, `no tool matched "`+query+`"`) {
			t.Errorf("%s の結果 = %+v, want 一致なし", query, outcome)
		}
	}
}

// TestSearchScoreOrder はスコア規則（完全一致 / セグメント / 部分一致 / 説明 /
// サーバ名）の順位を確認する（D-TS-4）。
func TestSearchScoreOrder(t *testing.T) {
	registry, err := tool.NewRegistry(
		newFakeMCPTool("mcp__a__widget", "a", "widget tool", `{"type":"object"}`),
		newFakeMCPTool("mcp__a__widgetry", "a", "widgetry tool", `{"type":"object"}`),
		newFakeMCPTool("mcp__a__other", "a", "handles widget", `{"type":"object"}`),
		newFakeMCPTool("mcp__remotedocs__nothing", "widget-srv", "nothing here", `{"type":"object"}`),
	)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	search := tool.NewSearch(registry, tool.SearchOptions{})

	want := []string{
		"mcp__a__widget",
		"mcp__a__widgetry",
		"mcp__a__other",
		"mcp__remotedocs__nothing",
	}
	outcome := executeOutcome(t, search, bashExec(t), `{"query":"widget"}`)
	if outcome.Failed {
		t.Fatalf("検索に失敗しました: %s", outcome.Text)
	}
	if !slices.Equal(outcome.SearchHits, want) {
		t.Fatalf("SearchHits = %v, want %v", outcome.SearchHits, want)
	}

	// 名前の完全一致は最優先になる。
	exact := executeOutcome(t, search, bashExec(t), `{"query":"mcp__a__widgetry"}`)
	if len(exact.SearchHits) == 0 || exact.SearchHits[0] != "mcp__a__widgetry" {
		t.Fatalf("完全一致の結果 = %v", exact.SearchHits)
	}
}

// TestSearchDescriptionNormalizesSeparators は説明の比較でも _ と - を同一視することを
// 確認する（P1-1）。
func TestSearchDescriptionNormalizesSeparators(t *testing.T) {
	registry, err := tool.NewRegistry(
		newFakeMCPTool("mcp__probe__connect", "probe-srv", "Connects to chrome-devtools", `{"type":"object"}`),
		newFakeMCPTool("mcp__probe__unrelated", "probe-srv", "Nothing about browsers", `{"type":"object"}`),
	)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	search := tool.NewSearch(registry, tool.SearchOptions{})

	// query の _ 表記は説明中の - 表記に一致する（説明一致の重み 10）。
	outcome := executeOutcome(t, search, bashExec(t), `{"query":"chrome_devtools"}`)
	if outcome.Failed {
		t.Fatalf("検索に失敗しました: %s", outcome.Text)
	}
	if !slices.Equal(outcome.SearchHits, []string{"mcp__probe__connect"}) {
		t.Fatalf("SearchHits = %v, want [mcp__probe__connect]", outcome.SearchHits)
	}
}

// TestSearchOrderIsDeterministic は同点の順位が prefix → 名前の昇順で決まることを確認する（R-TS-2）。
func TestSearchOrderIsDeterministic(t *testing.T) {
	registry, err := tool.NewRegistry(
		newFakeMCPTool("mcp__bbb__alpha", "bbb", "dup", `{"type":"object"}`),
		newFakeMCPTool("mcp__aaa__alpha", "aaa", "dup", `{"type":"object"}`),
	)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	search := tool.NewSearch(registry, tool.SearchOptions{})

	first := executeOutcome(t, search, bashExec(t), `{"query":"dup"}`)
	second := executeOutcome(t, search, bashExec(t), `{"query":"dup"}`)
	if first.Text != second.Text {
		t.Fatalf("出力が一致しません:\n%s\n---\n%s", first.Text, second.Text)
	}
	want := []string{"mcp__aaa__alpha", "mcp__bbb__alpha"}
	if !slices.Equal(first.SearchHits, want) {
		t.Fatalf("SearchHits = %v, want %v", first.SearchHits, want)
	}
}

// TestSearchNamesFormat は names 形式の出力を固定する（A-TS-5）。
func TestSearchNamesFormat(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	outcome := executeOutcome(t, search, bashExec(t), `{"query":"click"}`)
	want := "1. mcp__chrome__click  (chrome-devtools)  args: pageId, uid, dblClick?, " +
		"includeSnapshot?, modal?, offsetX?, ...\n" +
		"   Clicks on the provided element\n" +
		"[Summary only: no full schema. Use detail=\"full\" with the exact tool name for the complete JSON Schema.]"
	if outcome.Text != want {
		t.Fatalf("出力が一致しません:\n got: %q\nwant: %q", outcome.Text, want)
	}
	if !slices.Equal(outcome.SearchHits, []string{"mcp__chrome__click"}) {
		t.Errorf("SearchHits = %v", outcome.SearchHits)
	}
}

// TestSearchEmptyQueryListsTools は空 query が一覧返却になることを確認する（R-TS-1 / A-TS-14）。
func TestSearchEmptyQueryListsTools(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	all := executeOutcome(t, search, bashExec(t), `{"query":""}`)
	if all.Failed {
		t.Fatalf("一覧の取得に失敗しました: %s", all.Text)
	}
	// 空 query は名前昇順。組み込み 3（builtin）も含む。
	want := []string{
		"bash",
		"edit",
		"mcp__chrome__click",
		"mcp__chrome__take_snapshot",
		"mcp__docs__read_page",
		"mcp__github__search_code",
		"write",
	}
	if !slices.Equal(all.SearchHits, want) {
		t.Fatalf("SearchHits = %v, want %v", all.SearchHits, want)
	}
	if strings.Contains(all.Text, "tools shown") {
		t.Errorf("件数が収まっているのに注記があります: %s", all.Text)
	}

	// 空白のみも一覧返却。limit で絞ると注記が付く。
	spaces := executeOutcome(t, search, bashExec(t), `{"query":"   ","limit":2}`)
	if spaces.Failed {
		t.Fatalf("空白 query の結果 = %+v", spaces)
	}
	if !slices.Equal(spaces.SearchHits, want[:2]) {
		t.Fatalf("SearchHits = %v, want %v", spaces.SearchHits, want[:2])
	}
	if !strings.Contains(spaces.Text, "[2 of 7 tools shown. Refine the query or raise limit.]") ||
		!strings.HasSuffix(spaces.Text, "for the complete JSON Schema.]") {
		t.Errorf("注記がありません: %s", spaces.Text)
	}
}

// TestSearchServerFilter は server 絞り込みがサーバ名と prefix の両方で効くことを確認する（A-TS-14）。
func TestSearchServerFilter(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	tests := []struct {
		name   string
		server string
		want   []string
	}{
		{name: "サーバ名", server: "chrome-devtools", want: []string{"mcp__chrome__click", "mcp__chrome__take_snapshot"}},
		{name: "prefix", server: "chrome", want: []string{"mcp__chrome__click", "mcp__chrome__take_snapshot"}},
		{name: "サーバ名と prefix が違う", server: "docs", want: []string{"mcp__docs__read_page"}},
		{name: "実サーバ名", server: "docs-server", want: []string{"mcp__docs__read_page"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outcome := executeOutcome(t, search, bashExec(t),
				`{"query":"","server":"`+test.server+`"}`)
			if !slices.Equal(outcome.SearchHits, test.want) {
				t.Fatalf("SearchHits = %v, want %v", outcome.SearchHits, test.want)
			}
		})
	}

	// query との併用。該当が無ければ 0 件エラー。
	outcome := executeOutcome(t, search, bashExec(t), `{"query":"click","server":"github"}`)
	if !outcome.Failed || !strings.Contains(outcome.Text, `no tool matched "click"`) {
		t.Fatalf("結果 = %+v", outcome)
	}
}

// TestSearchArgValidation は入力検証を確認する（R-TOL-11 / §13.3.1）。
func TestSearchArgValidation(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	tests := []struct {
		name      string
		arguments string
		want      string
	}{
		{name: "query なし", arguments: `{"limit":3}`, want: "query is required"},
		{name: "query の型違い", arguments: `{"query":3}`, want: "引数が不正です"},
		{name: "未知キー", arguments: `{"query":"x","bogus":1}`, want: "引数が不正です"},
		{name: "limit 下限", arguments: `{"query":"x","limit":0}`, want: "limit must be between 1 and 20"},
		{name: "limit 上限", arguments: `{"query":"x","limit":21}`, want: "limit must be between 1 and 20"},
		{name: "detail 不正", arguments: `{"query":"x","detail":"summary"}`, want: "detail must be"},
		{name: "JSON でない", arguments: `{"query":`, want: "引数が不正です"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outcome := executeOutcome(t, search, bashExec(t), test.arguments)
			if !outcome.Failed || !strings.Contains(outcome.Text, test.want) {
				t.Fatalf("結果 = %+v, want %q を含む失敗", outcome, test.want)
			}
			if len(outcome.SearchHits) != 0 {
				t.Errorf("失敗時に SearchHits が入っています: %v", outcome.SearchHits)
			}
		})
	}
}

// TestSearchDefaultLimitFollowsOptions は limit 省略時に SearchOptions の件数を使うことを確認する。
func TestSearchDefaultLimitFollowsOptions(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{MaxResults: 2})
	outcome := executeOutcome(t, search, bashExec(t), `{"query":""}`)
	if len(outcome.SearchHits) != 2 {
		t.Fatalf("返却件数 = %d, want 2", len(outcome.SearchHits))
	}
	if !strings.Contains(outcome.Text, "[2 of 7 tools shown.") {
		t.Errorf("注記がありません: %s", outcome.Text)
	}
}

// TestSearchExactNameReturnsFullSchema は detail 省略でも完全一致でスキーマ全文を返すことと、
// detail: "names" 明示時は従来どおり軽量形式になることを確認する（R-TS-3）。
func TestSearchExactNameReturnsFullSchema(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})

	// detail 省略の完全一致は full と同じスキーマ全文を返す。
	omitted := executeOutcome(t, search, bashExec(t), `{"query":"mcp__chrome__click"}`)
	hasSchema := strings.Contains(omitted.Text, "<schema>") &&
		(strings.Contains(omitted.Text, `"required":["pageId","uid"]`) ||
			strings.Contains(omitted.Text, `"required": ["pageId", "uid"]`))
	if omitted.Failed || !hasSchema {
		t.Fatalf("detail 省略の完全一致 = %q, want スキーマ全文", omitted.Text)
	}
	if !slices.Equal(omitted.SearchHits, []string{"mcp__chrome__click"}) {
		t.Errorf("SearchHits = %v", omitted.SearchHits)
	}

	// detail: "names" 明示時は完全一致でも軽量形式のままであり、要約のみである旨の注記が付く（R-TS-3a）。
	names := executeOutcome(t, search, bashExec(t), `{"query":"mcp__chrome__click","detail":"names"}`)
	if names.Failed || strings.Contains(names.Text, "<schema>") ||
		!strings.HasPrefix(names.Text, "1. mcp__chrome__click") ||
		!strings.HasSuffix(names.Text, "for the complete JSON Schema.]") {
		t.Fatalf("detail:names の完全一致 = %q, want 軽量形式＋要約注記", names.Text)
	}

	// detail 省略の完全一致は全文注記が付き、要約注記は付かない（R-TS-3a）。
	if strings.Contains(omitted.Text, "[Summary only:") ||
		!strings.Contains(omitted.Text, "[Full schema above;") {
		t.Errorf("detail 省略の完全一致 = %q, want 全文注記のみ", omitted.Text)
	}
}

// TestSearchFullDetail は detail: "full" の完全一致でスキーマを返すことを確認する（R-TS-3）。
func TestSearchFullDetail(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	outcome := executeOutcome(t, search, bashExec(t),
		`{"query":"mcp__chrome__click","detail":"full"}`)
	if outcome.Failed {
		t.Fatalf("失敗しました: %s", outcome.Text)
	}
	wantPrefix := "mcp__chrome__click  (chrome-devtools)\nClicks on the provided element\n<schema>"
	if !strings.HasPrefix(outcome.Text, wantPrefix) {
		t.Fatalf("出力の先頭 = %q, want %q", outcome.Text, wantPrefix)
	}
	if !strings.HasSuffix(outcome.Text, "returns the same.]") ||
		!strings.Contains(outcome.Text, "</schema>\n[Full schema above;") {
		t.Fatalf("出力の末尾 = %q, want 全文注記", outcome.Text)
	}
	if !strings.Contains(outcome.Text, `"required":["pageId","uid"]`) &&
		!strings.Contains(outcome.Text, `"required": ["pageId", "uid"]`) {
		t.Errorf("スキーマの全文が入っていません: %s", outcome.Text)
	}
	if !slices.Equal(outcome.SearchHits, []string{"mcp__chrome__click"}) {
		t.Errorf("SearchHits = %v", outcome.SearchHits)
	}
}

// TestSearchFullDetailWithoutExactMatch は完全一致が無いときに候補と再検索の案内を返すことを
// 確認する（R-TS-3）。
func TestSearchFullDetailWithoutExactMatch(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})
	outcome := executeOutcome(t, search, bashExec(t), `{"query":"click","detail":"full"}`)
	if outcome.Failed {
		t.Fatalf("失敗しました: %s", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "1. mcp__chrome__click  (chrome-devtools)") {
		t.Fatalf("候補一覧がありません: %s", outcome.Text)
	}
	if strings.Contains(outcome.Text, "<schema>") {
		t.Fatalf("完全一致が無いのにスキーマを返しています: %s", outcome.Text)
	}
	lines := strings.Split(outcome.Text, "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "[No exact match.") || !strings.Contains(last, "complete tool name") {
		t.Fatalf("末尾の案内 = %q", last)
	}
	// detail: "full" で完全一致が無いときは要約注記を付けず、再検索の案内だけにする（R-TS-3a）。
	if strings.Contains(outcome.Text, "[Summary only:") {
		t.Errorf("要約注記が付いています: %s", outcome.Text)
	}
}

// TestSearchFullDetailRequiresExactName は detail: "full" の完全一致が厳密であることを
// 確認する（R-TS-3 / P2-1）。
func TestSearchFullDetailRequiresExactName(t *testing.T) {
	_, search := newSearchFixture(t, tool.SearchOptions{})

	// 前後の空白は落とす。
	padded := executeOutcome(t, search, bashExec(t),
		`{"query":"  mcp__chrome__click  ","detail":"full"}`)
	if padded.Failed || !strings.Contains(padded.Text, "<schema>") {
		t.Fatalf("前後の空白付きの完全一致 = %+v", padded)
	}

	// 大文字小文字と - / _ の違いは完全一致とみなさない。
	tests := []struct {
		name  string
		query string
	}{
		{name: "大文字違い", query: "MCP__Chrome__Click"},
		{name: "_ と - の違い", query: "mcp__docs__read-page"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			outcome := executeOutcome(t, search, bashExec(t),
				`{"query":"`+test.query+`","detail":"full"}`)
			if outcome.Failed {
				t.Fatalf("失敗しました: %s", outcome.Text)
			}
			if strings.Contains(outcome.Text, "<schema>") {
				t.Fatalf("完全一致でないのにスキーマを返しています: %s", outcome.Text)
			}
			if len(outcome.SearchHits) == 0 {
				t.Fatalf("候補一覧がありません: %s", outcome.Text)
			}
			lines := strings.Split(outcome.Text, "\n")
			last := lines[len(lines)-1]
			if !strings.HasPrefix(last, "[No exact match.") {
				t.Fatalf("末尾の案内 = %q", last)
			}
		})
	}
}

// TestSearchFullDetailTruncatesSchema はスキーマ超過時に全文パスを示すことを確認する（A-TS-11）。
func TestSearchFullDetailTruncatesSchema(t *testing.T) {
	longProperties := make(map[string]string, 40)
	for index := range 40 {
		longProperties[string(rune('a'+index%26))+"_parameter"] = `{"type":"string"}`
	}
	schema, err := json.Marshal(map[string]any{"type": "object", "properties": longProperties})
	if err != nil {
		t.Fatalf("スキーマの作成に失敗しました: %v", err)
	}
	registry, err := tool.NewRegistry(
		newFakeMCPTool("mcp__big__schema", "big", "大きなスキーマ", string(schema)),
	)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	search := tool.NewSearch(registry, tool.SearchOptions{DetailSchemaMaxChars: 100})
	execCtx := bashExec(t)

	outcome := executeOutcome(t, search, execCtx, `{"query":"mcp__big__schema","detail":"full"}`)
	if outcome.Failed {
		t.Fatalf("失敗しました: %s", outcome.Text)
	}
	wantPath := filepath.Join(execCtx.SessionDir, "outputs", "1-1-mcp__big__schema-schema.txt")
	if !strings.Contains(outcome.Text, "…[truncated; full schema: "+wantPath) {
		t.Fatalf("全文パスがありません: %s", outcome.Text)
	}
	if !strings.Contains(outcome.Text, "cannot be parsed") {
		t.Errorf("切り詰めた JSON が解釈できない旨がありません: %s", outcome.Text)
	}
	// 切り詰め時は切り詰め注記が付き、全文注記は付かない（R-TS-3a）。
	if !strings.Contains(outcome.Text, "[Schema above is truncated;") ||
		strings.Contains(outcome.Text, "[Full schema above;") {
		t.Errorf("切り詰め注記がありません: %s", outcome.Text)
	}
	data, readErr := os.ReadFile(wantPath)
	if readErr != nil {
		t.Fatalf("全文を読めませんでした: %v", readErr)
	}
	if string(data) != string(schema) {
		t.Errorf("全文が一致しません: %d 文字, want %d 文字", len(data), len(schema))
	}
	// 先頭は detail_schema_max_chars ルーンで切る。
	_, schemaBody, found := strings.Cut(outcome.Text, "<schema>")
	if !found {
		t.Fatalf("スキーマの開始がありません: %s", outcome.Text)
	}
	head, _, found := strings.Cut(schemaBody, "…[truncated;")
	if !found {
		t.Fatalf("切り詰めの目印がありません: %s", outcome.Text)
	}
	if got := len([]rune(head)); got != 100 {
		t.Errorf("スキーマの先頭 = %d ルーン, want 100", got)
	}
}

// TestSearchDescriptionFormatting は説明の 1 行化と切り詰めを確認する。
func TestSearchDescriptionFormatting(t *testing.T) {
	long := strings.Repeat("word ", 40)
	registry, err := tool.NewRegistry(
		newFakeMCPTool("mcp__fmt__multi", "fmt", "line one\nline two   three", `{"type":"object"}`),
		newFakeMCPTool("mcp__fmt__long", "fmt", long, `{"type":"object"}`),
		newFakeMCPTool("mcp__fmt__none", "fmt", "", `{"type":"object"}`),
	)
	if err != nil {
		t.Fatalf("Registry の作成に失敗しました: %v", err)
	}
	search := tool.NewSearch(registry, tool.SearchOptions{})

	multi := executeOutcome(t, search, bashExec(t), `{"query":"multi"}`)
	if !strings.Contains(multi.Text, "\n   line one line two three") {
		t.Fatalf("説明が 1 行になっていません: %q", multi.Text)
	}

	truncated := executeOutcome(t, search, bashExec(t), `{"query":"long"}`)
	lines := strings.Split(truncated.Text, "\n")
	if len(lines) != 3 {
		t.Fatalf("行数 = %d, want 3: %q", len(lines), truncated.Text)
	}
	line := strings.TrimPrefix(lines[1], "   ")
	if got := len([]rune(line)); got != 121 {
		t.Fatalf("説明の長さ = %d, want 121: %q", got, line)
	}
	if !strings.HasSuffix(line, "…") {
		t.Errorf("末尾が … ではありません: %q", line)
	}

	noDescription := executeOutcome(t, search, bashExec(t), `{"query":"none"}`)
	if strings.Contains(noDescription.Text, "\n   ") {
		t.Errorf("説明が無いのに空行があります: %q", noDescription.Text)
	}

	// 詳細形式では説明を切り詰めず全文を返す。
	full := executeOutcome(t, search, bashExec(t), `{"query":"mcp__fmt__long","detail":"full"}`)
	if full.Failed {
		t.Fatalf("詳細形式が失敗しました: %s", full.Text)
	}
	if !strings.Contains(full.Text, strings.TrimSpace(long)) {
		t.Fatalf("詳細形式に説明全文が含まれていません: %q", full.Text)
	}
	if strings.Contains(full.Text, "…\n<schema>") {
		t.Fatalf("詳細形式で説明が切り詰められています: %q", full.Text)
	}
}
