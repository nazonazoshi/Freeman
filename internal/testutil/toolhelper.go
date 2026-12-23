package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ToolHelperArg はテストバイナリ自身をツール実行のヘルパーとして起動する印。
const ToolHelperArg = "freeman-tool-helper"

// ToolHelperCommand はテストバイナリをヘルパーとして呼ぶシェルコマンドを返す。
//
// bash と cmd.exe の両方で動くよう、OS に合わせて引数を引用する。
func ToolHelperCommand(mode string, args ...string) string {
	path, err := filepath.Abs(os.Args[0])
	if err != nil {
		path = os.Args[0]
	}
	parts := []string{quoteShellArg(path), ToolHelperArg, mode}
	for _, arg := range args {
		parts = append(parts, quoteShellArg(arg))
	}
	return strings.Join(parts, " ")
}

// quoteShellArg はシェルの 1 引数として安全な形に引用する。
func quoteShellArg(arg string) string {
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(arg, `"`, `""`) + `"`
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// RunToolHelper はヘルパーモードで呼ばれたテストバイナリの処理を実行し、終了する。
//
// 呼ばれた側はテストを実行せず os.Exit する。通常の go test 起動では何もしない。
func RunToolHelper(args []string) bool {
	if len(args) < 2 || args[0] != ToolHelperArg {
		return false
	}
	mode, rest := args[1], args[2:]
	switch mode {
	case "sleep":
		// PID ファイルが指定されていれば書いてから眠る。ツールの kill で止められる。
		if len(rest) > 0 && rest[0] != "" {
			_ = os.WriteFile(rest[0], []byte(strconv.Itoa(os.Getpid())), 0o600)
		}
		time.Sleep(time.Minute)
	case "seq":
		count, _ := strconv.Atoi(rest[0])
		for i := 1; i <= count; i++ {
			_, _ = fmt.Fprintln(os.Stdout, i)
		}
	case "noise-fail":
		padding := strings.Repeat("x", 80)
		for i := 1; i <= 100; i++ {
			_, _ = fmt.Fprintf(os.Stdout, "noise-%d-%s\n", i, padding)
		}
		fmt.Fprintln(os.Stderr, "--- FAIL: TestSomething")
		for i := 1; i <= 100; i++ {
			_, _ = fmt.Fprintf(os.Stdout, "noise-%d-%s\n", i, padding)
		}
		os.Exit(1)
	case "check":
		data, err := os.ReadFile(rest[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Print(string(data))
		if strings.TrimSpace(string(data)) != "pass" {
			os.Exit(1)
		}
	case "cat-status":
		data, err := os.ReadFile(rest[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Print(string(data))
	case "write-pass":
		if err := os.WriteFile(rest[0], []byte("pass\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "copy-transcript":
		data, err := os.ReadFile(rest[0])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(rest[1], data, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode:", mode)
		os.Exit(2)
	}
	os.Exit(0)
	return true
}
