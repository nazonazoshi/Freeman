package subagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/tool"
)

// Tool は subagent ツール（tool.Tool 実装）。
//
// セッションごとに 1 つ作り、ターン開始時に親セッションと解決済みの設定を束縛する。
// parentCfg は sessionConfig → pinAlwaysPublic の 2 段で確定した値である。
type Tool struct {
	manager   *Manager
	parent    *session.Session
	parentCfg *config.Config
	startup   StartupLimits
	// progress は親のツール行へ進捗を流すコールバック。SetProgress と Execute の
	// 競合を避けるため atomic で持つ。
	progress atomic.Pointer[progressFunc]
}

// progressFunc は親の subagent 行へ進捗を流すコールバック。
type progressFunc func(agent.ToolEvent)

// NewTool はセッションに束縛した subagent ツールを作る。
func NewTool(manager *Manager, parent *session.Session, parentCfg *config.Config) *Tool {
	return &Tool{
		manager:   manager,
		parent:    parent,
		parentCfg: parentCfg,
		startup:   manager.StartupLimits(),
	}
}

// SetProgress は進捗コールバックを設定する。nil で解放する。
func (t *Tool) SetProgress(fn func(agent.ToolEvent)) {
	if fn == nil {
		t.progress.Store(nil)
		return
	}
	value := progressFunc(fn)
	t.progress.Store(&value)
}

// Definition はツール定義を返す。
//
// tasks.maxItems と task.maxLength は起動時の設定で作り、実行時の検証は
// min(起動時, スナップショット) を使う（R-SUB-22）。
func (t *Tool) Definition() tool.Definition {
	return tool.Definition{
		Name:        Name,
		Description: t.description(),
		Parameters:  t.parameters(),
	}
}

// Execute は引数を検証し、サブエージェントを実行して結果を整形する。
//
// 即時エラー（§4.2.4）は ERROR: 接頭辞の失敗結果にし、子を 1 つも作らない。
func (t *Tool) Execute(
	ctx context.Context, args json.RawMessage, exec tool.ExecContext,
) (tool.Outcome, error) {
	// 管理アクション（第2期 §4.8.3）は action の有無で分岐する。
	// probe は未知キーを許す通常の JSON 読みで action の有無だけを見る
	// （DecodeArgs は未知キーをエラーにするため、分岐には使えない）。
	var probe struct {
		Action *string `json:"action"`
	}
	if err := json.Unmarshal(args, &probe); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", Name, err)
	}
	if probe.Action != nil {
		return t.executeAction(ctx, args, exec)
	}
	in, err := t.decode(args)
	if err != nil {
		return tool.Fail("%s", err)
	}
	if t.parent.Kind() == repository.KindSubagent || t.parent.Ephemeral() {
		// 子のレジストリには subagent を登録しないので通常は到達しない（二重防御）。
		return tool.Fail("subagent cannot be launched from a subagent session")
	}
	result, err := t.manager.RunCall(ctx, t.parent, t.parentCfg, exec.TurnID, in, t.onTool())
	if err != nil {
		return tool.Fail("%s", err)
	}
	return tool.Outcome{Text: Format(result), Failed: result.Failed}, nil
}

// executeAction は管理アクションを実行する（第2期計画書 §7）。
func (t *Tool) executeAction(
	ctx context.Context, raw json.RawMessage, exec tool.ExecContext,
) (tool.Outcome, error) {
	var decoded args
	if err := tool.DecodeArgs(raw, &decoded); err != nil {
		return tool.Fail("%s: 引数が不正です: %v", Name, err)
	}
	act, err := decodeAction(decoded)
	if err != nil {
		return tool.Fail("%s", err)
	}
	if t.parent.Kind() == repository.KindSubagent || t.parent.Ephemeral() {
		return tool.Fail("subagent cannot be launched from a subagent session")
	}

	var res ActionResult
	switch act.action {
	case "status":
		res, err = t.manager.Status(ctx, t.parent.ID(), act.id)
	case "wait":
		res, err = t.manager.Wait(ctx, act.id, act.timeoutMs)
	case "stop":
		res, err = t.manager.Stop(ctx, act.id)
	case "output":
		res, err = t.manager.Output(ctx, act.id, exec.OutputMaxChars)
	case "resume":
		res, err = t.resumeTarget(ctx, decoded, exec, act)
	default:
		return tool.Fail("unknown action %q", act.action)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return tool.Outcome{}, err
		}
		return tool.Fail("%s", err)
	}
	return tool.Outcome{Text: res.Text, Failed: res.Failed}, nil
}

// resumeTarget は resume の実行を Manager へ委ねる（M6-4 で実体化する）。
func (t *Tool) resumeTarget(
	ctx context.Context, decoded args, exec tool.ExecContext, act actionInput,
) (ActionResult, error) {
	task := strings.TrimSpace(*decoded.Task)
	asyncFlag := decoded.Async != nil && *decoded.Async
	return t.manager.Resume(ctx, t.parent, t.parentCfg, exec.TurnID, act.id, task, asyncFlag, exec.OutputMaxChars)
}

// onTool は設定済みの進捗コールバックを返す。未設定なら nil。
func (t *Tool) onTool() func(agent.ToolEvent) {
	value := t.progress.Load()
	if value == nil {
		return nil
	}
	return func(event agent.ToolEvent) { (*value)(event) }
}

// args は subagent の引数。
type args struct {
	Task     *string    `json:"task"`
	Label    *string    `json:"label"`
	Preset   *string    `json:"preset"`
	Tasks    *[]taskArg `json:"tasks"`
	Model    *string    `json:"model"`
	Provider *string    `json:"provider"`
	CWD      *string    `json:"cwd"`
	// Async は第2期の非同期実行。true のときは単一タスクのみ許可する（D2-2）。
	Async *bool `json:"async"`
	// Action は第2期の管理アクション（status / wait / stop / resume / output）。
	Action *string `json:"action"`
	// ID は管理アクションの対象 run ID。
	ID *string `json:"id"`
	// TimeoutMs は wait の上限（ms）。
	TimeoutMs *int `json:"timeout_ms"`
}

// taskArg は tasks の 1 要素。
type taskArg struct {
	Task     string  `json:"task"`
	Label    *string `json:"label"`
	Preset   *string `json:"preset"`
	Model    *string `json:"model"`
	Provider *string `json:"provider"`
}

// actionInput は管理アクションの引数。
type actionInput struct {
	action    string
	id        string
	timeoutMs int
}

// decodeAction は action の排他表（第2期計画書 §7.1）で検証する。
func decodeAction(decoded args) (actionInput, error) {
	action := strings.TrimSpace(*decoded.Action)
	switch action {
	case "status", "wait", "stop", "output", "resume":
	default:
		return actionInput{}, fmt.Errorf("unknown action %q", action)
	}
	// 共通: task / tasks / label / preset / model / provider / cwd は
	// アクション側では使えない（resume の task / async を除く）。
	in := actionInput{action: action}
	if decoded.ID != nil {
		in.id = strings.TrimSpace(*decoded.ID)
	}

	switch action {
	case "status":
		if decoded.Task != nil || decoded.Tasks != nil || decoded.Label != nil ||
			decoded.Preset != nil || decoded.Model != nil || decoded.Provider != nil ||
			decoded.CWD != nil || decoded.Async != nil || decoded.TimeoutMs != nil {
			return actionInput{}, errors.New("status cannot be combined with task arguments")
		}
	case "wait":
		if in.id == "" {
			return actionInput{}, errors.New("id is required for wait")
		}
		if decoded.Task != nil || decoded.Tasks != nil || decoded.Label != nil ||
			decoded.Preset != nil || decoded.Model != nil || decoded.Provider != nil ||
			decoded.CWD != nil || decoded.Async != nil {
			return actionInput{}, errors.New("wait cannot be combined with task arguments")
		}
		in.timeoutMs = 120000
		if decoded.TimeoutMs != nil {
			if *decoded.TimeoutMs <= 0 || *decoded.TimeoutMs > 600000 {
				return actionInput{}, errors.New("timeout_ms must be between 1 and 600000")
			}
			in.timeoutMs = *decoded.TimeoutMs
		}
	case "stop", "output":
		if in.id == "" {
			return actionInput{}, fmt.Errorf("id is required for %s", action)
		}
		if decoded.Task != nil || decoded.Tasks != nil || decoded.Label != nil ||
			decoded.Preset != nil || decoded.Model != nil || decoded.Provider != nil ||
			decoded.CWD != nil || decoded.Async != nil || decoded.TimeoutMs != nil {
			return actionInput{}, fmt.Errorf("%s cannot be combined with task arguments", action)
		}
	case "resume":
		if in.id == "" {
			return actionInput{}, errors.New("id is required for resume")
		}
		if decoded.Task == nil || strings.TrimSpace(*decoded.Task) == "" {
			return actionInput{}, errors.New("task is required for resume")
		}
		if decoded.Tasks != nil || decoded.Label != nil || decoded.Preset != nil ||
			decoded.Model != nil || decoded.Provider != nil || decoded.CWD != nil || decoded.TimeoutMs != nil {
			return actionInput{}, errors.New("resume cannot be combined with tasks, label, preset, model, provider, cwd or timeout_ms")
		}
	}
	if action != "wait" && decoded.TimeoutMs != nil {
		return actionInput{}, fmt.Errorf("timeout_ms cannot be combined with %s", action)
	}
	return in, nil
}

// decode は引数を検証して CallInput へ変換する（§4.2.2）。
func (t *Tool) decode(raw json.RawMessage) (CallInput, error) {
	var decoded args
	if err := tool.DecodeArgs(raw, &decoded); err != nil {
		return CallInput{}, fmt.Errorf("%s: 引数が不正です: %w", Name, err)
	}
	asyncFlag := decoded.Async != nil && *decoded.Async

	// 起動側に id / timeout_ms は使えない（第2期計画書 §7.1 の排他表）。
	if decoded.ID != nil || decoded.TimeoutMs != nil {
		return CallInput{}, errors.New("id and timeout_ms cannot be combined with task or tasks")
	}
	hasTask := decoded.Task != nil
	// tasks は空配列でも指定として扱う（task との併記を即時エラーにする）。
	hasTasks := decoded.Tasks != nil
	if hasTask && hasTasks || !hasTask && !hasTasks {
		return CallInput{}, errors.New("specify either task or tasks")
	}

	if asyncFlag && decoded.Tasks != nil {
		return CallInput{}, errors.New("async cannot be combined with tasks")
	}
	in := CallInput{Async: asyncFlag}
	if decoded.CWD != nil {
		in.CWD = strings.TrimSpace(*decoded.CWD)
	}

	if hasTask {
		task := strings.TrimSpace(*decoded.Task)
		if task == "" {
			return CallInput{}, errors.New("task is required")
		}
		in.Tasks = []Input{{
			Task:     task,
			Label:    value(decoded.Label),
			Preset:   value(decoded.Preset),
			Model:    value(decoded.Model),
			Provider: value(decoded.Provider),
		}}
		return in, nil
	}

	// tasks は単一実行の見出し・モデル指定と排他（§4.2.2）。
	if decoded.Label != nil {
		return CallInput{}, errors.New("label cannot be combined with tasks")
	}
	if decoded.Preset != nil {
		return CallInput{}, errors.New("preset cannot be combined with tasks")
	}
	if decoded.Model != nil {
		return CallInput{}, errors.New("model cannot be combined with tasks")
	}
	if decoded.Provider != nil {
		return CallInput{}, errors.New("provider cannot be combined with tasks")
	}
	for _, item := range *decoded.Tasks {
		task := strings.TrimSpace(item.Task)
		if task == "" {
			return CallInput{}, errors.New("task is required")
		}
		in.Tasks = append(in.Tasks, Input{
			Task:     task,
			Label:    value(item.Label),
			Preset:   value(item.Preset),
			Model:    value(item.Model),
			Provider: value(item.Provider),
		})
	}
	return in, nil
}

// value は *string の値を返し、nil なら空文字を返す。
func value(item *string) string {
	if item == nil {
		return ""
	}
	return strings.TrimSpace(*item)
}

// parameters は引数の JSON Schema を返す。
func (t *Tool) parameters() json.RawMessage {
	maxChars := min(t.startup.TaskMaxChars, t.parentCfg.Subagent.TaskMaxChars)
	maxTasks := min(t.startup.MaxTasks, t.parentCfg.Subagent.MaxTasks)
	schema := fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "task":      {"type": "string", "maxLength": %d, "description": "Instruction for the subagent. Exclusive with tasks."},
    "label":     {"type": "string", "maxLength": %d, "description": "Short heading for the result. Exclusive with tasks."},
    "preset":    {"type": "string", "description": "Model preset hash (required). Exclusive with model, provider and tasks."},
    "tasks": {
      "type": "array",
      "maxItems": %d,
      "description": "Independent tasks to run in parallel. Exclusive with task, label, preset, model and provider.",
      "items": {
        "type": "object",
        "properties": {
          "task":     {"type": "string", "maxLength": %d, "description": "Instruction for this subagent."},
          "label":    {"type": "string", "maxLength": %d, "description": "Short heading for this result."},
          "preset":   {"type": "string", "description": "Model preset hash (required). Exclusive with model and provider."},
          "model":    {"type": "string", "description": "Not usable: preset is required. Exclusive with preset."},
          "provider": {"type": "string", "description": "Not usable: preset is required. Exclusive with preset."}
        },
        "required": ["task", "preset"]
      }
    },
    "model":     {"type": "string", "description": "Not usable: preset is required. Exclusive with preset and tasks."},
    "provider":  {"type": "string", "description": "Not usable: preset is required. Exclusive with preset and tasks."},
    "cwd":       {"type": "string", "description": "Working directory for the subagent. Relative paths are resolved from the parent cwd."},
    "async": {"type": "boolean", "description": "Start the subagent in the background and return immediately with its run id. Single task only; cannot be combined with tasks. Automatically stopped when the parent turn ends."},
    "action": {"type": "string", "enum": ["status", "wait", "stop", "resume", "output"], "description": "Management action for an existing run. Exclusive with task/tasks except resume."},
    "id": {"type": "string", "description": "Run id for action (status/wait/stop/resume/output)."},
    "timeout_ms": {"type": "integer", "minimum": 1, "maximum": 600000, "description": "Wait limit in milliseconds for action wait."}
  }
}`, maxChars, labelMaxRunes, maxTasks, maxChars, labelMaxRunes)
	return json.RawMessage(schema)
}

// descriptionIntro はツール説明の前半（§4.2.1）。
const descriptionIntro = `Launches a subagent for one self-contained task and returns only its final message. The
subagent has the same tools as you, except this tool. Delegate self-contained work such
as research, implementation, review, or a second opinion.

Writing and splitting tasks:
- Your conversation is not passed. State: goal, context, role/scope (e.g. "research only"),
  edit permission ("do not change any files" for read-only), done criteria, scope bounds
  (allowed/off-limits files, required checks), and expected report (changed files,
  verification results, remaining work).
- Keep each task small. Split large work into separate calls instead of one oversized
  delegation that can exhaust total-duration limits.

Single vs. parallel ("tasks"):
- Use "tasks" only for independent read-only work; run writes sequentially. Every
  subagent can write, so parallel writes to the same cwd can conflict (files, git
  index.lock, test runs) — the harness neither serializes nor rejects them.
- Split multi-aspect work (e.g. review: implementation correctness, test validity, spec
  consistency, wording/docs) into focused parallel tasks. Use a single task when one
  conclusion across the whole change is needed.

Sync vs. async:
- Default to synchronous "task". Use "async": true (single task only) only when you have
  other work to do in the same turn; retrieve results via action "wait"/"status" or the
  completion notice. Any async subagent still running when the parent turn ends is
  automatically stopped, so call action "wait" before finishing the turn if you need its result.
`

// descriptionPresetsIntro はプリセット一覧の前置き（R-SUB-2a）。
const descriptionPresetsIntro = "\nAvailable presets: "

// descriptionPresetsHint はプリセットの選び方の指示。
const descriptionPresetsHint = "\n\"preset\" is required on every task and is specified by hash. Compare each description with the content, difficulty and cost of the work and choose " +
	"one (a different model from yours gives a different viewpoint). Calls without it fail.\n"

// descriptionNoPresets はプリセットが 0 件のときの文面。
const descriptionNoPresets = "\nNo presets are configured. \"preset\" is not usable.\n"

// description はツール説明を組み立てる（R-SUB-2a）。
//
// プリセットの用途説明はここにだけ載せ、子の system プロンプトや task へは渡さない。
func (t *Tool) description() string {
	var builder strings.Builder
	builder.WriteString(descriptionIntro)
	presets := t.parentCfg.Subagent.Presets
	if len(presets) == 0 {
		builder.WriteString(descriptionNoPresets)
		return builder.String()
	}
	builder.WriteString(descriptionPresetsIntro)
	for index, preset := range presets {
		if index > 0 {
			builder.WriteString("; ")
		}
		effort := strings.ToLower(strings.TrimSpace(preset.ReasoningEffort))
		if effort == "" {
			fmt.Fprintf(&builder, "%s (%s/%s) — %s",
				presetHash(preset),
				strings.TrimSpace(preset.Provider),
				strings.TrimSpace(preset.Model), strings.TrimSpace(preset.Description))
		} else {
			fmt.Fprintf(&builder, "%s (%s/%s, thinking=%s) — %s",
				presetHash(preset),
				strings.TrimSpace(preset.Provider),
				strings.TrimSpace(preset.Model), effort, strings.TrimSpace(preset.Description))
		}
	}
	builder.WriteString("\n")
	builder.WriteString(descriptionPresetsHint)
	return builder.String()
}
