package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"freeman/internal/tool"
)

// emptyInputSchema は inputSchema が使えないときのスキーマ（§12.6）。
var emptyInputSchema = json.RawMessage(`{"type":"object","properties":{}}`)

// toolAdapter は MCP の 1 ツールを tool.Tool へ適合させる（§12.13）。
//
// 1 ツール = 1 アダプタ。接続はサーバ単位で Manager が共有するため、
// 同じサーバのツールは同じセッションを使い回す（R-MCP-13）。
type toolAdapter struct {
	manager *Manager
	// name は正規化した名前と由来（サーバ名・元ツール名）。
	name Name
	// server は起動時スナップショットのサーバ定義。
	server Server
	// definition は API へ渡す正規化済みの定義。
	definition tool.Definition
}

// Definition は API へ渡すツール定義を返す。
func (t *toolAdapter) Definition() tool.Definition { return t.definition }

// Origin はトレースに載せる由来を返す（§12.8）。
func (t *toolAdapter) Origin() tool.Origin {
	return tool.Origin{MCP: &tool.MCPOrigin{
		Server:    t.server.Name,
		Transport: t.server.Transport,
		Tool:      t.name.Tool,
	}}
}

// Execute は tools/call を実行し、結果を 1 本のテキストへ平坦化して返す（§12.6）。
//
// 未接続なら接続してから呼ぶ。接続・初期化の失敗は当該サーバだけを unavailable にし、
// ERROR: 接頭辞の結果にしてターンを継続する（R-MCP-3）。実装上の異常だけを error で返す。
// 受信上限を超えた呼び出しも ERROR: の結果にし、接続が壊れる経路では接続を破棄する（R-MCP-14）。
// cwd はセッションの作業ディレクトリで、MCP の roots としてサーバへ申告する
// （chrome-devtools-mcp の screenshot の保存先などがセッションの cwd になる）。
func (t *toolAdapter) Execute(ctx context.Context, args json.RawMessage, exec tool.ExecContext) (tool.Outcome, error) {
	if outcome, ok := validateArguments(t.definition.Name, args); !ok {
		// 引数検証で落ちた回は予算を消費しない（R-MCP-17）。
		return outcome, nil
	}
	// 予算の消費は接続より前に行う。予算切れのターンで毎回 connect し直さないため（R-MCP-17）。
	if used, ok := exec.Budget.Take(); !ok {
		limit := exec.Budget.Limit()
		t.manager.logger.Warn("mcp call budget exceeded",
			"server", t.name.Server, "used", used, "limit", limit)
		return tool.Outcome{
			Text:   fmt.Sprintf("ERROR: mcp call budget exceeded (limit %d)", limit),
			Failed: true,
		}, nil
	}
	conn, err := t.manager.connect(ctx, t.name.Server, exec.CWD)
	if err != nil {
		// 失敗理由は Manager が警告ログに残す。モデルへは固定文言だけを返す（R-MCP-8）。
		return tool.Outcome{
			Text:   fmt.Sprintf("ERROR: mcp server %q is not connected", t.name.Server),
			Failed: true,
		}, nil
	}
	// 受信上限は呼び出し時点の settings の値。ERROR: の文面と平坦化の打ち切りに使う。
	// Refresh 直後は既存接続の実際の上限とズレ得る（新しい上限は次回接続から。D-MCP-6）。
	maxBytes := t.manager.maxMessageBytes()
	// tools/call のタイムアウトは call_timeout_ms。文脈の期限が先ならそちらが優先される（§12.7）。
	callCtx, cancel := t.manager.callContext(ctx, t.name.Server)
	defer cancel()
	// HTTP の JSON 応答本文の上限超過は tripper がこの記録に書き込む（D-MCP-14）。
	record := &callRecord{}
	callCtx = context.WithValue(callCtx, callRecordKey{}, record)
	result, err := conn.callTool(callCtx, t.name.Tool, args)
	if err != nil {
		return t.failureOutcome(ctx, callCtx, conn, record, maxBytes, err), nil
	}
	return flattenResult(t.definition.Name, result, maxBytes), nil
}

// isJSONRPCError は JSON-RPC エラー応答かどうかを返す。
func isJSONRPCError(err error) bool {
	_, ok := errors.AsType[*jsonrpc.Error](err)
	return ok
}

// failureOutcome は tools/call の失敗を D-MCP-7 の表で分類し、破棄する経路だけ接続を捨てる。
//
// 破棄の判定はエラーだけを根拠にし、tripper の記録は文面と理由のためにだけ使う（D-MCP-14）。
// 親 ctx が既に終わっている（ユーザーの停止）ときは破棄しない（D-MCP-13）。
func (t *toolAdapter) failureOutcome(parentCtx, callCtx context.Context, conn *connection, record *callRecord, maxBytes int, err error) tool.Outcome {
	// 上から順に評価する。破棄しないのは JSON-RPC のエラー応答を返した場合だけである。
	discard := true
	reason := "呼び出しの失敗"
	switch {
	case isJSONRPCError(err):
		// サーバが返した JSON-RPC のエラー応答。接続は正常なので保持する。
		discard = false
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		// call_timeout_ms の期限切れ。サーバがキャンセルを無視しても資源を残さない（R-MCP-15）。
		reason = "call_timeout_ms の期限切れ"
		if parentCtx.Err() == nil {
			// 理由と値だけを残す（R-MCP-18）。エラー文には接続先の URL が入り得るため出さない。
			t.manager.logger.Warn("mcp call timeout",
				"server", t.name.Server, "timeout_ms", t.server.CallTimeout.Milliseconds())
		}
	case errors.Is(err, sdkmcp.ErrConnectionClosed):
		reason = "接続断"
	}
	if record.bodyTooLargeExceeded() {
		reason = fmt.Sprintf("受信上限 %d バイト超過", maxBytes)
		// 理由と上限値だけを残す（R-MCP-18）。本文は出さない。
		t.manager.logger.Warn("mcp response too large", "server", t.name.Server, "limit", maxBytes)
	}
	if parentCtx.Err() != nil {
		// 親ターンの停止。SDK は呼び出しを即座に retire するため、接続は生かしておく（D-MCP-13）。
		discard = false
	}
	if discard {
		t.manager.Discard(t.name.Server, conn, reason)
	}
	return tool.Outcome{Text: failureText(t.definition.Name, record.bodyTooLargeExceeded(), maxBytes, err), Failed: true}
}

// failureText は failed の呼び出しの ERROR: 文面を組み立てる。
//
// SDK のエラーには受信サイズが残らないため、上限超過は記録から組み立てて上限値を出す（R-MCP-14）。
// stdio のフレーム超過は接続断として現れる（識別子が無い）ので、接続断の文面にも上限値を添える。
func failureText(name string, bodyTooLarge bool, maxBytes int, err error) string {
	switch {
	case bodyTooLarge:
		return fmt.Sprintf("ERROR: %s: MCP の応答本文が受信上限（%d バイト）を超えました", name, maxBytes)
	case errors.Is(err, sdkmcp.ErrConnectionClosed):
		return fmt.Sprintf("ERROR: %s: MCP の接続が切断されました（受信上限 %d バイト）: %v", name, maxBytes, err)
	default:
		return fmt.Sprintf("ERROR: %s: %v", name, err)
	}
}

// normalizeInputSchema は inputSchema をプロバイダ向けに整える（§12.6）。
//
// トップレベルの $schema を落とし（一部プロバイダで 400 になるため）、
// type: "object" が無ければ付ける。オブジェクトでない・null・壊れている場合は
// {"type":"object","properties":{}} にする。map を経由するため鍵順は常に同一になる。
func normalizeInputSchema(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return emptyInputSchema
	}
	var schema map[string]any
	if err := json.Unmarshal(trimmed, &schema); err != nil || schema == nil {
		return emptyInputSchema
	}
	delete(schema, "$schema")
	if kind, ok := schema["type"].(string); !ok || kind != "object" {
		schema["type"] = "object"
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		return emptyInputSchema
	}
	return encoded
}
