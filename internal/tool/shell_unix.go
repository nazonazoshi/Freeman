//go:build !windows

package tool

import (
	"os/exec"

	"freeman/internal/shell"
)

// shellCommand は spec のシェルで command を実行する exec.Cmd を作る。
//
// Unix では指定できるのは bash だけ（config が検証する）。agent.shell に
// フルパスが指定されていればそれを、無ければ PATH 上の bash を使う。
func shellCommand(spec shell.Spec, command string) *exec.Cmd {
	return exec.Command(spec.Executable(), spec.Command(command)...)
}
