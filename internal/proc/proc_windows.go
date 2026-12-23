//go:build windows

package proc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// jobs は Start で起動したコマンドごとのジョブオブジェクト。
//
// ジョブは「所属」でプロセスを止めるため、スナップショットの親子関係をたどれない
// 孤児プロセス（Git Bash の find.exe など、中間の親が先に終了したもの）も止められる。
var (
	jobsMu sync.Mutex
	jobs   = map[*exec.Cmd]windows.Handle{}
)

// SetProcessGroup は何もしない。
// Windows には Unix のプロセスグループが無い。Start がジョブオブジェクトへ登録する。
func SetProcessGroup(cmd *exec.Cmd) {}

// WrapBatch は .bat / .cmd を cmd.exe 経由で実行できるように cmd を書き換える。
//
// CreateProcess はバッチファイルを直接起動できないため、cmd.exe /S /C を通す。
// それ以外の実行ファイルと既に解決に失敗している cmd はそのまま残す。
func WrapBatch(cmd *exec.Cmd) {
	if cmd == nil || cmd.Err != nil || cmd.Path == "" {
		return
	}
	switch strings.ToLower(filepath.Ext(cmd.Path)) {
	case ".bat", ".cmd":
	default:
		return
	}
	shell := comspec()
	line := quoteCmdArg(cmd.Path)
	for _, arg := range cmd.Args[1:] {
		line += " " + quoteCmdArg(arg)
	}
	cmd.Path = shell
	cmd.Args = []string{shell, "/S", "/C", line}
	// 既存の SysProcAttr は保持し、CmdLineQuantity だけを足す。
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.CmdLine = `"` + shell + `" /S /C "` + line + `"`
	cmd.SysProcAttr = attr
}

// comspec は cmd.exe のパスを返す。
func comspec() string {
	if shell := os.Getenv("COMSPEC"); shell != "" {
		return strings.Trim(shell, `"`)
	}
	return "cmd.exe"
}

// quoteCmdArg は cmd.exe 向けに引数を引用符で包む。空白や特殊文字を含むときだけ包む。
//
// 内部の引用符は "" に二重化する。cmd.exe は \" をエスケープとして解釈しないため、
// Go 標準の CommandLineToArgvW 向けエスケープは使えない。
func quoteCmdArg(arg string) string {
	if arg == "" {
		return `""`
	}
	if strings.ContainsAny(arg, " \t\"&|<>()^") {
		return `"` + strings.ReplaceAll(arg, `"`, `""`) + `"`
	}
	return arg
}

// Start は cmd を開始し、ジョブオブジェクトへ登録する。
//
// 一時停止（CREATE_SUSPENDED）で起動し、ジョブへ登録してから再開する。登録前に
// 子プロセスが生まれると、その子はジョブに入らず止められなくなるためである。
// ジョブには KILL_ON_JOB_CLOSE を付け、Release で確実に後始末できるようにする。
//
// ジョブを作れない・登録できない環境（Freeman 自体がジョブの中で動いている場合など）
// ではジョブを使わず通常起動し、停止は従来のスナップショット方式へフォールバックする。
// Start で起動した cmd は、Wait の後に Release を呼ぶこと（ジョブハンドルを閉じる）。
func Start(cmd *exec.Cmd) error {
	if cmd == nil {
		return errors.New("proc: コマンドが nil です")
	}
	job, err := createJob()
	if err != nil {
		// ジョブが使えなくてもコマンド自体は動かせるようにする。
		return cmd.Start()
	}
	attr := syscall.SysProcAttr{}
	if cmd.SysProcAttr != nil {
		attr = *cmd.SysProcAttr
	}
	attr.CreationFlags |= windows.CREATE_SUSPENDED
	cmd.SysProcAttr = &attr
	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	pid := uint32(cmd.Process.Pid)
	assigned := assignJob(job, pid) == nil
	if !assigned {
		// 登録できなければジョブは捨てて再開する（停止はスナップショット方式になる）。
		_ = windows.CloseHandle(job)
	}
	if err := resumeProcess(pid); err != nil {
		// 未登録ならジョブは既に閉じている。登録済みのときだけここで閉じる。
		if assigned {
			_ = windows.CloseHandle(job)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if !assigned {
		return nil
	}
	jobsMu.Lock()
	jobs[cmd] = job
	jobsMu.Unlock()
	return nil
}

// createJob は KILL_ON_JOB_CLOSE を付けたジョブオブジェクトを作る。
func createJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// assignJob は停止状態のプロセスをジョブへ登録する。
func assignJob(job windows.Handle, pid uint32) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	return windows.AssignProcessToJobObject(job, process)
}

// resumeProcess は pid のスレッドをすべて再開する。
//
// os/exec はスレッドハンドルを公開しないため、スナップショットから列挙して開く。
// 途中のスレッドで失敗しても残りは再開する（再開漏れで止まったままのスレッドを
// 残さない）。1 本でも再開できれば成功として扱う。
func resumeProcess(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	var firstErr error
	resumed := false
	for err := windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			if firstErr == nil {
				firstErr = openErr
			}
			continue
		}
		_, resumeErr := windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if resumeErr != nil {
			if firstErr == nil {
				firstErr = resumeErr
			}
			continue
		}
		resumed = true
	}
	if !resumed {
		if firstErr != nil {
			return firstErr
		}
		return errors.New("proc: 起動したプロセスのスレッドが見つかりません")
	}
	return nil
}

// Release は cmd に結び付けたジョブを閉じる。cmd.Wait が返った後に呼ぶ。
//
// KILL_ON_JOB_CLOSE により、残っているプロセス（パイプを握った孤児など）はここで終了する。
func Release(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	jobsMu.Lock()
	defer jobsMu.Unlock()
	job, ok := jobs[cmd]
	if !ok {
		return
	}
	delete(jobs, cmd)
	_ = windows.CloseHandle(job)
}

// terminateJob は cmd に結び付けたジョブを終了する。ジョブが無ければ false を返す。
//
// Release がジョブを閉じるのと同じロックの中で終了する。ロックの外で参照を持つと、
// Release に続く二重終了で閉じたハンドルへ触れる恐れがある。
func terminateJob(cmd *exec.Cmd) (bool, error) {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	job, ok := jobs[cmd]
	if !ok {
		return false, nil
	}
	return true, windows.TerminateJobObject(job, 1)
}

// KillTree は root とその子孫、および cmd が Start で起動されたものであれば
// ジョブに属する全プロセスを強制終了する。
//
// ジョブがあれば所属で止めるため、親子関係が切れた孤児も漏れない。無ければ
// スナップショットを先に取り、親から順に止める（root を止めれば子の新規生成が止まる）。
// Windows は親が終了しても子の ParentProcessID に元の親 PID が残るため、
// root が既に終了していても孫は止められる。ただし親子関係が snapshot 時点に
// 存在したものに限る。
func KillTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if ok, err := terminateJob(cmd); ok {
		// ジョブに属するプロセスをまとめて終了する。
		return err
	}
	root := cmd.Process.Pid
	children := descendants(root)
	var errs []error
	ordered := append([]int{root}, children...)
	for _, pid := range ordered {
		if err := terminate(pid); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// AwaitGone は Windows では何もしない。ジョブの終了（TerminateJobObject）か
// スナップショットの停止で子孫まで終了させている。
func AwaitGone(cmd *exec.Cmd) {}

// GroupAlive は PID が生存しているかを返す（Windows にプロセスグループは無い）。
func GroupAlive(pid int) bool { return Alive(pid) }

// Alive は PID のプロセスが生存しているかを返す。
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION|syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		// アクセス拒否はプロセスが存在している可能性があるため生存とみなす。
		return errors.Is(err, syscall.ERROR_ACCESS_DENIED)
	}
	defer syscall.CloseHandle(handle)
	event, err := syscall.WaitForSingleObject(handle, 0)
	if err != nil {
		return true
	}
	return event == syscall.WAIT_TIMEOUT
}

// descendants は parent の子孫 PID を、親から遠い順（BFS）で返す。
func descendants(parent int) []int {
	children := make(map[int][]int)
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer syscall.CloseHandle(snapshot)
	var entry syscall.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := syscall.Process32First(snapshot, &entry); err != nil {
		return nil
	}
	for {
		children[int(entry.ParentProcessID)] = append(children[int(entry.ParentProcessID)], int(entry.ProcessID))
		if err := syscall.Process32Next(snapshot, &entry); err != nil {
			break
		}
	}
	var result []int
	seen := map[int]bool{parent: true}
	queue := []int{parent}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, child := range children[current] {
			if child == 0 || seen[child] {
				continue
			}
			seen[child] = true
			result = append(result, child)
			queue = append(queue, child)
		}
	}
	return result
}

// terminate は PID のプロセスを強制終了する。既に終了していれば成功として扱う。
func terminate(pid int) error {
	if pid <= 0 || !Alive(pid) {
		return nil
	}
	handle, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		if !Alive(pid) {
			return nil
		}
		return err
	}
	defer syscall.CloseHandle(handle)
	if err := syscall.TerminateProcess(handle, 1); err != nil {
		if !Alive(pid) {
			return nil
		}
		return err
	}
	return nil
}
