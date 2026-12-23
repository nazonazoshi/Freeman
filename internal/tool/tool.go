// Package tool はエージェントが呼び出すツール（bash / edit / write）と、
// ツール結果の切り詰め・全文保存を担う（docs/機能仕様書.md §4.4 / §7）。
//
// このパッケージはプロバイダ・SSE・DB に依存しない。ツールの引数は各ツールが
// JSON Schema に対してクライアント側で追加検証し、未知キーと型不一致は即エラー文字列にする
// （R-TOL-11）。
package tool

import (
	"context"
	"encoding/json"
	"sync"
)

// Definition は API の tools へ渡すツール定義。
type Definition struct {
	// Name はツール名。
	Name string
	// Description はモデル向けの説明（英語）。
	Description string
	// Parameters は引数の JSON Schema。
	Parameters json.RawMessage
}

// ExecContext は 1 回のツール実行の前提。
type ExecContext struct {
	// CWD はセッションの作業ディレクトリ。
	CWD string
	// SessionDir はセッションディレクトリの絶対パス。全文保存の起点。
	SessionDir string
	// Turn はセッション内のターン番号。全文ファイル名に使う。
	Turn int
	// TurnID はターン ID。subagent が子の parent_turn_id に記録する。
	// 呼び出し元が指定しなければ空文字（従来と同じ）。
	TurnID string
	// Seq はセッション内で一意なツール呼び出し連番。全文ファイル名に使う。
	Seq int
	// OutputMaxChars は 1 ツールあたりの返却上限（文字数）。
	OutputMaxChars int
	// Budget はターン単位の MCP 呼び出し予算。nil なら無制限（R-MCP-17）。
	// 呼び出し元が 1 ターンに 1 つ作り、MCP のアダプタが消費する（D-MCP-11）。
	Budget *CallBudget
	// ViaInvoke は tool_invoke 経由の実行か（invoke-only ツールの直接実行拒否に使う）。
	ViaInvoke bool
}

// CallBudget はターン内の MCP 呼び出し回数を数える。nil なら無制限。
//
// 数えるのはツール呼び出しの試行回数で、接続に失敗した回も含む（R-MCP-17）。
// 1 ターンに 1 つ作り、そのターンのツール呼び出しで共有する。上限に達した後は
// 回数を増やさずに失敗を返すため、予算切れのターンで毎回 connect し直すことにはならない。
type CallBudget struct {
	mu    sync.Mutex
	used  int
	limit int
}

// NewCallBudget は limit 回を上限とする予算を作る。limit が 0 以下なら無制限。
func NewCallBudget(limit int) *CallBudget {
	return &CallBudget{limit: limit}
}

// Take は呼び出し 1 回分を予算から取る。取れたら消費後の回数と true を返す。
//
// 上限に達しているときは回数を増やさず、現在の回数と false を返す（以後も同じ結果になる）。
func (b *CallBudget) Take() (used int, ok bool) {
	if b == nil {
		return 0, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit > 0 && b.used >= b.limit {
		return b.used, false
	}
	b.used++
	return b.used, true
}

// Limit は予算の上限を返す。0 以下なら無制限。limit は生成後に変わらないためロックしない。
func (b *CallBudget) Limit() int {
	if b == nil {
		return 0
	}
	return b.limit
}

// Image はツールが返す画像 1 件。バイト列はデコード済みで、切り詰め・全文保存の
// 対象にはしない（保存は呼び出し側が添付として行う）。
type Image struct {
	// MIMEType は画像のメディア種別（例: "image/png"）。
	MIMEType string
	// Data は画像のバイト列。
	Data []byte
}

// Outcome はツールの生の実行結果。切り詰めと全文保存は Registry が行う。
//
// Target・Via・Origin・SearchHits はメタツール経由の実行を示すメタデータ（R-TS-9）。
// Images はツールが生成した画像。埋めないツールは従来と完全に同じ挙動になる。
type Outcome struct {
	// Text はモデルへ返す本文（切り詰め前）。
	Text string
	// ExitCode は終了コード。該当しないツールは 0。
	ExitCode int
	// Failed は失敗（終了コード非 0 または ERROR: 接頭辞）かを表す。
	Failed bool
	// Target は実際に実行されたツール名。空なら呼び出し名そのもの。
	Target string
	// Via は経由したメタツール名（"tool_invoke"）。空なら直接呼び出し。
	Via string
	// Origin は実行対象の提供元。空なら呼び出し名の提供元（Registry.Origin）。
	Origin Origin
	// SearchHits は tool_search が返したツール名の一覧。
	SearchHits []string
	// Truncated はメタツールが内側で切り詰めたかを表す（tool_invoke 用、R-TS-9）。
	// 通常のツールはゼロ値のままにし、切り詰めと全文保存は Registry が行う。
	Truncated bool
	// FullOutputPath はメタツールが内側で保存した全文の保存先（tool_invoke 用）。
	FullOutputPath string
	// Images はツールが生成した画像。空なら画像なし。
	Images []Image
}

// Result は切り詰め後のツール結果。
type Result struct {
	// Text はモデルへ返す本文。失敗は ERROR: 接頭辞または exit code 非 0 で判別できる。
	Text string
	// ExitCode は終了コード。
	ExitCode int
	// Failed は失敗かを表す。
	Failed bool
	// Truncated は本文を切り詰めたかを表す。
	Truncated bool
	// FullOutputPath は全文の保存先。切り詰めていなければ空。
	FullOutputPath string
	// Target は実際に実行されたツール名。空なら呼び出し名そのもの（R-TS-9）。
	Target string
	// Via は経由したメタツール名（"tool_invoke"）。空なら直接呼び出し。
	Via string
	// Origin は実行対象の提供元。空なら呼び出し名の提供元。
	Origin Origin
	// SearchHits は tool_search が返したツール名の一覧。
	SearchHits []string
	// Images はツールが生成した画像。切り詰め対象外でそのまま引き継ぐ。
	Images []Image
}

// Origin はツールの提供元。トレースに載せる（§12.8）。
//
// tool パッケージは MCP の実装（internal/mcp と SDK）を知らないため、由来は
// この型で受け取るだけにする。
type Origin struct {
	// MCP は MCP ツールの由来。nil なら組み込みツール（bash / edit / write）。
	MCP *MCPOrigin
}

// MCPOrigin は MCP ツールの由来（§12.8）。
type MCPOrigin struct {
	// Server は MCP サーバ名。
	Server string
	// Transport は "stdio" または "http"。
	Transport string
	// Tool はサーバが返した元のツール名。
	Tool string
}

// OriginProvider は提供元を返すツールが実装する任意のインターフェース。
//
// 組み込みツールは実装しない。実装しなくてもツールとして使える。
type OriginProvider interface {
	Origin() Origin
}

// Tool はツールの実装。
//
// 引数の検証失敗・ツール固有の失敗は Outcome.Failed と ERROR: 接頭辞の本文で返す。
// 戻り値の error は実装上の異常だけに使う。
type Tool interface {
	// Definition は API へ渡すツール定義を返す。
	Definition() Definition
	// Execute は args（JSON オブジェクト）を検証して実行する。
	Execute(ctx context.Context, args json.RawMessage, exec ExecContext) (Outcome, error)
}
