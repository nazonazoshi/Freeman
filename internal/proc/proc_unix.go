//go:build !windows

package proc

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// SetProcessGroup は子プロセスを新しいプロセスグループへ移す。
// プロセスグループ ID は先頭プロセスの PID になる。
func SetProcessGroup(cmd *exec.Cmd) {
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.Setpgid = true
	cmd.SysProcAttr = attr
}

// WrapBatch は Unix では何もしない（バッチファイルは存在しない）。
func WrapBatch(*exec.Cmd) {}

// Start は cmd を開始する。Unix はプロセスグループごと止まるため、Windows の
// ジョブオブジェクトに相当する事前登録は要らない。
func Start(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("proc: コマンドが nil です")
	}
	return cmd.Start()
}

// Release は Unix では何もしない。プロセスグループは KillTree で止まる。
func Release(*exec.Cmd) {}

// KillTree はプロセスグループ全体へ SIGKILL を送る。
// 既に終了していれば ESRCH になるだけなので成功として扱う。
func KillTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	// 負の PID はプロセスグループ全体を指す。
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// AwaitGone は残った孫プロセスが消えるまで最大 500ms 待つ。
// 直接の子は呼び出し側の Wait で回収済みなので、ここで残るのは孫プロセスだけ。
func AwaitGone(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	for range 50 {
		if !GroupAlive(pid) {
			return
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		time.Sleep(10 * time.Millisecond)
	}
}

// GroupAlive はプロセスグループに属するプロセスが残っているかを返す。
func GroupAlive(pid int) bool {
	err := syscall.Kill(-pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}

// Alive は PID のプロセスが生存しているかを返す。
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	return errors.Is(err, syscall.EPERM)
}
