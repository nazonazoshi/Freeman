package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"freeman/internal/config"
)

func TestRunHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"-help"}, {"--port", "0", "--help"}} {
		var stderr bytes.Buffer
		if code := run(args, &stderr); code != 0 {
			t.Fatalf("%v: 終了コード = %d, want 0: %s", args, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "--addr") || !strings.Contains(stderr.String(), "--home") {
			t.Errorf("%v: 使い方にフラグがありません: %q", args, stderr.String())
		}
	}
}

func TestRunWithInvalidArgumentsExitsWithUsage(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "サブコマンド", args: []string{"serve"}},
		{name: "値なしフラグ", args: []string{"--addr"}},
		{name: "不明なフラグ", args: []string{"--bogus"}},
		{name: "addr と port の同時指定", args: []string{"--addr", "127.0.0.1:8788", "--port", "8789"}},
		{name: "addr の形式不正", args: []string{"--addr", "8788"}},
		{name: "port の範囲外", args: []string{"--port", "65536"}},
		{name: "port が数値でない", args: []string{"--port", "abc"}},
		{name: "余分な引数", args: []string{"--port", "8788", "extra"}},
		{name: "help に余分な引数", args: []string{"--help", "extra"}},
		{name: "home が空", args: []string{"--home", " "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(tt.args, &stderr); code != 2 {
				t.Fatalf("終了コード = %d, want 2", code)
			}
			usage := stderr.String()
			if !strings.Contains(usage, "使い方: freeman") {
				t.Errorf("使い方が stderr にありません: %q", usage)
			}
			if !strings.Contains(usage, "FREEMAN_HOME") {
				t.Errorf("設定の説明が使い方にありません: %q", usage)
			}
		})
	}
}

func TestParseArgsFlags(t *testing.T) {
	homePath := filepath.Join(t.TempDir(), "freeman-test")
	opts, help, err := parseArgs([]string{"--addr", "127.0.0.1:0", "--home=" + homePath})
	if err != nil || help {
		t.Fatalf("help=%v err=%v", help, err)
	}
	if opts.addr != "127.0.0.1:0" || opts.home != homePath {
		t.Errorf("opts = %+v", opts)
	}
}

func TestApplyOptionsOverridesConfig(t *testing.T) {
	cfg := &config.Config{Server: config.ServerConfig{Addr: "127.0.0.1:8108", AllowedHosts: []string{"localhost"}}}
	if err := applyOptions(cfg, cliOptions{addrSet: true, addr: "192.0.2.10:9999"}); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "192.0.2.10:9999" {
		t.Errorf("Addr = %s", cfg.Server.Addr)
	}
	if !contains(cfg.Server.AllowedHosts, "192.0.2.10") {
		t.Errorf("AllowedHosts = %v, want 192.0.2.10 を含む", cfg.Server.AllowedHosts)
	}

	cfg = &config.Config{Server: config.ServerConfig{Addr: "127.0.0.1:8108", AllowedHosts: []string{"localhost", "127.0.0.1"}}}
	opts, _, _ := parseArgs([]string{"--port", "9999"})
	if err := applyOptions(cfg, opts); err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != "127.0.0.1:9999" {
		t.Errorf("Addr = %s, want 127.0.0.1:9999", cfg.Server.Addr)
	}
}

func contains(list []string, want string) bool {
	return slices.Contains(list, want)
}
