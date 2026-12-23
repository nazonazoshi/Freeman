package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// editName は edit ツールの名前。
const editName = "edit"

// editParameters は edit の引数スキーマ。
const editParameters = `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File to edit: a path relative to the session cwd, or an absolute path"},
    "old_text": {"type": "string", "description": "Exact text to replace. Matching is byte-for-byte"},
    "new_text": {"type": "string", "description": "Replacement text"},
    "replace_all": {"type": "boolean", "description": "Replace every occurrence when true. Defaults to false"}
  },
  "required": ["path", "old_text", "new_text"],
  "additionalProperties": false
}`

// editDescription は edit の説明（英語）。
//
// 編集は bash の sed 等ではなくこのツールを使う、と明示する。説明が弱いとモデルが
// bash へ流れ、置換の失敗が可視化されない（§4.4.2）。
const editDescription = "Modify an existing file by replacing an exact occurrence of " +
	"`old_text` with `new_text`. Use this instead of shell commands for any change to an " +
	"existing file; do not use `sed -i` or shell redirection. " +
	"`old_text` must be text that is in the file right now: copy it from the file, and never " +
	"put the intended replacement there. " +
	"Fails immediately when `old_text` is absent, or when it appears more than once and " +
	"`replace_all` is not true; the file is then left unchanged. No fuzzy matching is done."

// Edit は完全一致の置換ツール。
type Edit struct{}

var _ Tool = (*Edit)(nil)

// NewEdit は edit ツールを作る。
func NewEdit() *Edit { return &Edit{} }

// editArgs は edit の引数。
type editArgs struct {
	Path       string `json:"path"`
	OldText    string `json:"old_text"`
	NewText    string `json:"new_text"`
	ReplaceAll bool   `json:"replace_all"`
}

// Definition は edit のツール定義を返す。
func (e *Edit) Definition() Definition {
	return Definition{Name: editName, Description: editDescription, Parameters: json.RawMessage(editParameters)}
}

// Execute は完全一致で置換する。
//
// old_text が 0 件、または replace_all なしで 2 件以上なら即失敗し、ファイルを変更しない（R-TOL-4）。
func (e *Edit) Execute(_ context.Context, raw json.RawMessage, execCtx ExecContext) (Outcome, error) {
	var args editArgs
	if err := DecodeArgs(raw, &args); err != nil {
		return Fail("%s: 引数が不正です: %v", editName, err)
	}
	if args.OldText == "" {
		return Fail("%s: old_text is required", editName)
	}
	path, err := resolvePath(execCtx.CWD, args.Path)
	if err != nil {
		return Fail("%s: %v", editName, err)
	}

	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Fail("%s: file not found: %s", editName, path)
		}
		return Fail("%s: ファイルを確認できませんでした: %s: %v", editName, path, err)
	}
	if info.IsDir() {
		return Fail("%s: ディレクトリは編集できません: %s", editName, path)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return Fail("%s: ファイルを読み込めませんでした: %s: %v", editName, path, err)
	}

	positions := matchPositions(string(original), args.OldText)
	switch {
	case len(positions) == 0:
		// old_text と new_text の取り違えは典型的な失敗なので、new_text がファイル内に
		// あるときは入れ替えを名指しして返す（ファイルは変更しない）。
		if args.NewText != "" && args.NewText != args.OldText &&
			strings.Contains(string(original), args.NewText) {
			return Fail("%s: old_text not found in %s, but new_text is present; "+
				"old_text and new_text look swapped: put the text currently in the file in "+
				"old_text and the replacement in new_text",
				editName, path)
		}
		return Fail("%s: old_text not found in %s; it may be from another file or from memory. "+
			"Read the current content of %s (or the section you intend to change) and retry "+
			"with old_text copied from it",
			editName, path, path)
	case len(positions) > 1 && !args.ReplaceAll:
		return Fail("%s: old_text is not unique in %s (%d matches at lines %s); "+
			"set replace_all to true to replace every occurrence",
			editName, path, len(positions), formatLines(positions, string(original)))
	}

	replaced := len(positions)
	if !args.ReplaceAll {
		replaced = 1
	}
	updated := strings.Replace(string(original), args.OldText, args.NewText, replaced)
	if err := writeFileAtomic(path, []byte(updated), info.Mode().Perm()); err != nil {
		return Fail("%s: %v", editName, err)
	}
	return Outcome{Text: fmt.Sprintf("OK: %s (%s)", path, replacementCount(replaced))}, nil
}

// matchPositions は text 中の needle の出現位置（バイト単位、重複なし）を返す。
func matchPositions(text, needle string) []int {
	positions := make([]int, 0, 4)
	for offset := 0; offset <= len(text)-len(needle); {
		index := strings.Index(text[offset:], needle)
		if index < 0 {
			break
		}
		position := offset + index
		positions = append(positions, position)
		offset = position + len(needle)
	}
	return positions
}

// formatLines は出現位置を行番号の一覧にする。
func formatLines(positions []int, text string) string {
	lines := make([]string, 0, len(positions))
	for _, position := range positions {
		lines = append(lines, fmt.Sprintf("%d", lineNumber(text, position)))
	}
	return strings.Join(lines, ", ")
}

// lineNumber は 1 始まりの行番号を返す。
func lineNumber(text string, position int) int {
	return strings.Count(text[:position], "\n") + 1
}

// replacementCount は置換件数の英語表現を返す。
func replacementCount(count int) string {
	if count == 1 {
		return "1 replacement"
	}
	return fmt.Sprintf("%d replacements", count)
}
