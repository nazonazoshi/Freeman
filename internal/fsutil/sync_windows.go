//go:build windows

package fsutil

// SyncDir は Windows では何もしない。
// Windows のディレクトリハンドルは FlushFileBuffers できないため、
// MoveFileEx（os.Rename）の完了をもって永続化とみなす。
func SyncDir(string) error { return nil }
