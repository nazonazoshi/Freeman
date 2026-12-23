package config

import (
	"context"
	"testing"
	"time"
)

type memoryAppConfigStore struct {
	values map[string]string
}

func newMemoryAppConfigStore() *memoryAppConfigStore {
	return &memoryAppConfigStore{values: map[string]string{}}
}

func (s *memoryAppConfigStore) Get(_ context.Context, key string) (string, bool, error) {
	v, ok := s.values[key]
	return v, ok, nil
}

func (s *memoryAppConfigStore) Set(_ context.Context, key, value string, _ time.Time) error {
	s.values[key] = value
	return nil
}

func (s *memoryAppConfigStore) Delete(_ context.Context, key string) error {
	delete(s.values, key)
	return nil
}

func TestAppConfigMaxDurationMin(t *testing.T) {
	ctx := t.Context()
	store := newMemoryAppConfigStore()

	cfg := Defaults(t.TempDir())
	cfg.Agent.MaxDurationMin = 12
	cfg.Subagent.MaxDurationMin = 45

	if _, err := cfg.SeedAppConfigFromConfig(ctx, store); err != nil {
		t.Fatalf("SeedAppConfigFromConfig に失敗しました: %v", err)
	}
	if got := store.values[KeyAgentMaxDurationMin]; got != "12" {
		t.Errorf("seeded %s = %q, want 12", KeyAgentMaxDurationMin, got)
	}
	if got := store.values[KeySubagentMaxDurationMin]; got != "45" {
		t.Errorf("seeded %s = %q, want 45", KeySubagentMaxDurationMin, got)
	}

	// 保存と 0（無制限）の上書き保持を確認する。
	if err := cfg.SetAgentMaxDurationMin(ctx, store, 0); err != nil {
		t.Fatalf("SetAgentMaxDurationMin(0) に失敗しました: %v", err)
	}
	if err := cfg.SetSubagentMaxDurationMin(ctx, store, 0); err != nil {
		t.Fatalf("SetSubagentMaxDurationMin(0) に失敗しました: %v", err)
	}
	if cfg.Agent.MaxDurationMin != 0 || cfg.Subagent.MaxDurationMin != 0 {
		t.Errorf("メモリ上の値が 0 になっていません: agent=%d, subagent=%d", cfg.Agent.MaxDurationMin, cfg.Subagent.MaxDurationMin)
	}

	// config.json が非ゼロでも DB の "0" が勝つこと。
	reloaded := Defaults(cfg.Home)
	reloaded.Agent.MaxDurationMin = 99
	reloaded.Subagent.MaxDurationMin = 30
	if err := reloaded.ApplyAppConfig(ctx, store); err != nil {
		t.Fatalf("ApplyAppConfig に失敗しました: %v", err)
	}
	if reloaded.Agent.MaxDurationMin != 0 {
		t.Errorf("reloaded.Agent.MaxDurationMin = %d, want 0", reloaded.Agent.MaxDurationMin)
	}
	if reloaded.Subagent.MaxDurationMin != 0 {
		t.Errorf("reloaded.Subagent.MaxDurationMin = %d, want 0", reloaded.Subagent.MaxDurationMin)
	}

	// 負値・上限超過は拒否する。
	if err := cfg.SetAgentMaxDurationMin(ctx, store, -1); err == nil {
		t.Error("負値の SetAgentMaxDurationMin がエラーになりませんでした")
	}
	if err := cfg.SetAgentMaxDurationMin(ctx, store, MaxDurationMinLimit+1); err == nil {
		t.Error("上限超過の SetAgentMaxDurationMin がエラーになりませんでした")
	}
	if err := cfg.SetSubagentMaxDurationMin(ctx, store, -1); err == nil {
		t.Error("負値の SetSubagentMaxDurationMin がエラーになりませんでした")
	}
	if err := cfg.SetSubagentMaxDurationMin(ctx, store, MaxDurationMinLimit+1); err == nil {
		t.Error("上限超過の SetSubagentMaxDurationMin がエラーになりませんでした")
	}

	// DB の不正値も ApplyAppConfig でエラーにする。
	store.values[KeyAgentMaxDurationMin] = "-5"
	if err := reloaded.ApplyAppConfig(ctx, store); err == nil {
		t.Error("負値の DB 値で ApplyAppConfig がエラーになりませんでした")
	}
	store.values[KeyAgentMaxDurationMin] = "99999"
	if err := reloaded.ApplyAppConfig(ctx, store); err == nil {
		t.Error("上限超過の DB 値で ApplyAppConfig がエラーになりませんでした")
	}
	store.values[KeyAgentMaxDurationMin] = "0"
	store.values[KeySubagentMaxDurationMin] = "abc"
	if err := reloaded.ApplyAppConfig(ctx, store); err == nil {
		t.Error("非数値の DB 値で ApplyAppConfig がエラーになりませんでした")
	}
}
