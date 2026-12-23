package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// invokeName は tool_invoke の名前。
const invokeName = "tool_invoke"

// invokeDescription は tool_invoke の説明（英語、§13.3.2）。
const invokeDescription = "Invokes a tool that is not listed in the function list by its full name. " +
	"Pass the tool's arguments as a JSON object in `arguments`. " +
	"Use tool_search first to learn the name and schema. Tools already listed in the function list " +
	"should be called directly, not via tool_invoke."

// invokeParameters は tool_invoke の引数スキーマ（§13.3.2）。
const invokeParameters = `{
  "type": "object",
  "properties": {
    "name":      {"type": "string", "description": "Full tool name, e.g. mcp__chrome__click."},
    "arguments": {"type": "object", "description": "Arguments for the target tool, as a JSON object."}
  },
  "required": ["name"]
}`

// invokeArgumentsNotObject は arguments が JSON オブジェクトでないときの文言（R-TS-5）。
const invokeArgumentsNotObject = "arguments は JSON オブジェクトである必要があります"

// Invoke は tool_invoke の実装。
//
// 対象は公開集合に無い検索対象ツールだけ（MCP・subagent など）。
// 公開済み（組み込み 3・always_public）とメタ 2（tool_search / tool_invoke）は
// 対象外とし、入れ子・無限再帰を防ぐ（R-TS-6a / R-TS-8）。
// 実行は Registry.Execute を同じ ExecContext で再帰的に呼ぶ（R-TS-7）。
type Invoke struct {
	registry *Registry
	// index は未知名のときに候補を出すために使う（R-TS-6）。
	index *searchIndex
}

var _ Tool = (*Invoke)(nil)

// NewInvoke は registry を対象に tool_invoke を作る。
func NewInvoke(registry *Registry) *Invoke {
	return &Invoke{registry: registry, index: newSearchIndex(registry)}
}

// invokeArgs は tool_invoke の引数。arguments は省略可能で、オブジェクトと
// オブジェクトを表す文字列の両方を受ける（R-TS-20）。
type invokeArgs struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Definition は tool_invoke のツール定義を返す。
func (i *Invoke) Definition() Definition {
	return Definition{
		Name:        invokeName,
		Description: invokeDescription,
		Parameters:  json.RawMessage(invokeParameters),
	}
}

// Execute は対象ツールを Registry 経由で 1 回実行する。
func (i *Invoke) Execute(ctx context.Context, raw json.RawMessage, exec ExecContext) (Outcome, error) {
	var args invokeArgs
	if err := DecodeArgs(raw, &args); err != nil {
		return Fail("%s: 引数が不正です: %v", invokeName, err)
	}
	if args.Name == "" {
		return Fail("%s: name is required", invokeName)
	}

	targetArgs, ok := normalizeInvokeArguments(args.Arguments)
	if !ok {
		return Fail("%s: %s", invokeName, invokeArgumentsNotObject)
	}

	if !i.registry.IsInvocable(args.Name) {
		if _, ok := i.registry.Lookup(args.Name); ok {
			// 登録はあるが対象外（公開済み、またはメタ 2 の入れ子・自己参照。R-TS-8）。
			return Fail("%s: %q cannot be invoked via %s", invokeName, args.Name, invokeName)
		}
		return i.unknown(args.Name), nil
	}
	origin := i.registry.Origin(args.Name)

	innerExec := exec
	innerExec.ViaInvoke = true
	inner, err := i.registry.Execute(ctx, args.Name, string(targetArgs), innerExec)
	if err != nil {
		// 実装上の異常は外へ漏らさず、対象ツール名付きの失敗結果にする（R-TS-22）。
		return Fail("%s: %v", args.Name, err)
	}
	return Outcome{
		Text:           inner.Text,
		ExitCode:       inner.ExitCode,
		Failed:         inner.Failed,
		Truncated:      inner.Truncated,
		FullOutputPath: inner.FullOutputPath,
		Target:         args.Name,
		Via:            invokeName,
		Origin:         origin,
		Images:         inner.Images,
	}, nil
}

// unknown は未登録名の失敗結果を作る。検索索引から候補を最大 3 件添える（R-TS-6）。
func (i *Invoke) unknown(name string) Outcome {
	lines := []string{fmt.Sprintf("ERROR: %s: unknown tool %q", invokeName, name)}
	if result := i.index.search(candidateQuery(name), "", searchCandidateCount); len(result.entries) > 0 {
		lines = append(lines, "Candidates:", formatEntries(result.entries, len(result.entries), false))
	}
	return Outcome{Text: strings.Join(lines, "\n"), Failed: true}
}

// candidateQuery は未知名を語に割って検索語にする（mcp__chrome__clik → mcp chrome clik）。
func candidateQuery(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' {
			return ' '
		}
		return r
	}, name)
}

// normalizeInvokeArguments は arguments を JSON オブジェクトへ揃える。
//
// 省略なら {}、オブジェクトならそのまま、オブジェクトを表す文字列ならパースして
// 使い、それ以外は ok=false（R-TS-5 / R-TS-20）。
func normalizeInvokeArguments(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := strings.TrimSpace(string(raw))
	switch {
	case trimmed == "":
		return json.RawMessage("{}"), true
	case strings.HasPrefix(trimmed, "{"):
		return json.RawMessage(trimmed), true
	}
	var text string
	if err := json.Unmarshal([]byte(trimmed), &text); err != nil {
		return nil, false
	}
	inner := strings.TrimSpace(text)
	if !strings.HasPrefix(inner, "{") || !json.Valid([]byte(inner)) {
		return nil, false
	}
	return json.RawMessage(inner), true
}
