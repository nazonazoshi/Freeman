package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"freeman/internal/proc"
	"freeman/internal/shell"
)

// bashName は bash ツールの名前。
const bashName = "bash"

// timeoutExitCode はタイムアウト・シグナルによる終了の終了コード。
const timeoutExitCode = -1

// defaultBashTimeout は agent.bash_timeout_s の既定値。
const defaultBashTimeout = 120 * time.Second

// bashWaitDelay はプロセス終了後、孤児がパイプを握ったままでも Wait を返すまでの上限。
//
// 停止・タイムアウトでは KillTree が孤児ごと止めるため、通常はこの待ちに達しない。
// 効くのは、コマンド自身がバックグラウンドで子を残して親だけ先に終わった場合である。
const bashWaitDelay = 2 * time.Second

// bashParameters は bash の引数スキーマ。
const bashParameters = `{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Command line to run with agent.shell"},
    "description": {"type": "string", "description": "One-line summary of what the command does, written in the user's language and in active voice"},
    "timeout_s": {"type": "integer", "description": "Timeout in seconds. Defaults to agent.bash_timeout_s"}
  },
  "required": ["command", "description"],
  "additionalProperties": false
}`

// bashDescription は bash の説明（英語）。
//
// 「fix code にも使う」と書くと、モデルが sed / cat > によるファイル編集まで bash で
// 済ませてしまい、edit / write が選ばれない。bash は調査・実行に限定し、編集は
// edit / write へ誘導する（§4.4）。
//
// 「exit code: N はコマンドの終了コードであり、ツール自体の失敗ではない」ことも書く。
// grep は一致 0 件で 1、diff は差分ありで 1 を返すため、これが無いとモデルが正常な
// 結果を失敗として扱い、同じ検索をやり直す。
//
// 実行するシェルは agent.shell で変わるため、説明には固定の呼び出し形式を書かない。
// 上限（A-TS-2）に収めるため、シェルの指定方法はここでは短く触れるだけにする。
const bashDescription = "Run a shell command in the session working directory (via agent.shell). " +
	"stdout and stderr are combined, and the result ends with `exit code: N`. " +
	"Use this to inspect the repository, run builds and tests, and read their output. " +
	"Do not modify files through this tool (no sed -i, no shell redirection into files); " +
	"use `edit` or `write` instead. " +
	"A non-zero `exit code: N` is the command's own status, not a tool failure: `grep` " +
	"returns 1 when nothing matched and `diff` returns 1 when the files differ, and both " +
	"can be the expected result."

// Bash はシェル（agent.shell、既定は Unix が bash -c、Windows が cmd.exe /C）で
// コマンドを実行するツール。
type Bash struct {
	// DefaultTimeout は timeout_s 省略時のタイムアウト。
	DefaultTimeout time.Duration
	// Shell は実行に使うシェル。Path が空なら名前で起動する。
	Shell shell.Spec
}

var _ Tool = (*Bash)(nil)

// NewBash は bash ツールを作る。timeout が 0 以下なら既定 120 秒（agent.bash_timeout_s）、
// spec が空なら OS の既定のシェルを使う。
func NewBash(timeout time.Duration, spec shell.Spec) *Bash {
	if timeout <= 0 {
		timeout = defaultBashTimeout
	}
	if spec.Kind == "" {
		spec = shell.Default()
	}
	return &Bash{DefaultTimeout: timeout, Shell: spec}
}

// bashArgs は bash の引数。
type bashArgs struct {
	Command     string `json:"command"`
	Description string `json:"description"`
	TimeoutS    int    `json:"timeout_s"`
}

// Definition は bash のツール定義を返す。
func (b *Bash) Definition() Definition {
	return Definition{Name: bashName, Description: bashDescription, Parameters: json.RawMessage(bashParameters)}
}

// Execute はコマンドを実行し、stdout と stderr を結合して exit code を付けて返す（R-TOL-1）。
//
// タイムアウトと中断ではプロセスツリー全体を停止し（Unix は SIGKILL、Windows はジョブオブジェクト）、孤児プロセスを残さない（R-TOL-2）。
func (b *Bash) Execute(ctx context.Context, raw json.RawMessage, execCtx ExecContext) (Outcome, error) {
	var args bashArgs
	if err := DecodeArgs(raw, &args); err != nil {
		return Fail("%s: 引数が不正です: %v", bashName, err)
	}
	if args.Command == "" {
		return Fail("%s: command is required", bashName)
	}
	if args.Description == "" {
		return Fail("%s: description is required", bashName)
	}
	if args.TimeoutS < 0 {
		return Fail("%s: timeout_s must not be negative", bashName)
	}
	timeout := b.DefaultTimeout
	if args.TimeoutS > 0 {
		timeout = time.Duration(args.TimeoutS) * time.Second
	}
	if execCtx.CWD == "" {
		return Fail("%s: 作業ディレクトリが未設定です", bashName)
	}

	cmd := shellCommand(b.Shell, args.Command)
	cmd.Dir = execCtx.CWD
	// 子プロセスを同じプロセスグループにまとめ、タイムアウト時に一括で kill する。
	// Windows はジョブオブジェクトへ登録し、孤児ごと止める。
	proc.SetProcessGroup(cmd)
	// 孤児がパイプを握ったままでも Wait を返す（A8 の孤児なし）。
	cmd.WaitDelay = bashWaitDelay
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	if err := proc.Start(cmd); err != nil {
		return Fail("%s: コマンドを開始できませんでした: %v", bashName, err)
	}
	defer proc.Release(cmd)
	done := make(chan struct{}, 1)
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
		outcome, err := bashOutcome(&output, cmd, waitErr)
		if err != nil {
			return Fail("%s: コマンドの完了を待てませんでした: %v", bashName, err)
		}
		return outcome, nil
	case <-ctx.Done():
		_ = proc.KillTree(cmd)
		<-done
		proc.AwaitGone(cmd)
		outcome := Outcome{Text: withExitCode(&output, timeoutExitCode), ExitCode: timeoutExitCode, Failed: true}
		outcome.Text += "\n[interrupted by the user]\n"
		return outcome, nil
	case <-timer.C:
		_ = proc.KillTree(cmd)
		<-done
		proc.AwaitGone(cmd)
		text := withExitCode(&output, timeoutExitCode)
		return Outcome{
			Text:     fmt.Sprintf("%s\n[timeout: command exceeded %s; the process group was killed]", text, timeout),
			ExitCode: timeoutExitCode,
			Failed:   true,
		}, nil
	}
}

// bashOutcome はコマンドの終了結果を組み立てる。
func bashOutcome(output *bytes.Buffer, cmd *exec.Cmd, waitErr error) (Outcome, error) {
	exitCode := 0
	if waitErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			exitCode = exitErr.ExitCode()
		} else if errors.Is(waitErr, exec.ErrWaitDelay) {
			// プロセスは終了済みで、孤児がパイプを握っているだけ。終了コードはプロセスの値を使う。
			if state := cmd.ProcessState; state != nil {
				exitCode = state.ExitCode()
			}
		} else {
			return Outcome{}, waitErr
		}
	}
	return Outcome{
		Text:     withExitCode(output, exitCode),
		ExitCode: exitCode,
		Failed:   exitCode != 0,
	}, nil
}

// withExitCode は出力の末尾に exit code を付ける。
func withExitCode(output *bytes.Buffer, exitCode int) string {
	text := output.String()
	if text != "" && text[len(text)-1] != '\n' {
		text += "\n"
	}
	return fmt.Sprintf("%sexit code: %d", text, exitCode)
}
