package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/testutil"
)

// acceptanceDefaultAddr は受入基準 A1 が示す既定の待受先。
const acceptanceDefaultAddr = "127.0.0.1:8108"

// syncBuffer は子プロセスの stderr をテスト goroutine と共有する。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write は書き込みを受け付ける。
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String は現時点までの出力を返す。
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// buildBinary は実バイナリをビルドしてパスを返す（A1 / A24 / A25 の実起動用）。
func buildBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "freeman"+exeSuffix())
	build := exec.Command("go", "build", "-o", path, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("freeman のビルドに失敗しました: %v\n%s", err, out)
	}
	return path
}

// binaryEnv は FREEMAN_HOME を差し替えた子プロセス環境を返す。
func binaryEnv(home string, extra ...string) []string {
	env := make([]string, 0, len(os.Environ())+len(extra)+1)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, config.EnvHome+"=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, config.EnvHome+"="+home)
	return append(env, extra...)
}

// writeConfig は FREEMAN_HOME に config.json を書く。mode は A25 の権限検証に使う。
func writeConfig(t *testing.T, home string, content map[string]any, mode os.FileMode) {
	t.Helper()
	// 既存ファイルには既定プロファイルや各項目の既定値が補われないため、
	// テスト用の最小プロファイルを足し、書かれているプロファイルの必須項目も埋める。
	providers, _ := content["providers"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
	}
	for name, raw := range providers {
		profile, _ := raw.(map[string]any)
		if profile == nil {
			profile = map[string]any{}
		}
		for key, value := range map[string]any{"protocol": "openai-chat", "base_url": "https://example.test/v1", "user_agent": "freeman/0.1", "timeout_seconds": 300} {
			if _, ok := profile[key]; !ok {
				profile[key] = value
			}
		}
		providers[name] = profile
	}
	if _, ok := providers["opencode-go"]; !ok {
		providers["opencode-go"] = map[string]any{"protocol": "openai-chat", "base_url": "https://example.test/v1", "user_agent": "freeman/0.1", "timeout_seconds": 300}
	}
	content["providers"] = providers
	if _, ok := content["default_provider"]; !ok {
		content["default_provider"] = "opencode-go"
	}
	data, err := json.Marshal(content)
	if err != nil {
		t.Fatalf("設定の JSON 変換に失敗しました: %v", err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("FREEMAN_HOME の作成に失敗しました: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, config.ConfigFileName), data, mode); err != nil {
		t.Fatalf("config.json の書き込みに失敗しました: %v", err)
	}
	// WriteFile は既存ファイルの権限を変えないため、明示的に揃える。
	if err := os.Chmod(filepath.Join(home, config.ConfigFileName), mode); err != nil {
		t.Fatalf("config.json の権限変更に失敗しました: %v", err)
	}
}

// startBinary は実バイナリを起動し、stderr の収集と後始末を用意する。
func startBinary(t *testing.T, binary string, env []string) (*exec.Cmd, *syncBuffer) {
	t.Helper()
	return startBinaryArgs(t, binary, env)
}

// startBinaryArgs は引数付きで実バイナリを起動する。
func startBinaryArgs(t *testing.T, binary string, env []string, args ...string) (*exec.Cmd, *syncBuffer) {
	t.Helper()
	stderr := &syncBuffer{}
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("freeman の起動に失敗しました: %v", err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd, stderr
}

// waitForOutput は stderr に want が現れるまで待つ。
func waitForOutput(t *testing.T, stderr *syncBuffer, want string) {
	t.Helper()
	found := testutil.EventuallyWithin(20*time.Second, func() bool {
		return strings.Contains(stderr.String(), want)
	})
	if !found {
		t.Fatalf("stderr に %q が現れませんでした: %s", want, stderr.String())
	}
}

// exeSuffix は Windows の実行ファイル拡張子を返す。
func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// requestShutdown は実行中バイナリへ優しい終了（SIGINT）を頼む。
// main は SIGINT/SIGTERM の両方を受け付ける。Windows では Process.Signal が効かないため、
// 呼び出し側は Kill に落とす（終了コードは問わない）。
func requestShutdown(t *testing.T, cmd *exec.Cmd) bool {
	t.Helper()
	if runtime.GOOS == "windows" {
		return false
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("SIGINT の送信に失敗しました: %v", err)
	}
	return true
}

// stopBinary は SIGTERM を送り、グレースフルシャットダウンでの正常終了を確認する。
func stopBinary(t *testing.T, cmd *exec.Cmd, stderr *syncBuffer) {
	t.Helper()
	if !requestShutdown(t, cmd) {
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("プロセスの終了に失敗しました: %v", err)
		}
		// Kill の終了コード（Windows は 1）は問わない。
		_ = cmd.Wait()
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SIGTERM 後に異常終了しました: %v: %s", err, stderr.String())
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("SIGTERM 後に終了しませんでした: %s", stderr.String())
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("終了コード = %d, want 0: %s", code, stderr.String())
	}
}

// freeAddr は 127.0.0.1 の空きポートアドレスを返す。
func freeAddr(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("空きポートの取得に失敗しました: %v", err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("リスナのクローズに失敗しました: %v", err)
	}
	return addr
}

// portAvailable は addr で待ち受けできるかを返す。
func portAvailable(addr string) bool {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

// TestBinaryServesRootAndPrintsURLOnStderr は A1 を実バイナリで固定する。
//
// 既定の 127.0.0.1:8108 で待ち受け、`/` が 200 を返すこと、ブラウザを開けなくても
// URL が stderr に出ること、SIGTERM で終了コード 0 になることを確認する。
func TestBinaryServesRootAndPrintsURLOnStderr(t *testing.T) {
	if !portAvailable(acceptanceDefaultAddr) {
		t.Skipf("%s が使用中のため、既定アドレスでの実起動テストを省略します", acceptanceDefaultAddr)
	}
	binary := buildBinary(t)
	home := t.TempDir()
	// open_browser は明示で true にし、PATH を空にしてブラウザ起動を失敗させる。
	writeConfig(t, home, map[string]any{
		"server": map[string]any{"shutdown_timeout_sec": 2, "open_browser": true},
	}, 0o600)

	cmd, stderr := startBinary(t, binary, binaryEnv(home, "PATH="+t.TempDir()))

	url := "http://" + acceptanceDefaultAddr + "/"
	waitForOutput(t, stderr, "URL: "+url)
	if runtime.GOOS != "windows" {
		waitForOutput(t, stderr, "ブラウザを開けませんでした")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET / が失敗しました: %v: %s", err, stderr.String())
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / のステータス = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("本文の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(body), "Freeman") {
		t.Errorf("トップページに Freeman がありません: %s", body)
	}

	stopBinary(t, cmd, stderr)

	// シャットダウン後は待ち受けていない。
	if resp, err := client.Get(url); err == nil {
		_ = resp.Body.Close()
		t.Error("シャットダウン後もサーバが応答しています")
	}
}

// TestBinaryRejectsArgumentsWithUsage は A24 を実バイナリで固定する。
//
// 不正なフラグ・サブコマンドでは使い方を stderr に出して終了コード 2 で終わり、
// 設定も読まずサーバも起動しない。--help / -h は使い方を表示して終了コード 0。
func TestBinaryRejectsArgumentsWithUsage(t *testing.T) {
	binary := buildBinary(t)
	for _, args := range [][]string{{"serve"}, {"--bogus"}, {"--addr", "127.0.0.1:1", "--port", "2"}, {"--help", "extra"}} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			home := t.TempDir()
			stderr := &syncBuffer{}
			cmd := exec.Command(binary, args...)
			cmd.Env = binaryEnv(home)
			cmd.Stderr = stderr
			err := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("引数付き起動が終了コード付きで終わりませんでした: %v", err)
			}
			if code := exitErr.ExitCode(); code != 2 {
				t.Fatalf("終了コード = %d, want 2", code)
			}
			usage := stderr.String()
			if !strings.Contains(usage, "使い方: freeman") {
				t.Errorf("使い方が stderr にありません: %q", usage)
			}
			if !strings.Contains(usage, "FREEMAN_HOME") {
				t.Errorf("使い方に設定の説明がありません: %q", usage)
			}
			// 設定を読まないため config.json を生成せず、待受もしない。
			if _, statErr := os.Stat(filepath.Join(home, config.ConfigFileName)); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("引数付き起動で config.json が生成されています: %v", statErr)
			}
			if strings.Contains(usage, "URL: http") {
				t.Errorf("引数付き起動でサーバが起動しています: %q", usage)
			}
		})
	}
}

// TestBinaryHelpExitsZero は --help / -h が使い方を表示して正常終了することを実バイナリで固定する。
func TestBinaryHelpExitsZero(t *testing.T) {
	binary := buildBinary(t)
	for _, args := range [][]string{{"--help"}, {"-h"}} {
		home := t.TempDir()
		stderr := &syncBuffer{}
		cmd := exec.Command(binary, args...)
		cmd.Env = binaryEnv(home)
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: 終了コード = %v, want 0: %s", args, err, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--addr") {
			t.Errorf("%v: 使い方に --addr がありません: %q", args, stderr.String())
		}
		if _, err := os.Stat(filepath.Join(home, config.ConfigFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%v: help 表示で config.json が生成されています", args)
		}
	}
}

// TestBinaryFlagsOverrideAddrAndHome は --addr / --port / --home の上書きを実バイナリで固定する。
func TestBinaryFlagsOverrideAddrAndHome(t *testing.T) {
	binary := buildBinary(t)
	addr := freeAddr(t)
	_, port, _ := net.SplitHostPort(addr)
	home := t.TempDir()
	// config.json の addr とは違うポートで待ち受け、保存先は --home で別の場所にする。
	writeConfig(t, home, map[string]any{
		"server": map[string]any{
			"addr": "127.0.0.1:1", "open_browser": false, "shutdown_timeout_sec": 2,
		},
	}, 0o600)
	altHome := t.TempDir()
	// altHome へは config.json が無いため既定設定が生成される前提だが、ポートは --port で上書きする。
	cmd, stderr := startBinaryArgs(t, binary, binaryEnv(t.TempDir()), "--port", port, "--home", altHome)
	waitForOutput(t, stderr, "URL: http://"+addr+"/")
	if _, err := os.Stat(filepath.Join(altHome, config.ConfigFileName)); err != nil {
		t.Errorf("--home の保存先に config.json がありません: %v", err)
	}
	stopBinary(t, cmd, stderr)

	// --addr の単独指定でも起動できる。
	addr2 := freeAddr(t)
	cmd, stderr = startBinaryArgs(t, binary, binaryEnv(home), "--addr", addr2)
	waitForOutput(t, stderr, "URL: http://"+addr2+"/")
	stopBinary(t, cmd, stderr)
}

// TestBinaryWarnsInsecureConfigWithoutLeakingAPIKey は A25 を実バイナリで固定する。
//
// 0600 でない config.json は起動時に警告し、API キーは stderr のログへ出さない。
func TestBinaryWarnsInsecureConfigWithoutLeakingAPIKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows では 0600 の権限検査を行わない")
	}
	binary := buildBinary(t)
	home := t.TempDir()
	addr := freeAddr(t)
	const apiKey = "sk-test-secret-value-never-logged"
	writeConfig(t, home, map[string]any{
		"server": map[string]any{
			"addr": addr, "open_browser": false, "shutdown_timeout_sec": 2,
		},
		"providers": map[string]any{
			"opencode-go": map[string]any{"api_key": apiKey},
		},
	}, 0o644)

	cmd, stderr := startBinary(t, binary, binaryEnv(home))
	waitForOutput(t, stderr, "config.json の権限が 0600 ではありません")
	waitForOutput(t, stderr, "URL: http://"+addr+"/")

	if strings.Contains(stderr.String(), apiKey) {
		t.Fatalf("API キーがログに出ています: %s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "mode=0644") {
		t.Errorf("警告に実際の権限がありません: %s", stderr.String())
	}

	stopBinary(t, cmd, stderr)
}
