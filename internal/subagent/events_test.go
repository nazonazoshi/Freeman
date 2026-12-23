package subagent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"freeman/internal/subagent"
)

// nextRunEvent は次の横断イベントを期限付きで読む。
func nextRunEvent(t *testing.T, sub *subagent.RunSubscription) subagent.RunEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	event, ok := sub.Next(ctx)
	if !ok {
		t.Fatal("イベントが途切れました")
	}
	return event
}

// changedRunID は changed イベントの run_id を取り出す。
func changedRunID(t *testing.T, event subagent.RunEvent) string {
	t.Helper()
	changed, ok := event.Payload.(subagent.RunChanged)
	if !ok {
		t.Fatalf("changed ペイロード = %T, want subagent.RunChanged", event.Payload)
	}
	return changed.RunID
}

// runOnce は子 1 タスクを同期実行して Outcome を返す。
func runOnce(t *testing.T, f *fixture, label, text string) subagent.Outcome {
	t.Helper()
	f.chat.push(step{text: text})
	result := f.runCall(t, subagent.CallInput{
		Tasks: []subagent.Input{{Task: "調査してください", Label: label}},
	})
	if len(result.Outcomes) != 1 {
		t.Fatalf("Outcomes = %d 件, want 1", len(result.Outcomes))
	}
	return result.Outcomes[0]
}

// setSnapshotFunc は購読者に捕捉される snapshot の供給関数を仕込む。
//
// seq は捕捉回数を数え、hook は捕捉中に呼ばれて検証用の副作用を挟める。
func setSnapshotFunc(t *testing.T, m *subagent.Manager, seq *atomic.Int64,
	hook func(context.Context, string) error) {
	t.Helper()
	m.SetRunSnapshotFunc(func(ctx context.Context, parentID string) (subagent.RunSnapshot, error) {
		if hook != nil {
			if err := hook(ctx, parentID); err != nil {
				return subagent.RunSnapshot{}, err
			}
		}
		n := seq.Add(1)
		return subagent.RunSnapshot{
			Runs:       []subagent.RunSnapshotRow{{ID: fmt.Sprintf("snap-%d", n), Status: "completed"}},
			Unnotified: int(n),
		}, nil
	})
}

// TestSubscribeRunsSnapshot は snapshot がそのまま payload になることを確認する。
func TestSubscribeRunsSnapshot(t *testing.T) {
	f := newFixture(t)
	var seq atomic.Int64
	setSnapshotFunc(t, f.manager, &seq, nil)
	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()

	event := nextRunEvent(t, sub)
	if event.Name != subagent.RunSnapshotEvent {
		t.Fatalf("Name = %q, want %q", event.Name, subagent.RunSnapshotEvent)
	}
	if event.ParentSessionID != f.parent.ID() {
		t.Fatalf("ParentSessionID = %q, want %q", event.ParentSessionID, f.parent.ID())
	}
	got, ok := event.Payload.(subagent.RunSnapshot)
	if !ok {
		t.Fatalf("Payload = %T, want subagent.RunSnapshot", event.Payload)
	}
	if len(got.Runs) != 1 || got.Runs[0].ID != "snap-1" || got.Unnotified != 1 {
		t.Fatalf("Payload = %+v, want 供給関数が返した snapshot", got)
	}
	// RunSnapshot は chat.SubagentsView と同形 JSON（runs / unnotified）になる。
	wrapped := subagent.RunSnapshot{
		Runs: []subagent.RunSnapshotRow{
			{
				ID: "sub_x", Async: true, Name: "子", Task: "調査", Provider: "p", Model: "m",
				Status: "completed", Calls: 2, StartedAt: time.Unix(10, 0).UTC(),
				ElapsedMS: 3, ChildSessionID: "child_x",
			},
		},
		Unnotified: 7,
	}
	raw, err := json.Marshal(wrapped)
	if err != nil {
		t.Fatalf("RunSnapshot の JSON 化に失敗しました: %v", err)
	}
	want := `{"runs":[{"id":"sub_x","async":true,"name":"子","task":"調査","provider":"p","model":"m","status":"completed","calls":2,"started_at":"1970-01-01T00:00:10Z","elapsed_ms":3,"child_session_id":"child_x"}],"unnotified":7}`
	if string(raw) != want {
		t.Fatalf("RunSnapshot JSON = %s, want %s", raw, want)
	}
	changedRaw, err := json.Marshal(subagent.RunChanged{RunID: "sub_x"})
	if err != nil {
		t.Fatalf("RunChanged の JSON 化に失敗しました: %v", err)
	}
	if string(changedRaw) != `{"run_id":"sub_x"}` {
		t.Fatalf("RunChanged JSON = %s", changedRaw)
	}
}

// TestSubscribeRunsEmptySnapshot は供給未注入・供給失敗時に空ビューを積むことを確認する。
func TestSubscribeRunsEmptySnapshot(t *testing.T) {
	f := newFixture(t)
	// 未注入: 空ビュー（Runs 空配列・Unnotified 0）。
	sub := f.manager.SubscribeRuns(f.parent.ID())
	event := nextRunEvent(t, sub)
	got, ok := event.Payload.(subagent.RunSnapshot)
	if !ok || got.Runs == nil || len(got.Runs) != 0 || got.Unnotified != 0 {
		t.Fatalf("未注入時の Payload = %+v, want 空ビュー", event.Payload)
	}
	sub.Cancel()

	// 供給失敗: 空ビュー。
	f.manager.SetRunSnapshotFunc(func(context.Context, string) (subagent.RunSnapshot, error) {
		return subagent.RunSnapshot{Runs: []subagent.RunSnapshotRow{{ID: "bad"}}, Unnotified: 9}, errors.New("供給失敗")
	})
	sub2 := f.manager.SubscribeRuns(f.parent.ID())
	defer sub2.Cancel()
	event2 := nextRunEvent(t, sub2)
	got2, ok := event2.Payload.(subagent.RunSnapshot)
	if !ok || got2.Runs == nil || len(got2.Runs) != 0 || got2.Unnotified != 0 {
		t.Fatalf("供給失敗時の Payload = %+v, want 空ビュー", event2.Payload)
	}
	raw, err := json.Marshal(got2)
	if err != nil {
		t.Fatalf("空ビュー snapshot の JSON 化に失敗しました: %v", err)
	}
	if string(raw) != `{"runs":[],"unnotified":0}` {
		t.Fatalf("空ビュー JSON = %s", raw)
	}
}

// TestSubscribeRunsChangedOrder は changed の順序と run_id を確認する。
// 1 実行につき create 時（開始）と finish 時（確定）の 2 回届く。
func TestSubscribeRunsChangedOrder(t *testing.T) {
	f := newFixture(t)
	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()
	nextRunEvent(t, sub) // snapshot を読み切る

	first := runOnce(t, f, "a", "子1")
	second := runOnce(t, f, "b", "子2")

	want := []string{first.RunID, first.RunID, second.RunID, second.RunID}
	for i, runID := range want {
		event := nextRunEvent(t, sub)
		if event.Name != subagent.RunChangedEvent || changedRunID(t, event) != runID {
			t.Fatalf("%d件目 = %+v payload=%v, want changed %s", i+1, event, event.Payload, runID)
		}
	}
}

// TestSubscribeRunsAtomic は snapshot 捕捉中に確定発行が挟まっても取りこぼさないことを確認する（-race）。
//
// 旧 API（snapshot 値渡し）の原子性ギャップでは、捕捉後に確定が挟まると
// changed が捨てられ古い snapshot だけ残った。新 API では捕捉と登録が
// 同一の runSubsMu 臨界区間で原子化される。
// ここでは snapshotFunc の捕捉をブロックし、その間に実 store.finish 経路
// （子実行）で確定発行を挟もうと試みる。捕捉中は publishRunChanged が
// runSubsMu でブロックされるため確定は進まず、捕捉解放後に登録された購読へ
// snapshot の後ろに changed が必ず届く（取りこぼしなし）。
func TestSubscribeRunsAtomic(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "原子性検証の子"})

	var seq atomic.Int64
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	f.manager.SetRunSnapshotFunc(func(ctx context.Context, parentID string) (subagent.RunSnapshot, error) {
		n := seq.Add(1)
		if n == 1 {
			enterOnce.Do(func() { close(entered) })
			<-release
		}
		return subagent.RunSnapshot{
			Runs:       []subagent.RunSnapshotRow{{ID: fmt.Sprintf("snap-%d", n), Status: "completed"}},
			Unnotified: int(n),
		}, nil
	})

	subCh := make(chan *subagent.RunSubscription, 1)
	go func() {
		subCh <- f.manager.SubscribeRuns(f.parent.ID())
	}()
	<-entered

	// 捕捉中に実確定発行（子実行→store.finish→publishRunChanged）を挟む。
	type callResult struct {
		outcome subagent.Outcome
		err     error
	}
	resultCh := make(chan callResult, 1)
	go func() {
		result, err := f.call(t.Context(), subagent.CallInput{
			Tasks: []subagent.Input{{Task: "調査してください", Label: "atomic"}},
		}, nil)
		var outcome subagent.Outcome
		if err == nil && len(result.Outcomes) == 1 {
			outcome = result.Outcomes[0]
		}
		resultCh <- callResult{outcome: outcome, err: err}
	}()

	// 捕捉が解放されるまで発行が完了していないこと（runSubsMu でブロックされ、
	// 捕捉後に挟まって changed が捨てられる隙間が無いこと）を確認する。
	select {
	case res := <-resultCh:
		t.Fatalf("捕捉中に発行が先行完了しました（原子性なし）: %+v", res)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)

	sub := <-subCh
	if sub == nil {
		t.Fatal("SubscribeRuns が nil を返しました")
	}
	defer sub.Cancel()

	// 捕捉中に発行された確定が、登録後に必ず届く。
	event := nextRunEvent(t, sub)
	if event.Name != subagent.RunSnapshotEvent {
		t.Fatalf("先頭イベント = %q, want snapshot", event.Name)
	}
	res := <-resultCh
	if res.err != nil {
		t.Fatalf("子実行が失敗しました: %v", res.err)
	}
	charEvent := nextRunEvent(t, sub)
	if charEvent.Name != subagent.RunChangedEvent || changedRunID(t, charEvent) != res.outcome.RunID {
		t.Fatalf("捕捉後のイベント = %+v, want changed %s（取りこぼし）", charEvent, res.outcome.RunID)
	}
	_ = event
}

// TestSubscribeRunsAtomicStore は store.finish 経由の並行発行で取りこぼしが無いことを確認する。
func TestSubscribeRunsAtomicStore(t *testing.T) {
	f := newFixture(t)
	var seq atomic.Int64
	setSnapshotFunc(t, f.manager, &seq, nil)
	// 1 実行で create 時と finish 時の 2 件が届くため、合計が購読バッファ内に収まる件数にする
	// （満杯置換による snapshot 混入を起こさず、取りこぼしなしを検証する）。
	const n = 6
	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()
	nextRunEvent(t, sub) // snapshot

	for i := range n {
		f.chat.push(step{text: fmt.Sprintf("子%d", i)})
	}
	var wg sync.WaitGroup
	for i := range n {
		task := subagent.Input{Task: "調査してください", Label: fmt.Sprintf("t%d", i)}
		wg.Go(func() {
			_, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{task}}, nil)
			if err != nil {
				t.Errorf("RunCall が失敗しました: %v", err)
			}
		})
	}
	wg.Wait()

	got := map[string]bool{}
	// 1 実行につき create 時と finish 時で 2 回届く。
	for range 2 * n {
		event := nextRunEvent(t, sub)
		if event.Name != subagent.RunChangedEvent {
			t.Fatalf("Name = %q, want changed（snapshot 混入は取りこぼしの兆候）", event.Name)
		}
		got[changedRunID(t, event)] = true
	}
	if len(got) != n {
		t.Fatalf("changed の distinct run_id = %d 件, want %d", len(got), n)
	}
	// 全件が DB 上も completed であること（発行と確定の対応）。
	runs := f.runs(t)
	if len(runs) != n {
		t.Fatalf("subagent_runs = %d 件, want %d", len(runs), n)
	}
	for _, run := range runs {
		if !got[run.ID] {
			t.Fatalf("run %s の changed がありません", run.ID)
		}
	}
}

// TestSubscribeRunsFullReplacesWithSnapshot は満杯置換後の残キューが
// 最新状態に追いつくことを確認する。
//
// 満杯時の置換は「キュー全体を snapshot 1 件へ捨て、現在 changed を後ろに付け直す」
// ため、置換後に残るのは最新 changed 1 件だけではない
// （残キューは [snapshot, 溢れた changed, その後の changed…] になる）。
// よって「2 件目が最終 changed」といった件数固定の期待では壊れる。
// ここでは snapshot を読まずにキュー上限を超えて連投し、残キューを順に読み切って、
// (1) snapshot が先頭に現れること、(2) その後に残る changed が連投順序の末尾と
// 一致すること、(3) snapshot より古い changed が snapshot の後ろに逆転して
// 残っていないこと、を検証する。読み切った最後の changed が真の最新 RunID に
// 一致すれば、取りこぼし後も最終状態へ追いついたといえる。
func TestSubscribeRunsFullReplacesWithSnapshot(t *testing.T) {
	f := newFixture(t)
	var seq atomic.Int64
	called := make(chan int64, 1)
	f.manager.SetRunSnapshotFunc(func(ctx context.Context, parentID string) (subagent.RunSnapshot, error) {
		n := seq.Add(1)
		select {
		case called <- n:
		default:
		}
		return subagent.RunSnapshot{
			Runs:       []subagent.RunSnapshotRow{{ID: fmt.Sprintf("snap-%d", n), Status: "completed"}},
			Unnotified: int(n),
		}, nil
	})
	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()
	// snapshot を読まずにキューを満杯超に連投し、発行順の RunID を記録する。
	// 1 実行で create 時と finish 時の 2 件が届くため、記録も 2 件ずつ積む。
	const over = subagent.RunSubscriptionBuffer + 4
	sent := make([]string, 0, 2*over)
	order := make(map[string]int, over)
	for i := range over {
		outcome := runOnce(t, f, fmt.Sprintf("t%d", i), "子")
		order[outcome.RunID] = i
		sent = append(sent, outcome.RunID, outcome.RunID)
	}
	latestRunID := sent[len(sent)-1]

	// 残キューを順に読み切る。キューが空になれば短い期限で Next が終了する
	// （heartbeat 間隔より短い期限なので heartbeat は混ざらない）。
	var drained []subagent.RunEvent
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		event, ok := sub.Next(ctx)
		cancel()
		if !ok {
			break
		}
		drained = append(drained, event)
		if len(drained) > subagent.RunSubscriptionBuffer*2 {
			t.Fatalf("読み切り対象が多すぎます: %d 件 drained=%+v", len(drained), drained)
		}
	}
	if len(drained) == 0 {
		t.Fatal("残キューが空です（snapshot が現れていません）")
	}

	// (1) snapshot が先頭に現れること。
	snapIdx := -1
	for i, event := range drained {
		if event.Name == subagent.RunSnapshotEvent {
			if snapIdx >= 0 {
				t.Fatalf("snapshot が複数回現れました: drained=%+v", drained)
			}
			snapIdx = i
		}
	}
	if snapIdx < 0 {
		t.Fatalf("snapshot が現れませんでした: drained=%+v", drained)
	}
	if snapIdx != 0 {
		t.Fatalf("snapshot の位置 = %d, want 先頭 (0): drained=%+v", snapIdx, drained)
	}
	snap, ok := drained[snapIdx].Payload.(subagent.RunSnapshot)
	if !ok {
		t.Fatalf("snapshot payload = %T, want subagent.RunSnapshot", drained[snapIdx].Payload)
	}
	// 満杯置換の snapshot は、旧キャッシュ（"seed" / 初回捕捉）ではなく
	// 置換時点で供給関数から再捕捉した最新の識別子でなければならない。
	// seq は初回捕捉で 1、満杯置換で 2 になる（changed 後続で再置換される場合はさらに進む）。
	if len(snap.Runs) != 1 || snap.Runs[0].ID == "" {
		t.Fatalf("snapshot payload = %+v, want 再捕捉 snapshot", snap)
	}
	if got := fmt.Sprintf("snap-%d", seq.Load()); snap.Runs[0].ID != got {
		t.Fatalf("置換 snapshot ID = %s, want 最新再捕捉値 %s（キャッシュのまま）", snap.Runs[0].ID, got)
	}

	// snapshot より前に残った changed（あれば）の最大発行順を控える。
	beforeMax := -1
	for _, event := range drained[:snapIdx] {
		if event.Name != subagent.RunChangedEvent {
			t.Fatalf("snapshot 前のイベント Name = %q, want changed", event.Name)
		}
		if idx := order[changedRunID(t, event)]; idx > beforeMax {
			beforeMax = idx
		}
	}

	// (2)(3) snapshot の後に残る changed は発行順の末尾連続区間であり、
	// snapshot より古い changed が逆転して残っていない（単調増加）。
	var after []string
	for _, event := range drained[snapIdx+1:] {
		if event.Name != subagent.RunChangedEvent {
			t.Fatalf("snapshot 後のイベント Name = %q, want changed: drained=%+v", event.Name, drained)
		}
		after = append(after, changedRunID(t, event))
	}
	if len(after) == 0 {
		t.Fatalf("snapshot 後に changed が残っていません: drained=%+v", drained)
	}
	// 末尾連続区間であること（古い changed が途中に混ざっていない）。
	tail := sent[len(sent)-len(after):]
	for i, runID := range after {
		if runID != tail[i] {
			t.Fatalf("snapshot 後の changed[%d] = %s, want 連投順序の末尾 %s（after=%v tail=%v）", i, runID, tail[i], after, tail)
		}
		if idx := order[runID]; idx <= beforeMax {
			t.Fatalf("snapshot より古い changed が逆転して残っています: run %s の発行順 %d <= snapshot 前の最大 %d", runID, idx, beforeMax)
		}
	}
	// 読み切った最終状態（最後に観測した changed）が真の最新 RunID と一致すること。
	if last := after[len(after)-1]; last != latestRunID {
		t.Fatalf("最後に観測した changed = %s, want 最新 RunID %s", last, latestRunID)
	}
}

// TestCreatePublishesChangedBeforeFinish は行作成（実行開始）時点で changed が届くことを確認する。
// これが無いと、右ペインは子完了時まで行を表示しない。
func TestCreatePublishesChangedBeforeFinish(t *testing.T) {
	f := newFixture(t)
	release := make(chan struct{})
	f.chat.push(step{text: "ブロック中の子", block: release})
	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()
	nextRunEvent(t, sub) // snapshot を読み切る

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.call(t.Context(), subagent.CallInput{
			Tasks: []subagent.Input{{Task: "調査してください", Label: "slow"}},
		}, nil)
	}()

	// 子がブロック中（未完了）でも、作成時の changed が届く。
	event := nextRunEvent(t, sub)
	if event.Name != subagent.RunChangedEvent {
		t.Fatalf("Name = %q, want changed（行作成時の発行）", event.Name)
	}
	runID := changedRunID(t, event)
	if runID == "" {
		t.Fatal("作成時 changed の run_id が空です")
	}
	// その時点で DB の行が running で読める（フロントの再取得が拾う状態）。
	runs := f.runs(t)
	found := false
	for _, run := range runs {
		if run.ID == runID {
			found = true
			if run.Status != "running" {
				t.Fatalf("作成直後の status = %q, want running", run.Status)
			}
		}
	}
	if !found {
		t.Fatalf("作成時の changed の run %s が DB にありません: %+v", runID, runs)
	}

	close(release)
	<-done

	// 完了時にもう 1 件 changed が届く。
	event = nextRunEvent(t, sub)
	if event.Name != subagent.RunChangedEvent || changedRunID(t, event) != runID {
		t.Fatalf("完了時イベント = %+v, want changed %s", event, runID)
	}
}

// TestRunHubFinalize は Finalize の冪等とクローズ後の即終了を確認する。
func TestRunHubFinalize(t *testing.T) {
	f := newFixture(t)
	sub := f.manager.SubscribeRuns(f.parent.ID())
	if err := f.manager.Finalize(t.Context()); err != nil {
		t.Fatalf("Finalize が失敗しました: %v", err)
	}
	if err := f.manager.Finalize(t.Context()); err != nil {
		t.Fatalf("Finalize 2回目が失敗しました: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, ok := sub.Next(ctx); ok {
		t.Fatal("Finalize 後の Next が ok=true を返しました")
	}
	late := f.manager.SubscribeRuns(f.parent.ID())
	ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
	defer cancel2()
	if _, ok := late.Next(ctx2); ok {
		t.Fatal("クローズ後 SubscribeRuns の Next が ok=true を返しました")
	}
	// Manager 未注入でも即終了購読が返る。
	closed := subagent.NewClosedRunSubscription()
	if _, ok := closed.Next(ctx2); ok {
		t.Fatal("NewClosedRunSubscription の Next が ok=true を返しました")
	}
}

// TestRunSubscriptionHeartbeat はアイドル時に heartbeat が返りキューを占有しないことを確認する。
func TestRunSubscriptionHeartbeat(t *testing.T) {
	f := newFixture(t)
	// 既定の間隔（2 秒）では遅いため、生成時 Options で短縮した Manager を作り直す。
	mgr := f.newManagerWith(subagent.Options{
		Startup: subagent.StartupLimits{
			MaxTasks:      8,
			TaskMaxChars:  20000,
			MaxConcurrent: 4,
		},
		RunHeartbeat: 100 * time.Millisecond,
	})
	f.manager = mgr
	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()
	nextRunEvent(t, sub) // snapshot

	start := time.Now()
	event := nextRunEvent(t, sub)
	if event.Name != subagent.RunHeartbeatEvent {
		t.Fatalf("Name = %q, want heartbeat", event.Name)
	}
	if _, ok := event.Payload.(subagent.RunHeartbeat); !ok {
		t.Fatalf("heartbeat Payload = %T, want subagent.RunHeartbeat", event.Payload)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("heartbeat が早く返りました: %v", elapsed)
	}
	// heartbeat の後も changed が届く（キューを占有していない）。
	outcome := runOnce(t, f, "x", "子")
	changed := nextRunEvent(t, sub)
	if changed.Name != subagent.RunChangedEvent || changedRunID(t, changed) != outcome.RunID {
		t.Fatalf("heartbeat 後のイベント = %+v, want changed %s", changed, outcome.RunID)
	}
}

// TestMarkNotifiedPublishesChanged は通知確定で changed が届くことを確認する。
// unnotified 件数は確定で減るため、発行しないと未読バッジが消えない。
func TestMarkNotifiedPublishesChanged(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "調査結果"})

	res, err := f.call(t.Context(), subagent.CallInput{Tasks: []subagent.Input{{Task: "調べて"}}, Async: true}, nil)
	if err != nil {
		t.Fatalf("async 起動に失敗しました: %v", err)
	}
	oc := res.Outcomes[0]
	if err := f.runMgr.WaitTurn(t.Context(), oc.ChildTurnID); err != nil {
		t.Fatalf("終端待ちに失敗しました: %v", err)
	}

	sub := f.manager.SubscribeRuns(f.parent.ID())
	defer sub.Cancel()
	nextRunEvent(t, sub) // snapshot を読み切る

	// 通知確定（追記成功後）で changed が 1 件届く。
	if _, err := f.manager.MarkNotified(t.Context(), []string{oc.RunID}); err != nil {
		t.Fatalf("MarkNotified に失敗しました: %v", err)
	}
	event := nextRunEvent(t, sub)
	if event.Name != subagent.RunChangedEvent || changedRunID(t, event) != oc.RunID {
		t.Fatalf("MarkNotified 後のイベント = %+v, want changed %s", event, oc.RunID)
	}
	// その時点で DB の未通知は解消している（フロント再取得でバッジが消える状態）。
	if pending := f.manager.PendingNotifications(t.Context(), f.parent.ID()); len(pending) != 0 {
		t.Fatalf("確定後の pending = %+v, want 空", pending)
	}

	// 2 回目は確定が増えないため発行しない（heartbeat 以外が届かない）。
	if n, err := f.manager.MarkNotified(t.Context(), []string{oc.RunID}); err != nil || n != 0 {
		t.Fatalf("MarkNotified（2 回目） = %d, %v, want 0, nil", n, err)
	}
	// Next は heartbeat 間隔（2 秒）でも起きるため、その間は changed が来ないことを確認する。
	ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
	defer cancel()
	event2, ok := sub.Next(ctx)
	if !ok || event2.Name != subagent.RunHeartbeatEvent {
		t.Fatalf("2 回目の確定後のイベント = %+v (ok=%v), want heartbeat", event2, ok)
	}
}

// TestRunSubscriptionCancel は Cancel で購読者数が戻ることを確認する。
func TestRunSubscriptionCancel(t *testing.T) {
	f := newFixture(t)
	sub := f.manager.SubscribeRuns(f.parent.ID())
	if got := f.manager.RunSubscriberCount(f.parent.ID()); got != 1 {
		t.Fatalf("購読者数 = %d, want 1", got)
	}
	if got := f.manager.RunSubscriberCount("no-such-parent"); got != 0 {
		t.Fatalf("購読者数（未知親） = %d, want 0", got)
	}
	sub.Cancel()
	if got := f.manager.RunSubscriberCount(f.parent.ID()); got != 0 {
		t.Fatalf("Cancel 後の購読者数 = %d, want 0", got)
	}
	sub.Cancel() // 冪等
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, ok := sub.Next(ctx); ok {
		t.Fatal("Cancel 後の Next が ok=true を返しました")
	}
}
