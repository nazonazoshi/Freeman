//go:build windows

package shell

import (
	"os/exec"
	"syscall"
)

// hideWindow はコンソールウィンドウを開かないようにする（サーバは GUI 無しで動く）。
func hideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}

// isWindows は Windows 上かを返す。
func isWindows() bool { return true }
