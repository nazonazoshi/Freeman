package tool

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// 検索の既定値（§13.4）。設定値は SearchOptions で受け取る。
const (
	// searchDefaultMaxResults は limit 省略時の返却件数。
	searchDefaultMaxResults = 8
	// searchMinLimit は limit の下限。
	searchMinLimit = 1
	// searchMaxLimit は limit の上限。
	searchMaxLimit = 20
	// searchDefaultSchemaMaxChars は detail: "full" で返すスキーマの上限（文字数）。
	searchDefaultSchemaMaxChars = 4000
	// searchMaxArgNames は names 形式で列挙する引数名の上限。
	searchMaxArgNames = 6
	// searchDescriptionMaxRunes は 1 行説明の上限。
	searchDescriptionMaxRunes = 120
	// searchCandidateCount は未知名のときに提示する候補の上限（R-TS-6）。
	searchCandidateCount = 3
)

// スコアの重み（§13.3.1）。語ごとに該当する項目を合計する。
const (
	searchScoreNameExact    = 100
	searchScoreSegmentExact = 40
	searchScoreNamePartial  = 20
	searchScoreDescription  = 10
	searchScoreServer       = 5
)

// SearchOptions は tool_search の設定（tools.search 節）。
type SearchOptions struct {
	// MaxResults は limit 省略時の返却件数。0 以下なら既定値。
	MaxResults int
	// DetailSchemaMaxChars は detail: "full" で返すスキーマの上限。0 以下なら既定値。
	DetailSchemaMaxChars int
}

// withDefaults は 0 以下の指定を既定値で埋め、limit の上限を守る。
func (o SearchOptions) withDefaults() SearchOptions {
	if o.MaxResults <= 0 {
		o.MaxResults = searchDefaultMaxResults
	}
	o.MaxResults = min(o.MaxResults, searchMaxLimit)
	if o.DetailSchemaMaxChars <= 0 {
		o.DetailSchemaMaxChars = searchDefaultSchemaMaxChars
	}
	return o
}

// builtinServerName は組み込みツール（MCP 由来でない）を検索結果に表示するサーバ名。
const builtinServerName = "builtin"

// searchEntry は索引の 1 件。
type searchEntry struct {
	// name は正規化済みのツール名（Definition().Name）。
	name string
	// normName は小文字化し _ と - を同一視した名前。
	normName string
	// segments は normName を __ と _ で割ったもの。
	segments []string
	// description はツールの説明。
	description string
	// normDescription は正規化した説明（比較用、正規化名と同じ規則）。
	normDescription string
	// params は引数の JSON Schema。
	params json.RawMessage
	// server は MCP のサーバ名（Origin.MCP.Server）。組み込みは "builtin"。
	server string
	// prefix はツール名の <prefix>。取れなければサーバ名。
	prefix string
	// normServer と normPrefix は比較用に正規化した値。
	normServer string
	normPrefix string
	// tool は実行に使うツール本体。
	tool Tool
}

// searchIndex は登録ツールの検索索引。
//
// 構築時に 1 回だけ作り、以降は変えない（R-TS-4）。ターン中のリフレッシュは無い。
type searchIndex struct {
	entries []searchEntry
}

// searchResult は検索の結果。
type searchResult struct {
	// entries は limit 適用後の一覧（表示順）。
	entries []searchEntry
	// total は limit 適用前の件数。
	total int
}

// newSearchIndex は Registry の登録ツールから索引を作る。
//
// 対象は公開集合に無い検索対象ツールだけ（MCP・subagent など）。
// 公開済み（組み込み 3・always_public）とメタ 2（tool_search / tool_invoke）は入れない。組み込みの表示サーバ名は
// "builtin" とし、prefix も "builtin" に寄せる。
func newSearchIndex(registry *Registry) *searchIndex {
	index := &searchIndex{}
	for _, name := range registry.Names() {
		if name == searchName || name == invokeName || registry.IsPublished(name) {
			continue
		}
		item, ok := registry.Lookup(name)
		if !ok {
			continue
		}
		origin := registry.Origin(name)
		server := builtinServerName
		if origin.MCP != nil {
			server = origin.MCP.Server
		}
		definition := item.Definition()
		entry := searchEntry{
			name:            name,
			normName:        normalizeSearchText(name),
			segments:        nameSegments(name),
			description:     definition.Description,
			normDescription: normalizeSearchText(definition.Description),
			params:          definition.Parameters,
			server:          server,
			tool:            item,
		}
		if origin.MCP != nil {
			entry.prefix = namePrefix(entry.normName, origin.MCP.Server)
		} else {
			entry.prefix = server
		}
		entry.normServer = normalizeSearchText(entry.server)
		entry.normPrefix = normalizeSearchText(entry.prefix)
		index.entries = append(index.entries, entry)
	}
	// 索引自体も決定的な順序で持つ（同じ索引から同じ出力を作るため、R-TS-2）。
	slices.SortFunc(index.entries, compareEntries)
	return index
}

// compareEntries は prefix → 名前の昇順で並べる（R-TS-2）。
func compareEntries(a, b searchEntry) int {
	return cmp.Or(cmp.Compare(a.normPrefix, b.normPrefix), cmp.Compare(a.normName, b.normName))
}

// normalizeSearchText は小文字化し、- を _ に寄せる（§13.3.1）。
func normalizeSearchText(text string) string {
	return strings.ReplaceAll(strings.ToLower(text), "-", "_")
}

// nameSegments は正規化名を __ と _ で割る。mcp__chrome__take_snapshot なら
// mcp / chrome / take / snapshot になる。
func nameSegments(name string) []string {
	return strings.FieldsFunc(normalizeSearchText(name), func(r rune) bool { return r == '_' })
}

// namePrefix は正規化名 mcp__<prefix>__<tool> から prefix を取る。
// 取れなければサーバ名で代用する（§13.2.1）。
func namePrefix(normName, server string) string {
	parts := strings.Split(normName, "__")
	if len(parts) >= 3 && parts[0] == "mcp" && parts[1] != "" {
		return parts[1]
	}
	if server != "" {
		return normalizeSearchText(server)
	}
	return parts[0]
}

// queryWords は query を空白で語へ分け、比較用に正規化する。
func queryWords(query string) []string {
	fields := strings.Fields(query)
	words := make([]string, 0, len(fields))
	for _, field := range fields {
		words = append(words, normalizeSearchText(field))
	}
	return words
}

// score は語ごとの重みを合計する。該当しない語は 0 点。
func (e searchEntry) score(words []string) int {
	total := 0
	for _, word := range words {
		if word == "" {
			continue
		}
		if e.normName == word {
			total += searchScoreNameExact
		}
		if slices.Contains(e.segments, word) {
			total += searchScoreSegmentExact
		}
		if strings.Contains(e.normName, word) {
			total += searchScoreNamePartial
		}
		if strings.Contains(e.normDescription, word) {
			total += searchScoreDescription
		}
		if strings.Contains(e.normServer, word) || strings.Contains(e.normPrefix, word) {
			total += searchScoreServer
		}
	}
	return total
}

// matchesServer は server 絞り込みを判定する。サーバ名と prefix の両方を受け付ける。
func (e searchEntry) matchesServer(server string) bool {
	if server == "" {
		return true
	}
	normalized := normalizeSearchText(server)
	return e.normServer == normalized || e.normPrefix == normalized
}

// exact は query がツール名に完全一致する 1 件を返す（R-TS-3）。
//
// 完全一致は仕様どおり厳密に判定する。前後の空白だけを落とし、大文字小文字や
// - と _ の違いは同一視しない（別ツールのスキーマを誤って渡さないため）。
func (i *searchIndex) exact(query, server string) (searchEntry, bool) {
	name := strings.TrimSpace(query)
	if name == "" {
		return searchEntry{}, false
	}
	for _, entry := range i.entries {
		if entry.name == name && entry.matchesServer(server) {
			return entry, true
		}
	}
	return searchEntry{}, false
}

// search は索引から候補を引く。空 query は一覧返却として名前昇順で返す（R-TS-1）。
func (i *searchIndex) search(query, server string, limit int) searchResult {
	candidates := make([]searchEntry, 0, len(i.entries))
	for _, entry := range i.entries {
		if entry.matchesServer(server) {
			candidates = append(candidates, entry)
		}
	}

	words := queryWords(query)
	if len(words) == 0 {
		slices.SortFunc(candidates, func(a, b searchEntry) int {
			return cmp.Compare(a.normName, b.normName)
		})
	} else {
		scores := make(map[string]int, len(candidates))
		for _, entry := range candidates {
			scores[entry.name] = entry.score(words)
		}
		scored := candidates[:0]
		for _, entry := range candidates {
			if scores[entry.name] > 0 {
				scored = append(scored, entry)
			}
		}
		candidates = scored
		slices.SortStableFunc(candidates, func(a, b searchEntry) int {
			return cmp.Or(
				cmp.Compare(scores[b.name], scores[a.name]),
				compareEntries(a, b),
			)
		})
	}

	result := searchResult{total: len(candidates)}
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	result.entries = candidates
	return result
}

// entryNames は表示順のツール名を返す（SearchHits 用、R-TS-14）。
func entryNames(entries []searchEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.name)
	}
	return names
}

// oneLineDescription は説明の空白を 1 つに畳み、上限を超えたら末尾を … で切る。
func oneLineDescription(description string) string {
	line := strings.Join(strings.Fields(description), " ")
	runes := []rune(line)
	if len(runes) <= searchDescriptionMaxRunes {
		return line
	}
	return string(runes[:searchDescriptionMaxRunes]) + "…"
}

// argNames はスキーマの properties と required から引数名を並べる。
//
// 必須を先に、次に任意を名前昇順で並べ、任意には ? を付ける。合計が上限を
// 超えたら残りを ... で省略する（§13.3.1）。
func argNames(params json.RawMessage) []string {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(params, &schema); err != nil {
		return nil
	}

	required := make([]string, 0, len(schema.Required))
	seen := make(map[string]struct{}, len(schema.Required))
	for _, name := range schema.Required {
		if name == "" {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		required = append(required, name)
	}
	slices.Sort(required)

	optional := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		if _, exists := seen[name]; exists {
			continue
		}
		optional = append(optional, name)
	}
	slices.Sort(optional)
	for index, name := range optional {
		optional[index] = name + "?"
	}

	names := append(required, optional...)
	if len(names) > searchMaxArgNames {
		names = append(names[:searchMaxArgNames:searchMaxArgNames], "...")
	}
	return names
}

// searchNamesNote は names 形式に添える注記。スキーマ全文を含まないことを明示し、
// detail: "full" の再取得が必要かどうかをモデルに判断させる（R-TS-3a）。
const searchNamesNote = "[Summary only: no full schema. Use detail=\"full\" " +
	"with the exact tool name for the complete JSON Schema.]"

// searchFullNote はスキーマ全文を返したときに添える注記（R-TS-3a）。
const searchFullNote = "[Full schema above; re-running with detail=\"full\" returns the same.]"

// searchTruncatedNote はスキーマが切り詰められたときに添える注記（R-TS-3a）。
// 上記全文ファイルへのパスは schemaText が既に示しているため、再検索しても同じである旨だけを伝える。
const searchTruncatedNote = "[Schema above is truncated; the full schema is in the file shown above.]"

// formatEntries は names 形式の一覧を組み立てる（A-TS-5）。
//
// total は limit 適用前の件数で、表示件数より多ければ件数注記を足す。
// searchNote は true のとき末尾に要約のみである旨の注記を付ける
// （tool_search の返却）。false なら付けない（tool_invoke の候補表示）（R-TS-3a）。
func formatEntries(entries []searchEntry, total int, searchNote bool) string {
	var builder strings.Builder
	for index, entry := range entries {
		fmt.Fprintf(&builder, "%d. %s  (%s)", index+1, entry.name, entry.server)
		if names := argNames(entry.params); len(names) > 0 {
			builder.WriteString("  args: ")
			builder.WriteString(strings.Join(names, ", "))
		}
		builder.WriteString("\n")
		if line := oneLineDescription(entry.description); line != "" {
			builder.WriteString("   ")
			builder.WriteString(line)
			builder.WriteString("\n")
		}
	}
	if len(entries) < total {
		fmt.Fprintf(&builder, "[%d of %d tools shown. Refine the query or raise limit.]\n",
			len(entries), total)
	}
	if searchNote {
		builder.WriteString(searchNamesNote + "\n")
	}
	return strings.TrimSuffix(builder.String(), "\n")
}

// formatFullEntry はスキーマ全文の 1 件を組み立てる（R-TS-3a）。
//
// 説明は切り詰めず全文を返す（プリセット一覧など末尾の情報が落ちないようにする）。
// 末尾に「全文である旨と detail: "full" の再取得は不要である旨」を付け、
// detail 省略の完全一致でも同じ全文を返すこと（再取得しても同じ）を分かるようにする。
func formatFullEntry(entry searchEntry, schema string, truncated bool) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "%s  (%s)\n", entry.name, entry.server)
	if description := strings.TrimSpace(entry.description); description != "" {
		builder.WriteString(description)
		builder.WriteString("\n")
	}
	builder.WriteString("<schema>")
	builder.WriteString(schema)
	builder.WriteString("</schema>\n")
	if truncated {
		builder.WriteString(searchTruncatedNote)
	} else {
		builder.WriteString(searchFullNote)
	}
	return builder.String()
}

// schemaText は detail: "full" で返すスキーマを用意する。
//
// 上限を超えたら先頭だけを返し、全文を outputs/<turn>-<seq>-<対象名>-schema.txt へ
// 保存してパスを示す（R-TS-3）。切り詰めたかどうかも返す（R-TS-3a）。
func schemaText(entry searchEntry, exec ExecContext, maxChars int) (string, bool, error) {
	text := strings.TrimSpace(string(entry.params))
	if text == "" {
		return "{}", false, nil
	}
	if runeLen(text) <= maxChars {
		return text, false, nil
	}
	base := fmt.Sprintf("%d-%d-%s-schema", exec.Turn, exec.Seq, entry.name)
	path, err := saveOutputFile(exec, base, text)
	if err != nil {
		return "", false, err
	}
	head := string([]rune(text)[:maxChars])
	return fmt.Sprintf("%s…[truncated; full schema: %s; the schema above is incomplete "+
		"and cannot be parsed as JSON]", head, path), true, nil
}
