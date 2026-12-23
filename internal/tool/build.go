package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"freeman/internal/shell"
)

// FixedTool は tools.search.always_public の公開定義を固定したツール（D-TS-11）。
//
// 定義はセッション開始時に解決した写しで、リフレッシュで MCP の一覧が変わっても
// 変えない。実行は同じ名前で登録された MCP ツールへ委譲する。
type FixedTool struct {
	// Definition は API の tools 配列へ載せる固定定義。
	Definition Definition
	// Origin は固定したツールの提供元（MCP）。
	Origin Origin
}

// BuildInput はレジストリ構築の入力（§13.2 / §13.13.3 の共通経路）。
type BuildInput struct {
	// BashTimeout は bash の既定タイムアウト。
	BashTimeout time.Duration
	// Shell は bash ツールが使うシェル（agent.shell）。空なら OS の既定。
	Shell shell.Spec
	// MCP は登録する MCP ツール。並びは呼び出し側が決める（R-MCP-5）。
	MCP []Tool
	// InvokeOnly は tool_invoke 経由でのみ実行できるツール名（例: subagent）。
	// 直接の Registry.Execute は拒否するが、検索索引には含める。公開定義には載せない。
	InvokeOnly []string
	// MaxResults と DetailSchemaMaxChars は tool_search の設定。
	MaxResults           int
	DetailSchemaMaxChars int
	// AlwaysPublic は常に公開するツール名（設定値）。
	AlwaysPublic []string
	// Fixed はセッション開始時に解決済みの固定定義（D-TS-11）。
	Fixed []FixedTool
	// FixedResolved はセッション開始時の解決を済ませたことを表す。true なら Fixed が
	// 空でも再解決せず、Missing も返さない（P2-4）。
	FixedResolved bool
}

// BuildResult はレジストリ構築の結果。
type BuildResult struct {
	// Registry は構築したレジストリ。
	Registry *Registry
	// Resolved は公開定義を固定できたツール（AlwaysPublic の指定順）。
	Resolved []FixedTool
	// Missing は MCP 一覧に無かった always_public の名前。利用側が警告に使う。
	Missing []string
}

// Build はレジストリを作る。
//
// 公開は組み込み 3 + tool_search + tool_invoke（+ always_public）に固定し、
// 公開集合に無い MCP は検索索引と tool_invoke からだけ辿る（D-TS-2 / D-TS-3）。
// 公開済みツール（組み込み 3・always_public）は検索・invoke の対象にしない。
func Build(in BuildInput) (*BuildResult, error) {
	base, err := NewRegistry(builtinTools(in.BashTimeout, in.Shell, in.MCP)...)
	if err != nil {
		return nil, err
	}

	resolved := in.Fixed
	var missing []string
	if len(resolved) == 0 && !in.FixedResolved {
		resolved, missing = resolveFixedTools(base, in.AlwaysPublic)
	}

	// 公開済み（組み込み 3・always_public）は検索・invoke の対象から外す（R-TS-6a）。
	// base へ公開集合を張ってから索引を作る。実行は fixedMCPTool が base の生 MCP へ委譲する。
	publishedBase := []string{bashName, editName, writeName}
	for _, item := range resolved {
		if _, ok := base.Lookup(item.Definition.Name); ok {
			publishedBase = append(publishedBase, item.Definition.Name)
		}
	}
	if err := base.Publish(publishedBase); err != nil {
		return nil, err
	}
	search := NewSearch(base, SearchOptions{
		MaxResults:           in.MaxResults,
		DetailSchemaMaxChars: in.DetailSchemaMaxChars,
	})
	invoke := NewInvoke(base)

	// 固定定義と同じ名前の MCP ツールは登録しない。固定定義が同名で委譲する。
	fixedNames := make(map[string]struct{}, len(resolved))
	fixed := make([]Tool, 0, len(resolved))
	for _, item := range resolved {
		fixedNames[item.Definition.Name] = struct{}{}
		fixed = append(fixed, fixedMCPTool{definition: item.Definition, origin: item.Origin, base: base})
	}
	items := []Tool{NewBash(in.BashTimeout, in.Shell), NewEdit(), NewWrite(), search, invoke}
	for _, item := range in.MCP {
		if _, ok := fixedNames[item.Definition().Name]; ok {
			continue
		}
		items = append(items, item)
	}
	items = append(items, fixed...)

	registry, err := NewRegistry(items...)
	if err != nil {
		return nil, err
	}
	published := []string{bashName, editName, writeName, searchName, invokeName}
	for _, item := range resolved {
		published = append(published, item.Definition.Name)
	}
	if err := registry.Publish(published); err != nil {
		return nil, err
	}
	if len(in.InvokeOnly) > 0 {
		if err := registry.MarkInvokeOnly(in.InvokeOnly...); err != nil {
			return nil, err
		}
		// tool_invoke の実行先レジストリ（base）も同じ制限を持たせる。
		if err := base.MarkInvokeOnly(in.InvokeOnly...); err != nil {
			return nil, err
		}
	}
	return &BuildResult{Registry: registry, Resolved: resolved, Missing: missing}, nil
}

// builtinTools は bash / edit / write と MCP を登録順に並べる。
func builtinTools(bashTimeout time.Duration, spec shell.Spec, mcp []Tool) []Tool {
	items := []Tool{NewBash(bashTimeout, spec), NewEdit(), NewWrite()}
	return append(items, mcp...)
}

// resolveFixedTools は always_public を MCP の定義と Origin から解決する（R-TS-10）。
//
// 解決できない名前は Missing に集める。公開定義はここで写しを取り、以後変えない。
func resolveFixedTools(base *Registry, names []string) ([]FixedTool, []string) {
	var resolved []FixedTool
	var missing []string
	for _, name := range names {
		item, ok := base.Lookup(name)
		if ok {
			origin := base.Origin(name)
			if origin.MCP != nil {
				resolved = append(resolved, FixedTool{Definition: item.Definition(), Origin: origin})
				continue
			}
		}
		missing = append(missing, name)
	}
	return resolved, missing
}

// fixedMCPTool は固定した公開定義を返し、実行を base の同名 MCP ツールへ委譲する。
//
// リフレッシュでツールが消えても定義と公開集合は変えない（D-TS-11）。委譲先が
// 無いときは MCP の未接続と同じ ERROR: を返してターンを継続する（R-TS-17）。
type fixedMCPTool struct {
	definition Definition
	origin     Origin
	base       *Registry
}

var _ Tool = fixedMCPTool{}
var _ OriginProvider = fixedMCPTool{}

// Definition は固定した定義を返す。
func (f fixedMCPTool) Definition() Definition { return f.definition }

// Origin は固定した提供元を返す。
func (f fixedMCPTool) Origin() Origin { return f.origin }

// Execute は base の同名ツールへ委譲する。
func (f fixedMCPTool) Execute(ctx context.Context, args json.RawMessage, exec ExecContext) (Outcome, error) {
	// invoke-only の固定公開は直接呼び出せない（tool_invoke 経由のみ）。
	if f.base.IsInvokeOnly(f.definition.Name) && !exec.ViaInvoke {
		return Outcome{
			Text:   fmt.Sprintf("ERROR: %s must be invoked via tool_invoke", f.definition.Name),
			Failed: true,
		}, nil
	}
	if item, ok := f.base.Lookup(f.definition.Name); ok {
		return item.Execute(ctx, args, exec)
	}
	if f.origin.MCP != nil {
		return Outcome{
			Text:   fmt.Sprintf("ERROR: mcp server %q is not connected", f.origin.MCP.Server),
			Failed: true,
		}, nil
	}
	return Outcome{Text: fmt.Sprintf("ERROR: unknown tool: %s", f.definition.Name), Failed: true}, nil
}
