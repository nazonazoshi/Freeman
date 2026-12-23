package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// writeName は write ツールの名前。
const writeName = "write"

// writeParameters は write の引数スキーマ。
const writeParameters = `{
  "type": "object",
  "properties": {
    "path": {"type": "string", "description": "File to write: a path relative to the session cwd, or an absolute path"},
    "content": {"type": "string", "description": "Full file content. An existing file is replaced completely"}
  },
  "required": ["path", "content"],
  "additionalProperties": false
}`

// writeDescription は write の説明（英語）。
//
// 新規作成と全体の書き直しはこのツール、部分的な変更は edit、と役割を分けて示す。
const writeDescription = "Create a new file, or overwrite an existing file completely. " +
	"Use this instead of shell redirection (`cat > file`, heredocs) when creating or " +
	"rewriting a file. For a small change to an existing file, use `edit`. " +
	"Missing parent directories are created. The result reports whether the file was " +
	"overwritten and how many lines it had before."

// Write はファイル全体を書くツール。
type Write struct{}

var _ Tool = (*Write)(nil)

// NewWrite は write ツールを作る。
func NewWrite() *Write { return &Write{} }

// writeArgs は write の引数。
// content は空文字を許すが省略は許さないため、ポインタで受けて nil を検査する。
type writeArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

// Definition は write のツール定義を返す。
func (w *Write) Definition() Definition {
	return Definition{Name: writeName, Description: writeDescription, Parameters: json.RawMessage(writeParameters)}
}

// Execute は新規作成または全体上書きを行う（R-TOL-7 / R-TOL-8）。
func (w *Write) Execute(_ context.Context, raw json.RawMessage, execCtx ExecContext) (Outcome, error) {
	var args writeArgs
	if err := DecodeArgs(raw, &args); err != nil {
		return Fail("%s: 引数が不正です: %v", writeName, err)
	}
	if args.Content == nil {
		return Fail("%s: content is required", writeName)
	}
	path, err := resolvePath(execCtx.CWD, args.Path)
	if err != nil {
		return Fail("%s: %v", writeName, err)
	}

	mode := defaultFileMode
	existingLines := 0
	overwritten := false
	info, statErr := os.Stat(path)
	switch {
	case statErr == nil && info.IsDir():
		return Fail("%s: ディレクトリには書き込めません: %s", writeName, path)
	case statErr == nil:
		previous, readErr := os.ReadFile(path)
		if readErr != nil {
			return Fail("%s: 既存ファイルを読み込めませんでした: %s: %v", writeName, path, readErr)
		}
		existingLines = countLines(string(previous))
		overwritten = true
		mode = info.Mode().Perm()
	case errors.Is(statErr, fs.ErrNotExist):
	default:
		return Fail("%s: ファイルを確認できませんでした: %s: %v", writeName, path, statErr)
	}

	if err := writeFileAtomic(path, []byte(*args.Content), mode); err != nil {
		return Fail("%s: %v", writeName, err)
	}

	lines := countLines(*args.Content)
	if overwritten {
		return Outcome{Text: fmt.Sprintf("OK: %s (overwritten, was %d lines)", path, existingLines)}, nil
	}
	return Outcome{Text: fmt.Sprintf("OK: %s (created, %d lines)", path, lines)}, nil
}
