package agent_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// fixture は一時 FREEMAN_HOME に DB とセッション管理を用意する。
type fixture struct {
	t       *testing.T
	cfg     *config.Config
	home    string
	repos   *repository.Repos
	manager *session.Manager
	chat    *scriptedChat
	session *session.Session
	cwd     string
	events  *eventRecorder
}

// newFixture は保存先・DB・セッションを作る。
func newFixture(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	manager, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	f := &fixture{
		t:       t,
		cfg:     cfg,
		home:    home,
		repos:   repos,
		manager: manager,
		chat:    &scriptedChat{},
		events:  &eventRecorder{},
		cwd:     t.TempDir(),
	}
	f.session = f.createSession("kimi-k3")
	return f
}

// createSession は fixture の cwd でセッションを作る。
func (f *fixture) createSession(model string) *session.Session {
	f.t.Helper()
	created, err := f.manager.Create(f.t.Context(), session.CreateInput{
		CWD:      f.cwd,
		Provider: "opencode-go",
		Model:    model,
	})
	if err != nil {
		f.t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return created
}

// newAgent は fixture のセッション向けに Agent を作る。
func (f *fixture) newAgent() *agent.Agent {
	f.t.Helper()
	return f.newAgentWithExtraTools()
}

// newAgentWithExtraTools は既定ツールの後ろに追加ツールを登録した Agent を作る。
func (f *fixture) newAgentWithExtraTools(extra ...tool.Tool) *agent.Agent {
	f.t.Helper()
	created, err := agent.New(agent.Options{
		Session:    f.session,
		Chat:       f.chat,
		Config:     f.cfg,
		Models:     provider.NewModelsStore(f.home),
		Events:     f.events.events(),
		ExtraTools: extra,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		f.t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	return created
}

// runTurn はユーザーメッセージ 1 件でターンを実行する。
func (f *fixture) runTurn(ctx context.Context, a *agent.Agent, text string) *agent.TurnOutcome {
	f.t.Helper()
	outcome, err := a.RunTurn(ctx, transcript.TextContent(text))
	if err != nil {
		f.t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	return outcome
}

// assistantText は指定ツール呼び出しを行うアシスタント応答を積む。
func (f *fixture) toolStep(text string, calls ...transcript.ToolCall) {
	f.chat.push(step{text: text, toolCalls: calls})
}

// textStep は本文だけのアシスタント応答を積む。
func (f *fixture) textStep(text string) { f.chat.push(step{text: text}) }

// readMessages はディスクの transcript を検証して返す。
func readMessages(t *testing.T, s *session.Session) []transcript.Message {
	t.Helper()
	data, err := os.ReadFile(s.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	messages, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("transcript が破損しています: %v\n%s", err, data)
	}
	return messages
}

// writeTranscript は外部編集を模して transcript を直接書き換える。
func writeTranscript(t *testing.T, s *session.Session, messages []transcript.Message) {
	t.Helper()
	data, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatalf("transcript の変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(s.TranscriptPath(), data, 0o600); err != nil {
		t.Fatalf("transcript の書き換えに失敗しました: %v", err)
	}
}

// turn は DB のターン行を読み直す。
func (f *fixture) turn(t *testing.T, id string) *repository.Turn {
	t.Helper()
	turn, err := f.repos.Turns.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("ターンの読み込みに失敗しました: %v", err)
	}
	return turn
}

// toolCall は bash ツール呼び出しを作る。
func toolCall(id, command string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:   id,
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "bash",
			Arguments: `{"command":` + quoteJSON(command) + `,"description":"テスト実行"}`,
		},
	}
}

// quoteJSON は文字列を JSON 文字列にする。
func quoteJSON(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

// step は 1 回のモデル呼び出しの台本。
type step struct {
	deltas         []string
	snapshot       bool
	text           string
	toolCalls      []transcript.ToolCall
	usage          *provider.Usage
	reasoning      string
	reasoningField string
	startErr       error
	eventError     error
	before         func(req provider.Request)
}

// scriptedChat は台本どおりにイベントを返すモックプロバイダ。
type scriptedChat struct {
	mu       sync.Mutex
	steps    []step
	requests []provider.Request
	// beforeNext は次に届くモデル呼び出しの直前だけ実行するフック。
	beforeNext []func(req provider.Request)
}

// push は台本を 1 つ積む。
func (c *scriptedChat) push(item step) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steps = append(c.steps, item)
}

// pushBeforeFirst は次に届くモデル呼び出しの直前だけ実行するフックを積む。
//
// 実行中の差し込みを再現するために使う（R-AGT-9）。
func (c *scriptedChat) pushBeforeFirst(fn func(req provider.Request)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.beforeNext = append(c.beforeNext, fn)
}

// Requests は受信したリクエストの複製を返す。
func (c *scriptedChat) Requests() []provider.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]provider.Request(nil), c.requests...)
}

// Stream は台本の次の応答をイベント列として返す。
func (c *scriptedChat) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	c.mu.Lock()
	c.requests = append(c.requests, req)
	hooks := c.beforeNext
	c.beforeNext = nil
	if len(c.steps) == 0 {
		c.mu.Unlock()
		return nil, &noScriptError{}
	}
	current := c.steps[0]
	c.steps = c.steps[1:]
	c.mu.Unlock()

	// 差し込みの再現は台本の応答を返す前に行う（R-AGT-9）。
	for _, hook := range hooks {
		hook(req)
	}
	if current.before != nil {
		current.before(req)
	}
	if current.startErr != nil {
		return nil, current.startErr
	}
	events := make(chan provider.Event, 64)
	go func() {
		defer close(events)
		if current.snapshot {
			events <- provider.Event{Kind: provider.EventSnapshot}
		}
		deltas := current.deltas
		if len(deltas) == 0 && current.text != "" {
			// 実プロバイダと同じく、本文は delta としても流す。
			deltas = []string{current.text}
		}
		for _, delta := range deltas {
			events <- provider.Event{Kind: provider.EventDelta, Text: delta}
		}
		if current.eventError != nil {
			events <- provider.Event{Kind: provider.EventError, Err: current.eventError}
			return
		}
		events <- provider.Event{
			Kind:           provider.EventDone,
			Text:           current.text,
			ToolCalls:      current.toolCalls,
			Usage:          current.usage,
			Reasoning:      current.reasoning,
			ReasoningField: current.reasoningField,
		}
	}()
	return events, nil
}

// Models はモックでは常に空を返す。
func (c *scriptedChat) Models(_ context.Context) ([]provider.Model, error) { return nil, nil }

// noScriptError は台本切れを表す。
type noScriptError struct{}

// Error は台本切れのメッセージを返す。
func (e *noScriptError) Error() string { return "モックの台本が尽きました" }

// eventRecorder はコールバックの呼び出しを記録する。
type eventRecorder struct {
	mu        sync.Mutex
	phases    []string
	deltas    []string
	snapshots []string
	tools     []agent.ToolEvent
	statuses  []string
	// applied は差し込み取り込み完了の通知（ID の並び）。
	applied [][]string
	// created は OnSessionCreated が受け取ったセッション ID の順。
	created []string
	// deleted は OnSessionDeleteRequested が受け取ったセッション ID の順。
	deleted []string
	// order は作成・削除予約の通知順（"created:<id>" / "delete:<id>"）。
	order []string
}

// events は記録用のコールバック束を返す。
func (r *eventRecorder) events() agent.Events {
	return agent.Events{
		OnPhase: func(phase string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.phases = append(r.phases, phase)
		},
		OnDelta: func(text string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.deltas = append(r.deltas, text)
		},
		OnSnapshot: func(text string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.snapshots = append(r.snapshots, text)
		},
		OnTool: func(event agent.ToolEvent) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.tools = append(r.tools, event)
		},
		OnStatus: func(line string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.statuses = append(r.statuses, line)
		},
		OnInjectApplied: func(injectIDs []string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.applied = append(r.applied, append([]string(nil), injectIDs...))
		},
		OnSessionCreated: func(sessionID string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.created = append(r.created, sessionID)
			r.order = append(r.order, "created:"+sessionID)
		},
		OnSessionDeleteRequested: func(sessionID string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.deleted = append(r.deleted, sessionID)
			r.order = append(r.order, "delete:"+sessionID)
		},
	}
}

// Applied は差し込み取り込み完了の通知（ID の並び）を返す。
func (r *eventRecorder) Applied() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]string, 0, len(r.applied))
	for _, ids := range r.applied {
		out = append(out, append([]string(nil), ids...))
	}
	return out
}

// Created は OnSessionCreated が受け取ったセッション ID を返す。
func (r *eventRecorder) Created() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.created...)
}

// Deleted は OnSessionDeleteRequested が受け取ったセッション ID を返す。
func (r *eventRecorder) Deleted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.deleted...)
}

// Order は作成・削除予約の通知順を返す。
func (r *eventRecorder) Order() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

// Phases は受け取った処理段階を返す。
func (r *eventRecorder) Phases() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.phases...)
}

// Deltas は受け取った delta を返す。
func (r *eventRecorder) Deltas() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.deltas...)
}

// Snapshots は受け取った snapshot を返す。
func (r *eventRecorder) Snapshots() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.snapshots...)
}

// Tools は受け取ったツールイベントを返す。
func (r *eventRecorder) Tools() []agent.ToolEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agent.ToolEvent(nil), r.tools...)
}

// Statuses は受け取ったステータス行を返す。
func (r *eventRecorder) Statuses() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.statuses...)
}

// readTrace は trace.jsonl の行を返す。
func readTrace(t *testing.T, s *session.Session) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.Dir(), "trace.jsonl"))
	if err != nil {
		t.Fatalf("trace.jsonl を読めませんでした: %v", err)
	}
	lines := make([]map[string]any, 0, 8)
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "" {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("trace.jsonl の行が JSON ではありません: %v: %s", err, line)
		}
		lines = append(lines, decoded)
	}
	return lines
}
