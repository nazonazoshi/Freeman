package config

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeTestConfig(t *testing.T, home string, cfg Config) {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("設定の JSON 変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ConfigFileName), data, configFileMode); err != nil {
		t.Fatalf("設定ファイルの書き込みに失敗しました: %v", err)
	}
}

func TestLocaleDefaultsAndFirstRunDetection(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "en_US.UTF-8")

	// Defaults は実行ホストのロケールに依存せず ja を返す。
	if got := Defaults(t.TempDir()).UI.Locale; got != "ja" {
		t.Errorf("Defaults().UI.Locale = %q, want ja", got)
	}

	// 初回生成時だけ OS のロケール（ここでは en_US）を書き込む。
	homeEn := t.TempDir()
	cfg, err := LoadWithOptions(nil, LoadOptions{Home: homeEn})
	if err != nil {
		t.Fatalf("LoadWithOptions(en) に失敗しました: %v", err)
	}
	if cfg.UI.Locale != "en" {
		t.Errorf("初回生成の UI.Locale = %q, want en", cfg.UI.Locale)
	}

	t.Setenv("LANG", "ja_JP.UTF-8")
	homeJa := t.TempDir()
	cfg, err = LoadWithOptions(nil, LoadOptions{Home: homeJa})
	if err != nil {
		t.Fatalf("LoadWithOptions(ja) に失敗しました: %v", err)
	}
	if cfg.UI.Locale != "ja" {
		t.Errorf("初回生成の UI.Locale = %q, want ja", cfg.UI.Locale)
	}
}

func TestLocaleMissingOrEmptyFallsBackToJA(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "en_US.UTF-8")
	home := t.TempDir()

	cfg := Defaults(home)
	writeTestConfig(t, home, cfg)
	path := filepath.Join(home, ConfigFileName)

	// ui 節が無い既存 config.json は ja として扱う。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	delete(obj, "ui")
	out, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, configFileMode); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadWithOptions(nil, LoadOptions{Home: home})
	if err != nil {
		t.Fatalf("LoadWithOptions に失敗しました: %v", err)
	}
	if loaded.UI.Locale != "ja" {
		t.Errorf("ui 未設定の UI.Locale = %q, want ja", loaded.UI.Locale)
	}

	// 空文字も ja として扱う。
	cfg.UI.Locale = ""
	writeTestConfig(t, home, cfg)
	loaded, err = LoadWithOptions(nil, LoadOptions{Home: home})
	if err != nil {
		t.Fatalf("LoadWithOptions(空文字) に失敗しました: %v", err)
	}
	if loaded.UI.Locale != "ja" {
		t.Errorf("ui.locale 空文字の UI.Locale = %q, want ja", loaded.UI.Locale)
	}

	// 不正値は検証エラーにする。
	cfg.UI.Locale = "fr"
	writeTestConfig(t, home, cfg)
	if _, err := LoadWithOptions(nil, LoadOptions{Home: home}); err == nil {
		t.Error("ui.locale=fr がエラーになりませんでした")
	}
}

func TestLocaleApplyAppConfigAndSetLocale(t *testing.T) {
	ctx := context.Background()
	store := newMemoryAppConfigStore()
	cfg := Defaults(t.TempDir())
	cfg.UI.Locale = "ja"

	if err := cfg.SetLocale(ctx, store, "en"); err != nil {
		t.Fatalf("SetLocale に失敗しました: %v", err)
	}
	if got := store.values[KeyLocale]; got != "en" {
		t.Errorf("保存された %s = %q, want en", KeyLocale, got)
	}
	if cfg.UI.Locale != "en" {
		t.Errorf("メモリ上の UI.Locale = %q, want en", cfg.UI.Locale)
	}

	// DB の値が config.json の値を上書きする。
	loaded := Defaults(cfg.Home)
	loaded.UI.Locale = "ja"
	if err := loaded.ApplyAppConfig(ctx, store); err != nil {
		t.Fatalf("ApplyAppConfig に失敗しました: %v", err)
	}
	if loaded.UI.Locale != "en" {
		t.Errorf("ApplyAppConfig 後の UI.Locale = %q, want en", loaded.UI.Locale)
	}

	// DB に行が無ければ config.json の値を使う。
	emptyStore := newMemoryAppConfigStore()
	loaded2 := Defaults(cfg.Home)
	loaded2.UI.Locale = "en"
	if err := loaded2.ApplyAppConfig(ctx, emptyStore); err != nil {
		t.Fatalf("ApplyAppConfig(空 DB) に失敗しました: %v", err)
	}
	if loaded2.UI.Locale != "en" {
		t.Errorf("DB 未設定の UI.Locale = %q, want en", loaded2.UI.Locale)
	}

	// 不正値は DB へ保存せずエラーにする。
	if err := cfg.SetLocale(ctx, store, "fr"); err == nil {
		t.Error("不正値の SetLocale がエラーになりませんでした")
	}
	if store.values[KeyLocale] != "en" {
		t.Errorf("不正値で DB が上書きされました: %q", store.values[KeyLocale])
	}

	// DB の不正値は ApplyAppConfig でエラーにする。
	store.values[KeyLocale] = "fr"
	if err := loaded2.ApplyAppConfig(ctx, store); err == nil {
		t.Error("不正値の DB 値で ApplyAppConfig がエラーになりませんでした")
	}

	// store が nil でもメモリ上の値は更新できる（ファイル保存へのフォールバック）。
	if err := cfg.SetLocale(ctx, nil, "ja"); err != nil {
		t.Fatalf("SetLocale(nil store) に失敗しました: %v", err)
	}
	if cfg.UI.Locale != "ja" {
		t.Errorf("SetLocale(nil store) 後の UI.Locale = %q, want ja", cfg.UI.Locale)
	}
}
