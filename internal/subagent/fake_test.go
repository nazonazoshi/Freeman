package subagent_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	runmgr "freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// fixture は一時 FREEMAN_HOME に DB・セッション・subagent.Manager を用意する。
type fixture struct {
	t        *testing.T
	cfg      *config.Config
	home     string
	cwd      string
	logger   *slog.Logger
	repos    *repository.Repos
	sessions *session.Manager
	models   *provider.ModelsStore
	chat     *scriptedChat
	mcp      *mcpTools
	manager  *subagent.Manager
	runMgr   *runmgr.Manager
	parent   *session.Session
	turnID   string
}

// newFixture は保存先・DB・親セッション・Manager を作る。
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
	sessions, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("セッション管理の作成に失敗しました: %v", err)
	}
	runs := runmgr.New(runmgr.Options{Base: t.Context(), MaxConcurrent: 4, Logger: logger})
	f := &fixture{
		t:        t,
		runMgr:   runs,
		cfg:      cfg,
		home:     home,
		cwd:      t.TempDir(),
		logger:   logger,
		repos:    repos,
		sessions: sessions,
		models:   provider.NewModelsStore(home),
		chat:     &scriptedChat{},
		mcp:      &mcpTools{},
	}
	f.parent = f.createSession("parent-model")
	// 既定プリセットを登録しておく（preset 必須化のため）。
	f.useDefaultPreset()
	f.manager = f.newManager()
	// subagent_runs.parent_turn_id は turns を参照するため、実在するターンを 1 つ作る。
	turn, err := f.parent.StartTurn(t.Context(), transcript.TextContent("親のターン"))
	if err != nil {
		t.Fatalf("親ターンの作成に失敗しました: %v", err)
	}
	f.turnID = turn.ID
	// テストで親エージェントをもう 1 ターン動かせるよう、作ったターンは確定しておく。
	if err := f.parent.FinishTurn(t.Context(), turn.ID, session.TurnResult{
		Status: repository.TurnReplied,
	}); err != nil {
		t.Fatalf("親ターンの確定に失敗しました: %v", err)
	}
	return f
}

// createSession は fixture の cwd でセッションを作る。
func (f *fixture) createSession(model string) *session.Session {
	f.t.Helper()
	created, err := f.sessions.Create(f.t.Context(), session.CreateInput{
		CWD:      f.cwd,
		Provider: "opencode-go",
		Model:    model,
	})
	if err != nil {
		f.t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return created
}

// newManager は fake プロバイダを注入した Manager を作る。
func (f *fixture) newManager() *subagent.Manager {
	f.t.Helper()
	return f.newManagerWithMCP(f.mcp.list)
}

// newManagerWithMCP は MCP 一覧の取得関数を差し替えた Manager を作る。nil も渡せる。
func (f *fixture) newManagerWithMCP(mcp func() []tool.Tool) *subagent.Manager {
	f.t.Helper()
	return f.newManagerWith(subagent.Options{
		Startup: subagent.StartupLimits{
			MaxTasks:      8,
			TaskMaxChars:  20000,
			MaxConcurrent: 4,
		},
		MCPTools: mcp,
	})
}

// newManagerWith は起動時の上限・停止猶予を差し替えた Manager を作る。
//
// MCPTools と NewChat・Logger は fixture の値で埋める（NewChat を指定した場合はそれを使う）。
func (f *fixture) newManagerWith(options subagent.Options) *subagent.Manager {
	f.t.Helper()
	options.Sessions = f.sessions
	options.Repos = f.repos
	options.Models = f.models
	if options.Runs == nil {
		options.Runs = f.runMgr
	}
	if options.ConfigResolver == nil {
		options.ConfigResolver = func(sess *session.Session) (*config.Config, error) {
			snap := sess.Snapshot()
			if snap == nil {
				return nil, nil
			}
			return f.cfg.ForSession(snap), nil
		}
	}
	if options.NewChat == nil {
		options.NewChat = func(_ string, _ config.ProviderConfig, _ provider.Options) (agent.Streamer, error) {
			return f.chat, nil
		}
	}
	options.Logger = f.logger
	created, err := subagent.NewManager(options)
	if err != nil {
		f.t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	return created
}

// newManagerWithChildScripts は子セッションごとに台本を 1 つずつ渡す Manager を作る。
//
// 並列実行では子の起動順が不定になるため、台本は「子 1 つにつき 1 つ」を順に配る。
// 同じ台本を並べれば、どの子が先に起動しても同じ手順になる。
func (f *fixture) newManagerWithChildScripts(scripts ...[]step) (*subagent.Manager, []*scriptedChat) {
	f.t.Helper()
	chats := make([]*scriptedChat, len(scripts))
	for index, steps := range scripts {
		chats[index] = &scriptedChat{steps: append([]step(nil), steps...)}
	}
	var mu sync.Mutex
	next := 0
	manager := f.newManagerWith(subagent.Options{
		Startup:  subagent.StartupLimits{MaxTasks: 8, TaskMaxChars: 20000, MaxConcurrent: 4},
		MCPTools: f.mcp.list,
		NewChat: func(_ string, _ config.ProviderConfig, _ provider.Options) (agent.Streamer, error) {
			mu.Lock()
			defer mu.Unlock()
			if next >= len(chats) {
				return nil, errors.New("子の台本が尽きました")
			}
			chat := chats[next]
			next++
			return chat, nil
		},
	})
	return manager, chats
}

// saveModels は models.json を書き、モデルの有効性の検証に使えるようにする。
func (f *fixture) saveModels(providerName string, models ...provider.Model) {
	f.t.Helper()
	if err := f.models.Save(f.t.Context(), &provider.ModelsFile{
		Version:   1,
		Providers: map[string]provider.ProviderModels{providerName: {Models: models}},
	}); err != nil {
		f.t.Fatalf("models.json の保存に失敗しました: %v", err)
	}
}

// setPresets は親セッションのスナップショットへプリセットを足す。
//
// プリセットはセッション開始時のスナップショットから解決する（R-SUB-14）。
func (f *fixture) setPresets(presets ...config.SubagentPreset) {
	f.t.Helper()
	f.cfg.Subagent.Presets = presets
}

// useDefaultPreset は既定プリセット「既定サブ」を登録する。
//
// 個別ケースでない実行はこのプリセットで起動できるようにする。
// preset 必須化のため、プリセットを使わないケースは setPresets() で空にする。
func (f *fixture) useDefaultPreset() {
	f.t.Helper()
	f.setPresets(defaultPreset())
	f.saveModels("opencode-go", provider.Model{ID: "parent-model"})
}

// newTool は親セッションに束縛した subagent ツールを作る。
func (f *fixture) newTool() *subagent.Tool {
	f.t.Helper()
	return subagent.NewTool(f.manager, f.parent, f.cfg)
}

// newParentAgent は親セッション向けのエージェントを作る。
// subagent は tools へ公開せず、tool_search 経由でのみ発見させる（R-SUB-3）。
func (f *fixture) newParentAgent(extraTools []tool.Tool) *agent.Agent {
	f.t.Helper()
	created, err := agent.New(agent.Options{
		Session:         f.parent,
		Chat:            f.chat,
		Config:          f.cfg,
		Models:          f.models,
		ExtraTools:      extraTools,
		ExtraInvokeOnly: []string{subagent.Name},
		Logger:          f.logger,
	})
	if err != nil {
		f.t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	return created
}

// presetHashForTest は実装側と同じ入力（説明・名前）で
// ハッシュを計算するテスト用ヘルパー。
func presetHashForTest(preset config.SubagentPreset) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(preset.Description) + "\x00" + strings.TrimSpace(preset.Name)))
	return hex.EncodeToString(sum[:])[:8]
}

// defaultPreset は既定プリセット（既定サブ）の定義を返す。
//
// useDefaultPreset と defaultPresetHash はこの定義を共有する。
// ハッシュは説明・名前から作るため、説明を変えると既定ハッシュも変わる。
func defaultPreset() config.SubagentPreset {
	return config.SubagentPreset{Name: "既定サブ", Provider: "opencode-go", Model: "parent-model", Description: "テスト既定"}
}

// defaultPresetHash は既定プリセット（既定サブ）のハッシュを返す。
func defaultPresetHash() string {
	return presetHashForTest(defaultPreset())
}

// fillPreset は preset 未指定のタスクへ既定プリセットのハッシュを補う。
func fillPreset(in *subagent.CallInput) {
	for i := range in.Tasks {
		if in.Tasks[i].Preset == "" && in.Tasks[i].Model == "" && in.Tasks[i].Provider == "" {
			in.Tasks[i].Preset = defaultPresetHash()
		}
	}
}

// withDefaultPreset は JSON 引数へ既定プリセットを補う。
//
// 既に preset / model / provider / action を含む引数と tasks 形式はそのままにする。
func withDefaultPreset(arguments string) string {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arguments), &raw); err != nil {
		return arguments
	}
	if _, ok := raw["action"]; ok {
		return arguments
	}
	if _, ok := raw["tasks"]; ok {
		var tasks []map[string]json.RawMessage
		if err := json.Unmarshal(raw["tasks"], &tasks); err == nil {
			for i := range tasks {
				if _, has := tasks[i]["preset"]; !has {
					if _, hasModel := tasks[i]["model"]; !hasModel {
						if _, hasProvider := tasks[i]["provider"]; !hasProvider {
							tasks[i]["preset"] = json.RawMessage(strconv.Quote(defaultPresetHash()))
						}
					}
				}
			}
			if encoded, err := json.Marshal(tasks); err == nil {
				raw["tasks"] = encoded
			}
		}
	} else if _, hasTask := raw["task"]; hasTask {
		if _, has := raw["preset"]; !has {
			if _, hasModel := raw["model"]; !hasModel {
				if _, hasProvider := raw["provider"]; !hasProvider {
					raw["preset"] = json.RawMessage(strconv.Quote(defaultPresetHash()))
				}
			}
		}
	} else {
		return arguments
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return arguments
	}
	return string(encoded)
}

// executeTool は subagent ツールを 1 回実行する。
func (f *fixture) executeTool(t *testing.T, item tool.Tool, arguments string) tool.Result {
	t.Helper()
	arguments = withDefaultPreset(arguments)
	outcome, err := item.Execute(t.Context(), json.RawMessage(arguments), tool.ExecContext{
		CWD:            f.parent.CWD(),
		SessionDir:     f.parent.Dir(),
		Turn:           1,
		TurnID:         f.turnID,
		Seq:            1,
		OutputMaxChars: 8000,
	})
	if err != nil {
		t.Fatalf("ツールの実行に失敗しました: %v", err)
	}
	return tool.Result{Text: outcome.Text, ExitCode: outcome.ExitCode, Failed: outcome.Failed}
}

// runCall は RunCall を直接実行する。
//
// preset 未指定のタスクには既定プリセットを補うため、個別ケースでない実行は従来どおり動く。
func (f *fixture) runCall(t *testing.T, in subagent.CallInput) *subagent.CallResult {
	t.Helper()
	fillPreset(&in)
	result, err := f.manager.RunCall(t.Context(), f.parent, f.cfg, f.turnID, in, nil)
	if err != nil {
		t.Fatalf("RunCall が失敗しました: %v", err)
	}
	f.chat.requireDrained(t)
	return result
}

// call は RunCall を直接実行する薄いラッパー（テスト内での直接呼び出し用）。
//
// preset 未指定のタスクには既定プリセットを補う。
func (f *fixture) call(ctx context.Context, in subagent.CallInput, onTool func(agent.ToolEvent)) (*subagent.CallResult, error) {
	fillPreset(&in)
	return f.manager.RunCall(ctx, f.parent, f.cfg, f.turnID, in, onTool)
}

// childSessions は親の子セッションを返す。
func (f *fixture) childSessions(t *testing.T) []repository.Session {
	t.Helper()
	children, err := f.repos.Sessions.Children(t.Context(), f.parent.ID())
	if err != nil {
		t.Fatalf("子セッションの取得に失敗しました: %v", err)
	}
	return children
}

// runs は親の subagent_runs を返す。
func (f *fixture) runs(t *testing.T) []repository.Run {
	t.Helper()
	runs, err := f.repos.SubagentRuns.ListByParent(t.Context(), f.parent.ID())
	if err != nil {
		t.Fatalf("subagent_runs の取得に失敗しました: %v", err)
	}
	return runs
}

// childMessages は子セッションのメッセージを返す。
func (f *fixture) childMessages(t *testing.T, sessionID string) []repository.Message {
	t.Helper()
	messages, err := f.repos.Messages.ListBySession(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("子セッションのメッセージ取得に失敗しました: %v", err)
	}
	return messages
}

// readTranscript はディスクの transcript を検証して返す。
func readTranscript(t *testing.T, s *session.Session) []transcript.Message {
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

// step は 1 回のモデル呼び出しの台本。
type step struct {
	text      string
	toolCalls []transcript.ToolCall
	usage     *provider.Usage
	err       error
	// block はイベント列を閉じるまで待つ。ctx を見ないので、停止しない子の再現に使う。
	block <-chan struct{}
	// delay はイベント列を返す前に待つ時間。ctx を見ないのでタイムアウトの再現に使う。
	delay time.Duration
}

// scriptedChat は台本どおりにイベントを返す fake プロバイダ。
//
// 子は 1 タスクにつき 1 クライアントを作るため、台本は呼び出し順の FIFO で共有する。
type scriptedChat struct {
	mu       sync.Mutex
	steps    []step
	requests []provider.Request
}

// push は台本を積む。
func (c *scriptedChat) push(items ...step) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steps = append(c.steps, items...)
}

// Stream は台本の次の応答をイベント列として返す。
func (c *scriptedChat) Stream(_ context.Context, req provider.Request) (<-chan provider.Event, error) {
	c.mu.Lock()
	c.requests = append(c.requests, req)
	if len(c.steps) == 0 {
		c.mu.Unlock()
		return nil, errors.New("モックの台本が尽きました")
	}
	current := c.steps[0]
	c.steps = c.steps[1:]
	c.mu.Unlock()

	if current.err != nil {
		return nil, current.err
	}
	events := make(chan provider.Event, 16)
	go func() {
		defer close(events)
		if current.delay > 0 {
			time.Sleep(current.delay)
		}
		if current.block != nil {
			<-current.block
		}
		if current.text != "" {
			events <- provider.Event{Kind: provider.EventDelta, Text: current.text}
		}
		events <- provider.Event{
			Kind:      provider.EventDone,
			Text:      current.text,
			ToolCalls: current.toolCalls,
			Usage:     current.usage,
		}
	}()
	return events, nil
}

// Requests は受信したリクエストの複製を返す。
func (c *scriptedChat) Requests() []provider.Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]provider.Request(nil), c.requests...)
}

// requireDrained は台本を使い切ったことを確認する。
func (c *scriptedChat) requireDrained(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.steps) != 0 {
		t.Fatalf("台本が %d 件残っています", len(c.steps))
	}
}

// toolCall はツール呼び出しを作る。
func toolCall(id, name, arguments string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:       id,
		Type:     "function",
		Function: transcript.ToolFunction{Name: name, Arguments: arguments},
	}
}

// mcpTools は MCP ツール一覧を差し替えられる関数を提供する（R-SUB-15a）。
type mcpTools struct {
	mu    sync.Mutex
	items []tool.Tool
	calls int
}

// set は一覧を差し替える。
func (m *mcpTools) set(items ...tool.Tool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = items
}

// list は現在の一覧を返す。呼ばれた回数を数える。
func (m *mcpTools) list() []tool.Tool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	return append([]tool.Tool(nil), m.items...)
}

// Calls は一覧を取った回数を返す。
func (m *mcpTools) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// fakeMCPCall は MCP ツールの 1 回の実行記録。
type fakeMCPCall struct {
	Args       json.RawMessage
	CWD        string
	SessionDir string
}

// fakeMCPTool は MCP ツールの代役。実行時の ExecContext を記録する。
type fakeMCPTool struct {
	name        string
	server      string
	description string
	output      string

	mu    sync.Mutex
	calls []fakeMCPCall
}

// newFakeMCPTool は MCP ツールを作る。
func newFakeMCPTool(name, server, description, output string) *fakeMCPTool {
	return &fakeMCPTool{name: name, server: server, description: description, output: output}
}

// Definition はツール定義を返す。
func (f *fakeMCPTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        f.name,
		Description: f.description,
		Parameters:  json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`),
	}
}

// Origin は MCP の由来を返す。
func (f *fakeMCPTool) Origin() tool.Origin {
	original := f.name
	if parts := strings.Split(f.name, "__"); len(parts) >= 3 {
		original = parts[len(parts)-1]
	}
	return tool.Origin{MCP: &tool.MCPOrigin{Server: f.server, Transport: "stdio", Tool: original}}
}

// Execute は呼び出しを記録して固定の本文を返す。
func (f *fakeMCPTool) Execute(
	_ context.Context, args json.RawMessage, exec tool.ExecContext,
) (tool.Outcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fakeMCPCall{Args: append(json.RawMessage(nil), args...), CWD: exec.CWD,
		SessionDir: exec.SessionDir})
	f.mu.Unlock()
	return tool.Outcome{Text: f.output}, nil
}

// Calls は実行記録の複製を返す。
func (f *fakeMCPTool) Calls() []fakeMCPCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMCPCall(nil), f.calls...)
}

// toolNames は定義の名前を並び順のまま返す。
func toolNames(definitions []provider.Tool) []string {
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Function.Name)
	}
	return names
}

// definitionNames はツール定義の名前を並び順のまま返す。
func definitionNames(definitions []tool.Definition) []string {
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	return names
}

// subagentDir はセッションのディレクトリを返す。
func sessionDir(home, id string) string {
	return filepath.Join(home, "sessions", id)
}

// newGate は子の停止を再現するためのチャネルを返す。テスト終了時に必ず開ける。
func newGate(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return gate, release
}

// waitFor は条件が満たされるまで待つ。満たされなければテストを終える。
func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("待機中の条件が満たされませんでした")
}
