//go:build !windows

package shell

import "os/exec"

// hideWindow は何もしない（Unix にはコンソールウィンドウが無い）。
func hideWindow(cmd *exec.Cmd) {}

// isWindows は Windows 上かを返す。
func isWindows() bool { return false }
