package subagent

import (
	"context"
	"sync"
	"time"
)

// 親セッション単位の横断配信イベント名とバッファ（run.Manager の横断ハブと同型）。
const (
	// RunSnapshotEvent は購読開始時と満杯置換時に送る snapshot イベント。
	RunSnapshotEvent = "snapshot"
	// RunChangedEvent は run の確定（store.finish 成功）で送る changed イベント。
	RunChangedEvent = "changed"
	// RunHeartbeatEvent はアイドル時に Next から返す heartbeat イベント。
	RunHeartbeatEvent = "heartbeat"
	// RunSubscriptionBuffer は横断購読 1 件あたりのイベント数。
	RunSubscriptionBuffer = 16
	// RunHeartbeatInterval は無音時の heartbeat 間隔の既定値（横断ハブの 10 秒とは別物）。
	RunHeartbeatInterval = 2 * time.Second
)

// RunEvent は横断購読者へ配信する 1 イベント。Payload は JSON 化される値。
//
// snapshot イベントの Payload は RunSnapshot（chat.SubagentsView と同形 JSON）。
type RunEvent struct {
	ParentSessionID string
	RunID           string
	Name            string
	Payload         any
}

// RunSnapshotRow は snapshot の行要素。JSON は chat.SubagentRunRow と同形
// （フィールド名・省略規則を SubagentsView に揃える。§5.1）。
type RunSnapshotRow struct {
	ID             string     `json:"id"`
	Async          bool       `json:"async"`
	Name           string     `json:"name"`
	Preset         string     `json:"preset,omitempty"`
	Label          string     `json:"label,omitempty"`
	Task           string     `json:"task"`
	Provider       string     `json:"provider"`
	Model          string     `json:"model"`
	Status         string     `json:"status"`
	Error          *string    `json:"error,omitempty"`
	Calls          int        `json:"calls"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
	ElapsedMS      int64      `json:"elapsed_ms"`
	ChildSessionID string     `json:"child_session_id"`
}

// RunSnapshot は snapshot ペイロード。JSON は chat.SubagentsView と同形
// （{runs:[...], unnotified:N}）になる専用構造体（§5.1）。
//
// subagent から chat は import できないため、chat 側が SubagentsView を
// 本型へ変換して供給関数（SetRunSnapshotFunc）から返す。
type RunSnapshot struct {
	Runs       []RunSnapshotRow `json:"runs"`
	Unnotified int              `json:"unnotified"`
}

// RunChanged は changed イベントのペイロード。
type RunChanged struct {
	RunID string `json:"run_id"`
}

// RunHeartbeat は横断購読の heartbeat イベント。空なので {} になる。
type RunHeartbeat struct{}

// emptyRunSnapshot は供給失敗・未注入時の空ビュー snapshot。
func emptyRunSnapshot() RunSnapshot {
	return RunSnapshot{Runs: []RunSnapshotRow{}}
}

// captureRunSnapshotLocked は snapshot 供給関数を 1 回だけ呼んで捕捉する。
//
// 呼び出し側が runSubsMu 保持中に呼ぶ前提（捕捉と登録・置換を同一臨界区間で原子化する）。
// 供給関数は runSubsMu を取り直すような再入をしてはならない。
// 未注入・失敗時は空ビュー snapshot を返す。
func (m *Manager) captureRunSnapshotLocked(parentID string) RunSnapshot {
	fn := m.snapshotFunc
	if fn == nil {
		return emptyRunSnapshot()
	}
	// 通知スナップショットは購読登録や publish から呼ばれ、呼び出し元の要求文脈を持たない
	// （runSubsMu 保持中の短い DB 読み取り）。キャンセルを継承しない独立した文脈を使う。
	snapshot, err := fn(context.Background(), parentID)
	if err != nil {
		return emptyRunSnapshot()
	}
	if snapshot.Runs == nil {
		snapshot.Runs = []RunSnapshotRow{}
	}
	return snapshot
}

// SetRunSnapshotFunc は snapshot 供給関数を差し替える（chat 側が配線時に 1 回だけ呼ぶ）。
//
// 供給関数は runSubsMu 保持中に SubscribeRuns / 満杯置換から呼ばれるため、
// Manager のハブ状態を触る再入をしてはならない。nil を渡すと未注入（空ビュー）に戻る。
func (m *Manager) SetRunSnapshotFunc(fn func(ctx context.Context, parentID string) (RunSnapshot, error)) {
	if m == nil {
		return
	}
	m.runSubsMu.Lock()
	m.snapshotFunc = fn
	m.runSubsMu.Unlock()
}

// SubscribeRuns は親セッション単位の横断購読を登録し、snapshot をキューへ直接 1 件積む。
//
// snapshot の捕捉（供給関数の呼び出し）と購読登録は同一の runSubsMu 臨界区間で原子的に行うため、
// 捕捉後に確定（publishRunChanged）が挟まって changed が捨てられることはない（§5.1）。
// ハブが閉じている場合は即座に終了した購読を返す。Manager が nil のときも同様。
func (m *Manager) SubscribeRuns(parentID string) *RunSubscription {
	if m == nil {
		return NewClosedRunSubscription()
	}
	sub := &RunSubscription{
		parentID: parentID,
		signal:   make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	sub.manager = m
	m.runSubsMu.Lock()
	if m.runHubClosed {
		m.runSubsMu.Unlock()
		sub.close()
		return sub
	}
	// runSubsMu 保持中に供給関数を 1 回だけ呼んで捕捉し、登録までを原子化する。
	snapshot := m.captureRunSnapshotLocked(parentID)
	if m.runSubs == nil {
		m.runSubs = map[string]map[*RunSubscription]struct{}{}
	}
	sub.queue = append(sub.queue, RunEvent{ParentSessionID: parentID, Name: RunSnapshotEvent, Payload: snapshot})
	subs := m.runSubs[parentID]
	if subs == nil {
		subs = map[*RunSubscription]struct{}{}
		m.runSubs[parentID] = subs
	}
	subs[sub] = struct{}{}
	m.runSubsMu.Unlock()
	return sub
}

// NewClosedRunSubscription は即座に終了した購読（Next が即 false）を返す。
//
// service 層が Manager 未注入（subagents == nil）のときにも使えるよう、
// ハブを持たない即終了購読を作る専用コンストラクタ（§5.1）。
func NewClosedRunSubscription() *RunSubscription {
	sub := &RunSubscription{
		signal: make(chan struct{}, 1),
		done:   make(chan struct{}),
	}
	sub.close()
	return sub
}

// publishRunChanged は該当親の購読者キューへ changed を非ブロッキングで積む。
// ロック順序は runSubsMu → 購読者 mu の一方向に固定する。
// 満杯置換用の snapshot は、置換が実際に必要な購読者がいる場合のみ、
// runSubsMu 保持中に供給関数でその時点のものを捕捉する（キャッシュは持たない。§5.1）。
func (m *Manager) publishRunChanged(parentID, runID string) {
	if m == nil {
		return
	}
	event := RunEvent{ParentSessionID: parentID, RunID: runID, Name: RunChangedEvent, Payload: RunChanged{RunID: runID}}
	m.runSubsMu.Lock()
	subs := m.runSubs[parentID]
	if len(subs) == 0 {
		m.runSubsMu.Unlock()
		return
	}
	snapshot := emptyRunSnapshot()
	for sub := range subs {
		if sub.isFull() {
			// 満杯置換用の snapshot を runSubsMu 保持中に 1 回だけ捕捉する。
			snapshot = m.captureRunSnapshotLocked(parentID)
			break
		}
	}
	for sub := range subs {
		sub.push(event, snapshot)
	}
	m.runSubsMu.Unlock()
}

// unsubscribeRun は横断購読を解除する。
func (m *Manager) unsubscribeRun(sub *RunSubscription) {
	if m == nil {
		sub.close()
		return
	}
	m.runSubsMu.Lock()
	if subs, ok := m.runSubs[sub.parentID]; ok {
		delete(subs, sub)
		if len(subs) == 0 {
			delete(m.runSubs, sub.parentID)
		}
	}
	m.runSubsMu.Unlock()
	sub.close()
}

// closeRunHub は横断ハブを冪等に閉じ、全購読を終了させる。一度閉じたら再開しない。
func (m *Manager) closeRunHub() {
	if m == nil {
		return
	}
	m.runSubsMu.Lock()
	if m.runHubClosed {
		m.runSubsMu.Unlock()
		return
	}
	m.runHubClosed = true
	subs := make([]*RunSubscription, 0)
	for _, set := range m.runSubs {
		for sub := range set {
			subs = append(subs, sub)
		}
	}
	m.runSubs = map[string]map[*RunSubscription]struct{}{}
	m.runSubsMu.Unlock()
	for _, sub := range subs {
		sub.close()
	}
}

// Finalize は横断ハブを閉じる。親の run.Manager.Finalize へ compose する前提の公開 API。
// 冪等で、生成 goroutine は持たないため待ち合わせは無い。
//
// service 層への配線（chat.Service.Finalize への相乗り）は本フェーズでは行わず、
// Phase 2（計画書 §5.3）で実施する。
func (m *Manager) Finalize(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.closeRunHub()
	return nil
}

// RunSubscriberCount は親セッション単位の横断購読者数を返す（テスト・診断用）。
func (m *Manager) RunSubscriberCount(parentID string) int {
	if m == nil {
		return 0
	}
	m.runSubsMu.Lock()
	defer m.runSubsMu.Unlock()
	return len(m.runSubs[parentID])
}

// RunSubscription は親セッション単位の横断購読 1 件。Next はキューが空のアイドル時に heartbeat を返す。
type RunSubscription struct {
	manager  *Manager
	parentID string
	mu       sync.Mutex
	queue    []RunEvent
	closed   bool
	signal   chan struct{}
	done     chan struct{}
	once     sync.Once
}

// Next は次のイベントを返す。リクエスト ctx の終了、Cancel、ハブクローズの
// いずれでも速やかに終了する。heartbeat はキューに積まず、アイドル時にタイマで
// ここから返す（常駐 goroutine は設けない）。間隔は Manager 生成時に決まる。
func (s *RunSubscription) Next(ctx context.Context) (RunEvent, bool) {
	heartbeat := RunHeartbeatInterval
	if s.manager != nil && s.manager.runHeartbeat > 0 {
		heartbeat = s.manager.runHeartbeat
	}
	timer := time.NewTimer(heartbeat)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return RunEvent{}, false
		}
		if len(s.queue) > 0 {
			event := s.queue[0]
			s.queue[0] = RunEvent{}
			s.queue = s.queue[1:]
			s.mu.Unlock()
			return event, true
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return RunEvent{}, false
		case <-s.done:
			return RunEvent{}, false
		case <-s.signal:
		case <-timer.C:
			return RunEvent{ParentSessionID: s.parentID, Name: RunHeartbeatEvent, Payload: RunHeartbeat{}}, true
		}
	}
}

// Cancel は購読を解除する。生成には影響しない。冪等。
func (s *RunSubscription) Cancel() {
	if s.manager != nil {
		s.manager.unsubscribeRun(s)
		return
	}
	s.close()
}

// isFull は購読者キューが満杯（置換が必要）かどうかを返す。
func (s *RunSubscription) isFull() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && len(s.queue) >= RunSubscriptionBuffer
}

// push は購読者キューへ積む。満杯なら「その時点の snapshot」1件に置換し、
// 現在イベントを後ろに必ず付ける。発行側が runSubsMu 保持中に呼ぶため、snapshot 捕捉と
// キュー置換は同一臨界区間で原子的に行われる。
func (s *RunSubscription) push(event RunEvent, snapshot RunSnapshot) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.queue) >= RunSubscriptionBuffer {
		s.queue = []RunEvent{{ParentSessionID: event.ParentSessionID, Name: RunSnapshotEvent, Payload: snapshot}, event}
	} else {
		s.queue = append(s.queue, event)
	}
	s.mu.Unlock()
	s.notify()
}

// close は購読を閉じ、待機中の Next を起こす。未送信キューは捨てる。冪等。
func (s *RunSubscription) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.once.Do(func() { close(s.done) })
	s.notify()
}

// notify は待機中の Next を起こす。
func (s *RunSubscription) notify() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}
