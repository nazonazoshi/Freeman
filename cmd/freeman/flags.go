package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	"freeman/internal/config"
)

// usage はフラグの案内（--help とエラー時に表示する）。
const usage = `使い方: freeman [オプション]

Freeman はローカル Web サーバです。設定は $FREEMAN_HOME/config.json
（既定 ~/.freeman/config.json）で行い、フラグはそれを上書きします。

オプション:
  --addr host:port        待ち受けアドレス（既定は config.json の server.addr。
                          既定設定では 127.0.0.1:8108）。--port と同時指定はできません
  --port ポート           待ち受けポート（0～65535）。ホストは config.json の server.addr のまま
  --home ディレクトリ     保存先（config.json・DB など）。未指定なら $FREEMAN_HOME、
                          それもなければ ~/.freeman
  --help, -h              この使い方を表示して終了します
`

// cliOptions は起動フラグの解析結果。
type cliOptions struct {
	addr    string
	port    int
	home    string
	addrSet bool
	portSet bool
	homeSet bool
}

// parseArgs は起動フラグを解析する。
// help が true のときは使い方を表示して正常終了し、err が非 nil のときは使い方付きで異常終了する。
func parseArgs(args []string) (cliOptions, bool, error) {
	opts := cliOptions{port: -1}
	help := false
	fs := flag.NewFlagSet("freeman", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.addr, "addr", "", "待ち受けアドレス host:port")
	fs.IntVar(&opts.port, "port", -1, "待ち受けポート")
	fs.StringVar(&opts.home, "home", "", "保存先ディレクトリ")
	fs.BoolVar(&help, "help", false, "使い方を表示する")
	fs.BoolVar(&help, "h", false, "使い方を表示する")
	if err := fs.Parse(args); err != nil {
		return opts, false, err
	}
	if help {
		if fs.NArg() > 0 {
			return opts, false, fmt.Errorf("余分な引数があります: %s", strings.Join(fs.Args(), " "))
		}
		return opts, true, nil
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "addr":
			opts.addrSet = true
		case "port":
			opts.portSet = true
		case "home":
			opts.homeSet = true
		}
	})
	if fs.NArg() > 0 {
		return opts, false, fmt.Errorf("余分な引数があります: %s", strings.Join(fs.Args(), " "))
	}
	if opts.addrSet && opts.portSet {
		return opts, false, errors.New("--addr と --port は同時に指定できません")
	}
	if opts.addrSet {
		opts.addr = strings.TrimSpace(opts.addr)
		_, portStr, err := net.SplitHostPort(opts.addr)
		if err != nil || portStr == "" {
			return opts, false, fmt.Errorf("--addr は host:port 形式で指定してください: %s", opts.addr)
		}
		if p, err := strconv.Atoi(portStr); err != nil || p < 0 || p > 65535 {
			return opts, false, fmt.Errorf("--addr のポートは 0～65535 の数値で指定してください: %s", opts.addr)
		}
	}
	if opts.portSet && (opts.port < 0 || opts.port > 65535) {
		return opts, false, fmt.Errorf("--port は 0～65535 の範囲で指定してください: %d", opts.port)
	}
	if opts.homeSet {
		opts.home = strings.TrimSpace(opts.home)
		if opts.home == "" {
			return opts, false, errors.New("--home の値が空です")
		}
	}
	return opts, false, nil
}

// homeDir は --home の解決結果（絶対パス）を返す。
func (o cliOptions) homeDir() (string, error) {
	home, err := filepath.Abs(o.home)
	if err != nil {
		return "", fmt.Errorf("--home の解決に失敗しました: %s: %w", o.home, err)
	}
	return home, nil
}

// applyOptions はフラグで config.json の読み込み結果を上書きする（ファイルには書き戻さない）。
func applyOptions(cfg *config.Config, opts cliOptions) error {
	if opts.addrSet {
		cfg.Server.Addr = opts.addr
	}
	if opts.portSet {
		host, _, err := net.SplitHostPort(cfg.Server.Addr)
		if err != nil {
			return fmt.Errorf("server.addr の形式が不正なため --port を適用できません: %s: %w", cfg.Server.Addr, err)
		}
		cfg.Server.Addr = net.JoinHostPort(host, strconv.Itoa(opts.port))
	}
	// フラグで変えたホストが config の allowed_hosts に無くてもアクセスできるよう補う。
	addAllowedHost(cfg)
	return nil
}

// addAllowedHost は待受アドレスのホストを allowed_hosts へ足す（ワイルド cards と重複は除く）。
func addAllowedHost(cfg *config.Config) {
	host, _, err := net.SplitHostPort(cfg.Server.Addr)
	if err != nil || host == "" || host == "0.0.0.0" || host == "::" {
		return
	}
	for _, h := range cfg.Server.AllowedHosts {
		if strings.EqualFold(strings.TrimSpace(h), host) {
			return
		}
	}
	cfg.Server.AllowedHosts = append(cfg.Server.AllowedHosts, host)
}
