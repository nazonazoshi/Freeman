package tool

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
)

// EnvironmentInfoName は environment_info ツールの名前。
const EnvironmentInfoName = "environment_info"

const environmentInfoDescription = "Returns this process's environment: FREEMAN_HOME, the skills directory, config path, and session paths. " +
	"Use before installing or locating a skill / スキルをインストールする前にホームを確認する。"

const environmentInfoParameters = `{
  "type": "object",
  "properties": {},
  "additionalProperties": false
}`

// EnvironmentInfoValues は environment_info が返す環境情報のスナップショット。
//
// 返す項目はこの構造体に列挙したものだけに限る。config.json の中身や
// API キー、環境変数の一覧などは含めない（許可リスト方式）。
// 空文字の項目は出力に載せない。
type EnvironmentInfoValues struct {
	// Home は解決済みの FREEMAN_HOME（--home / FREEMAN_HOME / 既定 ~/.freeman）。
	Home string
	// SkillsDir はスキル展開先（<home>/skills）。
	SkillsDir string
	// ConfigPath は config.json の絶対パス。
	ConfigPath string
	// SessionsDir はセッション保存先（<home>/sessions）。
	SessionsDir string
	// DBPath は SQLite の解決済みパス（config.json の db.path）。
	DBPath string
	// MCPCacheFile は MCP ツール定義キャッシュの解決済みパス。
	MCPCacheFile string
	// CWD はセッションの作業ディレクトリ。
	CWD string
	// SessionDir はセッションディレクトリの絶対パス。
	SessionDir string
	// TranscriptPath は transcript.json の絶対パス。
	TranscriptPath string
	// Platform は GOOS/GOARCH。空なら実行環境で埋める。
	Platform string
}

// EnvironmentInfo は environment_info ツール。
//
// 値のスナップショットを持つだけの純粋なツールで、実行時は整形して返すのみ。
// 呼び出しごとにファイルシステムや設定を読み直すことはしない。
// 公開一覧には載せず、tool_search → tool_invoke でのみ辿る（InvokeOnly）。
type EnvironmentInfo struct {
	values EnvironmentInfoValues
}

var _ Tool = (*EnvironmentInfo)(nil)

// NewEnvironmentInfo は環境情報のスナップショットからツールを作る。
func NewEnvironmentInfo(values EnvironmentInfoValues) *EnvironmentInfo {
	if values.Platform == "" {
		values.Platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	return &EnvironmentInfo{values: values}
}

// Definition はツール定義を返す。
func (t *EnvironmentInfo) Definition() Definition {
	return Definition{Name: EnvironmentInfoName, Description: environmentInfoDescription, Parameters: json.RawMessage(environmentInfoParameters)}
}

type environmentInfoArgs struct{}

// Execute は環境情報を key: value 形式で返す。引数は空オブジェクトのみ受け付ける。
func (t *EnvironmentInfo) Execute(_ context.Context, raw json.RawMessage, _ ExecContext) (Outcome, error) {
	var args environmentInfoArgs
	if err := DecodeArgs(raw, &args); err != nil {
		return Fail("%s: 引数が不正です: %v", EnvironmentInfoName, err)
	}
	var b strings.Builder
	write := func(key, value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		b.WriteString(key)
		b.WriteString(": ")
		b.WriteString(value)
		b.WriteString("\n")
	}
	v := t.values
	write("FREEMAN_HOME", v.Home)
	write("skills_dir", v.SkillsDir)
	write("config_path", v.ConfigPath)
	write("sessions_dir", v.SessionsDir)
	write("db_path", v.DBPath)
	write("mcp_cache_file", v.MCPCacheFile)
	write("cwd", v.CWD)
	write("session_dir", v.SessionDir)
	write("transcript_path", v.TranscriptPath)
	write("platform", v.Platform)
	return Outcome{Text: strings.TrimRight(b.String(), "\n")}, nil
}
