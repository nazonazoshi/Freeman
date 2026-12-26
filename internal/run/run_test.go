package run_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"freeman/internal/agent"
	"freeman/internal/run"
	"freeman/internal/testutil"
)

// nextEvent は次のイベントを期限付きで読む。
func nextEvent(t *testing.T, sub *run.Subscription) run.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	event, ok := sub.Next(ctx)
	if !ok {
		t.Fatal("イベントが途切れました")
	}
	return event
}

// waitFor はイベントを done / error まで読み、途中の delta を集める。
func waitFor(t *testing.T, sub *run.Subscription, name string) run.Event {
	t.Helper()
	for {
		event := nextEvent(t, sub)
		if event.Name == name {
			return event
		}
	}
}

// newManager はテスト用の Manager を作る。
func newManager(t *testing.T, opts run.Options) *run.Manager {
	t.Helper()
	if opts.Base == nil {
		opts.Base = t.Context()
	}
	manager := run.New(opts)
	t.Cleanup(func() {
		// 終端確定待ちは Cleanup の中で行うため、t.Context() ではなく
		// context.Background() を期限付きで使う（t.Context は Cleanup より先に
		// キャンセルされ、待たずに戻ってしまう）。
		manager.CancelAll()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = manager.Wait(ctx)
	})
	return manager
}

// startText は指定の本文を delta で配信する StartInput を作る。
func startInput(turnID, sessionID string, exec func(context.Context, *run.Emitter) run.Outcome) run.StartInput {
	return run.StartInput{
		TurnID:    turnID,
		SessionID: sessionID,
		Meta:      run.Meta{TurnID: turnID, Model: "model-a", Provider: "profile-a"},
		Turn:      run.TurnState{ID: turnID, Seq: 1, Status: run.StatusRunning},
		Exec:      exec,
	}
}

// TestSubscribeReplaysMetaSnapshotAndStreamsEvents は購読の replay とイベント内容を固定する。
func TestSubscribeReplaysMetaSnapshotAndStreamsEvents(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		<-gate
		emitter.Delta("hello ")
		emitter.Delta("world")
		emitter.Tool(run.ToolState{State: "started", Name: "bash", Message: "ls"})
		emitter.Tool(run.ToolState{State: "completed", Name: "bash", Message: "ls"})
		emitter.Status(run.Status{Turn: 1, ContextLabel: "1.0k"})
		return run.Outcome{Status: "replied", Summary: "world", Usage: run.Usage{PromptTokens: 10, CompletionTokens: 2, CostKnown: true}}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	close(gate)

	metas := 0
	deltas := []string{}
	tools := []run.ToolState{}
	for {
		event := nextEvent(t, sub)
		switch event.Name {
		case run.EventMeta:
			metas++
		case run.EventSnapshot:
			snapshot := event.Payload.(run.Snapshot)
			if snapshot.Turn.ID != "turn-1" {
				t.Fatalf("snapshot のターン = %+v", snapshot.Turn)
			}
		case run.EventDelta:
			deltas = append(deltas, event.Payload.(run.Delta).Text)
		case run.EventTool:
			tools = append(tools, event.Payload.(run.ToolState))
		case run.EventStatus:
			status := event.Payload.(run.Status)
			if status.ContextLabel != "1.0k" {
				t.Fatalf("status のラベルが不正です: %+v", status)
			}
		case run.EventUsage:
			usage := event.Payload.(run.Usage)
			if usage.PromptTokens != 10 || usage.CompletionTokens != 2 || !usage.CostKnown {
				t.Fatalf("usage が不正です: %+v", usage)
			}
		case run.EventDone:
			done := event.Payload.(run.Done)
			if done.Status != "replied" || done.Summary != "world" {
				t.Fatalf("done が不正です: %+v", done)
			}
			if metas != 1 {
				t.Fatalf("meta の受信回数 = %d, want 1", metas)
			}
			if strings.Join(deltas, "") != "hello world" {
				t.Fatalf("delta の連結 = %q", strings.Join(deltas, ""))
			}
			if len(tools) != 2 || tools[0].State != "started" || tools[1].State != "completed" {
				t.Fatalf("tool イベント = %+v", tools)
			}
			return
		}
	}
}

// TestDisconnectKeepsGenerationAndReconnectSnapshots は SSE 切断が購読解除だけで、
// 再接続が snapshot で本文を復元することを固定する（A13）。
//
// 「切断しても生成が続く」ことは、固定の待ちではなく生成 goroutine の停止点までの
// 進行（synctest.Wait）で確かめる。
func TestDisconnectKeepsGenerationAndReconnectSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testDisconnectKeepsGeneration(t)
	})
}

// testDisconnectKeepsGeneration は synctest の bubble 内で実行する本体。
func testDisconnectKeepsGeneration(t *testing.T) {
	t.Helper()
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	finish := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("first ")
		// ツール実行中の切断でも、再接続の snapshot に状態が残ることを見る（A13）。
		emitter.Tool(run.ToolState{State: "started", Name: "bash", Message: "echo hi"})
		<-gate
		if err := ctx.Err(); err != nil {
			return run.Outcome{Status: run.StatusError, Error: err.Error()}
		}
		emitter.Delta("second")
		<-finish
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	var finishOnce sync.Once
	stop := func() { finishOnce.Do(func() { close(finish) }) }
	defer stop()

	first, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	for {
		event := nextEvent(t, first)
		if event.Name == run.EventSnapshot {
			break
		}
	}
	first.Cancel()
	if manager.SubscriberCount("turn-1") != 0 {
		t.Fatal("購読解除されていません")
	}
	close(gate)
	// 解放後の生成は「second を配信して finish で止まる」ところまで進む。
	synctest.Wait()
	if !manager.Has("turn-1") {
		t.Fatal("購読解除で生成が止まりました")
	}

	second, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("再購読できませんでした")
	}
	defer second.Cancel()
	var snapshot run.Snapshot
	for {
		event := nextEvent(t, second)
		if event.Name == run.EventSnapshot {
			snapshot = event.Payload.(run.Snapshot)
			break
		}
	}
	// 既に確定済みの "first " は snapshot に入れない（ツール実行が反復境界）。
	// 現在反復の本文だけを置くため、再接続画面のライブバブルに過去本文が重ならない。
	if snapshot.Text != "second" {
		t.Fatalf("再購読の snapshot = %q, want \"second\"", snapshot.Text)
	}
	if snapshot.Tool == nil || snapshot.Tool.State != "started" || snapshot.Tool.Name != "bash" {
		t.Fatalf("再購読の snapshot にツール状態がありません: %+v", snapshot.Tool)
	}
	stop()
	if event := waitFor(t, second, run.EventDone); event.Name != run.EventDone {
		t.Fatalf("終端イベント = %q", event.Name)
	}
}

// TestSubscriptionOverflowRecoversWithSnapshot は購読バッファ溢れが snapshot で回復することを固定する。
//
// 消費者が追い付くとキューが溢れないため、購読後は生成完了までイベントを読まずに溢れを確定させ、
// その後に drain して snapshot 回復を検証する。
func TestSubscriptionOverflowRecoversWithSnapshot(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	gate := make(chan struct{})
	const deltas = 400
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		<-gate
		for range deltas {
			emitter.Delta("x")
		}
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	close(gate)

	// バースト中は消費しない。生成完了（終端確定）を待ってから読むことで、
	// 消費速度に依存せずにバッファ溢れを起こす。
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.WaitTurn(ctx, "turn-1"); err != nil {
		t.Fatalf("生成の完了待ちが失敗しました: %v", err)
	}

	var text strings.Builder
	sawSnapshot := false
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			t.Fatal("終端イベントが届きませんでした")
		}
		switch event.Name {
		case run.EventSnapshot:
			sawSnapshot = true
			text.Reset()
			text.WriteString(event.Payload.(run.Snapshot).Text)
		case run.EventDelta:
			text.WriteString(event.Payload.(run.Delta).Text)
		case run.EventDone:
			if !sawSnapshot {
				t.Fatal("溢れても snapshot が届いていません")
			}
			if text.Len() != deltas {
				t.Fatalf("復元した本文の長さ = %d, want %d", text.Len(), deltas)
			}
			return
		}
	}
}

// TestStartRejectsConcurrentSessionAndLimit は 409 と 429 の条件を固定する。
func TestStartRejectsConcurrentSessionAndLimit(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	release := make(chan struct{})
	blocking := func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		<-release
		return run.Outcome{Status: "replied"}
	}
	if err := manager.Start(startInput("turn-1", "session-1", blocking)); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	if err := manager.Start(startInput("turn-2", "session-1", blocking)); !errors.Is(err, run.ErrSessionBusy) {
		t.Fatalf("同一セッションの開始 = %v, want ErrSessionBusy", err)
	}
	if err := manager.Start(startInput("turn-3", "session-2", blocking)); !errors.Is(err, run.ErrRunLimit) {
		t.Fatalf("上限超過の開始 = %v, want ErrRunLimit", err)
	}
	close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait が失敗しました: %v", err)
	}
	// 終端後は同じセッションでも開始できる。
	if err := manager.Start(startInput("turn-4", "session-1", func(context.Context, *run.Emitter) run.Outcome {
		return run.Outcome{Status: "replied"}
	})); err != nil {
		t.Fatalf("終端後の開始が失敗しました: %v", err)
	}
}

// TestStopCancelsExecAndSendsError は Stop が生成を中断して終端を返すことを固定する。
func TestStopCancelsExecAndSendsError(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	cancelled := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("partial")
		<-ctx.Done()
		close(cancelled)
		return run.Outcome{Status: run.StatusError, Error: "利用者が停止しました"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, _ := manager.Subscribe("turn-1")
	defer sub.Cancel()
	if !manager.Stop("turn-1") {
		t.Fatal("Stop が対象を見つけられませんでした")
	}
	event := waitFor(t, sub, run.EventError)
	failed := event.Payload.(run.Failed)
	if failed.Message != "利用者が停止しました" {
		t.Fatalf("error の文言 = %q", failed.Message)
	}
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("Exec の context がキャンセルされていません")
	}
	if manager.Stop("turn-1") {
		t.Fatal("終端したターンを停止できてしまいました")
	}
}

// TestStoppedStatusCarriesReason は時間上限・コスト上限で止めた理由が
// 終端の error イベントに載ることを固定する（A11 の UI 表示経路）。
func TestStoppedStatusCarriesReason(t *testing.T) {
	tests := []struct {
		status  string
		message string
	}{
		{status: "stopped_max_duration", message: "max_duration_m=2 に達したため停止しました"},
		{status: "stopped_max_cost", message: "max_cost_usd=1.00 に達したため停止しました"},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			manager := newManager(t, run.Options{MaxConcurrent: 1})
			start := startInput("turn-1", "session-1", func(context.Context, *run.Emitter) run.Outcome {
				return run.Outcome{Status: tt.status, Error: tt.message}
			})
			if err := manager.Start(start); err != nil {
				t.Fatalf("Start が失敗しました: %v", err)
			}
			sub, ok := manager.Subscribe("turn-1")
			if !ok {
				t.Fatal("購読できませんでした")
			}
			defer sub.Cancel()
			event := waitFor(t, sub, run.EventError)
			failed, ok := event.Payload.(run.Failed)
			if !ok {
				t.Fatalf("error のペイロード = %T", event.Payload)
			}
			if failed.Status != tt.status || failed.Message != tt.message {
				t.Fatalf("error の内容 = %+v", failed)
			}
		})
	}
}

// partialRecorder は部分保存の呼び出しを記録する。
type partialRecorder struct {
	mu    sync.Mutex
	saved []string
}

func (r *partialRecorder) save(_ context.Context, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saved = append(r.saved, text)
	return nil
}

func (r *partialRecorder) texts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.saved...)
}

// TestPartialSaveByBytes は 2KB 相当のバイト閾値で部分保存することを固定する（R-SES-4）。
func TestPartialSaveByBytes(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1, PartialBytes: 4, PartialInterval: time.Hour})
	recorder := &partialRecorder{}
	input := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("ab")
		emitter.Delta("cd")
		emitter.Delta("ef")
		return run.Outcome{Status: "replied"}
	})
	input.SavePartial = recorder.save
	if err := manager.Start(input); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait が失敗しました: %v", err)
	}
	saved := recorder.texts()
	if len(saved) != 1 || saved[0] != "abcd" {
		t.Fatalf("部分保存 = %v, want [abcd]", saved)
	}
}

// TestSnapshotResetsPartialSave は Snapshot が旧本文の部分保存を新しい本文で
// 上書きし、比較基準をリセットすることを確認する（R-PRV-15）。
func TestSnapshotResetsPartialSave(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1, PartialBytes: 4, PartialInterval: time.Hour})
	recorder := &partialRecorder{}
	input := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("旧本文です")
		emitter.Snapshot("")
		return run.Outcome{Status: "replied"}
	})
	input.SavePartial = recorder.save
	if err := manager.Start(input); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait が失敗しました: %v", err)
	}
	saved := recorder.texts()
	if len(saved) != 2 || saved[0] != "旧本文です" || saved[1] != "" {
		t.Fatalf("部分保存 = %v, want [旧本文です, 空]", saved)
	}
}

// TestSnapshotBeforeSaveDoesNotWritePartial は保存前の空 Snapshot が
// 不要な部分保存行を作らないことを確認する（R-PRV-15）。
func TestSnapshotBeforeSaveDoesNotWritePartial(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1, PartialBytes: 4, PartialInterval: time.Hour})
	recorder := &partialRecorder{}
	input := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Snapshot("")
		return run.Outcome{Status: "replied"}
	})
	input.SavePartial = recorder.save
	if err := manager.Start(input); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait が失敗しました: %v", err)
	}
	if saved := recorder.texts(); len(saved) != 0 {
		t.Fatalf("部分保存 = %v, want なし", saved)
	}
}

// TestPartialSaveByInterval は時間間隔で部分保存することを固定する（R-SES-4）。
//
// 生成側の 60ms は仮想時間なので、実時間を待たずに Interval の超過を再現できる。
func TestPartialSaveByInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newManager(t, run.Options{
			MaxConcurrent: 1, PartialBytes: 1 << 20, PartialInterval: 30 * time.Millisecond,
		})
		recorder := &partialRecorder{}
		input := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
			emitter.Delta("あ")
			synctest.Sleep(60 * time.Millisecond)
			emitter.Delta("い")
			return run.Outcome{Status: "replied"}
		})
		input.SavePartial = recorder.save
		if err := manager.Start(input); err != nil {
			t.Fatalf("Start が失敗しました: %v", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := manager.Wait(ctx); err != nil {
			t.Fatalf("Wait が失敗しました: %v", err)
		}
		saved := recorder.texts()
		if len(saved) == 0 || saved[len(saved)-1] != "あい" {
			t.Fatalf("部分保存 = %v, want 最後が あい", saved)
		}
	})
}

// TestHeartbeatKeepsConnectionAlive は無音時に comment を送ることを固定する（§4.13.3）。
//
// heartbeat の間隔は仮想時間で進めるため、実時間を待たずに決定的に検証できる。
func TestHeartbeatKeepsConnectionAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newManager(t, run.Options{MaxConcurrent: 1, Heartbeat: 20 * time.Millisecond})
		release := make(chan struct{})
		// 失敗時も生成を止めて bubble を抜けられるように、必ず解放する。
		defer close(release)
		start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
			<-release
			return run.Outcome{Status: "replied"}
		})
		if err := manager.Start(start); err != nil {
			t.Fatalf("Start が失敗しました: %v", err)
		}
		sub, _ := manager.Subscribe("turn-1")
		defer sub.Cancel()
		nextEvent(t, sub) // meta
		nextEvent(t, sub) // snapshot
		// 無音のまま次のイベントを待つと、間隔の経過で heartbeat が届く。
		if event := nextEvent(t, sub); event.Comment != "heartbeat" {
			t.Fatalf("heartbeat 以外のイベント = %+v", event)
		}
	})
}

// TestFinalizeCancelsAndWaits はシャットダウン時の終端確定待ちを固定する（R-CLI-4）。
func TestFinalizeCancelsAndWaits(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	finished := make(chan struct{})
	input := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		<-ctx.Done()
		close(finished)
		return run.Outcome{Status: run.StatusError, Error: "中断"}
	})
	input.Turn.Seq = 1
	if err := manager.Start(input); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.Finalize(ctx); err != nil {
		t.Fatalf("Finalize が失敗しました: %v", err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("Finalize が Exec の終了を待っていません")
	}
}

// TestCancelAllCancelsEveryExecAndIsIdempotent は全 Run への中断伝播と二重中断の
// 判定を固定する。run 構造体から context を外しても、Exec へ渡す context の
// キャンセルと終端確定待ちが変わらないことの回帰テスト。
func TestCancelAllCancelsEveryExecAndIsIdempotent(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	canceled := make(chan string, 2)
	targets := [][2]string{{"turn-1", "session-1"}, {"turn-2", "session-2"}}
	for _, target := range targets {
		turnID, sessionID := target[0], target[1]
		input := startInput(turnID, sessionID, func(ctx context.Context, emitter *run.Emitter) run.Outcome {
			<-ctx.Done()
			canceled <- turnID
			return run.Outcome{Status: run.StatusError, Error: "中断"}
		})
		if err := manager.Start(input); err != nil {
			t.Fatalf("Start が失敗しました: %v", err)
		}
	}
	if count := manager.CancelAll(); count != len(targets) {
		t.Fatalf("CancelAll = %d, want %d", count, len(targets))
	}
	if count := manager.CancelAll(); count != 0 {
		t.Fatalf("中断済みの CancelAll = %d, want 0", count)
	}
	for range targets {
		select {
		case <-canceled:
		case <-time.After(3 * time.Second):
			t.Fatal("Exec の context がキャンセルされていません")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait が失敗しました: %v", err)
	}
}

// goroutineDump は全 goroutine のスタックダンプを返す。
func goroutineDump() string {
	buf := make([]byte, 1<<20)
	return string(buf[:runtime.Stack(buf, true)])
}

// TestSubscribeAtStartReceivesMetaOnce は Run 開始の境界で購読しても meta が
// 二重配信されないことを固定する。
//
// meta の配信と「配信済み」の記録は同じ r.mu の臨界区間にあるため、開始直後に
// 購読しても replay と broadcast の両方では届かない。開始と購読を競わせる回帰テスト。
func TestSubscribeAtStartReceivesMetaOnce(t *testing.T) {
	const attempts = 10
	for range attempts {
		manager := newManager(t, run.Options{MaxConcurrent: 1})
		gate := make(chan struct{})
		input := startInput("turn-1", "session-1", func(context.Context, *run.Emitter) run.Outcome {
			<-gate
			return run.Outcome{Status: "replied"}
		})
		started := make(chan struct{})
		var mu sync.Mutex
		subs := []*run.Subscription{}
		collectedCount := func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(subs)
		}
		var workers sync.WaitGroup
		const workerCount = 4
		for range workerCount {
			workers.Go(func() {
				<-started
				for manager.Has("turn-1") {
					sub, ok := manager.Subscribe("turn-1")
					if !ok {
						return
					}
					mu.Lock()
					subs = append(subs, sub)
					mu.Unlock()
				}
			})
		}
		if err := manager.Start(input); err != nil {
			t.Fatalf("Start が失敗しました: %v", err)
		}
		close(started)

		// 購読と生成が重なっていることを確かめてから生成を進める。重ならなかった場合は
		// 下の購読数の検査で落ちる。
		testutil.EventuallyWithin(3*time.Second, func() bool {
			return collectedCount() >= workerCount
		})
		close(gate)

		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		if err := manager.WaitTurn(ctx, "turn-1"); err != nil {
			cancel()
			t.Fatalf("生成の完了待ちが失敗しました: %v", err)
		}
		workers.Wait()
		cancel()

		mu.Lock()
		collected := append([]*run.Subscription(nil), subs...)
		mu.Unlock()
		if len(collected) < workerCount {
			t.Fatalf("購読数 = %d, want %d 以上", len(collected), workerCount)
		}
		for _, sub := range collected {
			metas, done := 0, false
			for {
				event, ok := sub.Next(ctx)
				if !ok {
					break
				}
				switch event.Name {
				case run.EventMeta:
					metas++
				case run.EventDone, run.EventError:
					done = true
				}
			}
			if !done {
				t.Fatal("終端イベントが届きませんでした")
			}
			if metas != 1 {
				t.Fatalf("meta の受信回数 = %d, want 1", metas)
			}
		}
	}
}

// TestWaitTimeoutLeavesNoWaitingGoroutine は Wait のタイムアウト後に待機 goroutine が
// 残らないことを固定する。
func TestWaitTimeoutLeavesNoWaitingGoroutine(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	release := make(chan struct{})
	input := startInput("turn-1", "session-1", func(context.Context, *run.Emitter) run.Outcome {
		<-release
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(input); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := manager.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait = %v, want context.DeadlineExceeded", err)
	}
	if dump := goroutineDump(); strings.Contains(dump, "internal/run.(*Manager).Wait") {
		t.Fatalf("タイムアウト後に Wait の待機 goroutine が残っています:\n%s", dump)
	}
	if !manager.Has("turn-1") {
		t.Fatal("タイムアウトで Run が終了してしまいました")
	}

	// タイムアウト後も、対象 Run の終了まで改めて待てる。
	close(release)
	waitCtx, waitCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer waitCancel()
	if err := manager.Wait(waitCtx); err != nil {
		t.Fatalf("終了後の Wait が失敗しました: %v", err)
	}
	if manager.Has("turn-1") {
		t.Fatal("終了した Run が登録に残っています")
	}
}

// TestTerminalUsageSkippedWhenNothingWasBilled は、モデルを呼ぶ前に失敗したターンで
// ゼロの終端 usage を配信しないことを固定する。配信するとフッターの既知コストが $? に
// 置き換わってしまう（前ターンの表示を壊さない）。
func TestTerminalUsageSkippedWhenNothingWasBilled(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, _ *run.Emitter) run.Outcome {
		select {
		case <-gate:
		case <-ctx.Done():
			return run.Outcome{Status: run.StatusError, Error: "interrupted"}
		}
		return run.Outcome{Status: run.StatusError, Error: "設定の読み込みに失敗しました"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		close(gate)
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	close(gate)

	for {
		event := nextEvent(t, sub)
		switch event.Name {
		case run.EventUsage:
			t.Fatalf("利用ゼロの終端 usage を配信しています: %+v", event.Payload)
		case run.EventDone:
			t.Fatalf("失敗したターンで done を配信しています: %+v", event.Payload)
		case run.EventError:
			failed := event.Payload.(run.Failed)
			if failed.Status != run.StatusError {
				t.Fatalf("error の status = %q", failed.Status)
			}
			return
		}
	}
}

// TestTerminalUsageKeptWhenOnlyCostIsUnknown は、トークン数がある終端 usage は
// コスト不明でも配信することを固定する（R-CST-3 の $? 表示）。
func TestTerminalUsageKeptWhenOnlyCostIsUnknown(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, _ *run.Emitter) run.Outcome {
		select {
		case <-gate:
		case <-ctx.Done():
			return run.Outcome{Status: "error", Error: "interrupted"}
		}
		return run.Outcome{
			Status:  "replied",
			Summary: "こんにちは",
			Usage:   run.Usage{PromptTokens: 12, CompletionTokens: 3},
		}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	close(gate)

	usage := waitFor(t, sub, run.EventUsage).Payload.(run.Usage)
	if usage.PromptTokens != 12 || usage.CompletionTokens != 3 || usage.CostKnown {
		t.Fatalf("usage = %+v", usage)
	}
	done := waitFor(t, sub, run.EventDone).Payload.(run.Done)
	if done.Usage.PromptTokens != 12 {
		t.Fatalf("done の usage = %+v", done.Usage)
	}
}

// benchEvent はベンチマークで読んだイベントの退避先（最適化による削除を防ぐ）。
var benchEvent run.Event

// BenchmarkSubscriptionNext は購読の 1 イベント消費（Next）のコストを測る。
//
// 生成側は要求ごとに 1 イベントを配信し、ベンチマーク側は消費だけを行う。キューは
// 溢れないため、snapshot への置き換えは起きない。
func BenchmarkSubscriptionNext(b *testing.B) {
	// Base と後始末の context は、テスト終了前のキャンセルを避けるため
	// b.Context() ではなく context.Background() を使う（F5-3 の残置と同じ理由）。
	manager := run.New(run.Options{Base: context.Background(), MaxConcurrent: 1})
	request := make(chan struct{})
	input := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		for {
			select {
			case <-ctx.Done():
				return run.Outcome{Status: "replied"}
			case <-request:
				emitter.Delta("x")
			}
		}
	})
	if err := manager.Start(input); err != nil {
		b.Fatalf("Start が失敗しました: %v", err)
	}
	b.Cleanup(func() {
		manager.CancelAll()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = manager.Wait(ctx)
	})
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		b.Fatal("購読できませんでした")
	}
	b.Cleanup(sub.Cancel)

	for b.Loop() {
		request <- struct{}{}
		event, ok := sub.Next(b.Context())
		if !ok {
			b.Fatal("購読が閉じました")
		}
		benchEvent = event
	}
}

// TestPhaseEventAndSnapshotReconnect は、phase イベントの配信と、再接続時に snapshot から
// 現在の段階を復元できることを固定する（入力欄下の実行中表示）。
func TestPhaseEventAndSnapshotReconnect(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Phase(run.PhaseModel)
		<-gate
		emitter.Phase(run.PhaseTool)
		<-gate
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()

	// phase（model）を受け取る。
	sawModel := false
	for {
		event := nextEvent(t, sub)
		if event.Name == run.EventPhase && event.Payload.(run.Phase).Phase == run.PhaseModel {
			sawModel = true
			break
		}
		if event.Name == run.EventDone {
			t.Fatal("phase を受ける前に終端しました")
		}
	}
	if !sawModel {
		t.Fatal("phase=model を受けていません")
	}
	close(gate)

	// 再接続しても snapshot.phase から段階を復元できる。
	second, ok := manager.Subscribe("turn-1")
	if !ok {
		// 既に終端していたらこの検証は成立しないため失敗させる。
		t.Fatal("再購読できませんでした")
	}
	defer second.Cancel()
	phase := ""
	for {
		event := nextEvent(t, second)
		if event.Name == run.EventSnapshot {
			phase = event.Payload.(run.Snapshot).Phase
			break
		}
	}
	if phase != run.PhaseTool && phase != run.PhaseModel {
		t.Fatalf("snapshot.phase = %q, want model または tool", phase)
	}
}

// TestSnapshotTextContainsOnlyCurrentIteration は、ツール実行を挟んだ後に再接続しても
// snapshot.Text へ過去反復の本文が入らないことを固定する（R-WEB-8）。
// 再接続画面は確定済み部分を描画済みで、その末尾に snapshot を流し込むため、
// ターン全体の累積テキストが入ると過去本文が重なって表示が壊れる。
func TestSnapshotTextContainsOnlyCurrentIteration(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("第一の本文")
		emitter.Tool(run.ToolState{State: "started", Name: "bash", Message: "echo hi"})
		emitter.Tool(run.ToolState{State: "completed", Name: "bash", Message: "echo hi"})
		emitter.Delta("第二の本文")
		<-gate
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	// 生成側が第二の本文まで進むのを購読で確実に待つ。
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	sawSecond := false
	for {
		event := nextEvent(t, sub)
		if event.Name == run.EventDelta && event.Payload.(run.Delta).Text == "第二の本文" {
			sawSecond = true
			break
		}
		if event.Name == run.EventDone {
			t.Fatal("第二の本文の前に終端しました")
		}
	}
	if !sawSecond {
		t.Fatal("第二の本文を受けていません")
	}

	// 再接続しても、snapshot.Text は現在反復の本文だけ。
	second, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("再購読できませんでした")
	}
	defer second.Cancel()
	var snapshot run.Snapshot
	for {
		event := nextEvent(t, second)
		if event.Name == run.EventSnapshot {
			snapshot = event.Payload.(run.Snapshot)
			break
		}
	}
	if snapshot.Text != "第二の本文" {
		t.Fatalf("snapshot.Text = %q, want \"第二の本文\"（過去反復が混ざっています）", snapshot.Text)
	}
	close(gate)
}

// nextActiveEvent は横断購読の次のイベントを期限付きで読む。
func nextActiveEvent(t *testing.T, sub *run.ActiveSubscription) run.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	event, ok := sub.Next(ctx)
	if !ok {
		t.Fatal("横断イベントが途切れました")
	}
	return event
}

// waitActiveEvent は指定名の横断イベントまで読む。heartbeat は読み飛ばし、
// それ以外が先行したら失敗する（順序保証の検証用）。
func waitActiveEvent(t *testing.T, sub *run.ActiveSubscription, want string) run.Event {
	t.Helper()
	for {
		event := nextActiveEvent(t, sub)
		if event.Name == run.ActiveHeartbeatEvent {
			continue
		}
		if event.Name != want {
			t.Fatalf("%q の前に %q が先行しました", want, event.Name)
		}
		return event
	}
}

// applyActiveEvent は横断イベントを状態（sessionID → turnID）へ適用する。
// snapshot で状態を丸ごと置き換え、started は未登録セッションのみ、
// finished は一致するターンのみ許可するため、取りこぼしと二重配信を検出できる。
// 満杯置換（snapshot の後に同一イベントが冗長に付く）がある購読者には使わない。
func applyActiveEvent(t *testing.T, state map[string]string, event run.Event) {
	t.Helper()
	switch event.Name {
	case run.ActiveSnapshotEvent:
		snapshot := event.Payload.(run.ActiveSnapshot)
		next := map[string]string{}
		var prev time.Time
		for i, turn := range snapshot.Sessions {
			if turn.SessionID == "" || turn.TurnID == "" {
				t.Fatalf("snapshot の不正なターン: %+v", turn)
			}
			if _, dup := next[turn.SessionID]; dup {
				t.Fatalf("snapshot にセッションが重複しています: %+v", snapshot.Sessions)
			}
			if i > 0 && turn.StartedAt.Before(prev) {
				t.Fatalf("snapshot の並び順が started_at 順ではありません: %+v", snapshot.Sessions)
			}
			prev = turn.StartedAt
			next[turn.SessionID] = turn.TurnID
		}
		clear(state)
		maps.Copy(state, next)
	case run.ActiveStartedEvent:
		started := event.Payload.(run.ActiveStarted)
		if current, ok := state[started.SessionID]; ok {
			t.Fatalf("started の二重配信（取りこぼし/重複）: %+v（現在の状態は turn=%s）", started, current)
		}
		state[started.SessionID] = started.TurnID
	case run.ActiveFinishedEvent:
		finished := event.Payload.(run.ActiveFinished)
		current, ok := state[finished.SessionID]
		if !ok || current != finished.TurnID {
			t.Fatalf("finished に対応する started/snapshot がありません（二重配信または取りこぼし）: %+v（現在の状態は turn=%q, ok=%v）", finished, current, ok)
		}
		delete(state, finished.SessionID)
	case run.ActiveHeartbeatEvent:
		// heartbeat は状態を変えない。
	default:
		t.Fatalf("不明な横断イベント %q", event.Name)
	}
}

// assertActiveStateEqualsTurns は適用後の状態が真の ActiveTurns と一致することを確かめる。
func assertActiveStateEqualsTurns(t *testing.T, state map[string]string, turns []run.ActiveTurn) {
	t.Helper()
	if len(state) != len(turns) {
		t.Fatalf("購読状態 = %+v, ActiveTurns = %+v（件数の不一致）", state, turns)
	}
	for _, turn := range turns {
		if state[turn.SessionID] != turn.TurnID {
			t.Fatalf("購読状態 = %+v, ActiveTurns = %+v（%s の turn 不一致）", state, turns, turn.SessionID)
		}
	}
}

// drainActiveEvents は期限まで購読キューを読み、すべて状態へ適用する。
// キュー済みイベントは即座に読めるため、期限切れは「もう来ない」ことの確認に使う。
func drainActiveEvents(t *testing.T, sub *run.ActiveSubscription, state map[string]string, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return
		}
		applyActiveEvent(t, state, event)
	}
}

// blockedExec はゲートが閉じるまで待ち、ctx 終了でも戻る Exec。
func blockedExec(gate chan struct{}) func(context.Context, *run.Emitter) run.Outcome {
	return func(ctx context.Context, _ *run.Emitter) run.Outcome {
		select {
		case <-gate:
			return run.Outcome{Status: "replied"}
		case <-ctx.Done():
			return run.Outcome{Status: run.StatusError, Error: "中断"}
		}
	}
}

// TestActiveSubscriptionSnapshotOrderAndStartedFinished は snapshot 並び順、
// started/finished の順序と turn_id、JSON タグ、StartedAt 補完を固定する。
func TestActiveSubscriptionSnapshotOrderAndStartedFinished(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 4})
	base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	gate := make(chan struct{})
	startAt := func(turnID, sessionID string, startedAt time.Time) {
		t.Helper()
		in := startInput(turnID, sessionID, blockedExec(gate))
		in.Meta.StartedAt = startedAt
		if err := manager.Start(in); err != nil {
			t.Fatalf("Start %s が失敗しました: %v", turnID, err)
		}
	}
	// 開始順と逆順の StartedAt（同点は sessionID 順）で並ぶことを検証する。
	startAt("turn-b", "session-b", base.Add(2*time.Second))
	startAt("turn-a2", "session-a2", base.Add(time.Second))
	startAt("turn-a1", "session-a1", base.Add(time.Second))

	if got := manager.ActiveTurns(); len(got) != 3 || got[0].SessionID != "session-a1" || got[1].SessionID != "session-a2" || got[2].SessionID != "session-b" {
		t.Fatalf("ActiveTurns の並び順 = %+v", got)
	}

	sub := manager.SubscribeActive()
	defer sub.Cancel()
	event := nextActiveEvent(t, sub)
	if event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("第1イベント %q, want %q", event.Name, run.ActiveSnapshotEvent)
	}
	snapshot := event.Payload.(run.ActiveSnapshot)
	wantIDs := []string{"session-a1", "session-a2", "session-b"}
	if len(snapshot.Sessions) != 3 {
		t.Fatalf("snapshot 件数 = %d", len(snapshot.Sessions))
	}
	for i, want := range wantIDs {
		if snapshot.Sessions[i].SessionID != want {
			t.Fatalf("snapshot[%d] = %q, want %q", i, snapshot.Sessions[i].SessionID, want)
		}
	}
	raw, err := json.Marshal(snapshot.Sessions[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"session_id"`, `"turn_id"`, `"started_at"`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("ActiveTurn JSON に %s がありません: %s", key, raw)
		}
	}
	// StartedAt ゼロ値の補完。
	startAt("turn-c", "session-c", time.Time{})
	event = waitActiveEvent(t, sub, run.ActiveStartedEvent)
	started := event.Payload.(run.ActiveStarted)
	if started.SessionID != "session-c" || started.TurnID != "turn-c" || started.StartedAt.IsZero() {
		t.Fatalf("started = %+v", started)
	}
	if raw, _ := json.Marshal(started); !strings.Contains(string(raw), `"turn_id":"turn-c"`) {
		t.Fatalf("started JSON = %s", raw)
	}

	// started（session-c）を状態へ反映しておく。
	state := map[string]string{
		"session-a1": "turn-a1",
		"session-a2": "turn-a2",
		"session-b":  "turn-b",
	}
	if current := state[started.SessionID]; current != "" && current != started.TurnID {
		t.Fatalf("started の session/turn 不一致: %+v（既登録 turn=%s）", started, current)
	}
	state[started.SessionID] = started.TurnID

	close(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	// sessionID⇔turnID の対応表で finished を厳密に検証する（恒真の条件にしない）。
	wantFinished := map[string]string{ // sessionID → turnID
		"session-a1": "turn-a1",
		"session-a2": "turn-a2",
		"session-b":  "turn-b",
		"session-c":  "turn-c",
	}
	finished := map[string]bool{}
	for len(finished) < len(wantFinished) {
		event := nextActiveEvent(t, sub)
		if event.Name == run.ActiveHeartbeatEvent {
			continue
		}
		if event.Name != run.ActiveFinishedEvent {
			t.Fatalf("wait 中のイベント %q, want finished", event.Name)
		}
		fin := event.Payload.(run.ActiveFinished)
		if wantTurn, ok := wantFinished[fin.SessionID]; !ok || wantTurn != fin.TurnID {
			t.Fatalf("finished の session/turn 不一致: %+v, want 対応表 %+v", fin, wantFinished)
		}
		if raw, _ := json.Marshal(fin); !strings.Contains(string(raw), fmt.Sprintf(`"turn_id":%q`, fin.TurnID)) {
			t.Fatalf("finished JSON = %s", raw)
		}
		if finished[fin.TurnID] {
			t.Fatalf("finished の二重配信: %+v", fin)
		}
		// finished を適用すると状態から除かれる（対応する開始が無ければ失敗する）。
		applyActiveEvent(t, state, event)
		finished[fin.TurnID] = true
	}
	if len(state) != 0 {
		t.Fatalf("全 finished 適用後の状態 = %+v, want 空", state)
	}
	if got := manager.ActiveTurns(); len(got) != 0 {
		t.Fatalf("終了後の ActiveTurns = %+v", got)
	}
	// finished(旧turn) の後に started(新turn) が来る連続ターンは順序が保証される。
	// ここでは全 finished を受け取った後に新規購読 snapshot が空であることも確かめる。
	fresh := manager.SubscribeActive()
	defer fresh.Cancel()
	event = nextActiveEvent(t, fresh)
	if event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("再購読の第1イベント = %q", event.Name)
	}
	if snap := event.Payload.(run.ActiveSnapshot); len(snap.Sessions) != 0 {
		t.Fatalf("再購読 snapshot = %+v, want 空", snap.Sessions)
	}
}

// TestActiveSubscriptionConcurrentStartFinishAtomicity は並行開始/終了と購読で
// snapshot と started/finished の取りこぼし・二重配信が無いことを固定する（-race）。
// 各購読者の配信履歴を状態遷移として適用し、最終状態が真の ActiveTurns と一致する
// こと、遷移が一意（started は未登録セッションからのみ、finished は一致ターンのみ）
// であることを購読者ごとに検証する。
type midSub struct {
	sub   *run.ActiveSubscription
	state map[string]string
}

func TestActiveSubscriptionConcurrentStartFinishAtomicity(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 64})
	const sessions = 16
	gates := make([]chan struct{}, sessions)
	sessionID := func(i int) string { return fmt.Sprintf("session-%02d", i) }
	turnID := func(i int) string { return fmt.Sprintf("turn-%02d", i) }
	for i := range gates {
		gates[i] = make(chan struct{})
	}
	active := manager.SubscribeActive()
	defer active.Cancel()
	if event := nextActiveEvent(t, active); event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("第1イベント = %q", event.Name)
	}

	var wg sync.WaitGroup
	var midMu sync.Mutex
	mids := map[int]*midSub{}
	for i := range sessions {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := startInput(turnID(i), sessionID(i), blockedExec(gates[i]))
			in.Meta.StartedAt = time.Date(2026, 12, 16, 0, 0, i, 0, time.UTC)
			if err := manager.Start(in); err != nil {
				t.Errorf("Start %s: %v", turnID(i), err)
				return
			}
			// 並行購読: snapshot に既に含まれるか、後続 started で届くかのどちらか。
			// snapshot は購読時点の状態を原子的に捕捉するため、ここで真と一致する。
			mid := manager.SubscribeActive()
			midMu.Lock()
			mids[i] = &midSub{sub: mid, state: map[string]string{}}
			midMu.Unlock()
		}(i)
	}
	wg.Wait()
	if len(mids) != sessions {
		t.Fatalf("中間購読者数 = %d, want %d", len(mids), sessions)
	}
	// 各購読者のキュー先頭は snapshot（購読時点の真の状態）。
	for i, mid := range mids {
		event := nextActiveEvent(t, mid.sub)
		if event.Name != run.ActiveSnapshotEvent {
			t.Fatalf("購読者 %d の第1イベント = %q, want snapshot", i, event.Name)
		}
		applyActiveEvent(t, mid.state, event)
		// snapshot の各ターンは対応表 session-%02d ⇔ turn-%02d でなければならない。
		for sid, tid := range mid.state {
			if sid != "session-"+strings.TrimPrefix(tid, "turn-") {
				t.Fatalf("購読者 %d の snapshot 対応不一致: %s → %s", i, sid, tid)
			}
		}
	}
	// 全ターンが実行中であることが真の状態（対応表でも検証済み）。
	wantAll := map[string]string{}
	for i := range sessions {
		wantAll[sessionID(i)] = turnID(i)
	}
	assertActiveStateEqualsTurns(t, wantAll, manager.ActiveTurns())

	// 長命購読者 (active) に全 started が届くこと。snapshot は空だったので
	// 全件が started でなければならず、取りこぼし/二重は遷移検証で検出する。
	activeState := map[string]string{}
	for range sessions {
		event := nextActiveEvent(t, active)
		for event.Name == run.ActiveHeartbeatEvent {
			event = nextActiveEvent(t, active)
		}
		if event.Name != run.ActiveStartedEvent {
			t.Fatalf("購読者 active のイベント %q, want started", event.Name)
		}
		applyActiveEvent(t, activeState, event)
	}
	assertActiveStateEqualsTurns(t, activeState, manager.ActiveTurns())

	for _, g := range gates {
		close(g)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got := manager.ActiveTurns(); len(got) != 0 {
		t.Fatalf("全終了後の ActiveTurns = %+v", got)
	}

	// 各購読者の残キューをすべて適用し、遷移が一意であり、最終状態が真（空）と
	// 一致することを検証する。これにより取りこぼし（適用時に失敗）と
	// 二重配信（started の再登録/finished の再適用で失敗）を検出できる。
	// 満杯置換は起きない: oldest な購読者でも未消費は最大でも
	// 「購読後の started 群＋finished 群」で最大 32 件だが、snapshot は
	// 消費済みで active は started 群を消費済み。mid は snapshot 消費後に
	// 最大 15 started + 16 finished が残り得るため、置換された場合は
	// 検出できるよう snapshot は許容しつつ状態一致を必須とする。
	// 購読者ごとに期限を持つと 16 倍待たされるため、全員で共有する deadline を使う。
	// Wait 完了時点で全 finished はキュー済みなので、期限切れ後も
	// キュー済みイベントは Next が先に返す（キュー優先）ため取りこぼさない。
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer drainCancel()
	for _, mid := range mids {
		drainMidActive(t, drainCtx, mid.sub, mid.state)
		assertActiveStateEqualsTurns(t, mid.state, manager.ActiveTurns())
	}
	for _, mid := range mids {
		mid.sub.Cancel()
	}
	drainActiveEvents(t, active, activeState, 200*time.Millisecond)
	assertActiveStateEqualsTurns(t, activeState, manager.ActiveTurns())
	if count := manager.ActiveSubscriberCount(); count != 1 {
		t.Fatalf("購読者数 = %d, want 1（active のみ）", count)
	}
}

// drainMidActive は期限まで読み、満杯置換を許容しつつ状態遷移を検証する。
// 置換では snapshot の直後に「snapshot 捕捉時点で反映済みの」冗長イベントが
// 付くため、その 1 件だけは lenient に適用し、それ以外は厳密に適用する。
func drainMidActive(t *testing.T, ctx context.Context, sub *run.ActiveSubscription, state map[string]string) {
	t.Helper()
	redundantNext := false
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return
		}
		if redundantNext {
			applyLenientActiveEvent(t, state, event)
			redundantNext = false
			continue
		}
		if event.Name == run.ActiveSnapshotEvent {
			applyActiveEvent(t, state, event)
			redundantNext = true
			continue
		}
		applyActiveEvent(t, state, event)
	}
}

// applyLenientActiveEvent は満杯置換直後の冗長イベントを、状態と矛盾しない範囲で適用する。
// 冗長 finished は既に snapshot から除かれたターンを指し得るため、無いターンの
// finished は無視するが、別のターンが登録されたセッションへの finished は矛盾として失敗する。
func applyLenientActiveEvent(t *testing.T, state map[string]string, event run.Event) {
	t.Helper()
	switch event.Name {
	case run.ActiveStartedEvent:
		started := event.Payload.(run.ActiveStarted)
		if current, ok := state[started.SessionID]; ok && current != started.TurnID {
			t.Fatalf("冗長 started が状態と矛盾します: %+v（現在の状態は turn=%s）", started, current)
		}
		state[started.SessionID] = started.TurnID
	case run.ActiveFinishedEvent:
		finished := event.Payload.(run.ActiveFinished)
		if current, ok := state[finished.SessionID]; ok && current != finished.TurnID {
			t.Fatalf("冗長 finished が状態と矛盾します: %+v（現在の状態は turn=%s）", finished, current)
		}
		delete(state, finished.SessionID)
	case run.ActiveSnapshotEvent:
		applyActiveEvent(t, state, event)
	case run.ActiveHeartbeatEvent:
	default:
		t.Fatalf("不明な横断イベント %q", event.Name)
	}
}

// TestActiveSubscriptionOverflowRecoversToTrueState は満杯購読者へ started→finished
// 連投しても、snapshot 置換により最終状態が真と一致することを固定する。
func TestActiveSubscriptionOverflowRecoversToTrueState(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 64})
	sub := manager.SubscribeActive()
	defer sub.Cancel()
	if event := nextActiveEvent(t, sub); event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("第1イベント = %q", event.Name)
	}
	// キューを満杯にする: 連続 started を消費せずに積む（buffer=16 を超える連投）。
	gates := make([]chan struct{}, 0, 32)
	for i := range 32 {
		gate := make(chan struct{})
		gates = append(gates, gate)
		sid := fmt.Sprintf("overflow-session-%02d", i)
		tid := fmt.Sprintf("overflow-turn-%02d", i)
		in := startInput(tid, sid, blockedExec(gate))
		in.Meta.StartedAt = time.Date(2026, 12, 16, 0, 0, i, 0, time.UTC)
		if err := manager.Start(in); err != nil {
			t.Fatalf("Start %s: %v", tid, err)
		}
	}
	for _, gate := range gates {
		close(gate)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	// 全 started/finished は満杯置換で snapshot に統合される。残キューを drain し、
	// 最終適用状態が空（真）であることを検証する。
	state := map[string]string{}
	deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer deadlineCancel()
	for {
		event, ok := sub.Next(deadlineCtx)
		if !ok {
			break
		}
		switch event.Name {
		case run.ActiveSnapshotEvent:
			state = map[string]string{}
			for _, turn := range event.Payload.(run.ActiveSnapshot).Sessions {
				state[turn.SessionID] = turn.TurnID
			}
		case run.ActiveStartedEvent:
			started := event.Payload.(run.ActiveStarted)
			state[started.SessionID] = started.TurnID
		case run.ActiveFinishedEvent:
			fin := event.Payload.(run.ActiveFinished)
			if state[fin.SessionID] == fin.TurnID {
				delete(state, fin.SessionID)
			}
		case run.ActiveHeartbeatEvent:
			t.Fatalf("満杯連投中に heartbeat がキューを占有しました")
		}
	}
	if len(state) != 0 {
		t.Fatalf("最終状態 = %+v, want 空（ActiveTurns=%+v）", state, manager.ActiveTurns())
	}
}

// TestActiveFinalizeClosesHubAndSubscribeActiveAfterClose は Finalize の
// 冪等クローズ、ブロック中の Next の起床、クローズ後購読の即時終了を固定する。
func TestActiveFinalizeClosesHubAndSubscribeActiveAfterClose(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1, Heartbeat: time.Hour})
	sub := manager.SubscribeActive()
	if event := nextActiveEvent(t, sub); event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("第1イベント = %q", event.Name)
	}
	// キューは空で heartbeat 間隔も長いため、次の Next はブロックする。
	// ブロック中（waiter）に Finalize して起床し、ok=false を検証する。
	type nextResult struct {
		event run.Event
		ok    bool
	}
	result := make(chan nextResult, 1)
	go func() {
		event, ok := sub.Next(context.Background())
		result <- nextResult{event: event, ok: ok}
	}()
	// goroutine が Next に入る時間を確保してから Finalize する。
	// （Next はキュー空なら確実にブロックする。Heartbeat=1h のため
	// heartbeat での起床は起こらない。）
	time.Sleep(50 * time.Millisecond)
	select {
	case res := <-result:
		t.Fatalf("Finalize 前に Next が返りました: %+v ok=%v", res.event, res.ok)
	default:
		// ブロック中であることを確認できた。
		t.Log("Next ブロック中に Finalize します")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Finalize(ctx); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	select {
	case res := <-result:
		if res.ok {
			t.Fatalf("ブロック中の Next が ok=true で返りました: %+v", res.event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ブロック中の Next が Finalize で起床しませんでした")
	}
	// 再度 Finalize しても panics しない（冪等）。
	if err := manager.Finalize(ctx); err != nil {
		t.Fatalf("再 Finalize: %v", err)
	}
	// クローズ後購読は即座に終了した購読。
	late := manager.SubscribeActive()
	if _, ok := late.Next(context.Background()); ok {
		t.Fatal("クローズ後購読の Next が ok=true")
	}
}

// TestActiveHeartbeatDoesNotOccupyQueue はアイドル時に Next が heartbeat を返し、
// heartbeat がキューを占有せず、heartbeat 受信後もキュー済みイベントが
// 失われないことを固定する。
// Manager の heartbeat 間隔は Options.Heartbeat でテスト用に短く設定できるため、
// 20ms に設定する（到達不能な分岐は作らない）。
func TestActiveHeartbeatDoesNotOccupyQueue(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 4, Heartbeat: 20 * time.Millisecond})
	sub := manager.SubscribeActive()
	defer sub.Cancel()
	if event := nextActiveEvent(t, sub); event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("第1イベント = %q", event.Name)
	}
	// アイドル時は heartbeat が返る。
	event := nextActiveEvent(t, sub)
	if event.Name != run.ActiveHeartbeatEvent {
		t.Fatalf("アイドルイベント %q, want heartbeat", event.Name)
	}
	if raw, _ := json.Marshal(event.Payload); string(raw) != "{}" {
		t.Fatalf("heartbeat payload = %s, want {}", raw)
	}
	// heartbeat の後も started が届く。
	gate1 := make(chan struct{})
	in := startInput("turn-hb1", "session-hb1", blockedExec(gate1))
	if err := manager.Start(in); err != nil {
		t.Fatalf("Start turn-hb1: %v", err)
	}
	// started をキューに残したまま heartbeat 間隔より長く眠り、
	// 次の Next で heartbeat に埋没せず started が先に返ることを確かめる。
	// heartbeat はキューに積まれない（Timer 起点）ため、キュー済み started は
	// heartbeat より前に返らなければならない。
	time.Sleep(60 * time.Millisecond)
	event = nextActiveEvent(t, sub)
	if event.Name != run.ActiveStartedEvent {
		t.Fatalf("heartbeat 後のイベント %q, want started（キュー済み started の埋没）", event.Name)
	}
	if started := event.Payload.(run.ActiveStarted); started.SessionID != "session-hb1" || started.TurnID != "turn-hb1" {
		t.Fatalf("started = %+v", started)
	}
	// 連続で 2 件目をキューに積み、sleep 中に heartbeat 期限を何度か跨いでも
	// キュー済み started が失われないことを確かめる。
	gate2 := make(chan struct{})
	in2 := startInput("turn-hb2", "session-hb2", blockedExec(gate2))
	if err := manager.Start(in2); err != nil {
		t.Fatalf("Start turn-hb2: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	_ = waitActiveEvent(t, sub, run.ActiveStartedEvent) // turn-hb2 の started（キュー済み）
	close(gate1)
	close(gate2)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	// finished は heartbeat を挟んでも失われない。
	state := map[string]string{"session-hb1": "turn-hb1", "session-hb2": "turn-hb2"}
	seen := 0
	for seen < 2 {
		event = nextActiveEvent(t, sub)
		if event.Name == run.ActiveHeartbeatEvent {
			continue
		}
		applyActiveEvent(t, state, event)
		seen++
	}
	if len(state) != 0 {
		t.Fatalf("全 finished 適用後の状態 = %+v, want 空", state)
	}
}

// TestActiveCancelDecrementsSubscriberCount は Cancel で購読者数が戻ることと、
// Next が速やかに終了することを固定する。
func TestActiveCancelDecrementsSubscriberCount(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	sub := manager.SubscribeActive()
	if count := manager.ActiveSubscriberCount(); count != 1 {
		t.Fatalf("購読者数 = %d, want 1", count)
	}
	if event := nextActiveEvent(t, sub); event.Name != run.ActiveSnapshotEvent {
		t.Fatalf("第1イベント = %q", event.Name)
	}
	sub.Cancel()
	if count := manager.ActiveSubscriberCount(); count != 0 {
		t.Fatalf("Cancel 後の購読者数 = %d, want 0", count)
	}
	if _, ok := sub.Next(context.Background()); ok {
		t.Fatal("Cancel 後の Next が ok=true")
	}
	// Cancel は冪等。
	sub.Cancel()
	if count := manager.ActiveSubscriberCount(); count != 0 {
		t.Fatalf("再 Cancel 後の購読者数 = %d, want 0", count)
	}
}

// TestEventsHaveMonotonicSeq は broadcast ごとに Seq が 1 から単調増加し、
// ペイロードの event_seq と一致することを固定する（§4.7）。
func TestEventsHaveMonotonicSeq(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		select {
		case <-gate:
		case <-ctx.Done():
			return run.Outcome{Status: "error", Error: "interrupted"}
		}
		emitter.Delta("a")
		emitter.Delta("b")
		return run.Outcome{Status: "replied", Summary: "b"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	close(gate)
	for {
		event := nextEvent(t, sub)
		if event.Name == run.EventDone {
			return
		}
		if event.Comment != "" {
			if event.Seq != 0 {
				t.Fatalf("heartbeat に Seq が付いています: %+v", event)
			}
			continue
		}
		// 購読直後の合成 snapshot は seq を持たない（直後の broadcast から採番される）。
		if event.Name == run.EventSnapshot && event.Seq == 0 {
			continue
		}
		if event.Seq <= 0 {
			t.Fatalf("イベントに Seq がありません: %+v", event)
		}
		if delta, ok := event.Payload.(run.Delta); ok && delta.EventSeq != event.Seq {
			t.Fatalf("event_seq = %d, Seq = %d", delta.EventSeq, event.Seq)
		}
	}
}

// TestSubscribeAfterReplaysFromRing は切断→再接続で Last-Event-ID 以降だけを
// 取りこぼしなく replay することを固定する（M3 完了条件）。
func TestSubscribeAfterReplaysFromRing(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("one")
		<-gate
		emitter.Delta("two")
		emitter.Delta("three")
		return run.Outcome{Status: "replied", Summary: "three"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	first, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	// meta/snapshot を読み飛ばし、最初の delta の Seq を起点にする。
	var lastID int64
	for lastID == 0 {
		event := nextEvent(t, first)
		if event.Name == run.EventDelta {
			lastID = event.Seq
		}
	}
	first.Cancel()
	close(gate)

	sub, ok := manager.SubscribeAfter("turn-1", lastID)
	if !ok {
		t.Fatal("再接続できませんでした")
	}
	defer sub.Cancel()
	text := ""
	for {
		event := nextEvent(t, sub)
		if event.Seq <= lastID {
			t.Fatalf("replay に既読イベントが混ざっています: %+v (lastID=%d)", event, lastID)
		}
		if event.Name == run.EventDelta {
			text += event.Payload.(run.Delta).Text
		}
		if event.Name == run.EventDone {
			break
		}
	}
	if text != "twothree" {
		t.Fatalf("replay した delta = %q, want twothree", text)
	}
}

// TestSubscribeAfterFinishedKeepsRing は終了後も一定時間 replay できることを固定する。
func TestSubscribeAfterFinishedKeepsRing(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		select {
		case <-gate:
		case <-ctx.Done():
			return run.Outcome{Status: "error", Error: "interrupted"}
		}
		emitter.Delta("x")
		return run.Outcome{Status: "replied", Summary: "x"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("購読できませんでした")
	}
	close(gate)
	var lastID int64
	for {
		event := nextEvent(t, sub)
		if event.Name == run.EventDone {
			break
		}
		if event.Seq > 0 {
			lastID = event.Seq
		}
	}
	sub.Cancel()
	// 実行中ではなくなる（done 受信直後は後始末が終わっていないことがある）。
	if err := manager.Wait(t.Context()); err != nil {
		t.Fatalf("終了後の後始末を待てませんでした: %v", err)
	}
	replay, ok := manager.SubscribeAfter("turn-1", lastID)
	if !ok {
		t.Fatal("終了後の replay 購読ができませんでした")
	}
	defer replay.Cancel()
	event := nextEvent(t, replay)
	if event.Name != run.EventDone || event.Seq != lastID+1 {
		t.Fatalf("replay の終端 = %+v, want done seq=%d", event, lastID+1)
	}
}

// TestSubscribeAfterOutOfRangeFallsBackToSnapshot は ring に無い ID なら
// snapshot へ落ちることを固定する（§4.7）。
func TestSubscribeAfterOutOfRangeFallsBackToSnapshot(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("a")
		<-gate
		return run.Outcome{Status: "replied", Summary: "a"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.SubscribeAfter("turn-1", 9999)
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	defer close(gate)
	event := nextEvent(t, sub)
	// meta が先に出る場合を許しつつ、snapshot が来ることを確認する。
	for event.Name != run.EventSnapshot {
		event = nextEvent(t, sub)
	}
	if event.Payload.(run.Snapshot).Turn.ID != "turn-1" {
		t.Fatalf("snapshot = %+v", event.Payload)
	}
}

// drainTurn はターンを開始して終端まで読み切る（終了後保持のテスト用）。
// セッションはターンごとに分け、終端後の解放処理を待ってから次へ進む。
func drainTurn(t *testing.T, manager *run.Manager, turnID string) {
	t.Helper()
	// 実行完了が Subscribe より先に進むと購読できないため、購読後にゲートを開ける。
	gate := make(chan struct{})
	start := startInput(turnID, "session-"+turnID, func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("x")
		select {
		case <-gate:
		case <-ctx.Done():
			return run.Outcome{Status: "error", Error: "interrupted"}
		}
		return run.Outcome{Status: "replied", Summary: "x"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, ok := manager.Subscribe(turnID)
	if !ok {
		t.Fatalf("%s を購読できませんでした", turnID)
	}
	defer sub.Cancel()
	close(gate)
	waitFor(t, sub, run.EventDone)
	// done 受信直後は run 側の後始末（セッション登録解除と実行枠の解放）が
	// 終わっていないことがある。close(done) は release の後に実行されるため Wait で待つ。
	if err := manager.Wait(t.Context()); err != nil {
		t.Fatalf("%s の後始末を待てませんでした: %v", turnID, err)
	}
}

// TestFinishedRetentionPrunesOldest は終了 run の保持が件数上限で古い順に切られることを固定する（§5.4）。
func TestFinishedRetentionPrunesOldest(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	total := run.FinishedRetentionMax + 1
	for i := range total {
		drainTurn(t, manager, fmt.Sprintf("turn-%02d", i))
	}
	// 最古は保持から外れ、購読できない（Terminal 経路へ落ちる）。
	if _, ok := manager.SubscribeAfter("turn-00", 1); ok {
		t.Error("件数上限を超えた最古の run が保持されています")
	}
	// 最新はまだ replay できる。
	if _, ok := manager.SubscribeAfter(fmt.Sprintf("turn-%02d", total-1), 1); !ok {
		t.Error("最新の run が保持されていません")
	}
}

// TestReplayBufferOverflowFallsBackToSnapshot はリングが溢れた後の after 指定が
// snapshot へ落ちることを固定する（§4.7）。
func TestReplayBufferOverflowFallsBackToSnapshot(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	gate := make(chan struct{})
	generated := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		// リング容量の 2 倍を流し、最古の seq が必ず 1 より後になるようにする。
		for range 2 * run.ReplayBufferEvents {
			emitter.Delta("x")
		}
		close(generated)
		<-gate
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	defer close(gate)
	// 購読せずに生成を進め、リングが溢れたことを確定させる。
	<-generated

	// after=1 はリングの範囲外なので、snapshot からの回復に落ちる。
	replay, ok := manager.SubscribeAfter("turn-1", 1)
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer replay.Cancel()
	first := nextEvent(t, replay)
	if first.Name != run.EventSnapshot && first.Name != run.EventMeta {
		t.Fatalf("溢れ後の after=1 の先頭 = %q seq=%d, want snapshot/meta", first.Name, first.Seq)
	}

	// 対照: 溢れていなければ replay になる（after を最古-1 にすると delta が返る）。
	// ring の最古は 1 より後なので、after=1 で delta が返らないことが溢れの証拠になる。
}

// TestSnapshotFallbackHasSeqBoundary は溢れ後の snapshot が採番時点の seq を境界として持ち、
// 続く delta がその値より大きい seq で流れる（重ならない）ことを固定する（§4.7 / §8.1）。
func TestSnapshotFallbackHasSeqBoundary(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	gate := make(chan struct{})
	started := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		// リングを溢れさせ、最古の seq を 1 より後にする。
		for range 2 * run.ReplayBufferEvents {
			emitter.Delta("x")
		}
		close(started)
		<-gate
		emitter.Delta("after")
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	<-started
	// after=1 はリング範囲外なので snapshot から回復する。
	sub, ok := manager.SubscribeAfter("turn-1", 1)
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	var boundary int64
	for {
		event := nextEvent(t, sub)
		if event.Name == run.EventSnapshot {
			snapshot := event.Payload.(run.Snapshot)
			if event.Seq != snapshot.EventSeq {
				t.Fatalf("snapshot の id = %d, event_seq = %d が一致しません", event.Seq, snapshot.EventSeq)
			}
			if event.Seq == 0 {
				t.Fatal("snapshot に seq 境界がありません")
			}
			boundary = event.Seq
			break
		}
	}
	close(gate)
	// 境界より後の delta は必ず boundary より大きい seq を持つ。
	for {
		event := nextEvent(t, sub)
		if event.Name == run.EventDelta {
			if event.Seq <= boundary {
				t.Fatalf("delta の seq = %d が snapshot 境界 %d 以下です", event.Seq, boundary)
			}
			if delta := event.Payload.(run.Delta); delta.EventSeq != event.Seq {
				t.Fatalf("delta の event_seq = %d, id = %d", delta.EventSeq, event.Seq)
			}
			return
		}
	}
}

// TestReplayNotReplacedByOverflow は replay 中に broadcast が重なっても、
// replay イベントが snapshot 置換で失われないことを固定する（§8.1 / SubscriptionBuffer）。
func TestReplayNotReplacedByOverflow(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	gate := make(chan struct{})
	started := make(chan struct{})
	// キュー上限（256）を超えるがリング上限（1024）には収まる件数を replay させる。
	const replayCount = run.SubscriptionBuffer + 50
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		for range replayCount {
			emitter.Delta("x")
		}
		close(started)
		<-gate
		for range 10 {
			emitter.Delta("new")
		}
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	<-started
	// after=0 は先頭から replay する（ring は溢れていない）。
	sub, ok := manager.SubscribeAfter("turn-1", 0)
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	// replay 分を読み切る前に新しいイベントを流す。
	close(gate)
	count := 0
	var lastSeq int64
	for count < replayCount {
		event := nextEvent(t, sub)
		if event.Name == run.EventSnapshot {
			t.Fatalf("replay が snapshot に置換されました（%d 件目）", count)
		}
		if event.Seq <= lastSeq {
			t.Fatalf("seq が増加していません: %d -> %d", lastSeq, event.Seq)
		}
		lastSeq = event.Seq
		count++
	}
}

// TestFinishedRetentionExpires は保持期間を過ぎた run が購読時に捨てられることを固定する。
func TestFinishedRetentionExpires(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1, FinishedRetention: 5 * time.Second})
	drainTurn(t, manager, "turn-1")
	// 期間内は replay できる。
	if _, ok := manager.SubscribeAfter("turn-1", 1); !ok {
		t.Fatal("保持期間内に replay できませんでした")
	}
	// 期限を過ぎた状態を作る（実時間で待たず、保持期間を差し替える代わりに短い期限で再生成）。
	manager = newManager(t, run.Options{MaxConcurrent: 1, FinishedRetention: 20 * time.Millisecond})
	drainTurn(t, manager, "turn-2")
	time.Sleep(100 * time.Millisecond)
	if _, ok := manager.SubscribeAfter("turn-2", 1); ok {
		t.Error("保持期間を過ぎても replay できています")
	}
}

// TestRingTrimsByBytes はリングが概算バイト上限で古いイベントから捨てることを固定する（§5.4）。
func TestRingTrimsByBytes(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 1})
	gate := make(chan struct{})
	generated := make(chan struct{})
	// 1 件 64KiB の delta を 100 件（約 6.4MiB > 4MiB）流す。
	chunk := strings.Repeat("a", 64<<10)
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		for range 100 {
			emitter.Delta(chunk)
		}
		close(generated)
		<-gate
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	defer close(gate)
	<-generated
	// 最古の seq は 1 ではない（バイト上限で捨てられた）ため、after=1 は snapshot へ落ちる。
	sub, ok := manager.SubscribeAfter("turn-1", 1)
	if !ok {
		t.Fatal("購読できませんでした")
	}
	defer sub.Cancel()
	first := nextEvent(t, sub)
	if first.Name != run.EventSnapshot && first.Name != run.EventMeta {
		t.Fatalf("バイト上限超過後の after=1 の先頭 = %q, want snapshot/meta", first.Name)
	}
}

// TestToolStateFromEventCarriesAttachments は完了イベントの添付メタが
// tool ペイロードへ写り、開始イベントでは空になることを確認する。
// サブエージェントの子ターン（launch / launch_resume）も同じ変換を通るため、
// 子セッション画面でも画像メタが配信される仕様を固定する。
func TestToolStateFromEventCarriesAttachments(t *testing.T) {
	t.Parallel()
	done := run.ToolStateFromEvent(agent.ToolEvent{
		Phase: agent.ToolCompleted, ToolCallID: "call-1", Name: "mcp__chrome__take_screenshot",
		Output: "[image: image/png, 3 bytes]",
		Attachments: []agent.ToolAttachment{{
			ID: "att-1", Kind: "image", Filename: "image.png", Width: 3, Height: 2,
		}},
	})
	if len(done.Attachments) != 1 || done.Attachments[0].ID != "att-1" ||
		done.Attachments[0].Filename != "image.png" || done.Attachments[0].Width != 3 {
		t.Fatalf("完了イベントの添付 = %+v", done.Attachments)
	}
	data, err := json.Marshal(done)
	if err != nil {
		t.Fatalf("JSON 化に失敗しました: %v", err)
	}
	if !strings.Contains(string(data), `"attachments":[{"id":"att-1"`) {
		t.Fatalf("JSON に attachments がありません: %s", data)
	}
	started := run.ToolStateFromEvent(agent.ToolEvent{Phase: agent.ToolStarted, Name: "bash"})
	if len(started.Attachments) != 0 {
		t.Fatalf("開始イベントに添付が付いています: %+v", started.Attachments)
	}
	data, err = json.Marshal(started)
	if err != nil {
		t.Fatalf("JSON 化に失敗しました: %v", err)
	}
	if strings.Contains(string(data), `"attachments"`) {
		t.Fatalf("空の attachments は omitempty で出ないはず: %s", data)
	}
}

// TestToolStateFromEventEscapesOutput は完了イベントのツール出力が HTML として
// 解釈されないようエスケープされることを確認する。画面は run.output を {@html}
// で出す（スナップショット経路の applyToolResult と同じ扱い）。
func TestToolStateFromEventEscapesOutput(t *testing.T) {
	t.Parallel()
	raw := `<select>invalid</select> & <b>bold</b>`
	done := run.ToolStateFromEvent(agent.ToolEvent{
		Phase: agent.ToolCompleted, ToolCallID: "call-1", Name: "bash",
		Output: raw,
	})
	want := "&lt;select&gt;invalid&lt;/select&gt; &amp; &lt;b&gt;bold&lt;/b&gt;"
	if done.Output != want {
		t.Fatalf("エスケープ済み出力 = %q, want %q", done.Output, want)
	}
	started := run.ToolStateFromEvent(agent.ToolEvent{Phase: agent.ToolStarted, Name: "bash", Output: raw})
	if started.Output != "" {
		t.Fatalf("開始イベントに出力が入っています: %q", started.Output)
	}
}

// TestPendingInjectsInSnapshot は保留中差し込みが再接続用 snapshot へ入り、
// 取り込み完了で外れることを固定する。画面は保留中表示の復元と確定に使う。
func TestPendingInjectsInSnapshot(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	finish := make(chan struct{})
	defer close(finish)
	started := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		emitter.Delta("前半")
		close(started)
		<-gate
		emitter.InjectApplied([]string{"i-1"})
		<-finish
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	<-started
	manager.Broadcast("turn-1", run.EventInject, run.Injected{InjectID: "i-1", Text: "追加指示"})

	// 再接続 snapshot に保留中が入る。
	second, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("再購読できませんでした")
	}
	defer second.Cancel()
	var snapshot run.Snapshot
	for {
		event := nextEvent(t, second)
		if event.Name == run.EventSnapshot {
			snapshot = event.Payload.(run.Snapshot)
			break
		}
	}
	if len(snapshot.PendingInjects) != 1 || snapshot.PendingInjects[0].InjectID != "i-1" || snapshot.PendingInjects[0].Text != "追加指示" {
		t.Fatalf("snapshot.PendingInjects = %+v, want [i-1 追加指示]", snapshot.PendingInjects)
	}
	close(gate)

	// 取り込み完了イベントを受けたら、次回 snapshot からは外れる。
	waitFor(t, second, run.EventInjectApplied)
	third, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("再購読できませんでした")
	}
	defer third.Cancel()
	for {
		event := nextEvent(t, third)
		if event.Name == run.EventSnapshot {
			snapshot = event.Payload.(run.Snapshot)
			break
		}
	}
	if len(snapshot.PendingInjects) != 0 {
		t.Fatalf("取り込み後の snapshot.PendingInjects = %+v, want 空", snapshot.PendingInjects)
	}
}

// TestSessionCostLabelInSnapshot は usage のセッション累計ラベルが再接続用 snapshot へ入ることを固定する。
func TestSessionCostLabelInSnapshot(t *testing.T) {
	manager := newManager(t, run.Options{MaxConcurrent: 2})
	gate := make(chan struct{})
	started := make(chan struct{})
	start := startInput("turn-1", "session-1", func(ctx context.Context, emitter *run.Emitter) run.Outcome {
		cost := 0.12
		emitter.Usage(run.Usage{PromptTokens: 10, CompletionTokens: 1, Cost: &cost, CostKnown: true, SessionCostLabel: "$0.370000"})
		close(started)
		<-gate
		return run.Outcome{Status: "replied"}
	})
	if err := manager.Start(start); err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	<-started
	second, ok := manager.Subscribe("turn-1")
	if !ok {
		t.Fatal("再購読できませんでした")
	}
	defer second.Cancel()
	var snapshot run.Snapshot
	for {
		event := nextEvent(t, second)
		if event.Name == run.EventSnapshot {
			snapshot = event.Payload.(run.Snapshot)
			break
		}
	}
	if snapshot.SessionCostLabel != "$0.370000" {
		t.Fatalf("snapshot.SessionCostLabel = %q, want $0.370000", snapshot.SessionCostLabel)
	}
	close(gate)
}
