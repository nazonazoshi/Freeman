//go:build !windows

package fsutil

import (
	"fmt"
	"os"
)

// SyncDir はディレクトリのメタデータをディスクへ書き出す。
// rename の永続化に必要（Unix のみ）。
func SyncDir(dir string) error {
	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("ディレクトリのオープンに失敗しました: %s: %w", dir, err)
	}
	if err := directory.Sync(); err != nil {
		_ = directory.Close()
		return fmt.Errorf("ディレクトリの fsync に失敗しました: %s: %w", dir, err)
	}
	if err := directory.Close(); err != nil {
		return fmt.Errorf("ディレクトリのクローズに失敗しました: %s: %w", dir, err)
	}
	return nil
}
