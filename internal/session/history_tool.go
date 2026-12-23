package session

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"freeman/internal/tool"
)

// history_inspect / history_edit / history_attach_image ツール（tool_search → tool_invoke 経由）。
//
// モデルが transcript.json を直接編集すると JSON を壊しうるため、
// 履歴の確認と編集はこの専用ツールで行う（直接編集の Sync 採用は
// 安全弁として残す）。ツール定義は公開一覧に載せない。
const (
	// HistoryInspectName は history_inspect ツールの名前。
	HistoryInspectName = "history_inspect"
	// HistoryEditName は history_edit ツールの名前。
	HistoryEditName = "history_edit"
	// HistoryAttachName は history_attach_image ツールの名前。
	HistoryAttachName = "history_attach_image"
)

const historyInspectDescription = "Inspect or search this session's or another session's history (read referenced session / inspect another session / session_id / search history / 他セッション参照 / 履歴検索) " +
	"without editing it; otherwise called session history check / list / show. Omit session_id for this session, or pass another session's ID (ses_YYYYMMDD-HHMMSS-<hex8>) for read-only access. " +
	"Returns message count, per-role counts, total characters, validation result, compacted-result count, unanswered tool calls, and a per-message listing " +
	"(index, role, chars, preview, optional full content, tool_call_id, tool names, protected, has_image, compacted) for the requested range. " +
	"Set full_text=true to include message bodies (capped), and query to filter by case-insensitive substring (scans all messages when range is omitted). " +
	"Indexes are 0-based positions in the transcript and are what history_edit takes (for this session only). " +
	"Call this before editing history, when reading a referenced session, and whenever you are unsure what a history contains."

const historyInspectParameters = `{
  "type": "object",
  "properties": {
    "session_id": {"type": "string", "description": "Optional target session ID (ses_YYYYMMDD-HHMMSS-<hex8>) for read-only inspection. Omit for this session"},
    "from_index": {"type": "integer", "description": "First index to list (0-based). Omit for the last 20 messages (or all messages when query is set)"},
    "to_index": {"type": "integer", "description": "Last index to list, inclusive. Omit with from_index for the default range"},
    "role": {"type": "string", "description": "Only list messages with this role: user, assistant, or tool"},
    "full_text": {"type": "boolean", "description": "If true, include message content text (capped per message and per call). Default false"},
    "query": {"type": "string", "description": "Optional case-insensitive substring filter applied to message text"}
  },
  "additionalProperties": false
}`

const historyEditDescription = "Edit this session's history atomically (session history edit / trim / shorten / compact / summarize / prune / 削る / 圧縮 / 要約 / 削除): delete, replace text, truncate, " +
	"or replace a range with a summary. Indexes are 0-based positions at the start of this edit " +
	"(appends do not shift them). All operations are validated together: if any fails, nothing is " +
	"changed and the reason is returned. Tool calls and their results must stay paired. User messages " +
	"(including injected ones) and [harness] / [turn N] notes can be deleted, but their text cannot be " +
	"replaced or truncated; the first message carrying the leading <context> block cannot be edited or " +
	"deleted at all. replace_text cannot " +
	"target tool results (use truncate, or replace_range to summarize). Use this only when the user " +
	"asks to clean up, shorten, or remove history; never edit transcript.json directly with bash/edit/write."

const historyEditParameters = `{
  "type": "object",
  "properties": {
    "operations": {"type": "array", "description": "Operations to apply atomically (max 50 ops; delete max 200 indexes; replace_range span max 200). Indexes are positions at edit start",
      "items": {"type": "object",
        "properties": {
          "op": {"type": "string", "enum": ["delete", "replace_text", "truncate", "replace_range"], "description": "Operation kind"},
          "indexes": {"type": "array", "items": {"type": "integer"}, "description": "delete: indexes to remove"},
          "index": {"type": "integer", "description": "replace_text/truncate: target index"},
          "from": {"type": "integer", "description": "replace_range: first index (inclusive)"},
          "to": {"type": "integer", "description": "replace_range: last index (inclusive)"},
          "text": {"type": "string", "description": "replace_text: new body; replace_range: summary body"},
          "max_chars": {"type": "integer", "description": "truncate: keep at most this many characters from the start"}
        },
        "required": ["op"],
        "additionalProperties": false}}
  },
  "required": ["operations"],
  "additionalProperties": false
}`

// HistoryInspectTool は history_inspect ツール。
type HistoryInspectTool struct {
	session        *Session
	home           string
	runningChecker func(context.Context, string) (bool, error)
}

var _ tool.Tool = (*HistoryInspectTool)(nil)

// NewHistoryInspectTool はセッションに束ねた history_inspect ツールを作る。
func NewHistoryInspectTool(sess *Session) *HistoryInspectTool {
	return &HistoryInspectTool{session: sess}
}

// WithHome は他セッションの読み取り専用参照に使う FREEMAN_HOME を設定する。
func (t *HistoryInspectTool) WithHome(home string) *HistoryInspectTool {
	t.home = strings.TrimSpace(home)
	return t
}

// WithRunningChecker は他セッション参照時に実行中判定へ使うコールバックを設定する。
func (t *HistoryInspectTool) WithRunningChecker(fn func(context.Context, string) (bool, error)) *HistoryInspectTool {
	t.runningChecker = fn
	return t
}

// Definition はツール定義を返す。
func (t *HistoryInspectTool) Definition() tool.Definition {
	return tool.Definition{Name: HistoryInspectName, Description: historyInspectDescription, Parameters: json.RawMessage(historyInspectParameters)}
}

type historyInspectArgs struct {
	SessionID string `json:"session_id,omitempty"`
	FromIndex *int   `json:"from_index,omitempty"`
	ToIndex   *int   `json:"to_index,omitempty"`
	Role      string `json:"role,omitempty"`
	FullText  bool   `json:"full_text,omitempty"`
	Query     string `json:"query,omitempty"`
}

// Execute は履歴の概要または検索結果を返す。
func (t *HistoryInspectTool) Execute(ctx context.Context, args json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	var decoded historyInspectArgs
	if err := decodeHistoryArgs(args, &decoded); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", HistoryInspectName, err)
	}
	switch decoded.Role {
	case "", "user", "assistant", "tool":
	default:
		return tool.Fail("%s: role は user / assistant / tool で指定してください", HistoryInspectName)
	}
	opts := InspectOptions{
		From:     decoded.FromIndex,
		To:       decoded.ToIndex,
		Role:     decoded.Role,
		FullText: decoded.FullText,
		Query:    decoded.Query,
	}
	targetID := strings.TrimSpace(decoded.SessionID)
	var (
		check HistoryInspect
		err   error
	)
	if targetID == "" || targetID == t.session.ID() {
		check, err = t.session.InspectHistoryWithOptions(ctx, opts)
	} else {
		check, err = InspectExternalSession(ctx, t.home, targetID, opts, t.runningChecker)
	}
	if err != nil {
		return tool.Fail("%s: %v", HistoryInspectName, err)
	}
	data, err := json.MarshalIndent(check, "", "  ")
	if err != nil {
		return tool.Fail("%s: %v", HistoryInspectName, err)
	}
	return tool.Outcome{Text: string(data)}, nil
}

// HistoryEditTool は history_edit ツール。
type HistoryEditTool struct {
	session *Session
}

var _ tool.Tool = (*HistoryEditTool)(nil)

// NewHistoryEditTool はセッションに束ねた history_edit ツールを作る。
func NewHistoryEditTool(sess *Session) *HistoryEditTool {
	return &HistoryEditTool{session: sess}
}

// Definition はツール定義を返す。
func (t *HistoryEditTool) Definition() tool.Definition {
	return tool.Definition{Name: HistoryEditName, Description: historyEditDescription, Parameters: json.RawMessage(historyEditParameters)}
}

type historyEditArgs struct {
	Operations []HistoryEditOp `json:"operations"`
}

// Execute は履歴編集を原子的に適用する。
func (t *HistoryEditTool) Execute(ctx context.Context, args json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	var decoded historyEditArgs
	if err := decodeHistoryArgs(args, &decoded); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", HistoryEditName, err)
	}
	result, err := t.session.EditHistory(ctx, decoded.Operations)
	if err != nil {
		return tool.Fail("%s: %v", HistoryEditName, err)
	}
	text := fmt.Sprintf("履歴を編集しました: %d → %d 件（削除 %d 件、置換 %d 件、切り詰め %d 件、約 %d 文字削減）",
		result.Before, result.After, result.Deleted, result.Replaced, result.Truncated, result.SavedChars)
	return tool.Outcome{Text: text}, nil
}

// decodeHistoryArgs は引数を厳密にデコードする（tool.DecodeArgs と同じ規則）。
func decodeHistoryArgs(raw json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		raw = json.RawMessage("{}")
	}
	return tool.DecodeArgs(raw, target)
}

const historyAttachDescription = "Attach an image (data URL) to an assistant message in this session's history so the model can see it on the next model call. The image is validated and stored first; " +
	"if validation fails, history is unchanged and the reason is returned. With no index, attaches to " +
	"the most recent assistant message. The stored part uses an attachment:// reference (no base64 in " +
	"the transcript). Use this instead of editing transcript.json directly."

const historyAttachParameters = `{
  "type": "object",
  "properties": {
    "data_url": {"type": "string", "description": "Image as a data URL, e.g. data:image/png;base64,... (max per session limit)"},
    "index": {"type": "integer", "description": "Target assistant message index (0-based). Omit for the most recent assistant message"},
    "detail": {"type": "string", "description": "Optional image detail hint (e.g. auto, low, high)"}
  },
  "required": ["data_url"],
  "additionalProperties": false
}`

// HistoryAttachTool は history_attach_image ツール。
type HistoryAttachTool struct {
	session *Session
}

var _ tool.Tool = (*HistoryAttachTool)(nil)

// NewHistoryAttachTool はセッションに束ねた history_attach_image ツールを作る。
func NewHistoryAttachTool(sess *Session) *HistoryAttachTool {
	return &HistoryAttachTool{session: sess}
}

// Definition はツール定義を返す。
func (t *HistoryAttachTool) Definition() tool.Definition {
	return tool.Definition{Name: HistoryAttachName, Description: historyAttachDescription, Parameters: json.RawMessage(historyAttachParameters)}
}

type historyAttachArgs struct {
	DataURL string `json:"data_url"`
	Index   *int   `json:"index,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// Execute は画像を履歴へ取り込む。
func (t *HistoryAttachTool) Execute(ctx context.Context, args json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	var decoded historyAttachArgs
	if err := decodeHistoryArgs(args, &decoded); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", HistoryAttachName, err)
	}
	if strings.TrimSpace(decoded.DataURL) == "" {
		return tool.Fail("%s: data_url が空です", HistoryAttachName)
	}
	index, _, err := t.session.AttachImage(ctx, decoded.Index, decoded.DataURL, decoded.Detail)
	if err != nil {
		return tool.Fail("%s: %v", HistoryAttachName, err)
	}
	return tool.Outcome{Text: fmt.Sprintf("画像を履歴へ取り込みました（index %d の assistant メッセージ）。次回モデル呼び出しで見えます。", index)}, nil
}
