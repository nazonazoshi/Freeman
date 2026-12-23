package tool

import (
	"context"
	"encoding/json"
)

// searchName は tool_search の名前。
const searchName = "tool_search"

// searchDescription は tool_search の説明（英語、§13.3.1）。
//
// 検索 → 必要なら detail: "full" でスキーマ → tool_invoke で実行、という手順を
// 説明だけで誘導する（D-TS-8。システムプロンプトは変えない）。
// detail 省略でも query がツール名に完全一致すればスキーマ全文を返す（R-TS-3）。
const searchDescription = "Searches the available tools (including MCP servers) by keyword. " +
	"Returns compact entries: name, one-line description and argument names. " +
	"If query is a tool's complete name, the complete JSON Schema is returned even when detail is omitted. " +
	"Use detail=\"full\" to get the complete JSON Schema for a specific tool before calling it " +
	"with tool_invoke."

// searchParameters は tool_search の引数スキーマ（§13.3.1）。
const searchParameters = `{
  "type": "object",
  "properties": {
    "query":       {"type": "string", "description": "Keywords. Space-separated. Matched against tool name and description. Empty lists all tools."},
    "detail":      {"type": "string", "enum": ["names", "full"], "description": "names: compact entries. full: include the full input schema. Omitted: names, except that an exact tool-name match returns the full schema."},
    "limit":       {"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum entries to return. Default is the configured max_results."},
    "server":      {"type": "string", "description": "Restrict to one server (MCP server name or prefix, or \"builtin\" for built-in tools)."}
  },
  "required": ["query"]
}`

// detail 引数の値。
const (
	searchDetailNames = "names"
	searchDetailFull  = "full"
)

// searchFullRetryNote は detail: "full" で完全一致が無かったときに添える 1 行（R-TS-3）。
const searchFullRetryNote = "[No exact match. Search again with the complete tool name " +
	"to get its input schema.]"

// Search は tool_search の実装。
//
// 索引は構築時に 1 回だけ作り、以降は変えない（R-TS-4）。Registry を参照するのは
// 構築時だけなので、MCP ツールを含む Registry を作ってから渡せる（M15 の配線）。
type Search struct {
	index *searchIndex
	opts  SearchOptions
}

var _ Tool = (*Search)(nil)

// NewSearch は registry の登録ツールを対象に tool_search を作る。
func NewSearch(registry *Registry, opts SearchOptions) *Search {
	return &Search{index: newSearchIndex(registry), opts: opts.withDefaults()}
}

// searchArgs は tool_search の引数。query は必須キーなのでポインタで受ける。
type searchArgs struct {
	Query  *string `json:"query"`
	Detail *string `json:"detail"`
	Limit  *int    `json:"limit"`
	Server *string `json:"server"`
}

// Definition は tool_search のツール定義を返す。
func (s *Search) Definition() Definition {
	return Definition{
		Name:        searchName,
		Description: searchDescription,
		Parameters:  json.RawMessage(searchParameters),
	}
}

// Execute は検索し、names 形式または full 形式の一覧を返す。
func (s *Search) Execute(_ context.Context, raw json.RawMessage, exec ExecContext) (Outcome, error) {
	var args searchArgs
	if err := DecodeArgs(raw, &args); err != nil {
		return Fail("%s: 引数が不正です: %v", searchName, err)
	}
	if args.Query == nil {
		return Fail("%s: query is required", searchName)
	}

	limit := s.opts.MaxResults
	if args.Limit != nil {
		limit = *args.Limit
	}
	if limit < searchMinLimit || limit > searchMaxLimit {
		return Fail("%s: limit must be between %d and %d", searchName, searchMinLimit, searchMaxLimit)
	}

	detail := searchDetailNames
	detailOmitted := args.Detail == nil
	if args.Detail != nil {
		detail = *args.Detail
	}
	if detail != searchDetailNames && detail != searchDetailFull {
		return Fail("%s: detail must be %q or %q", searchName, searchDetailNames, searchDetailFull)
	}

	server := ""
	if args.Server != nil {
		server = *args.Server
	}
	query := *args.Query

	// detail: "full"、または detail 省略で query がツール名に完全一致したとき
	// （意図が明確なため再検索の往復を省く。R-TS-3）はスキーマ全文を返す。
	if entry, ok := s.index.exact(query, server); ok && (detail == searchDetailFull || detailOmitted) {
		schema, truncated, err := schemaText(entry, exec, s.opts.DetailSchemaMaxChars)
		if err != nil {
			return Fail("%s: %v", searchName, err)
		}
		return Outcome{
			Text:       formatFullEntry(entry, schema, truncated),
			SearchHits: []string{entry.name},
		}, nil
	}

	result := s.index.search(query, server, limit)
	if len(result.entries) == 0 {
		return Fail("%s: no tool matched %q", searchName, query)
	}

	// detail: "full" で完全一致が無いときは要約注記を省き、完全な名前での再検索だけを促す（R-TS-3 / R-TS-3a）。
	// それ以外は要約のみである旨の注記を付ける（R-TS-3a）。
	searchNote := detail != searchDetailFull
	text := formatEntries(result.entries, result.total, searchNote)
	if detail == searchDetailFull {
		// 完全一致が無いので、候補だけを示して完全な名前での再検索を促す（R-TS-3）。
		text += "\n" + searchFullRetryNote
	}
	return Outcome{Text: text, SearchHits: entryNames(result.entries)}, nil
}
