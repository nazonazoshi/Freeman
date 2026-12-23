package tool_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"freeman/internal/shell"
	"freeman/internal/testutil"
	"freeman/internal/tool"
)

// bashExec は bash ツール用の実行前提を作る。
func bashExec(t *testing.T) tool.ExecContext {
	t.Helper()
	dir := t.TempDir()
	return tool.ExecContext{
		CWD:            dir,
		SessionDir:     filepath.Join(dir, "session"),
		Turn:           1,
		Seq:            1,
		OutputMaxChars: 40000,
	}
}

// TestBashCombinesOutputAndExitCode は stdout と stderr の結合と exit code を確認する（R-TOL-1）。
func TestBashCombinesOutputAndExitCode(t *testing.T) {
	bash := tool.NewBash(time.Minute, shell.Spec{})
	execCtx := bashExec(t)

	tests := []struct {
		name     string
		command  string
		wantExit int
		wantSub  []string
		failed   bool
	}{
		{
			name:     "成功",
			command:  `echo out && echo err 1>&2 && exit 0`,
			wantExit: 0,
			wantSub:  []string{"out", "err", "exit code: 0"},
		},
		{
			name:     "失敗",
			command:  `echo before && echo boom 1>&2 && exit 3`,
			wantExit: 3,
			wantSub:  []string{"before", "boom", "exit code: 3"},
			failed:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			execCtx.Seq++
			result := runTool(t, bash, execCtx, `{"command":"`+test.command+`","description":"テスト実行"}`)
			if result.ExitCode != test.wantExit {
				t.Errorf("ExitCode = %d, want %d: %s", result.ExitCode, test.wantExit, result.Text)
			}
			if result.Failed != test.failed {
				t.Errorf("Failed = %v, want %v", result.Failed, test.failed)
			}
			for _, want := range test.wantSub {
				if !strings.Contains(result.Text, want) {
					t.Errorf("本文に %q がありません: %s", want, result.Text)
				}
			}
		})
	}
}

// TestBashUsesConfiguredShell は agent.shell で指定したシェルで実行することを確認する。
func TestBashUsesConfiguredShell(t *testing.T) {
	execCtx := bashExec(t)
	tests := []struct {
		name    string
		spec    shell.Spec
		command string
		want    string
	}{
		{
			name:    "既定のシェル",
			spec:    shell.Spec{},
			command: "echo hello",
			want:    "hello",
		},
	}
	if runtime.GOOS == "windows" {
		tests = append(tests,
			struct {
				name    string
				spec    shell.Spec
				command string
				want    string
			}{
				name:    "cmd",
				spec:    shell.Spec{Kind: shell.KindCmd},
				command: "echo hello",
				want:    "hello",
			},
		)
		if _, ok := shell.DetectGitBash(); ok {
			gitBash, err := shell.Resolve("bash")
			if err != nil {
				t.Fatalf("Git Bash を解決できませんでした: %v", err)
			}
			tests = append(tests,
				struct {
					name    string
					spec    shell.Spec
					command string
					want    string
				}{
					name:    "git bash",
					spec:    gitBash,
					command: `echo "hello from $BASH_VERSION"`,
					want:    "hello from",
				},
			)
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			execCtx.Seq++
			bash := tool.NewBash(time.Minute, test.spec)
			result := runTool(t, bash, execCtx,
				`{"command":`+quoteJSONForToolTest(test.command)+`,"description":"シェル確認"}`)
			if result.Failed {
				t.Fatalf("実行に失敗しました: %s", result.Text)
			}
			if !strings.Contains(result.Text, test.want) {
				t.Errorf("出力に %q がありません: %s", test.want, result.Text)
			}
		})
	}
}

// TestBashTimeoutKillsProcessGroup は A8 の契約（孤児プロセス不在）を確認する。
func TestBashTimeoutKillsProcessGroup(t *testing.T) {
	bash := tool.NewBash(time.Minute, shell.Spec{})
	execCtx := bashExec(t)
	pidFile := filepath.Join(execCtx.CWD, "child.pid")

	started := time.Now()
	command := testutil.ToolHelperCommand("sleep", pidFile)
	result := runTool(t, bash, execCtx,
		`{"command":`+quoteJSONForToolTest(command)+`,"description":"タイムアウト確認","timeout_s":1}`)
	elapsed := time.Since(started)

	if !result.Failed {
		t.Fatalf("タイムアウトが失敗になっていません: %+v", result)
	}
	if result.ExitCode != -1 {
		t.Errorf("ExitCode = %d, want -1", result.ExitCode)
	}
	if !strings.Contains(result.Text, "timeout") {
		t.Errorf("タイムアウトの表示がありません: %s", result.Text)
	}
	if elapsed > 20*time.Second {
		t.Errorf("タイムアウトが効いていません: %s", elapsed)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("子プロセスの PID を読めませんでした: %v", err)
	}
	waitProcessGone(t, parsePID(t, string(raw)))
}

// TestBashCancelKillsProcessGroup は利用者の停止（ctx のキャンセル）で
// ツールが戻り、子プロセスが残らないことを確認する（R-TOL-2）。
//
// シェル経由で起動した子（Unix は bash、Windows は既定のシェル）を、
// 実行中のキャンセルで止められることを固定する。Windows で中間の親が先に
// 終了して親子関係が切れる孤児（Git Bash の find.exe など）は、
// このテストの既定シェルでは再現しない。
func TestBashCancelKillsProcessGroup(t *testing.T) {
	bash := tool.NewBash(time.Minute, shell.Spec{})
	execCtx := bashExec(t)
	pidFile := filepath.Join(execCtx.CWD, "child.pid")

	command := testutil.ToolHelperCommand("sleep", pidFile)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	type result struct {
		outcome tool.Outcome
		err     error
		at      time.Time
	}
	done := make(chan result, 1)
	go func() {
		outcome, err := bash.Execute(ctx, []byte(
			`{"command":`+quoteJSONForToolTest(command)+`,"description":"中断確認"}`), execCtx)
		done <- result{outcome, err, time.Now()}
	}()

	// 子プロセスが起動して PID を書くのを待つ。
	var pid int
	ok := testutil.EventuallyWithin(10*time.Second, func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		value, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
		if convErr != nil {
			return false
		}
		pid = value
		return true
	})
	if !ok {
		t.Fatal("子プロセスの PID ファイルが作られませんでした")
	}

	canceled := time.Now()
	cancel()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Execute が失敗しました: %v", r.err)
		}
		if !r.outcome.Failed {
			t.Errorf("中断が失敗になっていません: %+v", r.outcome)
		}
		if r.outcome.ExitCode != -1 {
			t.Errorf("ExitCode = %d, want -1", r.outcome.ExitCode)
		}
		if !strings.Contains(r.outcome.Text, "[interrupted by the user]") {
			t.Errorf("中断の表示がありません: %s", r.outcome.Text)
		}
		if elapsed := r.at.Sub(canceled); elapsed > 10*time.Second {
			t.Errorf("中断に時間がかかりました: %s", elapsed)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("中断で Execute が戻りませんでした")
	}
	waitProcessGone(t, pid)
}

// TestBashRejectsInvalidArguments は未知キー・型不一致を即エラーにする（R-TOL-11）。
func TestBashRejectsInvalidArguments(t *testing.T) {
	bash := tool.NewBash(time.Minute, shell.Spec{})
	execCtx := bashExec(t)

	tests := []struct {
		name      string
		arguments string
		wantSub   string
	}{
		{name: "未知キー", arguments: `{"command":"true","description":"d","unknown":1}`, wantSub: "unknown field"},
		{name: "型不一致", arguments: `{"command":1,"description":"d"}`, wantSub: "cannot unmarshal"},
		{name: "description 欠落", arguments: `{"command":"true"}`, wantSub: "description is required"},
		{name: "command 欠落", arguments: `{"description":"d"}`, wantSub: "command is required"},
		{name: "オブジェクト以外", arguments: `["true"]`, wantSub: "JSON オブジェクト"},
		{name: "timeout_s が負", arguments: `{"command":"true","description":"d","timeout_s":-1}`,
			wantSub: "timeout_s"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := runTool(t, bash, execCtx, test.arguments)
			if !result.Failed {
				t.Fatalf("失敗になっていません: %+v", result)
			}
			if !strings.HasPrefix(result.Text, "ERROR: ") {
				t.Errorf("ERROR: 接頭辞がありません: %s", result.Text)
			}
			if !strings.Contains(result.Text, test.wantSub) {
				t.Errorf("本文に %q がありません: %s", test.wantSub, result.Text)
			}
		})
	}
}
