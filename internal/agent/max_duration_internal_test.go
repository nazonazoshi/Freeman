package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

type stepResponse struct {
	text           string
	toolCalls      []transcript.ToolCall
	reasoning      string
	reasoningField string
	err            error
	onCall         func()
}

type mockStepChat struct {
	mu    sync.Mutex
	steps []stepResponse
	calls int
}

func (m *mockStepChat) Stream(_ context.Context, _ provider.Request) (<-chan provider.Event, error) {
	m.mu.Lock()
	idx := m.calls
	m.calls++
	var step stepResponse
	if idx < len(m.steps) {
		step = m.steps[idx]
	}
	m.mu.Unlock()

	if step.onCall != nil {
		step.onCall()
	}
	if step.err != nil {
		return nil, step.err
	}
	ch := make(chan provider.Event, 1)
	ch <- provider.Event{
		Kind:           provider.EventDone,
		Text:           step.text,
		ToolCalls:      step.toolCalls,
		Usage:          &provider.Usage{PromptTokens: 10, CompletionTokens: 5},
		Reasoning:      step.reasoning,
		ReasoningField: step.reasoningField,
	}
	close(ch)
	return ch, nil
}

func (m *mockStepChat) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

type internalTestFixture struct {
	cfg     *config.Config
	repos   *repository.Repos
	session *session.Session
	logger  *slog.Logger
	nowTime time.Time
	mu      sync.Mutex
}

func newInternalTestFixture(t *testing.T) *internalTestFixture {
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
	sess, err := manager.Create(t.Context(), session.CreateInput{
		CWD:      t.TempDir(),
		Provider: "opencode-go",
		Model:    "test-model",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return &internalTestFixture{
		cfg:     cfg,
		repos:   repos,
		session: sess,
		logger:  logger,
		nowTime: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
	}
}

func (f *internalTestFixture) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nowTime
}

func (f *internalTestFixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nowTime = f.nowTime.Add(d)
}

func (f *internalTestFixture) newAgent(t *testing.T, chat Streamer, wrapUp bool, getter func() int) *Agent {
	t.Helper()
	a, err := New(Options{
		Session:             f.session,
		Chat:                chat,
		Config:              f.cfg,
		Logger:              f.logger,
		WrapUpOnMaxDuration: wrapUp,
		MaxDurationMin:      getter,
		now:                 f.now,
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	return a
}

func echoToolCall(id string) transcript.ToolCall {
	return transcript.ToolCall{
		ID:   id,
		Type: "function",
		Function: transcript.ToolFunction{
			Name:      "bash",
			Arguments: `{"command":"echo step","description":"step"}`,
		},
	}
}

func TestMaxDurationStopsParentWithoutWrapUp(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.MaxDurationMin = 5

	chat := &mockStepChat{
		steps: []stepResponse{
			{
				toolCalls: []transcript.ToolCall{echoToolCall("c1")},
				onCall:    func() { f.advance(5 * time.Minute) },
			},
			{text: "should not be called"},
		},
	}

	a := f.newAgent(t, chat, false, nil)
	outcome, err := a.RunTurn(t.Context(), transcript.TextContent("時間制限テスト"))
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnStoppedMaxDuration {
		t.Fatalf("Status = %s, want stopped_max_duration (err=%s)", outcome.Status, outcome.Error)
	}
	if !strings.Contains(outcome.Error, "max_duration_m=5") {
		t.Errorf("Error = %q", outcome.Error)
	}
	if chat.callCount() != 1 {
		t.Errorf("モデル呼び出し回数 = %d, want 1", chat.callCount())
	}
	msgs := f.session.Messages()
	last := msgs[len(msgs)-1]
	if !strings.HasPrefix(last.Content.Text(), "[harness] 時間上限（max_duration_m=5）") {
		t.Errorf("末尾メッセージが停止ノートではありません: %q", last.Content.Text())
	}
	stored, err := f.repos.Turns.Get(t.Context(), outcome.TurnID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnStoppedMaxDuration {
		t.Errorf("DB のターン状態 = %s, want stopped_max_duration", stored.Status)
	}
}

func TestMaxDurationSubagentWrapUpOnce(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.MaxDurationMin = 10

	chat := &mockStepChat{
		steps: []stepResponse{
			{
				toolCalls: []transcript.ToolCall{echoToolCall("c1")},
				onCall:    func() { f.advance(10 * time.Minute) },
			},
			{
				text: "調査結果のまとめです。",
				// ツール呼び出しが返っても実行しない。
				toolCalls: []transcript.ToolCall{echoToolCall("ignored")},
			},
			{text: "should not be called"},
		},
	}

	a := f.newAgent(t, chat, true, nil)
	outcome, err := a.RunTurn(t.Context(), transcript.TextContent("調査タスク"))
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnStoppedMaxDuration {
		t.Fatalf("Status = %s, want stopped_max_duration", outcome.Status)
	}
	if outcome.Text != "調査結果のまとめです。" {
		t.Errorf("outcome.Text = %q", outcome.Text)
	}
	if outcome.Calls != 2 {
		t.Errorf("outcome.Calls = %d, want 2", outcome.Calls)
	}
	if chat.callCount() != 2 {
		t.Errorf("モデル呼び出し回数 = %d, want 2", chat.callCount())
	}
	msgs := f.session.Messages()
	toolCount := 0
	sawWrapUpNote := false
	for _, msg := range msgs {
		if msg.Role == transcript.RoleTool {
			toolCount++
		}
		if strings.Contains(msg.Content.Text(), "これ以上ツールは使わず") {
			sawWrapUpNote = true
		}
	}
	if toolCount != 1 {
		t.Errorf("ツール実行回数 = %d, want 1（ラップアップの tool call は無視）", toolCount)
	}
	if !sawWrapUpNote {
		t.Error("ラップアップ指示の [harness] ノートがありません")
	}
	last := msgs[len(msgs)-1]
	if last.Role != transcript.RoleAssistant || last.Content.Text() != "調査結果のまとめです。" {
		t.Errorf("末尾メッセージ = %+v", last)
	}
}

func TestMaxDurationWrapUpErrorAndEmpty(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.MaxDurationMin = 1
		chat := &mockStepChat{
			steps: []stepResponse{
				{
					toolCalls: []transcript.ToolCall{echoToolCall("c1")},
					onCall:    func() { f.advance(time.Minute) },
				},
				{err: errors.New("wrap-up boom")},
			},
		}
		a := f.newAgent(t, chat, true, nil)
		outcome, err := a.RunTurn(t.Context(), transcript.TextContent("task"))
		if err != nil {
			t.Fatalf("RunTurn に失敗しました: %v", err)
		}
		if outcome.Status != repository.TurnStoppedMaxDuration {
			t.Fatalf("Status = %s, want stopped_max_duration", outcome.Status)
		}
		if chat.callCount() != 2 {
			t.Errorf("モデル呼び出し回数 = %d, want 2", chat.callCount())
		}
	})

	t.Run("empty", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.MaxDurationMin = 1
		chat := &mockStepChat{
			steps: []stepResponse{
				{
					toolCalls: []transcript.ToolCall{echoToolCall("c1")},
					onCall:    func() { f.advance(time.Minute) },
				},
				{text: "   \n"},
			},
		}
		a := f.newAgent(t, chat, true, nil)
		outcome, err := a.RunTurn(t.Context(), transcript.TextContent("task"))
		if err != nil {
			t.Fatalf("RunTurn に失敗しました: %v", err)
		}
		if outcome.Status != repository.TurnStoppedMaxDuration {
			t.Fatalf("Status = %s, want stopped_max_duration", outcome.Status)
		}
		if outcome.Text != "" {
			t.Errorf("outcome.Text = %q, want empty", outcome.Text)
		}
		msgs := f.session.Messages()
		if last := msgs[len(msgs)-1]; last.Role == transcript.RoleAssistant && strings.TrimSpace(last.Content.Text()) == "" {
			t.Error("空のラップアップ応答が保存されています")
		}
	})
	t.Run("wrap-up reasoning", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.MaxDurationMin = 1
		chat := &mockStepChat{
			steps: []stepResponse{
				{
					toolCalls: []transcript.ToolCall{echoToolCall("c1")},
					onCall:    func() { f.advance(time.Minute) },
				},
				{
					text:           "最終報告です",
					reasoning:      "まとめ方を考える",
					reasoningField: "reasoning_content",
				},
			},
		}
		a := f.newAgent(t, chat, true, nil)
		outcome, err := a.RunTurn(t.Context(), transcript.TextContent("task"))
		if err != nil {
			t.Fatalf("RunTurn に失敗しました: %v", err)
		}
		if outcome.Status != repository.TurnStoppedMaxDuration {
			t.Fatalf("Status = %s, want stopped_max_duration", outcome.Status)
		}
		// wrapUp の assistant メッセージにも推論内容が provider/model 付きで保存される。
		msgs := f.session.Messages()
		found := false
		for _, message := range msgs {
			if message.Role != transcript.RoleAssistant || message.Content.Text() != "最終報告です" {
				continue
			}
			found = true
			if message.Reasoning == nil {
				t.Fatal("wrapUp の推論内容が保存されていません")
			}
			if message.Reasoning.Text != "まとめ方を考える" || message.Reasoning.Field != "reasoning_content" {
				t.Errorf("wrapUp の推論内容 = %+v", message.Reasoning)
			}
			if message.Reasoning.Provider == "" || message.Reasoning.Model == "" {
				t.Errorf("wrapUp の推論内容に provider/model がありません: %+v", message.Reasoning)
			}
		}
		if !found {
			t.Fatal("wrapUp の assistant メッセージが保存されていません")
		}
	})
}

func TestMaxDurationLiveGetterChanges(t *testing.T) {
	t.Run("extend_and_disable", func(t *testing.T) {
		f := newInternalTestFixture(t)
		limit := 5
		var mu sync.Mutex
		getter := func() int {
			mu.Lock()
			defer mu.Unlock()
			return limit
		}
		setLimit := func(v int) {
			mu.Lock()
			defer mu.Unlock()
			limit = v
		}

		chat := &mockStepChat{
			steps: []stepResponse{
				{
					toolCalls: []transcript.ToolCall{echoToolCall("c1")},
					onCall: func() {
						f.advance(6 * time.Minute)
						setLimit(10) // 延長: 6 < 10 なので続行
					},
				},
				{
					toolCalls: []transcript.ToolCall{echoToolCall("c2")},
					onCall: func() {
						f.advance(20 * time.Minute)
						setLimit(0) // 無制限: 続行
					},
				},
				{text: "完了"},
			},
		}
		a := f.newAgent(t, chat, false, getter)
		outcome, err := a.RunTurn(t.Context(), transcript.TextContent("延長テスト"))
		if err != nil {
			t.Fatalf("RunTurn に失敗しました: %v", err)
		}
		if outcome.Status != repository.TurnReplied || outcome.Text != "完了" {
			t.Fatalf("outcome = %+v", outcome)
		}
	})

	t.Run("shorten", func(t *testing.T) {
		f := newInternalTestFixture(t)
		limit := 0 // 最初は無制限
		var mu sync.Mutex
		getter := func() int {
			mu.Lock()
			defer mu.Unlock()
			return limit
		}
		setLimit := func(v int) {
			mu.Lock()
			defer mu.Unlock()
			limit = v
		}
		chat := &mockStepChat{
			steps: []stepResponse{
				{
					toolCalls: []transcript.ToolCall{echoToolCall("c1")},
					onCall: func() {
						f.advance(3 * time.Minute)
						setLimit(2) // 短縮: 次の境界で即停止
					},
				},
				{text: "should not run"},
			},
		}
		a := f.newAgent(t, chat, false, getter)
		outcome, err := a.RunTurn(t.Context(), transcript.TextContent("短縮テスト"))
		if err != nil {
			t.Fatalf("RunTurn に失敗しました: %v", err)
		}
		if outcome.Status != repository.TurnStoppedMaxDuration {
			t.Fatalf("Status = %s, want stopped_max_duration", outcome.Status)
		}
		if !strings.Contains(outcome.Error, "max_duration_m=2") {
			t.Errorf("Error = %q", outcome.Error)
		}
	})
}

func TestMaxDurationCancelTakesPrecedenceOverWrapUp(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.MaxDurationMin = 1

	ctx, cancel := context.WithCancel(t.Context())
	chat := &mockStepChat{
		steps: []stepResponse{
			{
				toolCalls: []transcript.ToolCall{echoToolCall("c1")},
				onCall: func() {
					f.advance(2 * time.Minute)
					cancel()
				},
			},
			{text: "should not run"},
		},
	}

	a := f.newAgent(t, chat, true, nil)
	outcome, err := a.RunTurn(ctx, transcript.TextContent("cancel test"))
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error (interrupted)", outcome.Status)
	}
	if chat.callCount() != 1 {
		t.Errorf("モデル呼び出し回数 = %d, want 1", chat.callCount())
	}
}

func TestMaxDurationInjectionDoesNotResetElapsedOrWrapUp(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.MaxDurationMin = 5

	a := f.newAgent(t, &mockStepChat{
		steps: []stepResponse{
			{text: "wrap-up summary"},
		},
	}, true, nil)
	turn, err := a.StartTurn(t.Context(), transcript.TextContent("start"))
	if err != nil {
		t.Fatalf("StartTurn に失敗しました: %v", err)
	}
	state := &loopState{
		elapsed: f.now().Add(-5 * time.Minute),
	}
	res1, ok := a.prepareIteration(t.Context(), turn, state)
	if ok {
		t.Fatal("1 回目の上限到達で ok=true が返りました")
	}
	if res1.Status != repository.TurnStoppedMaxDuration || res1.Text != "wrap-up summary" {
		t.Fatalf("res1 = %+v", res1)
	}
	if !state.wrapUpAttempted {
		t.Fatal("wrapUpAttempted が true になっていません")
	}
	// 差し込み継続で同じ state を渡しても wrapUpAttempted はリセットされず再呼び出しされない。
	res2, ok := a.prepareIteration(t.Context(), turn, state)
	if ok {
		t.Fatal("2 回目の上限到達で ok=true が返りました")
	}
	if res2.Status != repository.TurnStoppedMaxDuration {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Text != "" {
		t.Errorf("2 回目で再ラップアップが実行されました: %q", res2.Text)
	}
}
