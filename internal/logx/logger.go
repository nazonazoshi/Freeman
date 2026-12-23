// Package logx は stderr と任意の日次ファイルへ書き込む slog.Logger を提供する。
package logx

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// dateLayout は日次ログファイル名の日付部分。
const dateLayout = "20060102"

// Or は logger が nil なら slog.Default を返す。
func Or(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}
	return slog.Default()
}

// NewLogger は stderr と、dir が空でなければ {dir}/YYYYMMDD.log にも書き込む
// slog.Logger を返す。返す io.Closer は日次ファイルのハンドルを閉じる。
func NewLogger(dir string, stderr io.Writer) (*slog.Logger, io.Closer, error) {
	if stderr == nil {
		stderr = os.Stderr
	}
	if dir == "" {
		return slog.New(slog.NewTextHandler(stderr, nil)), nopCloser{}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("ログディレクトリの作成に失敗しました: %s: %w", dir, err)
	}
	daily := &dailyWriter{dir: dir}
	return slog.New(slog.NewTextHandler(io.MultiWriter(stderr, daily), nil)), daily, nil
}

// dailyWriter は日付が変わったら書き込み先のファイルを切り替える io.Writer。
type dailyWriter struct {
	dir  string
	now  func() time.Time
	mu   sync.Mutex
	date string
	file *os.File
}

// Write は現在日付のログファイルへ p を書き込む。
func (w *dailyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := time.Now
	if w.now != nil {
		now = w.now
	}
	date := now().Format(dateLayout)
	if w.file == nil || w.date != date {
		if err := w.rotateLocked(date); err != nil {
			return 0, err
		}
	}
	return w.file.Write(p)
}

// Close は保持しているファイルハンドルを閉じる。
func (w *dailyWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// rotateLocked は日付のファイルを開き直す。呼び出し側でロックする。
func (w *dailyWriter) rotateLocked(date string) error {
	var errs []error
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			errs = append(errs, err)
		}
		w.file = nil
	}
	// ログには会話内容が含まれ得るため、所有者とグループのみ読み取り可能にする。
	file, err := os.OpenFile(filepath.Join(w.dir, date+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
	if err != nil {
		errs = append(errs, fmt.Errorf("ログファイルのオープンに失敗しました: %w", err))
		return errors.Join(errs...)
	}
	w.file = file
	w.date = date
	return errors.Join(errs...)
}

// nopCloser は何もしない io.Closer。
type nopCloser struct{}

// Close は常に nil を返す。
func (nopCloser) Close() error { return nil }
