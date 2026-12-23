package app

import (
	"fmt"
	"os/exec"
	"runtime"
)

// openBrowser は OS の既定ブラウザで url を開く。
// ブラウザの終了は待たない（サーバ起動を妨げない）。
func openBrowser(url string) error {
	var command string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		command, args = "open", []string{url}
	case "windows":
		command, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		command, args = "xdg-open", []string{url}
	}

	cmd := exec.Command(command, args...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("%s の起動に失敗しました: %w", command, err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
