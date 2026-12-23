package handler

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/labstack/echo/v5"
)

// ディレクトリ参照の利用者向けメッセージ。
const (
	// msgDirectoryUnreadable は指定パスを読めないときの文言。
	msgDirectoryUnreadable = "ディレクトリを読み取れませんでした。パスを確認してください。"
	// msgDirectoryNotDir はファイルを指定したときの文言。
	msgDirectoryNotDir = "指定したパスはディレクトリではありません。"
)

// directoriesResponse は GET /directories の応答。
type directoriesResponse struct {
	// Path は解決後の絶対パス。
	Path string `json:"path"`
	// Parent は親ディレクトリ。ルートなら空。
	Parent string `json:"parent"`
	// Directories はサブディレクトリ名の一覧。
	Directories []string `json:"directories"`
	// Files はファイル名の一覧。ファイルパスの参照で使う。
	Files []string `json:"files"`
}

// Directories は作業ディレクトリ選択用の一覧を返す。
type Directories struct{}

// NewDirectories は Directories ハンドラを生成する。
func NewDirectories() *Directories {
	return &Directories{}
}

// List は 1 階層分のサブディレクトリとファイルを返す（GET /directories）。
// path が空ならホームディレクトリを使う。
func (h *Directories) List(c *echo.Context) error {
	requested := strings.TrimSpace(c.QueryParam("path"))
	if requested == "" {
		cwd, err := os.UserHomeDir()
		if err != nil {
			return apperrValidationKey("directories.error.read_failed", msgDirectoryUnreadable)
		}
		requested = cwd
	}
	resolved, err := filepath.Abs(requested)
	if err != nil {
		return apperrValidationKey("directories.error.read_failed", msgDirectoryUnreadable)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return apperrValidationKey("directories.error.read_failed", msgDirectoryUnreadable)
	}
	if !info.IsDir() {
		return apperrValidationKey("directories.error.not_a_directory", msgDirectoryNotDir)
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return apperrValidationKey("directories.error.read_failed", msgDirectoryUnreadable)
	}
	dirNames := make([]string, 0, len(entries))
	fileNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			dirNames = append(dirNames, entry.Name())
			continue
		}
		fileNames = append(fileNames, entry.Name())
	}
	slices.Sort(dirNames)
	slices.Sort(fileNames)

	parent := filepath.Dir(resolved)
	if parent == resolved {
		// ルート（Unix の "/"、Windows の "C:\"）に親は無い。
		parent = ""
	}
	return c.JSON(http.StatusOK, directoriesResponse{
		Path:        resolved,
		Parent:      parent,
		Directories: dirNames,
		Files:       fileNames,
	})
}
