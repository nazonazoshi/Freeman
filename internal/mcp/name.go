package mcp

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// ツール名の正規化の定数（§12.5）。OpenAI 互換 API の名前は
// ^[A-Za-z0-9_-]{1,64}$ に制限される。
const (
	// toolNamePrefix は MCP ツール名の接頭辞。
	toolNamePrefix = "mcp__"
	// toolNameSeparator は <prefix> と <tool> の区切り。
	toolNameSeparator = "__"
	// maxToolNameLength は正規化後の名前の上限。
	maxToolNameLength = 64
	// hashSuffixLength は 64 文字を超えたときに付けるハッシュの長さ。
	hashSuffixLength = 8
)

// reservedToolNames は組み込みツール名。正規化した名前と衝突したら起動エラーにする（R-MCP-4）。
//
// 正規化した名前は必ず "mcp__" で始まるため実際には衝突しないが、接頭辞の規則を
// 変えたときに黙って壊れないよう検査を残す。
var reservedToolNames = map[string]struct{}{
	"bash":  {},
	"edit":  {},
	"write": {},
}

// Name は正規化したツール名と、その由来（§12.5）。
type Name struct {
	// Full は API へ渡す正規化済みの名前。
	Full string
	// Server はサーバ名。
	Server string
	// Prefix はツール名の <prefix>（未設定ならサーバ名）。
	Prefix string
	// Tool はサーバが返した元のツール名。
	Tool string
}

// nameSource は正規化の入力 1 件。
type nameSource struct {
	server string
	prefix string
	tool   string
}

// nameIndex は正規化したツール名の一覧と逆引きを保持する。
type nameIndex struct {
	byFull map[string]Name
	// all は <prefix> → <tool> の昇順。並びは起動ごとに同一になる（R-MCP-5 / A46）。
	all []Name
}

// newNameIndex はサーバと元ツール名の組から名前を確定する。
//
// 64 文字を超える名前はハッシュで短縮し、衝突（MCP 同士・組み込みツール）は
// 起動エラーにする（R-MCP-4）。エラーは入力順に依存しない。
func newNameIndex(sources []nameSource) (*nameIndex, error) {
	sorted := make([]nameSource, len(sources))
	copy(sorted, sources)
	sortNameSources(sorted)

	index := &nameIndex{byFull: make(map[string]Name, len(sorted))}
	for _, source := range sorted {
		name := Name{
			Full:   buildToolName(source.prefix, source.server, source.tool),
			Server: source.server,
			Prefix: source.prefix,
			Tool:   source.tool,
		}
		if err := checkReservedName(name.Full); err != nil {
			return nil, fmt.Errorf("%w（サーバ %s）", err, name.Server)
		}
		if other, exists := index.byFull[name.Full]; exists {
			return nil, fmt.Errorf("MCP のツール名が衝突しています: %s（サーバ %s の %q と %s の %q）",
				name.Full, other.Server, other.Tool, name.Server, name.Tool)
		}
		index.byFull[name.Full] = name
		index.all = append(index.all, name)
	}
	return index, nil
}

// sortNameSources は <prefix> → <tool> → サーバ名の昇順に並べる。
func sortNameSources(sources []nameSource) {
	slices.SortFunc(sources, func(a, b nameSource) int {
		return cmp.Or(
			cmp.Compare(a.prefix, b.prefix),
			cmp.Compare(a.tool, b.tool),
			cmp.Compare(a.server, b.server),
		)
	})
}

// Lookup は正規化済みの名前からサーバ名と元のツール名を引く。
func (i *nameIndex) Lookup(name string) (Name, bool) {
	if i == nil {
		return Name{}, false
	}
	found, ok := i.byFull[name]
	return found, ok
}

// checkReservedName は組み込みツール名との衝突を調べる（R-MCP-4）。
func checkReservedName(name string) error {
	if _, reserved := reservedToolNames[name]; reserved {
		return fmt.Errorf("MCP のツール名が組み込みツールと衝突しています: %s", name)
	}
	return nil
}

// buildToolName は §12.5 の規則でツール名を組み立てる。
func buildToolName(prefix, server, tool string) string {
	clean := sanitizeName(prefix)
	if clean == "" {
		clean = sanitizeName(server)
	}
	full := toolNamePrefix + clean + toolNameSeparator + sanitizeName(tool)
	if len(full) <= maxToolNameLength {
		return full
	}
	// 先頭 55 文字 + "-" + sha256 の先頭 8 文字（合計 64 文字）。
	sum := sha256.Sum256([]byte(full))
	keep := maxToolNameLength - hashSuffixLength - 1
	return full[:keep] + "-" + hex.EncodeToString(sum[:])[:hashSuffixLength]
}

// sanitizeName は [^A-Za-z0-9_-] を "_" へ置き換える。
func sanitizeName(value string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		default:
			return '_'
		}
	}, value)
}
