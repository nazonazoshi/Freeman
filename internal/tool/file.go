package tool

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"freeman/internal/fsutil"
)

// defaultFileMode は新規ファイルの権限。
const defaultFileMode fs.FileMode = 0o644

// writeFileAtomic は同一ディレクトリの一時ファイル＋rename で path を置き換える。
//
// 書き込みが途中で失敗しても既存ファイルは壊れない。mode は新規作成時と既存ファイルの
// 権限引き継ぎに使う（R-TOL-6）。
func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("ディレクトリの作成に失敗しました: %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("一時ファイルの作成に失敗しました: %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("一時ファイルの権限設定に失敗しました: %s: %w", tmpName, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("書き込みに失敗しました: %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("fsync に失敗しました: %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("一時ファイルのクローズに失敗しました: %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename に失敗しました: %s: %w", path, err)
	}
	return fsutil.SyncDir(dir)
}

// resolvePath は cwd 相対または絶対パスを絶対パスへ解決する。
// セッション外のパスも拒否しない（R-TOL-12 / A27）。
func resolvePath(cwd, path string) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", errors.New("path が空です")
	}
	if filepath.IsAbs(trimmed) {
		return filepath.Clean(trimmed), nil
	}
	if strings.TrimSpace(cwd) == "" {
		return "", errors.New("作業ディレクトリが未設定です")
	}
	return filepath.Join(cwd, trimmed), nil
}

// countLines は改行で区切った行数を返す。末尾の改行は行に数えない。
func countLines(text string) int {
	if text == "" {
		return 0
	}
	lines := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		lines++
	}
	return lines
}
