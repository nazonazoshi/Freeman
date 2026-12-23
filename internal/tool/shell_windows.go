package tool

import (
	"os/exec"
	"syscall"

	"freeman/internal/shell"
)

// shellCommand は spec のシェルで command を実行する exec.Cmd を作る。
//
// cmd.exe は CommandLineToArgvW と異なる解釈をするため、Go の引数エスケープに
// 任せず SysProcAttr.CmdLine にコマンドライン全体を組み立てて渡す。
// bash と PowerShell は通常の引数として渡せる。
func shellCommand(spec shell.Spec, command string) *exec.Cmd {
	executable := spec.Executable()
	args := spec.Command(command)
	cmd := exec.Command(executable, args...)
	switch spec.Kind {
	case shell.KindCmd:
		line := `"` + executable + `" /S /C "` + command + `"`
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
	default:
		// コンソールウィンドウを開かない（サーバは GUI 無しで動く）。
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	}
	return cmd
}
