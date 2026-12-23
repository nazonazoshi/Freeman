package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"freeman/internal/config"
	"freeman/internal/repository"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// session_new ツール（tool_search → tool_invoke 経由）。
//
// 「新しいセッションにしたい」「この会話を引き継いで」「指示を出して
// 新しいセッションで実行しておいて」に応える。作成は Manager.Create に寄せ、
// 引き継ぎ内容の切り出しだけをここで行う。
const (
	// SessionNewName は session_new ツールの名前。
	SessionNewName = "session_new"

	// SessionDeleteMarker は session_new の結果に現在のセッションの削除予約が
	// 含まれることを示す機械可読行。エージェントがこの行を拾って削除を予約する。
	SessionDeleteMarker = "[session_delete_requested]"

	// maxNewSessionTaskRunes は run の task の上限（文字数）。
	maxNewSessionTaskRunes = 20000
)

const sessionNewDescription = "Create a new root session (create a new session / start a fresh session / 新しいセッションを作る / 新規セッション): " +
	"mode=create makes an empty session. mode=fork carries this conversation into the new session: inherit=summary (default) starts it with only your handoff_summary (no raw messages are copied), " +
	"inherit=none starts it empty, inherit=range copies from_index..to_index (indexes from history_inspect; both ends are trimmed to a valid boundary and the adopted range is returned). " +
	"mode=run additionally starts the given task as the new session's first turn in the background (detached: no result is returned; the new session keeps running after this turn ends). " +
	"Defaults: same cwd, provider and model as this session. The new session is a plain root session (not a subagent child), and the UI switches to it automatically. " +
	"Set delete_current=true only when the user explicitly asks to delete this (current) session, such as \"このセッションは消してください\"; the current session is moved to trash after this turn finishes. Never set it on a guess. " +
	"Cannot be called from a subagent session. Do not copy transcript.json with bash; use this tool."

const sessionNewParameters = `{
  "type": "object",
  "properties": {
    "mode": {"type": "string", "description": "create | fork | run"},
    "inherit": {"type": "string", "description": "fork/run only: none | summary | range. Default summary for fork/run, none for create."},
    "handoff_summary": {"type": "string", "description": "Required for inherit=summary: summary of this conversation to carry over. It becomes the new session's only inherited message."},
    "from_index": {"type": "integer", "description": "inherit=range: first index to copy (0-based, history_inspect indexes)."},
    "to_index": {"type": "integer", "description": "inherit=range: last index to copy (inclusive)."},
    "task": {"type": "string", "description": "mode=run only: instruction for the new session's first turn. Runs detached in the background."},
    "title": {"type": "string", "description": "Optional title for the new session."},
    "delete_current": {"type": "boolean", "description": "Set true only when the user explicitly asks to delete this (current) session. The current session is moved to trash after this turn finishes. Default false."},
    "cwd": {"type": "string", "description": "Working directory. Omit for this session's cwd."},
    "provider": {"type": "string", "description": "Provider profile. Omit for this session's provider."},
    "model": {"type": "string", "description": "Model. Omit for this session's model."}
  },
  "required": ["mode"],
  "additionalProperties": false
}`

// NewSessionRunner は run モードの実行を配線層へ委譲する境界。
//
// session パッケージから agent / run を import できないため、
// 実体は web/chat の Service が提供する。戻り値は開始したターンの ID。
type NewSessionRunner interface {
	// StartDetachedTurn は新しいセッションで task のターンを切り離して開始する。
	StartDetachedTurn(ctx context.Context, sess *Session, task string) (string, error)
}

// SessionNewTool は session_new ツール。
type SessionNewTool struct {
	manager *Manager
	current *Session
	runner  NewSessionRunner
}

// NewSessionNewTool は session_new ツールを作る。runner が nil なら run は使えない。
func NewSessionNewTool(manager *Manager, current *Session, runner NewSessionRunner) *SessionNewTool {
	return &SessionNewTool{manager: manager, current: current, runner: runner}
}

var _ tool.Tool = (*SessionNewTool)(nil)

// Definition はツール定義を返す。
func (t *SessionNewTool) Definition() tool.Definition {
	return tool.Definition{Name: SessionNewName, Description: sessionNewDescription, Parameters: json.RawMessage(sessionNewParameters)}
}

type sessionNewArgs struct {
	Mode           string `json:"mode"`
	Inherit        string `json:"inherit,omitempty"`
	HandoffSummary string `json:"handoff_summary,omitempty"`
	FromIndex      *int   `json:"from_index,omitempty"`
	ToIndex        *int   `json:"to_index,omitempty"`
	Task           string `json:"task,omitempty"`
	Title          string `json:"title,omitempty"`
	DeleteCurrent  bool   `json:"delete_current,omitempty"`
	CWD            string `json:"cwd,omitempty"`
	Provider       string `json:"provider,omitempty"`
	Model          string `json:"model,omitempty"`
}

// NewSessionResult は session_new の結果。
type NewSessionResult struct {
	// Session は作ったセッション。
	Session *Session
	// Mode は実行したモード。
	Mode string
	// Inherit は実際に適用した引き継ぎ方。
	Inherit string
	// From / To は range 引き継ぎで実際に採用した範囲（両端を含む）。採用しなければ -1。
	From int
	To   int
	// TaskTurnID は run で開始したターンの ID。run 以外は空。
	TaskTurnID string
	// DeleteCurrent は現在のセッション（呼び出し元）の削除予約が立っているか。
	DeleteCurrent bool
}

// Execute は session_new を実行する。
func (t *SessionNewTool) Execute(ctx context.Context, args json.RawMessage, _ tool.ExecContext) (tool.Outcome, error) {
	var decoded sessionNewArgs
	if err := tool.DecodeArgs(emptyObjectIfBlank(args), &decoded); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", SessionNewName, err)
	}
	result, err := t.Create(ctx, decoded)
	if err != nil {
		return tool.Fail("%s: %v", SessionNewName, err)
	}
	text := fmt.Sprintf("新しいセッションを作成しました: %s（mode=%s, inherit=%s, messages=%d）\n[session_created] session_id=%s mode=%s",
		result.Session.ID(), result.Mode, result.Inherit, len(result.Session.Messages()), result.Session.ID(), result.Mode)
	if result.Mode == "run" {
		text += fmt.Sprintf("\nタスクは切り離して実行中です（turn=%s）。結果は返しません。新セッションで確認してください。", result.TaskTurnID)
	}
	if result.Inherit == "range" {
		text += fmt.Sprintf("\n引き継ぎ範囲: %d..%d", result.From, result.To)
	}
	if result.DeleteCurrent {
		text += fmt.Sprintf("\n現在のセッションを削除予約しました（このターンの確定後にゴミ箱へ移します）。\n%s", t.deleteMarkerLine())
	}
	return tool.Outcome{Text: text}, nil
}

// deleteMarkerLine は現在のセッションの削除予約を表す機械可読行を返す。
func (t *SessionNewTool) deleteMarkerLine() string {
	return fmt.Sprintf("%s session_id=%s", SessionDeleteMarker, t.current.ID())
}

func emptyObjectIfBlank(raw json.RawMessage) json.RawMessage {
	if strings.TrimSpace(string(raw)) == "" {
		return json.RawMessage("{}")
	}
	return raw
}

// Create はモードに応じて新しいセッションを作る（ツールと配線層の双方から使う土台）。
func (t *SessionNewTool) Create(ctx context.Context, args sessionNewArgs) (NewSessionResult, error) {
	if t.current.Kind() == repository.KindSubagent || t.current.Ephemeral() {
		return NewSessionResult{}, fmt.Errorf("このセッションからは新しいセッションを作れません")
	}
	mode := strings.TrimSpace(args.Mode)
	switch mode {
	case "create", "fork", "run":
	default:
		return NewSessionResult{}, fmt.Errorf("mode は create / fork / run のいずれかです: %q", args.Mode)
	}
	inherit := strings.TrimSpace(args.Inherit)
	if inherit == "" {
		if mode == "create" {
			inherit = "none"
		} else {
			inherit = "summary"
		}
	}
	switch inherit {
	case "none", "summary", "range":
	default:
		return NewSessionResult{}, fmt.Errorf("inherit は none / summary / range のいずれかです: %q", args.Inherit)
	}
	if mode == "create" && inherit != "none" {
		return NewSessionResult{}, fmt.Errorf("mode=create では inherit は使えません（fork を使ってください）")
	}
	if mode != "run" && strings.TrimSpace(args.Task) != "" {
		return NewSessionResult{}, fmt.Errorf("task は mode=run のときだけ指定できます")
	}
	if len([]rune(args.Task)) > maxNewSessionTaskRunes {
		return NewSessionResult{}, fmt.Errorf("task が長すぎます（上限 %d 文字）", maxNewSessionTaskRunes)
	}
	if mode == "run" {
		if strings.TrimSpace(args.Task) == "" {
			return NewSessionResult{}, fmt.Errorf("mode=run には task が必要です")
		}
		if t.runner == nil {
			return NewSessionResult{}, fmt.Errorf("run モードは現在の配線では使えません")
		}
	}

	// スナップショットは引き継ぎ元から渡す。プロバイダが現在設定から
	// 消えていても、引き継ぎ元の設定で作成できるようにするため。
	snapshot, err := loadSnapshotForFork(t.current)
	if err != nil {
		return NewSessionResult{}, err
	}

	var initial []transcript.Message
	adoptedFrom, adoptedTo := -1, -1
	switch inherit {
	case "none":
		// 空のまま。
	case "summary":
		summary := strings.TrimSpace(args.HandoffSummary)
		if summary == "" {
			return NewSessionResult{}, fmt.Errorf("inherit=summary には handoff_summary が必要です")
		}
		initial, err = SummaryHandoffMessages(summary)
		if err != nil {
			return NewSessionResult{}, err
		}
	case "range":
		if args.FromIndex == nil || args.ToIndex == nil {
			return NewSessionResult{}, fmt.Errorf("inherit=range には from_index と to_index が必要です")
		}
		initial, adoptedFrom, adoptedTo, err = RangeHandoffMessages(ctx, t.current, *args.FromIndex, *args.ToIndex)
		if err != nil {
			return NewSessionResult{}, err
		}
	}

	cwd := strings.TrimSpace(args.CWD)
	if cwd == "" {
		cwd = t.current.CWD()
	}
	providerName := strings.TrimSpace(args.Provider)
	if providerName == "" {
		providerName = t.current.Provider()
	}
	model := strings.TrimSpace(args.Model)
	if model == "" {
		model = t.current.Model()
	}

	created, err := t.manager.Create(ctx, CreateInput{
		CWD:             cwd,
		Provider:        providerName,
		Model:           model,
		Title:           strings.TrimSpace(args.Title),
		Snapshot:        snapshot,
		InitialMessages: initial,
		ForkedFromID:    t.current.ID(),
	})
	if err != nil {
		return NewSessionResult{}, err
	}

	result := NewSessionResult{
		Session:       created,
		Mode:          mode,
		Inherit:       inherit,
		From:          adoptedFrom,
		To:            adoptedTo,
		DeleteCurrent: args.DeleteCurrent,
	}
	if mode == "run" {
		task := strings.TrimSpace(args.Task)
		turnID, err := t.runner.StartDetachedTurn(ctx, created, task)
		if err != nil {
			// セッション自体は作成済み。自動切り替えできるようマーカーも含める。
			// 削除予約も立てているなら、作成通知と同じくマーカーを残して
			// UI 遷移後に旧セッションが残る不整合を避ける。
			message := fmt.Sprintf("セッション %s は作成しましたが、タスクを開始できませんでした: %v\n[session_created] session_id=%s mode=%s", created.ID(), err, created.ID(), mode)
			if result.DeleteCurrent {
				message += "\n現在のセッションを削除予約しました（このターンの確定後にゴミ箱へ移します）。\n" + t.deleteMarkerLine()
			}
			return result, errors.Join(errors.New(message), err)
		}
		result.TaskTurnID = turnID
	}
	return result, nil
}

// loadSnapshotForFork は引き継ぎ元の設定スナップショットを返す。無ければ nil を返す。
func loadSnapshotForFork(sess *Session) (*config.Snapshot, error) {
	return sess.Snapshot(), nil
}
