// Package run は Web のターン生成を HTTP リクエストから切り離して実行する。
//
// 生成はアプリ寿命 context から派生した goroutine が所有し、SSE の切断は購読解除だけを
// 意味する（R-WEB-7）。購読は turn_id 単位で、再接続時は保持している本文とツール状態を
// snapshot で戻してから差分を続ける（R-WEB-8）。購読バッファは 256 イベントで、溢れた
// 購読は snapshot へ切り替えて取りこぼしを回復する（R-WEB-9）。
package run

import (
	"cmp"
	"context"
	"errors"
	"html/template"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"freeman/internal/agent"
	"freeman/internal/apperr"
	"freeman/internal/logx"
	"freeman/internal/session"
)

// 購読・heartbeat・部分保存の既定値。
const (
	// SubscriptionBuffer は 1 購読あたりのイベント数（R-WEB-9）。
	SubscriptionBuffer = 256
	// ActiveSubscriptionBuffer は横断購読 1 件あたりのイベント数。
	// 発生はターン開始/終了のみで同時実行数は有界なため 16 程度に抑える。
	ActiveSubscriptionBuffer = 16
	// ReplayBufferEvents は replay 用リングバッファの件数上限（§5.4）。
	ReplayBufferEvents = 1024
	// ReplayBufferBytes は replay 用リングバッファの概算バイト上限（§5.4）。
	ReplayBufferBytes = 4 << 20
	// FinishedRetention は終了した run を replay 用に保持する期間（§5.4）。
	FinishedRetention = 10 * time.Minute
	// FinishedRetentionMax は保持する終了 run の件数上限（§5.4）。
	FinishedRetentionMax = 32
	// FinishedRetentionBytes は保持する終了 run の概算バイト上限（§5.4）。
	FinishedRetentionBytes = 64 << 20
	// DefaultHeartbeat は無音時の heartbeat 間隔（§4.13.3）。
	DefaultHeartbeat = 10 * time.Second
	// DefaultPartialInterval は assistant 本文の部分保存の間隔（R-SES-4）。
	DefaultPartialInterval = 2 * time.Second
	// DefaultPartialBytes は assistant 本文の部分保存のバイト閾値（R-SES-4）。
	DefaultPartialBytes = 2048
)

// 利用者向けメッセージ。
const (
	// msgRunLimit は同時実行上限の超過（R-WEB-10）。
	msgRunLimit = "同時に実行できるターン数の上限に達しました。実行中のターンが終わるか停止してから再試行してください。"
	// msgSessionBusy は同一セッションの二重送信（R-SES-7）。
	msgSessionBusy = "このセッションでは既にターンが実行中です。完了するか停止してから再試行してください。"
	// msgUnexpected は panic などで生成を継続できなくなったときの文言。
	msgUnexpected = "ターンの生成中に予期しないエラーが発生しました。再試行してください。"
)

// 生成を開始できない理由。
var (
	// ErrRunLimit は同時実行上限の超過（429）。
	ErrRunLimit = apperr.New(apperr.KindRunLimit, msgRunLimit, nil)
	// ErrSessionBusy は同一セッションの二重送信（409）。
	ErrSessionBusy = apperr.New(apperr.KindConflict, msgSessionBusy, nil)
)

// SSE のイベント名（§4.13.3）。
const (
	EventMeta     = "meta"
	EventSnapshot = "snapshot"
	EventDelta    = "delta"
	EventTool     = "tool"
	EventPhase    = "phase"
	EventStatus   = "status"
	EventUsage    = "usage"
	// EventInject は差し込みを受け付けたことを伝える。表示の重複を避けるため、
	// 実体は次のモデル呼び出し前に追記される。
	// 画面は受け付け直後は保留中として出し、EventInjectApplied で本編へ確定させる。
	EventInject = "inject"
	// EventInjectApplied は差し込みが transcript へ取り込まれたことを伝える。
	EventInjectApplied = "inject_applied"
	EventDone          = "done"
	EventError         = "error"
	// EventSessionCreated は session_new で新しいセッションが作られた通知。
	// UI は新しいセッションへ切り替える。
	EventSessionCreated = "session_created"
)

// 横断購読（実行中ターン一覧）のイベント名。ターン側とは名前空間が別接続上にあるため
// ワイヤー値は "snapshot"/"started"/"finished"/"heartbeat"。
// 定数名はターン側の EventSnapshot 等と衝突しないよう別名にする。
const (
	ActiveSnapshotEvent        = "snapshot"
	ActiveStartedEvent         = "started"
	ActiveFinishedEvent        = "finished"
	ActiveHeartbeatEvent       = "heartbeat"
	ActiveSessionsChangedEvent = "sessions_changed"
)

// heartbeat のコメント行。
const commentHeartbeat = "heartbeat"

// ターンステータス。確定値は repository.TurnStatus と同じ文字列を使う。
const (
	// StatusRunning は実行中。
	StatusRunning = "running"
	// StatusError は異常終了・中断。
	StatusError = "error"
)

// ターンの処理段階。agent の段階と文字列を揃える（画面表示用）。
const (
	// PhasePreparing はモデル呼び出しの準備中。
	PhasePreparing = "preparing"
	// PhaseModel はモデルと通信中。
	PhaseModel = "model"
	// PhaseTool はツール実行中。
	PhaseTool = "tool"
)

// Event は購読者へ配信する 1 イベント。Comment が空でなければ SSE のコメント行として送る。
// Seq は run 内で broadcast のたびに採番する連番（リングバッファ・replay 用）。
// 合成イベント（subscribe 時の snapshot 等）は 0 のまま。
type Event struct {
	Name    string
	Payload any
	Comment string
	Seq     int64
}

// ID は SSE の id: 行に出す値を返す。Seq が無ければ空（id 行を出さない）。
func (e Event) ID() string {
	if e.Seq <= 0 {
		return ""
	}
	return strconv.FormatInt(e.Seq, 10)
}

// Meta は meta イベントのペイロード（§4.13.3）。
type Meta struct {
	EventSeq int64  `json:"event_seq,omitempty"`
	TurnID   string `json:"turn_id"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	// Title はターン開始時点のセッションタイトル。
	// 会話欄だけを再描画する画面は、この値でヘッダーを更新する（R-SES-9）。
	Title     string    `json:"title,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

// TurnState は snapshot に入れるターンの状態。
type TurnState struct {
	ID     string `json:"id"`
	Seq    int    `json:"seq"`
	Status string `json:"status"`
}

// ToolState は tool イベントと snapshot のツール状態（§4.13.3）。
type ToolState struct {
	EventSeq int64  `json:"event_seq,omitempty"`
	State    string `json:"state"`
	// ToolCallID は開始と完了を対応付けるためのモデルの呼び出し ID。
	// メタツール（tool_invoke）経由では完了時の Name が対象ツール名へ変わるため、
	// 名前だけでは同じ実行を特定できない。
	ToolCallID string `json:"tool_call_id,omitempty"`
	Name       string `json:"name"`
	Message    string `json:"message"`
	// Kind は表示用の種別（検索 / 読取 / 実行 / 編集 / 書込）。
	Kind       string     `json:"kind,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	DurationMS *int64     `json:"duration_ms,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	// Output は完了イベントのツール結果本文。session_new の作成通知など機械可読な結果を UI が拾うために使う。
	Output string `json:"output,omitempty"`
	// Attachments はツールが生成し添付へ保存した画像。
	// サブエージェントの子ターンでも同じ変換で配信され、子セッション画面の
	// ToolRun が同じ reducer で描画する（原本は GET /attachments/:id）。
	Attachments []InjectedAttachment `json:"attachments,omitempty"`
}

// ActiveTurn は横断購読で配信する実行中ターンの情報。
type ActiveTurn struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	StartedAt time.Time `json:"started_at"`
}

// ActiveSnapshot は横断購読の snapshot イベント（実行中ターン一覧。 started_at 順）。
type ActiveSnapshot struct {
	Sessions []ActiveTurn `json:"sessions"`
}

// ActiveStarted は横断購読の started イベント。
type ActiveStarted struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	StartedAt time.Time `json:"started_at"`
}

// ActiveFinished は横断購読の finished イベント。
type ActiveFinished struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
}

// SessionsChanged は横断購読の sessions_changed イベント。
// 内容は通知のみで、正は DB の一覧である。
// Change は created / renamed / deleted / restored のいずれか。
type SessionsChanged struct {
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"`
	ParentID  string `json:"parent_id,omitempty"`
	Change    string `json:"change"`
}

// セッション一覧の変化種別。
const (
	SessionsCreated  = "created"
	SessionsRenamed  = "renamed"
	SessionsDeleted  = "deleted"
	SessionsRestored = "restored"
)

// ActiveHeartbeat は横断購読の heartbeat イベント。空なので {} になる。
type ActiveHeartbeat struct{}

// Snapshot は snapshot イベントのペイロード（R-WEB-8）。
type Snapshot struct {
	EventSeq int64      `json:"event_seq,omitempty"`
	Text     string     `json:"text"`
	Tool     *ToolState `json:"tool,omitempty"`
	Turn     TurnState  `json:"turn"`
	// Phase は再接続時にも現在の段階を表示するための処理段階。
	Phase string `json:"phase,omitempty"`
	// PendingInjects はモデルへ未取り込みの差し込み。画面は保留中として出し、
	// 本編の順序へは inject_applied で確定させる。再接続時もここから復元する。
	PendingInjects []Injected `json:"pending_injects,omitempty"`
	// SessionCostLabel はセッション累計コストの表示文字列。再接続時も途中経過を復元する。
	SessionCostLabel string `json:"session_cost_label,omitempty"`
}

// Phase は phase イベントのペイロード。入力欄下の実行中表示を切り替える。
type Phase struct {
	EventSeq int64  `json:"event_seq,omitempty"`
	Phase    string `json:"phase"`
}

// Status は status イベントのペイロード（§4.13.3 / R-STS-4）。
//
// 数値の context_tokens / context_window は HTTP API の usage と同じ snake_case で、
// リモート監視向け。既存の表示用ラベル（camelCase）は Web UI がそのまま使う。
type Status struct {
	EventSeq int64 `json:"event_seq,omitempty"`
	Turn     int   `json:"turn"`
	// ContextTokens は直前のモデル呼び出しの入出力合計。
	ContextTokens int `json:"context_tokens"`
	// ContextWindow はモデルの文脈長。不明なら 0。
	ContextWindow int    `json:"context_window"`
	ContextLabel  string `json:"contextLabel"`
	// ContextPercentLabel は文脈長に対する使用率（例: 21%）。文脈長が不明なら空。
	ContextPercentLabel string `json:"contextPercentLabel"`
	// CachedLabel は直前呼び出しのキャッシュ読取（例: 38.4k）。
	CachedLabel string `json:"cachedLabel,omitempty"`
	// CachedHitLabel は直前呼び出しの入力に対するキャッシュ読取率（例: 91%）。
	CachedHitLabel string `json:"cachedHitLabel,omitempty"`
	// CostLabel はセッション累計コストの表示文字列。実行中も右パネルを更新するために載せる。
	CostLabel string `json:"costLabel,omitempty"`
}

// Delta は delta イベントのペイロード。
type Delta struct {
	EventSeq int64  `json:"event_seq,omitempty"`
	Text     string `json:"text"`
}

// Injected は inject イベントのペイロード。受け付けた差し込みの本文を載せる。
type Injected struct {
	EventSeq    int64                `json:"event_seq,omitempty"`
	InjectID    string               `json:"inject_id,omitempty"`
	Text        string               `json:"text"`
	Attachments []InjectedAttachment `json:"attachments,omitempty"`
}

// WithEventSeq はSSEイベント連番を設定した差込ペイロードを返す。
func (p Injected) WithEventSeq(seq int64) any {
	p.EventSeq = seq
	return p
}

// InjectApplied は inject_applied イベントのペイロード。transcript へ
// 取り込み済みの差し込みIDを載せる。画面は保留中表示を本編の順序へ確定させる。
type InjectApplied struct {
	EventSeq  int64    `json:"event_seq,omitempty"`
	InjectIDs []string `json:"inject_ids"`
}

// WithEventSeq はSSEイベント連番を設定した取り込み完了ペイロードを返す。
func (p InjectApplied) WithEventSeq(seq int64) any {
	p.EventSeq = seq
	return p
}

// InjectedAttachment は差込イベントで画面へ渡す添付メタデータ。
type InjectedAttachment struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Filename string `json:"filename"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

// SessionCreated は session_created イベントのペイロード。
type SessionCreated struct {
	EventSeq int64 `json:"event_seq,omitempty"`
	// SessionID は作られた新しいセッションの ID。
	SessionID string `json:"session_id"`
	// Mode は session_new のモード（create / fork / run）。
	Mode string `json:"mode,omitempty"`
}

// Usage は usage / done イベントのペイロード（§4.13.3 / R-CST-4）。
type Usage struct {
	EventSeq         int64    `json:"event_seq,omitempty"`
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	CachedTokens     int      `json:"cached_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	Cost             *float64 `json:"cost"`
	CostKnown        bool     `json:"cost_known"`
	// ContextTokens は直前のモデル呼び出しの入出力合計。
	ContextTokens int `json:"context_tokens"`
	// ContextWindow はモデルの文脈長。不明なら 0。
	ContextWindow int `json:"context_window"`
	// SessionCostLabel はセッション累計コストの表示文字列（過去ターン＋当該ターンの累計）。
	// cost はターン累計のためそのままではフッター表示に使えない。
	SessionCostLabel string `json:"session_cost_label,omitempty"`
}

// hasUsage は利用量として表示する値が 1 つでもあるかを返す。
//
// モデルを呼ぶ前に失敗したターンは全項目がゼロでコストも不明になる。そのまま配信すると
// フッターの既知コストが $? に置き換わってしまう。
func (u Usage) hasUsage() bool {
	return u.PromptTokens != 0 || u.CompletionTokens != 0 || u.CachedTokens != 0 ||
		u.CacheWriteTokens != 0 || u.CostKnown || u.Cost != nil
}

// Done は done イベントのペイロード（§4.13.3 / R-CST-4）。
type Done struct {
	EventSeq int64  `json:"event_seq,omitempty"`
	Status   string `json:"status"`
	Summary  string `json:"summary"`
	// Usage はターン全体の合算利用量（R-CST-4）。
	Usage Usage `json:"usage"`
}

// Failed は error イベントのペイロード（§4.13.3）。
type Failed struct {
	EventSeq int64  `json:"event_seq,omitempty"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

// Outcome は 1 ターンの実行結果。Exec が返す。
type Outcome struct {
	// Status は確定したターンステータス。空なら error として扱う。
	Status string
	// Summary は done に載せる 1 行要約。
	Summary string
	// Error は失敗・停止の理由。空なら成功。
	Error string
	// Usage はターン全体の合算利用量。
	Usage Usage
}

// StartInput は 1 ターンの生成入力。
type StartInput struct {
	// TurnID は購読キー。必須。
	TurnID string
	// SessionID は二重送信の判定キー。必須。
	SessionID string
	// Meta はターン開始時に配信する情報。
	Meta Meta
	// Turn は snapshot に入れるターンの状態。
	Turn TurnState
	// SavePartial は assistant 本文の部分保存（R-SES-4）。nil なら保存しない。
	SavePartial func(ctx context.Context, text string) error
	// Exec は 1 ターンの生成を実行する。ctx はアプリ寿命から派生し、Stop でキャンセルされる。
	Exec func(ctx context.Context, emitter *Emitter) Outcome
}

// Options は Manager の生成入力。
type Options struct {
	// Base はアプリ寿命 context。Run はここから派生する（R-WEB-7）。
	Base context.Context
	// MaxConcurrent は同時 Run の上限。0 以下なら 1。
	MaxConcurrent int
	// Heartbeat は heartbeat の間隔。0 以下なら DefaultHeartbeat。
	Heartbeat time.Duration
	// PartialInterval は部分保存の間隔。0 以下なら DefaultPartialInterval。
	PartialInterval time.Duration
	// PartialBytes は部分保存のバイト閾値。0 以下なら DefaultPartialBytes。
	PartialBytes int
	// Logger は警告の出力先。nil なら slog.Default。
	Logger *slog.Logger
	// OnFinish は Run の終端確定後に呼ぶ。追記キューの起動に使う（R-AGT-10）。
	// Run の登録とセッションの実行中フラグを外した後に呼ぶため、ここから次の Run を
	// 開始できる。nil なら何もしない。
	OnFinish func(sessionID string)
	// FinishedRetention は終了 run を replay 用に保持する期間。0 以下なら既定値。
	// テストで短い値を注入する。
	FinishedRetention time.Duration
}

// Manager はターン生成を所有し、購読・停止・終端確定待ちを提供する。
type Manager struct {
	base     context.Context
	sem      chan struct{}
	mu       sync.Mutex
	runs     map[string]*run
	sessions map[string]string
	// finished は終了後も replay 用に保持する run（m.mu 管理）。finishedOrder は終了順。
	finished      map[string]*run
	finishedOrder []string
	// finishedRetention は終了 run の保持期間（Options.FinishedRetention か既定値）。
	finishedRetention time.Duration
	// actives は横断購読の正本。sessions と並設し、m.mu 管理。
	actives map[string]ActiveTurn
	// activeSubs は横断購読者の集合。m.mu 管理。
	activeSubs map[*ActiveSubscription]struct{}
	// hubClosed は一度閉じたら再開しない。m.mu 管理。
	hubClosed bool
	logger    *slog.Logger
	heartbeat time.Duration
	interval  time.Duration
	bytes     int
	onFinish  func(sessionID string)
}

// New は Manager を生成する。
func New(opts Options) *Manager {
	base := opts.Base
	if base == nil {
		base = context.Background()
	}
	maxConcurrent := opts.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	heartbeat := opts.Heartbeat
	retention := opts.FinishedRetention
	if retention <= 0 {
		retention = FinishedRetention
	}
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeat
	}
	interval := opts.PartialInterval
	if interval <= 0 {
		interval = DefaultPartialInterval
	}
	partialBytes := opts.PartialBytes
	if partialBytes <= 0 {
		partialBytes = DefaultPartialBytes
	}
	return &Manager{
		base:              base,
		sem:               make(chan struct{}, maxConcurrent),
		runs:              map[string]*run{},
		sessions:          map[string]string{},
		finished:          map[string]*run{},
		finishedRetention: retention,
		actives:           map[string]ActiveTurn{},
		activeSubs:        map[*ActiveSubscription]struct{}{},
		logger:            logx.Or(opts.Logger),
		heartbeat:         heartbeat,
		interval:          interval,
		bytes:             partialBytes,
		onFinish:          opts.OnFinish,
	}
}

// Start はターン生成をバックグラウンドで開始する。
//
// 同時実行上限を超えたら ErrRunLimit（429）、同一セッションで実行中なら
// ErrSessionBusy（409）を返す。
func (m *Manager) Start(in StartInput) error {
	if err := m.base.Err(); err != nil {
		return errors.New("サーバが終了処理中のためターンを開始できません")
	}
	// 同一セッションの二重送信は、同時実行上限より先に 409 として返す（R-SES-7）。
	m.mu.Lock()
	_, busy := m.sessions[in.SessionID]
	m.mu.Unlock()
	if busy {
		return ErrSessionBusy
	}
	select {
	case m.sem <- struct{}{}:
	default:
		return ErrRunLimit
	}

	m.mu.Lock()
	if _, busy := m.sessions[in.SessionID]; busy {
		m.mu.Unlock()
		<-m.sem
		return ErrSessionBusy
	}
	ctx, cancel := context.WithCancel(m.base)
	current := &run{
		manager: m,
		in:      in,
		cancel:  cancel,
		subs:    map[*Subscription]struct{}{},
		done:    make(chan struct{}),
		savedAt: time.Now(),
		meta:    in.Meta,
		turn:    in.Turn,
	}
	m.runs[in.TurnID] = current
	m.sessions[in.SessionID] = in.TurnID
	// 横断購読: actives への登録と同時に started を発行する（同一臨界区間で原子的に）。
	startedAt := in.Meta.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now()
	}
	turn := ActiveTurn{SessionID: in.SessionID, TurnID: in.TurnID, StartedAt: startedAt}
	m.actives[in.SessionID] = turn
	m.publishActiveLocked(Event{Name: ActiveStartedEvent, Payload: ActiveStarted(turn)})
	m.mu.Unlock()

	go current.run(ctx)
	return nil
}

// Subscribe は実行中のターンへ購読する。実行が終わっていれば ok は false。
func (m *Manager) Subscribe(turnID string) (*Subscription, bool) {
	// -1 は replay しない従来購読（snapshot から始める）。
	return m.SubscribeAfter(turnID, -1)
}

// SubscribeAfter は after より後のイベントを replay して購読する（§4.7 / §5.4）。
//
// 実行中ならその run に購読する。after が負なら従来どおり snapshot からの購読。
// after が 0 以上なら ring から続きを replay し、終了済みでも保持期間内なら読める。
func (m *Manager) SubscribeAfter(turnID string, after int64) (*Subscription, bool) {
	now := time.Now()
	m.mu.Lock()
	current, ok := m.runs[turnID]
	if !ok {
		current, ok = m.finished[turnID]
		if ok {
			// 保持期間を過ぎた run は購読時に捨てる（終了が続かないと prune が走らないため）。
			current.mu.Lock()
			expired := now.Sub(current.finishedAt) > m.finishedRetention
			current.mu.Unlock()
			if expired {
				delete(m.finished, turnID)
				current, ok = nil, false
			}
		}
	}
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return current.subscribeAfter(after)
}

// ActiveCount は実行中のターン数を返す（/options の MCP 更新の 409 判定に使う）。
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.runs)
}

// Has はターンの生成が実行中かを返す。
func (m *Manager) Has(turnID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.runs[turnID]
	return ok
}

// Available はターンを開始できる状態かを返す。
//
// 同一セッションが実行中でなく、同時実行枠にも空きがあるときだけ true。開始を試す前に
// 確かめることで、ターン行と user メッセージを作ってから失敗するのを避ける（R-AGT-10）。
func (m *Manager) Available(sessionID string) bool {
	if m.base.Err() != nil {
		return false
	}
	m.mu.Lock()
	_, busy := m.sessions[sessionID]
	m.mu.Unlock()
	if busy {
		return false
	}
	select {
	case m.sem <- struct{}{}:
		<-m.sem
		return true
	default:
		return false
	}
}

// ActiveSession はセッションで実行中のターン ID を返す。
func (m *Manager) ActiveSession(sessionID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	turnID, ok := m.sessions[sessionID]
	return turnID, ok
}

// Stop はターンの生成を中断する。対象が無い、既に中断済み、アプリ寿命の
// context が終わっている（派生した生成も終了済み）なら false。
func (m *Manager) Stop(turnID string) bool {
	m.mu.Lock()
	current, ok := m.runs[turnID]
	m.mu.Unlock()
	if !ok || m.base.Err() != nil {
		return false
	}
	return current.stop()
}

// stop は生成を中断する。既に中断済みなら false を返す。
//
// 二重中断の判定は run 構造体に context を持たせず、cancel を呼んだかどうかで行う。
func (r *run) stop() bool {
	if !r.stopped.CompareAndSwap(false, true) {
		return false
	}
	r.cancel()
	return true
}

// CancelAll は実行中の生成をすべて中断し、対象数を返す（シャットダウン用）。
// アプリ寿命の context が終わっていれば 0 を返す。
func (m *Manager) CancelAll() int {
	if m.base.Err() != nil {
		return 0
	}
	m.mu.Lock()
	targets := make([]*run, 0, len(m.runs))
	for _, current := range m.runs {
		targets = append(targets, current)
	}
	m.mu.Unlock()
	canceled := 0
	for _, current := range targets {
		if current.stop() {
			canceled++
		}
	}
	return canceled
}

// Wait は実行中の生成が終端確定するまで待つ。
//
// ctx が終われば ctx.Err() を返して即座に戻る。待機は呼び出し元の goroutine が
// Run ごとの done を直接待つため、タイムアウト後に待機用の goroutine は残らない。
// 待機中に開始された Run も対象に含めるため、未終端の Run が無くなるまで繰り返す。
func (m *Manager) Wait(ctx context.Context) error {
	for {
		m.mu.Lock()
		pending := make([]*run, 0, len(m.runs))
		for _, current := range m.runs {
			pending = append(pending, current)
		}
		m.mu.Unlock()
		if len(pending) == 0 {
			return nil
		}
		for _, current := range pending {
			if err := waitRun(ctx, current); err != nil {
				return err
			}
		}
	}
}

// waitRun は 1 Run の終端確定を待つ。ctx が終われば ctx.Err() を返す。
func waitRun(ctx context.Context, current *run) error {
	select {
	case <-current.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitTurn は指定ターンの終端確定を待つ。対象が無ければ即座に返る。
//
// 戻った時点で Exec は戻っており、中断の確定（DB の状態更新と transcript の書き込み）も
// 完了している。実行中のセッションを削除する前に、ディレクトリ移動との競合を避けるために使う。
// ctx が終われば ctx.Err() を返して即座に戻り、待機用の goroutine は残さない。
func (m *Manager) WaitTurn(ctx context.Context, turnID string) error {
	m.mu.Lock()
	current, ok := m.runs[turnID]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	return waitRun(ctx, current)
}

// Finalize は実行中の生成を中断し、ctx の期限まで終端確定を待つ（R-CLI-4）。
// 横断ハブは冒頭で冪等に閉じ、待機中 Next を起こしてから CancelAll → Wait する。
func (m *Manager) Finalize(ctx context.Context) error {
	m.closeActiveHub()
	m.CancelAll()
	return m.Wait(ctx)
}

// SubscriberCount はターンの購読数を返す（テスト・診断用）。
func (m *Manager) SubscriberCount(turnID string) int {
	m.mu.Lock()
	current, ok := m.runs[turnID]
	m.mu.Unlock()
	if !ok {
		return 0
	}
	current.mu.Lock()
	defer current.mu.Unlock()
	return len(current.subs)
}

// Broadcast は実行中ターンの購読者へ任意のイベントを配信する。
//
// エージェントの生成とは独立した通知（差し込みの受け付けなど）に使う。対象が
// 実行中でなければ何もしない。
func (m *Manager) Broadcast(turnID, name string, payload any) {
	m.mu.Lock()
	current, ok := m.runs[turnID]
	m.mu.Unlock()
	if !ok {
		return
	}
	current.broadcast(Event{Name: name, Payload: payload})
}

// release は実行枠とセッションの登録を返す。actives の削除と finished 発行は
// TurnID が一致する場合のみ行い、古いターンが新しいターンを消さないようにする。
func (m *Manager) release(sessionID, turnID string) {
	<-m.sem
	m.mu.Lock()
	delete(m.sessions, sessionID)
	if current, ok := m.actives[sessionID]; ok && current.TurnID == turnID {
		delete(m.actives, sessionID)
		m.publishActiveLocked(Event{Name: ActiveFinishedEvent, Payload: ActiveFinished{SessionID: sessionID, TurnID: turnID}})
	}
	m.mu.Unlock()
}

// SetOnFinish は Run の終端確定後に呼ぶ通知を差し替える。nil なら通知しない。
func (m *Manager) SetOnFinish(callback func(sessionID string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onFinish = callback
}

// notifyFinish は Run の終端確定後に終了通知を別 goroutine で呼ぶ。
//
// 通知先は次の Run（追記キュー）を開始する。defer の実行中に開始すると、実行枠の解放や
// done の close と競合するため、それらが終わってから呼ぶ（R-AGT-10）。
func (m *Manager) notifyFinish(sessionID string) {
	m.mu.Lock()
	callback := m.onFinish
	m.mu.Unlock()
	if callback == nil {
		return
	}
	go callback(sessionID)
}

// remove は終端した run を登録から外し、replay 用に一定期間保持する（§5.4）。
func (m *Manager) remove(turnID string, current *run) {
	now := time.Now()
	current.mu.Lock()
	current.finishedAt = now
	current.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs[turnID] == current {
		delete(m.runs, turnID)
	}
	if _, exists := m.finished[turnID]; !exists {
		m.finished[turnID] = current
		m.finishedOrder = append(m.finishedOrder, turnID)
	}
	// 終了 run の保持: 期限切れ・件数・バイト数で古いものから捨てる。
	m.pruneFinishedLocked(now)
}

// pruneFinishedLocked は保持中の終了 run を期限・件数・バイトで削る。m.mu を保持して呼ぶ。
func (m *Manager) pruneFinishedLocked(now time.Time) {
	kept := m.finishedOrder[:0]
	for _, id := range m.finishedOrder {
		current, ok := m.finished[id]
		if !ok {
			continue
		}
		current.mu.Lock()
		finishedAt := current.finishedAt
		current.mu.Unlock()
		if now.Sub(finishedAt) > m.finishedRetention {
			delete(m.finished, id)
			continue
		}
		kept = append(kept, id)
	}
	m.finishedOrder = kept
	// 件数上限: 終了時刻の古いものから捨てる（登録順は終了順に近い）。
	for len(m.finishedOrder) > FinishedRetentionMax {
		delete(m.finished, m.finishedOrder[0])
		m.finishedOrder = m.finishedOrder[1:]
	}
	// バイト上限: 合計が超える間、古いものから捨てる。
	total := 0
	for _, id := range m.finishedOrder {
		total += m.finishedBytesLocked(m.finished[id])
	}
	for total > FinishedRetentionBytes && len(m.finishedOrder) > 1 {
		id := m.finishedOrder[0]
		total -= m.finishedBytesLocked(m.finished[id])
		delete(m.finished, id)
		m.finishedOrder = m.finishedOrder[1:]
	}
}

// finishedBytesLocked は run の ring の概算バイトを返す。m.mu と r.mu を保持して呼ぶ。
func (m *Manager) finishedBytesLocked(current *run) int {
	if current == nil {
		return 0
	}
	current.mu.Lock()
	defer current.mu.Unlock()
	return current.ringBytes
}

// activeTurnsLocked は actives のコピーを started_at 順（同点は sessionID 順）で返す。m.mu を保持して呼ぶ。
func (m *Manager) activeTurnsLocked() []ActiveTurn {
	turns := make([]ActiveTurn, 0, len(m.actives))
	for _, turn := range m.actives {
		turns = append(turns, turn)
	}
	slices.SortFunc(turns, func(a, b ActiveTurn) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return turns
}

// ActiveTurns は現在実行中のターンを started_at 順で返す。
func (m *Manager) ActiveTurns() []ActiveTurn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeTurnsLocked()
}

// PublishSessionsChanged はセッション一覧の変化（新規作成）を横断購読者へ通知する。
func (m *Manager) PublishSessionsChanged(p SessionsChanged) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.publishActiveLocked(Event{Name: ActiveSessionsChangedEvent, Payload: p})
}

// publishActiveLocked は横断イベントを全購読者へ非ブロッキングで積む。m.mu を保持して呼ぶ。
// ロック順序は m.mu → 購読者 mu の一方向に固定し、snapshot は値で渡す（遅延関数方式は使わない）。
func (m *Manager) publishActiveLocked(event Event) {
	if len(m.activeSubs) == 0 {
		return
	}
	// snapshot は actives 変更後の状態を m.mu 臨界区間内で1回だけ組み立てる。
	snapshot := ActiveSnapshot{Sessions: m.activeTurnsLocked()}
	for sub := range m.activeSubs {
		sub.push(event, snapshot)
	}
}

// SubscribeActive は横断購読を登録し、snapshot をキューへ直接1件積む。
// snapshot 生成と登録は同一の m.mu 臨界区間で原子的に行う。
// ハブが閉じている場合は即座に終了した購読を返す。
func (m *Manager) SubscribeActive() *ActiveSubscription {
	sub := &ActiveSubscription{
		manager: m,
		signal:  make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
	m.mu.Lock()
	if m.hubClosed {
		m.mu.Unlock()
		sub.close()
		return sub
	}
	sub.queue = append(sub.queue, Event{Name: ActiveSnapshotEvent, Payload: ActiveSnapshot{Sessions: m.activeTurnsLocked()}})
	m.activeSubs[sub] = struct{}{}
	m.mu.Unlock()
	return sub
}

// ActiveSubscriberCount は横断購読者数を返す（テスト・診断用）。
func (m *Manager) ActiveSubscriberCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.activeSubs)
}

// closeActiveHub は横断ハブを冪等に閉じ、全購読を終了させる。一度閉じたら再開しない。
func (m *Manager) closeActiveHub() {
	m.mu.Lock()
	if m.hubClosed {
		m.mu.Unlock()
		return
	}
	m.hubClosed = true
	subs := make([]*ActiveSubscription, 0, len(m.activeSubs))
	for sub := range m.activeSubs {
		subs = append(subs, sub)
	}
	m.activeSubs = map[*ActiveSubscription]struct{}{}
	m.mu.Unlock()
	for _, sub := range subs {
		sub.close()
	}
}

// unsubscribeActive は横断購読を解除する。
func (m *Manager) unsubscribeActive(sub *ActiveSubscription) {
	m.mu.Lock()
	delete(m.activeSubs, sub)
	m.mu.Unlock()
	sub.close()
}

// ActiveSubscription は横断購読 1 件。Next はキューが空のアイドル時に heartbeat を返す。
type ActiveSubscription struct {
	manager *Manager
	mu      sync.Mutex
	queue   []Event
	closed  bool
	signal  chan struct{}
	done    chan struct{}
	once    sync.Once
}

// Next は次のイベントを返す。リクエスト ctx・Manager 寿命 ctx の終了、Cancel、
// ハブクローズのいずれでも速やかに終了する。heartbeat はキューに積まず、
// アイドル時にタイマでここから返す（常駐 goroutine は設けない）。
func (s *ActiveSubscription) Next(ctx context.Context) (Event, bool) {
	timer := time.NewTimer(s.manager.heartbeat)
	defer timer.Stop()
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return Event{}, false
		}
		if len(s.queue) > 0 {
			event := s.queue[0]
			s.queue[0] = Event{}
			s.queue = s.queue[1:]
			s.mu.Unlock()
			return event, true
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return Event{}, false
		case <-s.manager.base.Done():
			return Event{}, false
		case <-s.done:
			return Event{}, false
		case <-s.signal:
		case <-timer.C:
			return Event{Name: ActiveHeartbeatEvent, Payload: ActiveHeartbeat{}}, true
		}
	}
}

// Cancel は購読を解除する。生成には影響しない。冪等。
func (s *ActiveSubscription) Cancel() { s.manager.unsubscribeActive(s) }

// push は購読者キューへ積む。満杯なら「その時点の snapshot」1件に置換し、
// 現在イベントを後ろに必ず付ける。発行側が m.mu 保持中に呼ぶため、snapshot 捕捉と
// キュー置換は同一臨界区間で原子的に行われる。
func (s *ActiveSubscription) push(event Event, snapshot ActiveSnapshot) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.queue) >= ActiveSubscriptionBuffer {
		s.queue = []Event{{Name: ActiveSnapshotEvent, Payload: snapshot}, event}
	} else {
		s.queue = append(s.queue, event)
	}
	s.mu.Unlock()
	s.notify()
}

// close は購読を閉じ、待機中の Next を起こす。未送信キューは捨てる。冪等。
func (s *ActiveSubscription) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.once.Do(func() { close(s.done) })
	s.notify()
}

// notify は待機中の Next を起こす。
func (s *ActiveSubscription) notify() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}

// Subscription は 1 本の SSE 購読。Cancel は購読解除だけで生成は止めない。
type Subscription struct {
	run    *run
	mu     sync.Mutex
	queue  []Event
	closed bool
	signal chan struct{}
	// replayed は未消費の replay イベント数。0 より大きい間は overflow 置換を抑止する。
	replayed int
}

// Next は次のイベントを返す。購読が閉じたか ctx が終わったら ok は false。
func (s *Subscription) Next(ctx context.Context) (Event, bool) {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			event := s.queue[0]
			s.queue[0] = Event{}
			s.queue = s.queue[1:]
			if s.replayed > 0 {
				s.replayed--
			}
			s.mu.Unlock()
			return event, true
		}
		if s.closed {
			s.mu.Unlock()
			return Event{}, false
		}
		s.mu.Unlock()

		select {
		case <-ctx.Done():
			return Event{}, false
		case <-s.signal:
		}
	}
}

// Cancel は購読を解除する。生成は継続する。
func (s *Subscription) Cancel() { s.run.unsubscribe(s) }

// notify は待機中の Next を起こす。
func (s *Subscription) notify() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}

// push はイベントを積む。溢れたら snapshot で取りこぼしを回復する（R-WEB-9）。
// superseded は、snapshot に現在状態が含まれるため積まなくてよいイベントを表す。
func (s *Subscription) push(event Event, snapshot func() Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	// replay を読み切るまでは置換しない（replay と broadcast の取りこぼし防止）。
	// ただし積みすぎを防ぐため replay 上限+バッファを超えたら置換する。
	if len(s.queue) >= SubscriptionBuffer && (s.replayed == 0 || len(s.queue) >= SubscriptionBuffer+ReplayBufferEvents) {
		s.replayed = 0
		s.queue = append(s.queue[:0], snapshot())
		if event.Name == EventDelta {
			s.notify()
			return
		}
	}
	s.queue = append(s.queue, event)
	s.notify()
}

// close は購読を閉じる。積まれたイベントは読み切ってから終了する。
func (s *Subscription) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.notify()
}

// run は 1 ターンの生成を所有する。
type run struct {
	manager *Manager
	in      StartInput
	cancel  context.CancelFunc
	done    chan struct{}
	// stopped は Stop / CancelAll で cancel を呼んだかを表す。二重中断の判定に使う。
	stopped atomic.Bool

	mu       sync.Mutex
	subs     map[*Subscription]struct{}
	closed   bool
	meta     Meta
	metaSent bool
	text     strings.Builder
	turn     TurnState
	tool     *ToolState
	status   *Status
	phase    string
	// pendingInjects は受け付け済みだがモデルへ未取り込みの差し込み。再接続用に snapshot へも入れる。
	pendingInjects []Injected
	// sessionCostLabel はセッション累計コストの表示文字列。usage / status で更新し、snapshot へも載せる。
	sessionCostLabel string
	savedAt          time.Time
	savedText        string
	// seq は broadcast のたびに増える連番。リングバッファの ID になる。r.mu 管理。
	seq int64
	// ring は replay 用の直近イベント（古い順）。件数と概算バイトの両方で切る。r.mu 管理。
	ring      []Event
	ringBytes int
	// finishedAt は終了時刻。終了後保持の期限判定に使う。r.mu 管理。
	finishedAt time.Time
}

// run は生成を実行し、終端イベントを配信してから登録を外す。ctx は生成の寿命を持つ。
func (r *run) run(ctx context.Context) {
	// 終端確定の順序: cancel → 実行中フラグと実行枠の解放 → 登録解除 → done の close →
	// 終了通知（別 goroutine）。remove より先に release を終えることで、Wait() が
	// len(m.runs)==0 を見て即座に戻った場合でも実行枠・sessions・actives が解放済みになる。
	// 終了通知から次の Run（追記キュー）を開始できる（R-AGT-10）。
	defer r.manager.notifyFinish(r.in.SessionID)
	defer close(r.done)
	defer r.manager.remove(r.in.TurnID, r)
	defer r.manager.release(r.in.SessionID, r.in.TurnID)
	defer r.cancel()

	go r.heartbeatLoop()

	// meta の配信と「配信済み」の記録は同じ r.mu の臨界区間で行う。順序を分けると、
	// その間だけ購読した購読者が replay と broadcast で 2 回受け取る。
	r.mu.Lock()
	r.broadcastLocked(Event{Name: EventMeta, Payload: r.in.Meta})
	r.metaSent = true
	r.mu.Unlock()
	outcome := r.execute(ctx)
	if outcome.Status == "" {
		outcome.Status = StatusError
	}
	// ターン終了時は成功・失敗にかかわらず合計利用量を usage と done へ載せる（R-CST-4）。
	// ただしモデルを呼ぶ前に失敗したターンは全項目がゼロのままで、配信するとフッターの
	// 既知コストを前ターンの表示から $? へ置き換えてしまう。
	// 表示する値が 1 つも無いときは終端 usage を配信しない。
	if outcome.Usage.hasUsage() {
		r.broadcast(Event{Name: EventUsage, Payload: outcome.Usage})
	}
	if outcome.Error != "" || outcome.Status == StatusError {
		message := outcome.Error
		if message == "" {
			message = msgUnexpected
		}
		r.setTurnStatus(outcome.Status)
		r.broadcastAndClose(Event{Name: EventError, Payload: Failed{Status: outcome.Status, Message: message}})
		return
	}
	r.setTurnStatus(outcome.Status)
	r.broadcastAndClose(Event{Name: EventDone, Payload: Done{
		Status:  outcome.Status,
		Summary: outcome.Summary,
		Usage:   outcome.Usage,
	}})
}

// execute は Exec を呼び、panic をエラー結果へ変換する。
func (r *run) execute(ctx context.Context) (outcome Outcome) {
	defer func() {
		if recovered := recover(); recovered != nil {
			r.manager.logger.Error("ターンの生成で panic が発生しました",
				"turn_id", r.in.TurnID, "session_id", r.in.SessionID, "panic", recovered)
			outcome = Outcome{Status: StatusError, Error: msgUnexpected}
		}
	}()
	return r.in.Exec(ctx, &Emitter{run: r, ctx: ctx})
}

// setTurnStatus は snapshot に入れるターン状態を更新する。
func (r *run) setTurnStatus(status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.turn.Status = status
}

// heartbeatLoop は無音時の接続維持コメントを送る（§4.13.3）。
func (r *run) heartbeatLoop() {
	ticker := time.NewTicker(r.manager.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-ticker.C:
			r.broadcast(Event{Comment: commentHeartbeat})
		}
	}
}

// subscribeAfter は after より後のイベントを replay してから購読する（§5.4）。
//
// after の続きがリングバッファに残っていれば replay し、無ければ snapshot へ落とす。
// 購読登録と replay の積み込みは同一の r.mu 臨界区間で行い、二重配信・取りこぼしを防ぐ。
// replay 中は overflow 置換を抑止する（Subscription.replayed で管理）。
func (r *run) subscribeAfter(after int64) (*Subscription, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		// 終了済み run: リングに続きがあれば replay し、無ければ終端イベント 1 件で閉じる
		// （既存 Terminal の流用。呼び出し側は snapshot 等で状態を回復する）。
		// after 未指定（-1、従来購読）は既存どおり「終了していれば購読不可」とする。
		if after < 0 {
			return nil, false
		}
		sub := &Subscription{run: r, signal: make(chan struct{}, 1), closed: true}
		if events, ok := r.replayLocked(after); ok && len(events) > 0 {
			// 終了済みなので読むだけ。replayed は立てない（以降の push は無い）。
			sub.queue = append(sub.queue, events...)
		} else if len(r.ring) > 0 {
			sub.queue = append(sub.queue, r.ring[len(r.ring)-1])
		} else {
			return nil, false
		}
		sub.notify()
		return sub, true
	}
	sub := &Subscription{run: r, signal: make(chan struct{}, 1)}
	if events, ok := r.replayLocked(after); ok {
		// replay 中は overflow 置換を抑止する（Subscription.replayed で管理）。
		// 実行中の run はこの後 broadcast が積まれるため、読み切るまで置換しない。
		sub.queue = append(sub.queue, events...)
		sub.replayed = len(events)
	} else {
		// 購読前の情報を snapshot で復元させる（R-WEB-8）。
		// 合成イベントにも現在の seq を境界として載せ、snapshot の id 行と
		// ペイロードの event_seq を一致させる（§4.7）。以降の delta は seq+1 から続く。
		boundary := r.seq
		meta := r.meta
		meta.EventSeq = boundary
		snapshot := r.snapshotLocked()
		snapshot.EventSeq = boundary
		// meta は Run 開始時に全購読者へ配信するため、配信済みのときだけ replay する。
		if r.metaSent {
			sub.queue = append(sub.queue, Event{Name: EventMeta, Payload: meta, Seq: boundary})
		}
		sub.queue = append(sub.queue, Event{Name: EventSnapshot, Payload: snapshot, Seq: boundary})
		if r.status != nil {
			status := *r.status
			status.EventSeq = boundary
			sub.queue = append(sub.queue, Event{Name: EventStatus, Payload: status, Seq: boundary})
		}
	}
	if !r.closed {
		r.subs[sub] = struct{}{}
	}
	sub.notify()
	return sub, true
}

// replayLocked は after より後のリングバッファ内容を返す。r.mu を保持して呼ぶ。
//
// after が負（従来購読）またはリングの範囲外（取りこぼし）なら ok は false で、
// 呼び出し側は snapshot へ落とす。after=0 は「まだ何も読んでいない」なので、
// リングの最古が 1 でなければ（1 より後なら）範囲外として snapshot へ落とす。
func (r *run) replayLocked(after int64) ([]Event, bool) {
	if after < 0 || len(r.ring) == 0 {
		return nil, false
	}
	oldest := r.ring[0].Seq
	if after < oldest-1 || after > r.seq {
		return nil, false
	}
	events := make([]Event, 0, int(r.seq-after))
	for _, event := range r.ring {
		if event.Seq > after {
			events = append(events, event)
		}
	}
	return events, true
}

// unsubscribe は購読を解除する。生成には影響しない。
func (r *run) unsubscribe(sub *Subscription) {
	r.mu.Lock()
	delete(r.subs, sub)
	r.mu.Unlock()
	sub.close()
}

// broadcast は全購読者へイベントを配信する。
func (r *run) broadcast(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.broadcastLocked(event)
}

// broadcastLocked はロック保持中に全購読者へイベントを配信する。
func (r *run) broadcastLocked(event Event) {
	if r.closed {
		return
	}
	// 保留中差し込みの保持。再接続用 snapshot に載せ、取り込み完了で本編へ移す。
	switch event.Name {
	case EventInject:
		// 空IDの内部差し込みは inject_applied で照合できないため、再接続用 snapshot へも載せない。
		if inj, ok := event.Payload.(Injected); ok && inj.InjectID != "" {
			r.pendingInjects = append(r.pendingInjects, inj)
		}
	case EventInjectApplied:
		if applied, ok := event.Payload.(InjectApplied); ok && len(applied.InjectIDs) > 0 {
			done := make(map[string]struct{}, len(applied.InjectIDs))
			for _, id := range applied.InjectIDs {
				done[id] = struct{}{}
			}
			kept := r.pendingInjects[:0]
			for _, inj := range r.pendingInjects {
				if _, ok := done[inj.InjectID]; !ok {
					kept = append(kept, inj)
				}
			}
			r.pendingInjects = kept
		}
	}
	// 連番を振り、リングバッファとペイロードへ反映する（§4.7）。
	if event.Comment == "" {
		r.seq++
		event.Seq = r.seq
		event.Payload = withEventSeq(event.Payload, r.seq)
		r.appendRingLocked(event)
	}
	var snapshot *Snapshot
	snapshotEvent := func() Event {
		if snapshot == nil {
			value := r.snapshotLocked()
			snapshot = &value
		}
		return Event{Name: EventSnapshot, Payload: *snapshot}
	}
	for sub := range r.subs {
		sub.push(event, snapshotEvent)
	}
}

// withEventSeq は SSE ペイロードへ event_seq を埋め込んだ複製を返す。
// Web UI 経路は event_seq を無視するため互換は保たれる（§4.7）。
func withEventSeq(payload any, seq int64) any {
	switch p := payload.(type) {
	case Meta:
		p.EventSeq = seq
		return p
	case Snapshot:
		p.EventSeq = seq
		return p
	case ToolState:
		p.EventSeq = seq
		return p
	case Phase:
		p.EventSeq = seq
		return p
	case Status:
		p.EventSeq = seq
		return p
	case Usage:
		p.EventSeq = seq
		return p
	case Delta:
		p.EventSeq = seq
		return p
	case Injected:
		p.EventSeq = seq
		return p
	case InjectApplied:
		p.EventSeq = seq
		return p
	case Done:
		p.EventSeq = seq
		return p
	case Failed:
		p.EventSeq = seq
		return p
	case SessionCreated:
		p.EventSeq = seq
		return p

	default:
		// run から参照できない外部パッケージの型は、seq を載せるメソッドで受け付ける。
		if carrier, ok := payload.(interface{ WithEventSeq(int64) any }); ok {
			return carrier.WithEventSeq(seq)
		}
		return payload
	}
}

// appendRingLocked はイベントをリングバッファへ積み、件数と概算バイトで古いものから捨てる。
// バイト数は文字列長からの概算（payloadSize）で、上限判定の目安とする。r.mu を保持して呼ぶ。
func (r *run) appendRingLocked(event Event) {
	size := payloadSize(event)
	r.ring = append(r.ring, event)
	r.ringBytes += size
	for len(r.ring) > ReplayBufferEvents || (r.ringBytes > ReplayBufferBytes && len(r.ring) > 1) {
		r.ringBytes -= payloadSize(r.ring[0])
		r.ring[0] = Event{}
		r.ring = r.ring[1:]
	}
}

// payloadSize はイベント 1 件の概算バイト数を返す（JSON 化の実コストを避けた見積もり）。
func payloadSize(event Event) int {
	size := len(event.Comment) + len(event.Name) + 32
	switch p := event.Payload.(type) {
	case Delta:
		size += len(p.Text)
	case Snapshot:
		size += len(p.Text)
	case ToolState:
		size += len(p.Name) + len(p.Message) + len(p.Output)
	case Meta:
		size += len(p.TurnID) + len(p.Model) + len(p.Provider) + len(p.Title)
	case Done:
		size += len(p.Status) + len(p.Summary)
	case Failed:
		size += len(p.Status) + len(p.Message)
	case Injected:
		size += len(p.Text)
	case InjectApplied:
		for _, id := range p.InjectIDs {
			size += len(id) + 2
		}
	}
	return size
}

// broadcastAndClose は終端イベントを配信し、購読を閉じる。
func (r *run) broadcastAndClose(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	// 終端イベントにも連番を振り、リングバッファへ残す（replay の終点になる）。
	r.seq++
	event.Seq = r.seq
	event.Payload = withEventSeq(event.Payload, r.seq)
	r.appendRingLocked(event)
	r.closed = true
	for sub := range r.subs {
		sub.push(event, func() Event { return Event{Name: EventSnapshot, Payload: r.snapshotLocked()} })
		sub.close()
		delete(r.subs, sub)
	}
}

// snapshotLocked は現在の本文とツール状態を snapshot へ詰める。r.mu を保持して呼ぶ。
func (r *run) snapshotLocked() Snapshot {
	snapshot := Snapshot{Text: r.text.String(), Turn: r.turn, Phase: r.phase}
	if r.tool != nil {
		tool := *r.tool
		snapshot.Tool = &tool
	}
	if len(r.pendingInjects) > 0 {
		snapshot.PendingInjects = append([]Injected(nil), r.pendingInjects...)
	}
	if r.sessionCostLabel != "" {
		snapshot.SessionCostLabel = r.sessionCostLabel
	}
	return snapshot
}

// Emitter は 1 Run のイベント送信口。Exec から呼ぶ。
//
// メソッドはすべて購読者がいなくても安全で、生成を止めない。ctx は Exec へ渡した
// 生成の context をそのまま持つ。Emitter の寿命は Exec の呼び出しに限られる。
type Emitter struct {
	run *run
	ctx context.Context
}

// Delta はアシスタント本文の差分を配信し、必要なら部分保存する（R-SES-4）。
func (e *Emitter) Delta(text string) {
	r := e.run
	r.mu.Lock()
	r.text.WriteString(text)
	r.mu.Unlock()
	r.broadcast(Event{Name: EventDelta, Payload: Delta{Text: text}})
	e.savePartialIfDue()
}

// Snapshot は再試行などで表示を再基準化する（R-PRV-3 / R-PRV-15 / A30）。
func (e *Emitter) Snapshot(text string) {
	r := e.run
	r.mu.Lock()
	r.text.Reset()
	r.text.WriteString(text)
	// 旧試行の本文を部分保存の比較基準に残さない。
	hadSaved := r.savedText != ""
	r.savedText = ""
	r.mu.Unlock()
	r.broadcast(Event{Name: EventSnapshot, Payload: r.currentSnapshot()})
	// 保存済みの旧本文があるとき、または新しい本文があるときだけ DB の部分保存行を
	// 更新する。保存前の空 snapshot で不要な空の assistant 行を作らない。
	if hadSaved || text != "" {
		e.storePartial(text)
	}
}

// Tool はツール実行の状態を配信する（A14）。
//
// 反復の境界である。直前の本文は確定済みになったので、snapshot と部分保存に使う
// 蓄積をここで切り替える。再接続時は現在反復の本文だけが snapshot.Text に入るため、
// 確定済み部分を描いた画面へ重ねても、ライブ表示が壊れない。
func (e *Emitter) Tool(state ToolState) {
	r := e.run
	r.mu.Lock()
	r.text.Reset()
	r.savedText = ""
	stored := state
	r.tool = &stored
	r.mu.Unlock()
	r.broadcast(Event{Name: EventTool, Payload: state})
}

// Status はステータス行を配信する（R-STS-4）。
func (e *Emitter) Status(status Status) {
	r := e.run
	r.mu.Lock()
	if status.CostLabel != "" {
		r.sessionCostLabel = status.CostLabel
	}
	stored := status
	r.status = &stored
	r.mu.Unlock()
	r.broadcast(Event{Name: EventStatus, Payload: status})
}

// Phase は処理段階を配信し、再接続用の snapshot にも残す。
func (e *Emitter) Phase(phase string) {
	r := e.run
	r.mu.Lock()
	r.phase = phase
	r.mu.Unlock()
	r.broadcast(Event{Name: EventPhase, Payload: Phase{Phase: phase}})
}

// SessionCreated は新しいセッションの作成を配信する。
func (e *Emitter) SessionCreated(sessionID, mode string) {
	e.run.broadcast(Event{Name: EventSessionCreated, Payload: SessionCreated{SessionID: sessionID, Mode: mode}})
}

// InjectApplied は差し込みの取り込み完了を配信する。空のID（内部差し込み）は除く。
func (e *Emitter) InjectApplied(injectIDs []string) {
	ids := make([]string, 0, len(injectIDs))
	for _, id := range injectIDs {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	e.run.broadcast(Event{Name: EventInjectApplied, Payload: InjectApplied{InjectIDs: ids}})
}

// Usage はモデル呼び出しごとの累積利用量を配信する（R-CST-4）。
func (e *Emitter) Usage(usage Usage) {
	r := e.run
	if usage.SessionCostLabel != "" {
		r.mu.Lock()
		r.sessionCostLabel = usage.SessionCostLabel
		r.mu.Unlock()
	}
	r.broadcast(Event{Name: EventUsage, Payload: usage})
}

// currentSnapshot は現在状態の snapshot を返す。
func (r *run) currentSnapshot() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked()
}

// savePartialIfDue は 2 秒または 2KB の間隔で本文を部分保存する（R-SES-4）。
func (e *Emitter) savePartialIfDue() {
	r := e.run
	if r.in.SavePartial == nil {
		return
	}
	r.mu.Lock()
	text := r.text.String()
	added := max(len(text)-len(r.savedText), 0)
	due := text != r.savedText && (added >= r.manager.bytes || time.Since(r.savedAt) >= r.manager.interval)
	r.mu.Unlock()
	if !due {
		return
	}
	e.storePartial(text)
}

// storePartial は指定本文を部分保存し、比較基準を更新する。
func (e *Emitter) storePartial(text string) {
	r := e.run
	if r.in.SavePartial == nil {
		return
	}
	if err := r.in.SavePartial(e.ctx, text); err != nil {
		// 保存済みの記録を進めず、次の delta で同じ本文を書き直す（R-SES-4）。
		r.manager.logger.Warn("assistant 本文の部分保存に失敗しました",
			"turn_id", r.in.TurnID, "error", err)
		return
	}
	r.mu.Lock()
	r.savedAt = time.Now()
	r.savedText = text
	r.mu.Unlock()
}

// ToolStateFromEvent はエージェントのツールイベントを SSE の tool ペイロードへ変換する。
func ToolStateFromEvent(event agent.ToolEvent) ToolState {
	state := ToolState{
		State:      event.Phase,
		ToolCallID: event.ToolCallID,
		Name:       event.Name,
		Message:    event.Summary,
		Kind:       event.Kind,
	}
	if event.Phase == agent.ToolCompleted {
		// 画面は run.output を {@html} で出すため、スナップショット経路
		// （handler の applyToolResult）と同じくここでエスケープする。
		// ツール出力に含まれる HTML タグがチャット内で実要素化しないようにする。
		state.Output = template.HTMLEscapeString(event.Output)
		for _, att := range event.Attachments {
			state.Attachments = append(state.Attachments, InjectedAttachment{
				ID: att.ID, Kind: att.Kind, Filename: att.Filename, Width: att.Width, Height: att.Height,
			})
		}
		exitCode := event.ExitCode
		duration := event.Duration.Milliseconds()
		state.ExitCode = &exitCode
		state.DurationMS = &duration
		if !event.StartedAt.IsZero() {
			endedAt := event.StartedAt
			state.EndedAt = &endedAt
		}
		if event.Failed {
			state.State = "failed"
		}
	} else if !event.StartedAt.IsZero() {
		startedAt := event.StartedAt
		state.StartedAt = &startedAt
	}
	return state
}

// UsageFromSession はセッションの利用量を SSE の usage ペイロードへ変換する。
func UsageFromSession(usage session.Usage) Usage {
	return Usage{
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		CachedTokens:     usage.CachedTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
		Cost:             usage.CostUSD,
		CostKnown:        usage.CostKnown,
		ContextTokens:    usage.ContextTokens,
		ContextWindow:    usage.ContextWindow,
	}
}

// StatusFromInfo はステータス行の構造化内容を SSE の status ペイロードへ変換する。
// cache は直前呼び出し基準でフッター DTO と定義をそろえる。cost はターン累計のため載せない。
func StatusFromInfo(info agent.StatusInfo) Status {
	return Status{
		Turn:                info.Turn,
		ContextTokens:       info.ContextTokens,
		ContextWindow:       info.ContextWindow,
		ContextLabel:        info.ContextLabel,
		ContextPercentLabel: info.ContextPercentLabel,
		CachedLabel:         info.CachedLabel,
		CachedHitLabel:      info.CachedHitLabel,
	}
}
