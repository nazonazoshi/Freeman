package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

type recordingEvents struct {
	mu        sync.Mutex
	snapshots []string
}

func (r *recordingEvents) snapshot(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshots = append(r.snapshots, text)
}

func (r *recordingEvents) Events() Events {
	return Events{
		OnSnapshot: r.snapshot,
	}
}

func (r *recordingEvents) SnapshotList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.snapshots...)
}

func seedToolOutputs(t *testing.T, f *internalTestFixture, turnID string, count, size int) {
	t.Helper()
	for i := range count {
		callID := fmt.Sprintf("seed_%d", i)
		if _, err := f.session.Append(t.Context(), turnID, transcript.Message{
			Role:    transcript.RoleAssistant,
			Content: transcript.TextContent("call"),
			ToolCalls: []transcript.ToolCall{{
				ID:       callID,
				Type:     "function",
				Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"echo x"}`},
			}},
		}); err != nil {
			t.Fatalf("tool call append failed: %v", err)
		}
		if _, err := f.session.Append(t.Context(), turnID, transcript.Message{
			Role:       transcript.RoleTool,
			ToolCallID: callID,
			Content:    transcript.TextContent(strings.Repeat("x", size)),
		}); err != nil {
			t.Fatalf("tool result append failed: %v", err)
		}
	}
}

func countCompactedTools(msgs []transcript.Message) int {
	n := 0
	for _, m := range msgs {
		if m.Role == transcript.RoleTool && session.IsCompacted(m.Content.Text()) {
			n++
		}
	}
	return n
}

func TestEmergencyCompactProgressiveAndAdaptiveCooldown(t *testing.T) {
	f := newInternalTestFixture(t)
	// 128k 窓、KeepRecentTokens=20,000（強圧縮時は max(5000, 4000) = 5,000）。
	f.cfg.ModelOverrides = map[string]config.ModelOverride{
		"test-model": {ContextWindow: 128_000},
	}
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		KeepRecentTokens: 20_000,
		ReserveTokens:    16_000,
	}

	turn, err := f.session.StartTurn(t.Context(), transcript.TextContent("長い作業"))
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	// 各 4,000 tokens 相当（16,000 ASCII chars）を 3 件積む（合計 12,000 tokens）。
	// 通常 keep_recent=20,000 では 0 件省略だが、90% 超えで強圧縮 keep_recent=5,000 が走り 2 件省略される。
	seedToolOutputs(t, f, turn.ID, 3, 16_000)

	a := f.newAgent(t, &mockStepChat{}, false, nil)
	state := &loopState{
		elapsed: f.now(),
		usage: turnUsage{
			lastPrompt:     116_000, // 116,000 / 128,000 = 90.6%
			lastCompletion: 1_000,
			contextWindow:  128_000,
		},
	}
	if res, ok := a.maybeEmergencyCompact(t.Context(), turn.ID, state); !ok {
		t.Fatalf("maybeEmergencyCompact returned ok=false: %+v", res)
	}

	if compacted := countCompactedTools(f.session.Messages()); compacted != 2 {
		t.Fatalf("compacted tools = %d, want 2（強圧縮で古い 2 件が省略されること）", compacted)
	}
	// 残余 128,000 - 117,000 = 11,000 → cooldown = min(20,000, max(5,500, 4,000)) = 5,500。
	wantNextAt := 117_000 + 5_500
	if state.emergencyCompactNextAt != wantNextAt {
		t.Errorf("emergencyCompactNextAt = %d, want %d（固定 20k より短い適応クールダウン）",
			state.emergencyCompactNextAt, wantNextAt)
	}
	if !state.emergencyNotified {
		t.Error("emergencyNotified = false, want true")
	}
}

func TestEmergencyCompactStrongPassWhenFirstReplacesNothing(t *testing.T) {
	f := newInternalTestFixture(t)
	// 文脈長不明、閾値 10,000、keep_recent=20,000。
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		ThresholdTokens:  10_000,
		KeepRecentTokens: 20_000,
	}
	turn, err := f.session.StartTurn(t.Context(), transcript.TextContent("タスク"))
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	// 12,000 tokens 相当（通常 20,000 では 0 件省略、強圧縮 5,000 では 2 件省略）。
	seedToolOutputs(t, f, turn.ID, 3, 16_000)

	a := f.newAgent(t, &mockStepChat{}, false, nil)
	state := &loopState{
		elapsed: f.now(),
		usage:   turnUsage{lastPrompt: 12_000, lastCompletion: 500},
	}
	if res, ok := a.maybeEmergencyCompact(t.Context(), turn.ID, state); !ok {
		t.Fatalf("maybeEmergencyCompact returned ok=false: %+v", res)
	}
	if compacted := countCompactedTools(f.session.Messages()); compacted != 2 {
		t.Fatalf("compacted tools = %d, want 2", compacted)
	}
}

func TestOverflowRecoveryOnceAndResetsUI(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		KeepRecentTokens: 20_000,
	}
	rec := &recordingEvents{}
	chat := &mockStepChat{
		steps: []stepResponse{
			{err: fmt.Errorf("upstream: %w", provider.ErrContextOverflow)},
			{text: "回復して完了しました"},
		},
	}
	a := f.newAgent(t, chat, false, nil)
	a.SetEvents(rec.Events())

	turn, err := a.StartTurn(t.Context(), transcript.TextContent("巨大な処理"))
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	// 3 件 * 4,000 tokens（合計 12,000 tokens）。初回 compact(20k) は 0 件だが、
	// overflow 回復の強圧縮(5k) で 2 件省略されて再試行できる。
	seedToolOutputs(t, f, turn.ID, 3, 16_000)

	outcome, err := a.RunExistingTurn(t.Context(), turn)
	if err != nil {
		t.Fatalf("RunExistingTurn failed: %v", err)
	}
	if outcome.Status != repository.TurnReplied || outcome.Text != "回復して完了しました" {
		t.Fatalf("outcome = %+v", outcome)
	}
	if chat.callCount() != 2 {
		t.Errorf("モデル呼び出し回数 = %d, want 2", chat.callCount())
	}
	if compacted := countCompactedTools(f.session.Messages()); compacted != 2 {
		t.Errorf("compacted tools = %d, want 2", compacted)
	}
	snaps := rec.SnapshotList()
	if len(snaps) != 1 || snaps[0] != "" {
		t.Errorf("snapshots = %v, want [\"\"]", snaps)
	}
}

func TestOverflowRetryCapStopsSafely(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		KeepRecentTokens: 20_000,
	}
	chat := &mockStepChat{
		steps: []stepResponse{
			{err: fmt.Errorf("first: %w", provider.ErrContextOverflow)},
			{err: fmt.Errorf("second: %w", provider.ErrContextOverflow)},
			{text: "should not be called"},
		},
	}
	a := f.newAgent(t, chat, false, nil)
	turn, err := a.StartTurn(t.Context(), transcript.TextContent("巨大"))
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	seedToolOutputs(t, f, turn.ID, 3, 16_000)

	outcome, err := a.RunExistingTurn(t.Context(), turn)
	if err != nil {
		t.Fatalf("RunExistingTurn failed: %v", err)
	}
	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error", outcome.Status)
	}
	if outcome.Error != overflowRetryFailedReason {
		t.Errorf("Error = %q, want %q", outcome.Error, overflowRetryFailedReason)
	}
	if chat.callCount() != 2 {
		t.Errorf("モデル呼び出し回数 = %d, want 2", chat.callCount())
	}
	msgs := f.session.Messages()
	last := msgs[len(msgs)-1].Content.Text()
	if last != harnessText(overflowRetryFailedReason) {
		t.Errorf("末尾ノート = %q, want %q", last, harnessText(overflowRetryFailedReason))
	}
}

func TestOverflowUnrecoverableStopsImmediately(t *testing.T) {
	t.Run("no_compactable_tool_outputs", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.Compaction = config.CompactionConfig{
			Enabled:          true,
			KeepRecentTokens: 20_000,
		}
		chat := &mockStepChat{
			steps: []stepResponse{
				{err: fmt.Errorf("boom: %w", provider.ErrContextOverflow)},
				{text: "should not run"},
			},
		}
		a := f.newAgent(t, chat, false, nil)
		outcome, err := a.RunTurn(t.Context(), transcript.TextContent("tool なし"))
		if err != nil {
			t.Fatalf("RunTurn failed: %v", err)
		}
		if outcome.Status != repository.TurnError {
			t.Fatalf("Status = %s, want error", outcome.Status)
		}
		if outcome.Error != overflowNoToolReason {
			t.Errorf("Error = %q, want %q", outcome.Error, overflowNoToolReason)
		}
		if chat.callCount() != 1 {
			t.Errorf("モデル呼び出し回数 = %d, want 1", chat.callCount())
		}
	})

	t.Run("compaction_disabled", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.Compaction = config.CompactionConfig{
			Enabled:          false,
			KeepRecentTokens: 20_000,
		}
		chat := &mockStepChat{
			steps: []stepResponse{
				{err: fmt.Errorf("boom: %w", provider.ErrContextOverflow)},
				{text: "should not run"},
			},
		}
		a := f.newAgent(t, chat, false, nil)
		turn, err := a.StartTurn(t.Context(), transcript.TextContent("無効時"))
		if err != nil {
			t.Fatalf("StartTurn failed: %v", err)
		}
		seedToolOutputs(t, f, turn.ID, 3, 16_000)

		outcome, err := a.RunExistingTurn(t.Context(), turn)
		if err != nil {
			t.Fatalf("RunExistingTurn failed: %v", err)
		}
		if outcome.Status != repository.TurnError {
			t.Fatalf("Status = %s, want error", outcome.Status)
		}
		if outcome.Error != overflowDisabledReason {
			t.Errorf("Error = %q, want %q", outcome.Error, overflowDisabledReason)
		}
		if chat.callCount() != 1 {
			t.Errorf("モデル呼び出し回数 = %d, want 1", chat.callCount())
		}
	})

	t.Run("keep_recent_zero", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.Compaction = config.CompactionConfig{
			Enabled:          true,
			KeepRecentTokens: 0,
		}
		chat := &mockStepChat{
			steps: []stepResponse{
				{err: fmt.Errorf("boom: %w", provider.ErrContextOverflow)},
				{text: "should not run"},
			},
		}
		a := f.newAgent(t, chat, false, nil)
		turn, err := a.StartTurn(t.Context(), transcript.TextContent("保持0"))
		if err != nil {
			t.Fatalf("StartTurn failed: %v", err)
		}
		seedToolOutputs(t, f, turn.ID, 3, 16_000)

		outcome, err := a.RunExistingTurn(t.Context(), turn)
		if err != nil {
			t.Fatalf("RunExistingTurn failed: %v", err)
		}
		if outcome.Status != repository.TurnError {
			t.Fatalf("Status = %s, want error", outcome.Status)
		}
		if outcome.Error != overflowNoKeepRecentReason {
			t.Errorf("Error = %q, want %q", outcome.Error, overflowNoKeepRecentReason)
		}
		if chat.callCount() != 1 {
			t.Errorf("モデル呼び出し回数 = %d, want 1", chat.callCount())
		}
	})
}

func TestWrapUpOverflowRecovery(t *testing.T) {
	t.Run("recovers_on_retry", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.MaxDurationMin = 5
		f.cfg.Agent.Compaction = config.CompactionConfig{
			Enabled:          true,
			KeepRecentTokens: 20_000,
		}
		chat := &mockStepChat{
			steps: []stepResponse{
				{err: fmt.Errorf("wrap overflow: %w", provider.ErrContextOverflow)},
				{text: "最終まとめです"},
			},
		}
		a := f.newAgent(t, chat, true, nil)
		turn, err := a.StartTurn(t.Context(), transcript.TextContent("task"))
		if err != nil {
			t.Fatalf("StartTurn failed: %v", err)
		}
		seedToolOutputs(t, f, turn.ID, 3, 16_000)
		state := &loopState{elapsed: f.now().Add(-5 * time.Minute)}

		res := a.wrapUp(t.Context(), turn, state, 5, "時間上限です")
		if res.Status != repository.TurnStoppedMaxDuration {
			t.Fatalf("Status = %s, want stopped_max_duration", res.Status)
		}
		if res.Text != "最終まとめです" {
			t.Errorf("Text = %q, want 最終まとめです", res.Text)
		}
		if chat.callCount() != 2 {
			t.Errorf("モデル呼び出し回数 = %d, want 2", chat.callCount())
		}
	})

	t.Run("fails_to_stopped_max_duration", func(t *testing.T) {
		f := newInternalTestFixture(t)
		f.cfg.Agent.MaxDurationMin = 5
		f.cfg.Agent.Compaction = config.CompactionConfig{
			Enabled:          true,
			KeepRecentTokens: 20_000,
		}
		chat := &mockStepChat{
			steps: []stepResponse{
				{err: fmt.Errorf("first: %w", provider.ErrContextOverflow)},
				{err: fmt.Errorf("second: %w", provider.ErrContextOverflow)},
			},
		}
		a := f.newAgent(t, chat, true, nil)
		turn, err := a.StartTurn(t.Context(), transcript.TextContent("task"))
		if err != nil {
			t.Fatalf("StartTurn failed: %v", err)
		}
		seedToolOutputs(t, f, turn.ID, 3, 16_000)
		state := &loopState{elapsed: f.now().Add(-5 * time.Minute)}

		res := a.wrapUp(t.Context(), turn, state, 5, "時間上限です")
		if res.Status != repository.TurnStoppedMaxDuration {
			t.Fatalf("Status = %s, want stopped_max_duration", res.Status)
		}
		if res.Error != "時間上限です" {
			t.Errorf("Error = %q, want 時間上限です", res.Error)
		}
		if chat.callCount() != 2 {
			t.Errorf("モデル呼び出し回数 = %d, want 2", chat.callCount())
		}
	})
}

func TestOverflowCancelTakesPrecedence(t *testing.T) {
	f := newInternalTestFixture(t)
	f.cfg.Agent.Compaction = config.CompactionConfig{
		Enabled:          true,
		KeepRecentTokens: 20_000,
	}
	ctx, cancel := context.WithCancel(t.Context())
	chat := &mockStepChat{
		steps: []stepResponse{
			{
				err:    fmt.Errorf("overflow: %w", provider.ErrContextOverflow),
				onCall: func() { cancel() },
			},
			{text: "should not run"},
		},
	}
	a := f.newAgent(t, chat, false, nil)
	turn, err := a.StartTurn(t.Context(), transcript.TextContent("cancel"))
	if err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}
	seedToolOutputs(t, f, turn.ID, 3, 16_000)

	outcome, err := a.RunExistingTurn(ctx, turn)
	if err != nil {
		t.Fatalf("RunExistingTurn failed: %v", err)
	}
	if outcome.Status != repository.TurnError {
		t.Fatalf("Status = %s, want error", outcome.Status)
	}
	if outcome.Error != interruptedReason {
		t.Errorf("Error = %q, want %q", outcome.Error, interruptedReason)
	}
	if chat.callCount() != 1 {
		t.Errorf("モデル呼び出し回数 = %d, want 1", chat.callCount())
	}
}
