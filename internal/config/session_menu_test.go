package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// TestSessionMenuMaxPerCWD は session_menu.max_per_cwd の既定値・上書き・検証を固定する。
func TestSessionMenuMaxPerCWD(t *testing.T) {
	if got := Defaults("/tmp/home").SessionMenu.MaxPerCWD; got != 10 {
		t.Errorf("max_per_cwd の既定 = %d, want 10", got)
	}
	if DefaultSessionMenuMaxPerCWD != 10 {
		t.Errorf("DefaultSessionMenuMaxPerCWD = %d, want 10", DefaultSessionMenuMaxPerCWD)
	}
	if got := loadRetentionBody(t, `{}`).SessionMenu.MaxPerCWD; got != 10 {
		t.Errorf("節なしの既定 = %d, want 10", got)
	}
	if got := loadRetentionBody(t, `{"session_menu": {"max_per_cwd": 3}}`).SessionMenu.MaxPerCWD; got != 3 {
		t.Errorf("上書きした値 = %d, want 3", got)
	}

	for _, invalid := range []int{0, -1} {
		cfg := Defaults(t.TempDir())
		cfg.SessionMenu.MaxPerCWD = invalid
		err := cfg.ValidateForUse()
		if err == nil {
			t.Fatalf("%d が受理されています", invalid)
		}
		want := "session_menu.max_per_cwd は 1 以上で指定してください"
		if !strings.Contains(err.Error(), want) {
			t.Errorf("エラー = %q, want %q を含む", err.Error(), want)
		}
	}

	home := t.TempDir()
	t.Setenv(EnvHome, home)
	writeConfig(t, home, `{"session_menu": {"max_per_cwd": 0}}`, 0o600)
	var buf bytes.Buffer
	_, err := Load(slog.New(slog.NewTextHandler(&buf, nil)))
	if err == nil {
		t.Fatal("Load で 0 が受理されています")
	}
	if !strings.Contains(err.Error(), "session_menu.max_per_cwd は 1 以上で指定してください: 0") {
		t.Errorf("Load のエラー = %q", err.Error())
	}
}
