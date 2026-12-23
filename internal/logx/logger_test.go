package logx

import (
	"bytes"
	"freeman/internal/testutil"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNewLoggerWithoutDirWritesToStderrOnly(t *testing.T) {
	var buf bytes.Buffer
	logger, closer, err := NewLogger("", &buf)
	if err != nil {
		t.Fatalf("NewLogger が失敗しました: %v", err)
	}
	logger.Info("stderr のみ", "key", "value")
	if err := closer.Close(); err != nil {
		t.Fatalf("Close が失敗しました: %v", err)
	}
	if !strings.Contains(buf.String(), "stderr のみ") {
		t.Errorf("stderr にログがありません: %s", buf.String())
	}
}

func TestNewLoggerWithDirWritesDailyFile(t *testing.T) {
	dir := t.TempDir()
	var stderr bytes.Buffer
	logger, closer, err := NewLogger(dir, &stderr)
	if err != nil {
		t.Fatalf("NewLogger が失敗しました: %v", err)
	}
	logger.Info("ファイルにも書く", "key", "value")
	if err := closer.Close(); err != nil {
		t.Fatalf("Close が失敗しました: %v", err)
	}

	if !strings.Contains(stderr.String(), "ファイルにも書く") {
		t.Errorf("stderr にログがありません: %s", stderr.String())
	}

	path := filepath.Join(dir, time.Now().Format(dateLayout)+".log")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("日次ログファイルの読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(body), "ファイルにも書く") {
		t.Errorf("日次ログファイルにログがありません: %s", body)
	}
	testutil.AssertFileMode(t, path, 0o640)
}

func TestDailyWriterRotatesOnDateChange(t *testing.T) {
	dir := t.TempDir()
	first := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	current := first
	writer := &dailyWriter{dir: dir, now: func() time.Time { return current }}

	if _, err := writer.Write([]byte("first\n")); err != nil {
		t.Fatalf("Write が失敗しました: %v", err)
	}
	current = first.AddDate(0, 0, 1)
	if _, err := writer.Write([]byte("second\n")); err != nil {
		t.Fatalf("Write が失敗しました: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close が失敗しました: %v", err)
	}
	// 閉じた後の Write は開き直す。
	if _, err := writer.Write([]byte("third\n")); err != nil {
		t.Fatalf("Close 後の Write が失敗しました: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("2 回目の Close が失敗しました: %v", err)
	}

	for name, want := range map[string]string{
		"20260101.log": "first\n",
		"20260102.log": "second\nthird\n",
	} {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s の読み込みに失敗しました: %v", name, err)
		}
		if string(body) != want {
			t.Errorf("%s = %q, want %q", name, body, want)
		}
	}
}

func TestOr(t *testing.T) {
	logger, closer, err := NewLogger("", io.Discard)
	if err != nil {
		t.Fatalf("NewLogger が失敗しました: %v", err)
	}
	defer func() { _ = closer.Close() }()

	if Or(logger) != logger {
		t.Error("Or が渡したロガーを返していません")
	}
	if Or(nil) == nil {
		t.Error("Or(nil) が nil を返しました")
	}
}
