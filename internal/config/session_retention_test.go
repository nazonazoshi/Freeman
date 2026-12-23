package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// loadRetentionBody は home の config.json に本文を書いて読み込む。
func loadRetentionBody(t *testing.T, body string) *Config {
	t.Helper()
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	writeConfig(t, home, body, 0o600)
	var buf bytes.Buffer
	cfg, err := Load(slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil {
		t.Fatalf("Load が失敗しました: %v\nlog: %s", err, buf.String())
	}
	return cfg
}

// TestSessionRetentionDefaults は session_retention 節の既定値を固定する（計画書 §4・§8 ステップ1）。
func TestSessionRetentionDefaults(t *testing.T) {
	got := Defaults("/tmp/home").SessionRetention
	if got.MaxSessionsPerCWD != 50 {
		t.Errorf("max_sessions_per_cwd の既定 = %d, want 50", got.MaxSessionsPerCWD)
	}
	if DefaultSessionRetentionMaxPerCWD != 50 {
		t.Errorf("DefaultSessionRetentionMaxPerCWD = %d, want 50", DefaultSessionRetentionMaxPerCWD)
	}
	if got.TrashRetentionDays != 30 {
		t.Errorf("trash_retention_days の既定 = %d, want 30", got.TrashRetentionDays)
	}
	if DefaultTrashRetentionDays != 30 {
		t.Errorf("DefaultTrashRetentionDays = %d, want 30", DefaultTrashRetentionDays)
	}

	// session_retention 節が無い JSON を読むと既定値 50/30 が入る。
	cfg := loadRetentionBody(t, `{}`)
	if cfg.SessionRetention.MaxSessionsPerCWD != 50 || cfg.SessionRetention.TrashRetentionDays != 30 {
		t.Errorf("節なしの既定 = %+v, want {50 30}", cfg.SessionRetention)
	}
}

// TestSessionRetentionExplicitZero は明示した 0 が既定値で潰れないことを確認する（計画書 §4）。
// 0 は「無効」の意味であり、mergeDefaults で補完すると無効化できなくなる。
func TestSessionRetentionExplicitZero(t *testing.T) {
	cfg := loadRetentionBody(t, `{"session_retention": {"max_sessions_per_cwd": 0, "trash_retention_days": 0}}`)
	if cfg.SessionRetention.MaxSessionsPerCWD != 0 || cfg.SessionRetention.TrashRetentionDays != 0 {
		t.Errorf("明示した 0 が潰れています: %+v", cfg.SessionRetention)
	}

	// ValidateForUse（mergeDefaults + normalize）を通っても 0 のまま残る。
	cfg.SessionRetention = SessionRetentionConfig{}
	if err := cfg.ValidateForUse(); err != nil {
		t.Fatalf("ValidateForUse が失敗しました: %v", err)
	}
	if cfg.SessionRetention.MaxSessionsPerCWD != 0 || cfg.SessionRetention.TrashRetentionDays != 0 {
		t.Errorf("ValidateForUse で明示した 0 が潰れています: %+v", cfg.SessionRetention)
	}
}

// TestSessionRetentionNegative は負値が設定エラーになることを確認する（計画書 §4）。
func TestSessionRetentionNegative(t *testing.T) {
	for _, item := range []struct {
		name   string
		mutate func(*SessionRetentionConfig)
		want   string
	}{
		{
			name:   "max_sessions_per_cwd が負値",
			mutate: func(s *SessionRetentionConfig) { s.MaxSessionsPerCWD = -1 },
			want:   "session_retention.max_sessions_per_cwd は 0 以上で指定してください: -1",
		},
		{
			name:   "trash_retention_days が負値",
			mutate: func(s *SessionRetentionConfig) { s.TrashRetentionDays = -2 },
			want:   "session_retention.trash_retention_days は 0 以上で指定してください: -2",
		},
	} {
		t.Run(item.name, func(t *testing.T) {
			cfg := Defaults(t.TempDir())
			item.mutate(&cfg.SessionRetention)
			err := cfg.ValidateForUse()
			if err == nil {
				t.Fatal("負値が受理されています")
			}
			if !strings.Contains(err.Error(), item.want) {
				t.Errorf("エラー = %q, want %q を含む", err.Error(), item.want)
			}
		})
	}

	// Load 経路でも同じエラーになる。
	home := t.TempDir()
	t.Setenv(EnvHome, home)
	writeConfig(t, home, `{"session_retention": {"max_sessions_per_cwd": -1}}`, 0o600)
	var buf bytes.Buffer
	_, err := Load(slog.New(slog.NewTextHandler(&buf, nil)))
	if err == nil {
		t.Fatal("Load で負値が受理されています")
	}
	if !strings.Contains(err.Error(), "session_retention.max_sessions_per_cwd は 0 以上で指定してください: -1") {
		t.Errorf("Load のエラー = %q", err.Error())
	}
}
