// Package subagent はサブエージェントの実行と subagent ツールを担う
// （docs/サブエージェント機能仕様書.md §4.2〜§4.5）。
//
// 実行基盤は一本化されている。全タスクは launch が run.Manager の Exec として
// 起動され、同期呼び出しはその完了を待つだけ、非同期呼び出しは即座に戻る。
// 1 回の subagent 呼び出しは call オーケストレータが回す。単一実行は「タスク 1 件の
// call」として同じ経路を通る。子のレジストリは agent.New の共通経路（tool.Build）が
// 子の設定から作り、このパッケージは別途 tool.Build を呼ばない。
package subagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"freeman/internal/agent"
	"freeman/internal/config"
	"freeman/internal/logx"
	"freeman/internal/provider"
	"freeman/internal/reasoning"
	"freeman/internal/repository"
	runmgr "freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

const (
	// Name はツール名。
	Name = "subagent"
	// labelMaxRunes は label の上限（§4.2.2）。
	labelMaxRunes = 20
	// titleTaskRunes はタイトルに使う task 先頭の文字数（§4.4.1）。
	titleTaskRunes = 40
	// unnamedLabel は label も preset も無いときの表示名（R-SUB-19）。
	unnamedLabel = "【無題】"
	// progressInterval は親のツール行を更新する最小間隔（R-SUB-19）。
	progressInterval = 500 * time.Millisecond
	// defaultStopTimeout は子が ctx キャンセル後に戻るのを待つ猶予（R-SUB-9）。
	defaultStopTimeout = 30 * time.Second
)

// Outcome.Status の値（§4.5.1）。subagent_runs.status への変換は store が 1 箇所で行う。
const (
	// StatusCompleted は正常終了。
	StatusCompleted = "completed"
	// StatusFailed はエラー終了。
	StatusFailed = "failed"
	// StatusInterrupted は親または利用者の停止。
	StatusInterrupted = "interrupted"
	// StatusStoppedMaxDuration は実行時間上限での停止。
	StatusStoppedMaxDuration = "stopped_max_duration"
	// StatusStoppedMaxCost はコスト上限での停止。
	StatusStoppedMaxCost = "stopped_max_cost"
	// StatusSkipped は合算予算の超過で起動しなかったタスク。
	StatusSkipped = "skipped"
)

// StartupLimits は起動時の設定から写した上限。
//
// ツールのスキーマとプロセス全体のセマフォは起動時の値で固定する（R-SUB-22 の例外は
// max_concurrent だけ）。それ以外の上限は親セッションのスナップショットから取る。
type StartupLimits struct {
	// MaxTasks は 1 呼び出しの並列タスク数の上限。
	MaxTasks int
	// TaskMaxChars は 1 タスクの指示の上限文字数。
	TaskMaxChars int
	// MaxConcurrent はプロセス全体の同時子実行数。
	MaxConcurrent int
}

// Options は Manager の生成入力。
type Options struct {
	// Startup は起動時の subagent 設定の写し。Manager は *config.Config を保持しない。
	Startup StartupLimits
	// Sessions は子セッションの作成。必須。
	Sessions *session.Manager
	// Repos は DB のリポジトリ。必須。
	Repos *repository.Repos
	// Models は models.json のストア。子のコスト解決に使う。
	Models *provider.ModelsStore
	// MCPTools は MCP ツール一覧を返す関数。呼び出しごとに 1 回だけ呼ぶ（R-SUB-15a）。
	// nil なら MCP なし。
	MCPTools func() []tool.Tool
	// NewChat は子のモデルクライアント生成。nil なら provider.NewClient。
	NewChat func(name string, profile config.ProviderConfig, opts provider.Options) (agent.Streamer, error)
	// Runs は全子の登録先。nil なら NewManager が既定（上限 1）を作る。
	Runs *runmgr.Manager
	// ConfigResolver は子セッションのスナップショットから実行用設定を解決する（resume 用）。
	// nil なら resume は使えない。chat.Service.sessionConfig と同型の解決を注入する
	// （循環 import を避け、テストで差し替えやすくする。第2期計画書 §7.4）。
	ConfigResolver func(sess *session.Session) (*config.Config, error)
	// StopTimeout は子が ctx キャンセル後に戻るのを待つ猶予。0 なら 30 秒。
	// 戻らなければ ERROR: subagent did not stop in time を返し、子ターンは起動時回復で確定する。
	StopTimeout time.Duration
	// RunHeartbeat は子 run 横断購読の heartbeat 間隔。0 以下なら RunHeartbeatInterval（2 秒）。
	// 単体テストで短縮できるよう生成時に差し替え可能にする（横断前例の Options.Heartbeat と同型）。
	RunHeartbeat time.Duration
	// Logger は警告の出力先。nil なら slog.Default。
	Logger *slog.Logger
}

// Manager は子の実行を担う。
type Manager struct {
	sessions *session.Manager
	models   *provider.ModelsStore
	mcpTools func() []tool.Tool
	newChat  func(name string, profile config.ProviderConfig, opts provider.Options) (agent.Streamer, error)
	logger   *slog.Logger
	startup  StartupLimits
	store    *store
	// stopTimeout は子が ctx キャンセル後に戻るのを待つ猶予。
	stopTimeout time.Duration
	// sem はプロセス全体の同時子実行数（max_concurrent、起動時固定）。
	sem chan struct{}
	// runs は全子の登録先（同期実行もここで走る）。NewManager で既定を補うため nil は無い。
	runs *runmgr.Manager
	// mu は handles を守る。
	mu sync.Mutex
	// handles は run の登録簿（run ID → handle）。
	handles map[string]*subagentHandle
	// configResolver は resume 時の子設定解決。nil なら resume 不可。
	configResolver func(sess *session.Session) (*config.Config, error)
	// maxDurationResolver はサブエージェント実行時間上限（分）のライブ getter。
	maxDurationResolver atomic.Pointer[func() int]
	// notifier は子の完了通知の受け渡し先（chat.Service が差し込む）。
	notifier atomic.Pointer[notifyFunc]
	// turns は resume の running ターン判定に使う。Options.Repos.Turns から取る。
	turns *repository.Turns
	// subagentRuns は親ターン停止時に子 run を引く。Options.Repos から取る。
	subagentRuns *repository.SubagentRuns
	// runSubs は親セッション単位の横断購読者の集合。runSubsMu 管理。
	runSubs map[string]map[*RunSubscription]struct{}
	// runSubsMu は runSubs と runHubClosed、snapshotFunc を守る（ロック順序は runSubsMu → 購読者 mu）。
	runSubsMu sync.Mutex
	// runHubClosed は一度閉じたら再開しない。runSubsMu 管理。
	runHubClosed bool
	// snapshotFunc は購読時の snapshot 供給関数（chat 側が注入する）。runSubsMu 管理。
	// nil のときは空ビュー snapshot を積む。
	snapshotFunc func(ctx context.Context, parentID string) (RunSnapshot, error)
	// runHeartbeat は購読の heartbeat 間隔。生成時に固定する。
	runHeartbeat time.Duration
}

// subagentHandle は実行中（または直近完了した）run のメモリ上状態。
//
// DB 行が正であり、ここはライブ表示（呼び出し回数）と結果キャッシュのための付加情報である。
type subagentHandle struct {
	runID          string
	childSessionID string
	childTurnID    string
	parentID       string
	startedAt      time.Time
	calls          atomic.Int64
	done           chan struct{}
	closeOnce      sync.Once
	outcome        Outcome
	abandoned      atomic.Bool
	// stopRequested は run 登録前に停止要求を受けたことを表す。起動側が Start 前後に確認する。
	stopRequested atomic.Bool
}

// Notification は親への完了通知1件（第2期計画書 §6.4）。
type Notification struct {
	RunID           string
	ParentSessionID string
	// Text は "[harness] " 接頭辞を含まない本文。本文は含めない（子出力は含めない）。
	Text string
}

// notifyFunc は完了通知の受け渡し関数。
type notifyFunc func(parentSessionID string, n Notification)

// SetNotifier は完了通知の受け渡し先を差し替える（chat.Service が配線時に1回だけ呼ぶ）。
func (m *Manager) SetNotifier(fn func(parentSessionID string, n Notification)) {
	if fn == nil {
		m.notifier.Store(nil)
		return
	}
	value := notifyFunc(fn)
	m.notifier.Store(&value)
}

// PendingNotifications は親の未通知 run から通知本文を組み立てる（古い順）。
func (m *Manager) PendingNotifications(ctx context.Context, parentSessionID string) []Notification {
	rows, err := m.store.runs.ListUnnotified(ctx, parentSessionID)
	if err != nil {
		m.logger.Warn("未通知サブエージェントの取得に失敗しました", "error", err)
		return nil
	}
	out := make([]Notification, 0, len(rows))
	for i := range rows {
		out = append(out, Notification{
			RunID:           rows[i].ID,
			ParentSessionID: parentSessionID,
			Text:            notificationText(&rows[i]),
		})
	}
	return out
}

// MarkNotified は通知済みとして確定する（agent の追記成功後に chat 側から呼ぶ）。
// 確定した行は親ごとに changed を発行する。未読件数はこの確定で減るため、
// 発行しないとフロントのバッジが次の snapshot / load まで消えない。
func (m *Manager) MarkNotified(ctx context.Context, ids []string) (int, error) {
	n, err := m.store.runs.MarkNotified(ctx, ids, time.Now())
	if err != nil || n == 0 {
		return n, err
	}
	// 発行には親 ID が必要なので、確定した行だけを引いて親ごとにまとめる。
	// 取得に失敗した行は発行を飛ばす（確定自体は成功済みのため結果は変えない）。
	published := make(map[string]struct{})
	for _, id := range ids {
		run, err := m.store.runs.Get(ctx, id)
		if err != nil || run == nil || run.NotifiedAt == nil || run.ParentSessionID == "" {
			continue
		}
		if _, done := published[run.ParentSessionID]; done {
			continue
		}
		published[run.ParentSessionID] = struct{}{}
		m.publishRunChanged(run.ParentSessionID, id)
	}
	return n, nil
}

// notificationText は通知本文を組み立てる（§6.4）。子の出力本文は含めない。
func notificationText(row *repository.Run) string {
	elapsed := time.Duration(0)
	if row.EndedAt != nil {
		elapsed = row.EndedAt.Sub(row.StartedAt)
	}
	title := runTitle(row)
	status := string(row.Status)
	return fmt.Sprintf("subagent %s (%s) %s in %s.\nOutput: sessions/%s/transcript.json\nInspect with the subagent tool: {\"action\":\"status\",\"id\":\"%s\"}",
		row.ID, title, status, formatSeconds(elapsed), row.ChildSessionID, row.ID)
}

// closeDone は Outcome を入れて done を1回だけ閉じる。
func (h *subagentHandle) closeDone(outcome Outcome) {
	h.closeOnce.Do(func() {
		h.outcome = outcome
		close(h.done)
	})
}

// NewManager は Manager を生成する。
func NewManager(opts Options) (*Manager, error) {
	if opts.Sessions == nil {
		return nil, errors.New("セッション管理が nil です")
	}
	if opts.Repos == nil || opts.Repos.SubagentRuns == nil {
		return nil, errors.New("リポジトリが nil です")
	}
	if opts.Startup.MaxTasks < 1 {
		return nil, fmt.Errorf("subagent.max_tasks は 1 以上で指定してください: %d", opts.Startup.MaxTasks)
	}
	if opts.Startup.TaskMaxChars < 1 {
		return nil, fmt.Errorf("subagent.task_max_chars は 1 以上で指定してください: %d", opts.Startup.TaskMaxChars)
	}
	if opts.Startup.MaxConcurrent < 1 {
		return nil, fmt.Errorf("subagent.max_concurrent は 1 以上で指定してください: %d", opts.Startup.MaxConcurrent)
	}
	stopTimeout := opts.StopTimeout
	if stopTimeout <= 0 {
		stopTimeout = defaultStopTimeout
	}
	newChat := opts.NewChat
	if newChat == nil {
		newChat = func(name string, profile config.ProviderConfig, opts provider.Options) (agent.Streamer, error) {
			return provider.NewClient(name, profile, opts)
		}
	}
	runHeartbeat := opts.RunHeartbeat
	if runHeartbeat <= 0 {
		runHeartbeat = RunHeartbeatInterval
	}
	runs := opts.Runs
	if runs == nil {
		// Runs 未配線でも起動できるよう、同時子上限と同じ数の既定を作る。
		runs = runmgr.New(runmgr.Options{Base: context.Background(), MaxConcurrent: opts.Startup.MaxConcurrent, Logger: logx.Or(opts.Logger)})
	}
	manager := &Manager{
		sessions:       opts.Sessions,
		models:         opts.Models,
		mcpTools:       opts.MCPTools,
		newChat:        newChat,
		logger:         logx.Or(opts.Logger),
		startup:        opts.Startup,
		store:          newStore(opts.Repos.SubagentRuns),
		stopTimeout:    stopTimeout,
		sem:            make(chan struct{}, opts.Startup.MaxConcurrent),
		runs:           runs,
		handles:        map[string]*subagentHandle{},
		configResolver: opts.ConfigResolver,
		turns:          opts.Repos.Turns,
		subagentRuns:   opts.Repos.SubagentRuns,
		runSubs:        map[string]map[*RunSubscription]struct{}{},
		runHeartbeat:   runHeartbeat,
	}
	// store.create / finish の成功後に横断ハブへ changed を発行するよう配線する。
	// create 時（実行開始）の発行により、右ペインが完了を待たず即時に行を表示する。
	manager.store.onFinish = func(parentID, runID string) {
		manager.publishRunChanged(parentID, runID)
	}
	manager.store.onCreate = func(parentID, runID string) {
		manager.publishRunChanged(parentID, runID)
	}
	return manager, nil
}

// StartupLimits は起動時に固定した上限を返す（ツールのスキーマ上限の出所）。
func (m *Manager) StartupLimits() StartupLimits { return m.startup }

// Input は 1 タスク分の生入力（ツール引数からそのまま）。
type Input struct {
	Task     string
	Label    string
	Preset   string
	Model    string
	Provider string
}

// CallInput は 1 回の subagent 呼び出し分。
type CallInput struct {
	// Tasks は実行するタスク。単一実行は 1 件。
	Tasks []Input
	// CWD は呼び出し全体で 1 つ。空なら親の cwd。相対は親 cwd 基準。
	CWD string
	// Async は即座に戻る非同期実行。true のときは単一タスクのみ（D2-2）。
	Async bool
}

// Outcome は 1 タスクの実行結果。
type Outcome struct {
	// ParentSessionID は親セッション ID。store.finish の横断発行に使う。
	ParentSessionID string
	// Label は確定した見出し（既定ラベルを含む）。
	Label string
	// Preset は使ったプリセット名。指定が無ければ空。
	Preset string
	// Text は最終メッセージ、または部分出力。
	Text string
	// Partial は Text が部分出力かを表す。
	Partial bool
	// Failed は失敗・中断・上限停止かを表す。
	Failed bool
	// Status は completed / failed / interrupted / stopped_max_duration /
	// stopped_max_cost / skipped。
	Status string
	// Error は失敗・中断の理由。
	Error string
	// Calls は子ターンのモデル呼び出し回数。
	Calls int
	// Usage は子ターンの合算利用量。
	Usage session.Usage
	// CostUSD は子ターンのコスト。CostKnown が false なら意味を持たない。
	CostUSD float64
	// CostKnown はコストが判明しているかを表す。
	CostKnown bool
	// Elapsed は子の実行時間。
	Elapsed time.Duration
	// ChildSessionID は子セッション ID。子を作れなかったときは空。
	ChildSessionID string
	// ChildTurnID は子ターン ID。ターンを作れなかったときは空。
	ChildTurnID string
	// RunID は subagent_runs.id。記録を作れなかったときは空。
	RunID string
	// Async は第2期の非同期実行で作られた run かを表す。
	Async bool
	// SuppressNotify は async でも notified_at を埋める（起動失敗の後片付け用）。
	SuppressNotify bool
}

// CallResult は 1 回の呼び出しの結果。
type CallResult struct {
	// Outcomes は tasks の順。
	Outcomes []Outcome
	// Elapsed は呼び出し全体の実行時間。
	Elapsed time.Duration
	// Failed は全タスクが失敗したか、合算予算を超えたかを表す。
	Failed bool
	// BudgetExceeded は合算予算を超えたかを表す（R-SUB-11）。
	BudgetExceeded bool
	// BudgetByCalls は超過の根拠が max_calls_per_call かを表す（R-SUB-11）。
	// コスト不明の子が 1 件でも完了した呼び出しで true になる。
	BudgetByCalls bool
	// BudgetUsed は呼び出し内の合算コスト（R-SUB-11）。
	BudgetUsed float64
	// BudgetLimit は合算コストの上限（R-SUB-11）。0 なら無効。
	BudgetLimit float64
	// BudgetCalls は呼び出し内のモデル呼び出し回数の合算（R-SUB-11）。
	BudgetCalls int
	// BudgetCallsLimit は max_calls_per_call（BudgetByCalls のときの上限）。
	BudgetCallsLimit int
}

// RunCall は全タスクを事前検証し、検証を通ったものだけを実行する。
//
// 即時エラー（§4.2.4）は error で返し、子は 1 つも作らない。
// 実行基盤は一本化されており、同期でも非同期でも launch から登録する。
// 同期のときは handle.done を待つだけ、非同期のときは started を返す。
func (m *Manager) RunCall(
	ctx context.Context, parent *session.Session, parentCfg *config.Config,
	turnID string, in CallInput, onTool func(agent.ToolEvent),
) (*CallResult, error) {
	if parent == nil {
		return nil, errors.New("parent session is nil")
	}
	if parentCfg == nil {
		return nil, errors.New("parent config is nil")
	}
	tasks, cwd, err := m.prepare(parent, parentCfg, in)
	if err != nil {
		return nil, err
	}
	if in.Async && len(tasks) != 1 {
		return nil, errors.New("async subagent supports a single task")
	}
	var mcp []tool.Tool
	if m.mcpTools != nil {
		// MCP 一覧は呼び出しごとに 1 回だけ取り、全タスクで共有する（R-SUB-15a）。
		mcp = m.mcpTools()
	}
	c := &call{
		parent:      parent,
		cfg:         parentCfg,
		turnID:      turnID,
		cwd:         cwd,
		mcp:         mcp,
		onTool:      onTool,
		stopTimeout: m.stopTimeout,
		costLimit:   parentCfg.Subagent.CallMaxCostUSD,
		callsLimit:  parentCfg.Subagent.MaxCallsPerCall,
		total:       len(tasks),
	}
	started := time.Now()
	outcomes, err := m.launchTasks(ctx, c, tasks, in.Async)
	if err != nil {
		return nil, err
	}
	if in.Async {
		oc := asyncOutcome(outcomes[0])
		// started を返す通常起動は失敗扱いにしない。起動前の中断だけを失敗として返す。
		return &CallResult{Outcomes: []Outcome{oc}, Failed: oc.Status != StatusRunningAsync}, nil
	}
	result := &CallResult{Outcomes: outcomes}
	result.Elapsed = time.Since(started)
	result.BudgetUsed, result.BudgetCalls, result.BudgetByCalls, result.BudgetExceeded = c.budget()
	result.BudgetLimit = c.costLimit
	result.BudgetCallsLimit = c.callsLimit
	result.Failed = allFailed(result.Outcomes) || result.BudgetExceeded
	return result, nil
}

// asyncOutcome は非同期起動直後の Outcome を返す（started の整形は result 側が担う）。
//
// 起動前に中断が確定した Outcome は started に書き換えない（R-SUB-9）。
func asyncOutcome(outcome Outcome) Outcome {
	outcome.Async = true
	if outcome.Status == StatusInterrupted {
		return outcome
	}
	outcome.Status = StatusRunningAsync
	outcome.Text = fmt.Sprintf("started · run %s · check with action \"status\"", outcome.RunID)
	return outcome
}

// launchTasks は全タスクを max_parallel の範囲で起動し、tasks の順に Outcome と handle を返す。
//
// 同期呼び出しでは全 handle の done を待ち、Outcome は確定済みになる。
// 非同期呼び出し（単一タスク）では started の Outcome を返し、完了は通知と status/wait で知る。
// スロット待ちは親 ctx の間だけを守り（R-SUB-7）、まだ起動していないタスクは親の停止（interrupted')
// として確定する（R-SUB-9）。合算予算の判定（R-SUB-11）は起動直前に行うため、
// skipped になるタスクの組は tasks の順には決まらない（R-SUB-11 は順序を要求しない）。
func (m *Manager) launchTasks(ctx context.Context, c *call, tasks []preparedTask, async bool) ([]Outcome, error) {
	outcomes := make([]Outcome, len(tasks))
	if len(tasks) == 0 {
		return outcomes, nil
	}
	if async {
		outcome, _, err := m.launch(ctx, c, tasks[0], launchOptions{async: true})
		if err != nil {
			return nil, err
		}
		outcomes[0] = outcome
		return outcomes, nil
	}
	maxParallel := min(max(c.cfg.Subagent.MaxParallel, 1), len(tasks))
	slots := make(chan struct{}, maxParallel)
	var wg sync.WaitGroup
	for index, task := range tasks {
		if !acquire(ctx, slots) {
			// スロットを待っている間に親が停止した。子セッションも
			// subagent_runs も作らない（§4.3.3）。
			c.finishTask()
			outcomes[index] = c.waitFailure(newOutcome(task))
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			outcome, err := m.launchSync(ctx, c, task)
			if err != nil {
				outcomes[index] = c.launchFailure(newOutcome(task), err)
				c.finishTask()
				return
			}
			outcomes[index] = outcome
		})
	}
	wg.Wait()
	return outcomes, nil
}

// call は 1 回の subagent 呼び出しの共有状態。
type call struct {
	parent *session.Session
	cfg    *config.Config
	turnID string
	// cwd は呼び出し全体の作業ディレクトリ。
	cwd string
	// mcp は呼び出しで共有する MCP ツール一覧。
	mcp    []tool.Tool
	onTool func(agent.ToolEvent)
	// stopTimeout は子の後片付けを待つ猶予（R-SUB-9）。
	stopTimeout time.Duration
	// costLimit と callsLimit は 1 回の呼び出しの合算上限（R-SUB-11）。
	costLimit  float64
	callsLimit int

	mu       sync.Mutex
	lastSent time.Time
	// total は呼び出しのタスク数。done は確定したタスク数（並列の進捗表示、§4.6.1）。
	total int
	done  int
	// launched は起動したタスク数。最初の 1 件は必ず起動する。
	launched int
	// spent はコスト判明分の合算。
	spent float64
	// calls は全子のモデル呼び出し回数の合算。
	calls int
	// unknownCost はコスト不明の子が完了したかを表す。
	unknownCost bool
}

// startTask は合算予算の範囲内なら起動を 1 件数えて true を返す（R-SUB-11）。
//
// 最初の 1 件は予算に関係なく起動する。判定はセマフォ取得後・子の作成前に行う。
func (c *call) startTask() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.launched > 0 && c.exceededLocked() {
		return false
	}
	c.launched++
	return true
}

// finishTask は確定したタスクを 1 件数える。
func (c *call) finishTask() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done++
}

// addOutcome は完了したタスクのコストと呼び出し回数を呼び出し全体へ合算する。
func (c *call) addOutcome(outcome Outcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls += outcome.Calls
	if outcome.CostKnown {
		c.spent += outcome.CostUSD
		return
	}
	c.unknownCost = true
}

// budget は合算の内訳と、上限を超えたか・その根拠を返す。
//
// byCalls は超過の根拠が max_calls_per_call か（コスト不明の子が完了したか）を表す。
func (c *call) budget() (used float64, calls int, byCalls, exceeded bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spent, c.calls, c.unknownCost, c.exceededLocked()
}

// exceededLocked は合算が上限を超えたかを返す。mu を保持したまま呼ぶ。
//
// コスト不明の子が 1 件でも完了していれば、合算コストの代わりに
// max_calls_per_call（全子のモデル呼び出し回数の合算）で判定する。
// コストがすべて既知なら合算コストで判定する。どちらも 0 は無効（R-SUB-11）。
func (c *call) exceededLocked() bool {
	if c.unknownCost {
		return c.callsLimit > 0 && c.calls > c.callsLimit
	}
	return c.costLimit > 0 && c.spent > c.costLimit
}

// stopStatus は ctx の終わり方を分類する。
func (c *call) stopStatus(ctx context.Context) string {
	if ctx.Err() != nil {
		return StatusInterrupted
	}
	return ""
}

// stopReason は実行中の停止理由を返す。
func (c *call) stopReason(status string) string {
	if status == StatusInterrupted {
		return "subagent interrupted"
	}
	return ""
}

// preparedTask は検証と解決を終えた 1 タスク。
type preparedTask struct {
	task     string
	label    string
	preset   string
	provider string
	model    string
	// reasoningEffort は子の Thinking Level。空なら親を引き継ぐ。
	reasoningEffort string
	title           string
}

// prepare は全タスクを事前検証し、呼び出し全体の cwd とともに返す（§4.2.4）。
func (m *Manager) prepare(
	parent *session.Session, parentCfg *config.Config, in CallInput,
) ([]preparedTask, string, error) {
	if len(in.Tasks) == 0 {
		return nil, "", errors.New("task is required")
	}
	maxTasks := min(m.startup.MaxTasks, parentCfg.Subagent.MaxTasks)
	if len(in.Tasks) > maxTasks {
		return nil, "", fmt.Errorf("tasks exceeds %d items", maxTasks)
	}
	cwd, err := resolveCWD(parent.CWD(), in.CWD)
	if err != nil {
		return nil, "", err
	}
	taskLimit := min(m.startup.TaskMaxChars, parentCfg.Subagent.TaskMaxChars)

	tasks := make([]preparedTask, 0, len(in.Tasks))
	presetCounts := make(map[string]int, len(in.Tasks))
	for _, item := range in.Tasks {
		task := strings.TrimSpace(item.Task)
		if task == "" {
			return nil, "", errors.New("task is required")
		}
		if utf8.RuneCountInString(task) > taskLimit {
			return nil, "", fmt.Errorf("task exceeds %d characters", taskLimit)
		}
		preset := strings.TrimSpace(item.Preset)
		model := strings.TrimSpace(item.Model)
		providerName := strings.TrimSpace(item.Provider)
		if preset != "" && (model != "" || providerName != "") {
			return nil, "", errors.New("preset cannot be combined with model or provider")
		}
		// プリセットが無い実行は親モデルを継承してしまうため、別モデルでの実行を
		// 保証するには preset の明示指定を必須にする。model/provider の直接指定も
		// プリセット名が付かず表示と実績が揃わないため許可しない。
		if preset == "" {
			return nil, "", presetRequiredError(parentCfg)
		}
		resolved, ref, err := resolvePreset(parentCfg, preset)
		if err != nil {
			return nil, "", err
		}
		preset = ref
		providerName, model, err = m.resolveModel(parent, parentCfg, providerName, model, resolved)
		if err != nil {
			return nil, "", err
		}
		reasoningEffort := ""
		if resolved != nil {
			reasoningEffort = strings.ToLower(strings.TrimSpace(resolved.ReasoningEffort))
			if reasoningEffort != "" && !m.reasoningAllowed(providerName, model, reasoningEffort) {
				return nil, "", fmt.Errorf("preset %q reasoning_effort %q is not supported by model %q", preset, reasoningEffort, model)
			}
		}
		if preset != "" {
			presetCounts[preset]++
		}
		label := sanitizeLabel(item.Label)
		tasks = append(tasks, preparedTask{
			task:            task,
			label:           label,
			preset:          preset,
			provider:        providerName,
			model:           model,
			reasoningEffort: reasoningEffort,
		})
	}

	// 既定ラベルは並列実行のときだけ付ける（§4.2.2）。単一実行は label も preset も
	// 無ければ空のままにし、整形側がヘッダに名前を出さない。
	if len(tasks) > 1 {
		seen := make(map[string]int, len(tasks))
		for index := range tasks {
			if tasks[index].label != "" {
				continue
			}
			if name := tasks[index].preset; name != "" {
				seen[name]++
				if presetCounts[name] > 1 {
					tasks[index].label = fmt.Sprintf("%s-%d", name, seen[name])
				} else {
					tasks[index].label = name
				}
				continue
			}
			tasks[index].label = fmt.Sprintf("task-%d", index+1)
		}
	}
	for index := range tasks {
		tasks[index].title = taskTitle(tasks[index])
	}
	return tasks, cwd, nil
}

// presetRequiredError は preset 未指定（またはプリセット未設定）のときのエラーを返す。
//
// 呼出側は Available の中から用途に合うものを選び直して再呼出しする。
func presetRequiredError(parentCfg *config.Config) error {
	available := presetRefs(parentCfg)
	if len(available) == 0 {
		return errors.New("preset is required; no presets are configured")
	}
	return fmt.Errorf("preset is required. Available: %s", strings.Join(available, ", "))
}

// presetRefs はプリセットの指定方法（ハッシュ）をエラー文用に並べる。
//
// 名前は外部（モデル）へ出さない。ハッシュだけを公開し、解決時に内部で
// 正規名へ変換する。
func presetRefs(parentCfg *config.Config) []string {
	refs := make([]string, 0, len(parentCfg.Subagent.Presets))
	for _, preset := range parentCfg.Subagent.Presets {
		refs = append(refs, presetHash(preset))
	}
	return refs
}

// presetHash はプリセット（説明・名前）の短いハッシュを返す。
//
// 用途説明と名前を含めることで、provider/model/effort が同じでも
// 用途の違うプリセット同士のハッシュが衝突しない。区切りに NUL を使い、
// 説明や名前に「/」が含まれても別の入力と同じハッシュにならないようにする。
func presetHash(preset config.SubagentPreset) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(preset.Description) + "\x00" + strings.TrimSpace(preset.Name)))
	return hex.EncodeToString(sum[:])[:8]
}

// resolvePreset は preset の指定（ハッシュ先頭8桁）を
// セッションのスナップショットから解決し、解決後のプリセットと正規名を返す（R-SUB-14）。
//
// 名前は外部へ公開しないため、指定はハッシュのみ受け付ける。解決後の正規名は
// 記録・表示などの内部用にだけ使う。
func resolvePreset(parentCfg *config.Config, ref string) (*config.SubagentPreset, string, error) {
	if ref == "" {
		return nil, "", nil
	}
	presets := parentCfg.Subagent.Presets
	// ハッシュの先頭8桁で指定する。同じハッシュが複数ある場合は曖昧として拒否する。
	query := strings.ToLower(strings.TrimSpace(ref))
	if query != "" {
		var matched *config.SubagentPreset
		count := 0
		for index := range presets {
			if presetHash(presets[index]) == query {
				resolved := presets[index]
				matched = &resolved
				count++
			}
		}
		if count == 1 {
			return matched, strings.TrimSpace(matched.Name), nil
		}
		if count > 1 {
			return nil, "", fmt.Errorf("ambiguous preset hash %q", ref)
		}
	}
	available := presetRefs(parentCfg)
	if len(available) == 0 {
		return nil, "", fmt.Errorf("unknown preset %q. Available: none", ref)
	}
	return nil, "", fmt.Errorf("unknown preset %q. Available: %s", ref, strings.Join(available, ", "))
}

// resolveModel は provider と model の組を解決する（§4.4.2）。
func (m *Manager) resolveModel(
	parent *session.Session, parentCfg *config.Config,
	providerName, model string, preset *config.SubagentPreset,
) (string, string, error) {
	providerName, model = resolveModelPair(parent, parentCfg, providerName, model, preset)
	if _, ok := parentCfg.Providers[providerName]; !ok {
		return "", "", fmt.Errorf("provider %q is not configured", providerName)
	}
	if model == "" {
		// provider だけの指定で default_model が無い場合と、親の model が空の場合。
		return "", "", fmt.Errorf("model is required for provider %q", providerName)
	}
	if !m.modelEnabled(providerName, model) {
		return "", "", fmt.Errorf("model %q is not enabled for provider %q", model, providerName)
	}
	return providerName, model, nil
}

// resolveModelPair は引数とプリセットから provider と model の組を決める。
func resolveModelPair(
	parent *session.Session, parentCfg *config.Config,
	providerName, model string, preset *config.SubagentPreset,
) (string, string) {
	switch {
	case preset != nil:
		return strings.TrimSpace(preset.Provider), strings.TrimSpace(preset.Model)
	case providerName != "" && model != "":
		return providerName, model
	case model != "":
		return parent.Provider(), model
	case providerName != "":
		profile, ok := parentCfg.Providers[providerName]
		if !ok {
			return providerName, ""
		}
		return providerName, strings.TrimSpace(profile.DefaultModel)
	default:
		return parent.Provider(), parent.Model()
	}
}

// reasoningAllowed はプリセットの Thinking Level がそのモデルで使えるかを返す。
//
// モデル情報が無い・対応が不明なら許可する（セッション画面と同じ扱い）。
// 不正値は reasoning.Valid で弾く（モデル情報の有無によらない）。
func (m *Manager) reasoningAllowed(providerName, modelID, effort string) bool {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" {
		return true
	}
	if !reasoning.Valid(effort) {
		return false
	}
	if m.models == nil {
		return true
	}
	entry, ok := m.models.Entry(providerName)
	if !ok {
		return true
	}
	for index := range entry.Models {
		candidate := &entry.Models[index]
		if candidate.ID != modelID {
			continue
		}
		return candidate.ReasoningEffortAllowed(effort)
	}
	return true
}

// modelEnabled は models.json に記録がある場合だけモデルの有効性を確認する（§4.4.2）。
func (m *Manager) modelEnabled(providerName, model string) bool {
	if m.models == nil {
		return true
	}
	entry, ok := m.models.Entry(providerName)
	if !ok || len(entry.Models) == 0 {
		// 記録が無ければ起動を許可し、プロバイダのエラーを子の失敗として返す。
		return true
	}
	for _, candidate := range entry.Models {
		if candidate.ID == model && !candidate.Disabled {
			return true
		}
	}
	return false
}

// newOutcome はタスクの初期 Outcome を返す。
func newOutcome(task preparedTask, parentID ...string) Outcome {
	outcome := Outcome{Label: task.label, Preset: task.preset}
	if len(parentID) > 0 {
		outcome.ParentSessionID = parentID[0]
	}
	return outcome
}

// executeChild は子ターンの実行と確定だけを行う共通コア（第2期 §4.2）。
//
// abandoned が true のときは Outcome を確定せず、起動時回復に委ねる（第1期の abandon 仕様）。
// started は経過時間の基準として呼び出し側から渡す。
func (m *Manager) executeChild(
	ctx context.Context, c *call, task preparedTask,
	child *session.Session, ag *agent.Agent, turn *repository.Turn,
	reporter *progress, outcome Outcome, started time.Time,
) (result Outcome, abandoned bool) {
	turnOutcome, abandoned2 := m.runTurn(ctx, c, ag, turn, reporter)
	abandoned = abandoned2
	if abandoned {
		// 子ターンは起動時回復（RecoverRunning）で確定するので、ここでは記録を確定しない。
		status := c.stopStatus(ctx)
		if status == "" {
			status = StatusFailed
		}
		outcome.Elapsed = time.Since(started)
		return fail(outcome, status, "subagent did not stop in time"), true
	}
	if turnOutcome.err != nil {
		outcome = fail(outcome, StatusFailed, turnOutcome.err.Error())
	} else {
		outcome.Status = outcomeStatus(turnOutcome.outcome.Status)
		outcome.Error = turnOutcome.outcome.Error
		outcome.Calls = turnOutcome.outcome.Calls
		outcome.Usage = turnOutcome.outcome.Usage
		outcome.Text = turnOutcome.outcome.Text
	}
	// 親または利用者の停止（ctx キャンセル）なら interrupted として分類する。
	if status := c.stopStatus(ctx); status != "" && outcome.Status == StatusFailed {
		outcome.Status = status
		outcome.Error = c.stopReason(status)
	}
	if outcome.Status != StatusCompleted {
		// 中断・上限停止では最終本文が空になり得るため、子の transcript から拾う。
		if text := lastAssistantText(child.Messages()); text != "" {
			outcome.Text = text
			outcome.Partial = true
		}
	}
	outcome.Failed = outcome.Status != StatusCompleted
	outcome.Elapsed = time.Since(started)
	if outcome.Usage.CostUSD != nil {
		outcome.CostUSD = *outcome.Usage.CostUSD
	}
	outcome.CostKnown = outcome.Usage.CostKnown
	c.addOutcome(outcome)

	runID := outcome.RunID
	if runID != "" {
		// 中断で ctx がキャンセルされていても記録は残す。
		if err := m.store.finish(context.WithoutCancel(ctx), runID, outcome); err != nil {
			m.logger.Warn("サブエージェント実行の確定に失敗しました",
				"run_id", runID, "session_id", child.ID(), "error", err)
		}
	}
	return outcome, false
}

// StatusRunningAsync は async 起動直後の Outcome.Status。
const StatusRunningAsync = "running"

// pruneHandles は完了済み handle の蓄積を抑える（レビュー指摘4）。
//
// done が閉じた handle だけを対象に、登録総数が上限を超えたら古い順に外す。
// status/wait/output は DB からも答えられるため、完了 handle の喪失は表示の劣化にすぎない。
func (m *Manager) pruneHandles() {
	const maxHandles = 64
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.handles) <= maxHandles {
		return
	}
	// 完了済みだけを古い順に列挙して間引く。
	type entry struct {
		id        string
		startedAt time.Time
	}
	var doneList []entry
	for id, h := range m.handles {
		select {
		case <-h.done:
			doneList = append(doneList, entry{id: id, startedAt: h.startedAt})
		default:
		}
	}
	// 古い順に並べ替えて、必要分だけ外す。
	slices.SortFunc(doneList, func(a, b entry) int {
		return a.startedAt.Compare(b.startedAt)
	})
	for _, e := range doneList {
		if len(m.handles) <= maxHandles {
			break
		}
		delete(m.handles, e.id)
	}
}

// SetConfigResolver は resume 時の子設定解決関数を差し替える。
func (m *Manager) SetConfigResolver(fn func(sess *session.Session) (*config.Config, error)) {
	m.configResolver = fn
}

// SetMaxDurationResolver はサブエージェント実行時間上限（分）のライブ getter を差し替える。
func (m *Manager) SetMaxDurationResolver(fn func() int) {
	if fn == nil {
		m.maxDurationResolver.Store(nil)
		return
	}
	m.maxDurationResolver.Store(&fn)
}

// maxDurationMinFn は子エージェントに渡す時間上限 getter を返す。
// ライブ getter が設定されていればそれを優先し、未設定時は fallback を返す。
func (m *Manager) maxDurationMinFn(fallback int) func() int {
	if ptr := m.maxDurationResolver.Load(); ptr != nil {
		return *ptr
	}
	return func() int { return fallback }
}

// registerHandle は handle を登録簿へ入れる。
func (m *Manager) registerHandle(h *subagentHandle) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handles[h.runID] = h
}

// unregisterHandle は handle を登録簿から外す。
func (m *Manager) unregisterHandle(runID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.handles, runID)
}

// handleFor は run ID の handle を返す。無ければ nil。
func (m *Manager) handleFor(runID string) *subagentHandle {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.handles[runID]
}

// createRunRow は subagent_runs の行を作る。id を先に採番済みのときに使う（async）。
func (m *Manager) createRunRow(
	ctx context.Context, c *call, task preparedTask,
	child *session.Session, turn *repository.Turn, runID string, async bool,
) bool {
	record := repository.Run{
		ID:              runID,
		ParentSessionID: c.parent.ID(),
		ChildSessionID:  child.ID(),
		Task:            task.task,
		Provider:        task.provider,
		Model:           task.model,
		Status:          repository.RunRunning,
		StartedAt:       time.Now(),
		Async:           async,
	}
	if turn != nil && turn.ID != "" {
		childTurnID := turn.ID
		record.ChildTurnID = &childTurnID
	}
	if parentTurnID := strings.TrimSpace(c.turnID); parentTurnID != "" {
		record.ParentTurnID = &parentTurnID
	}
	if task.preset != "" {
		preset := task.preset
		record.Preset = &preset
	}
	if task.label != "" {
		label := task.label
		record.Label = &label
	}
	if err := m.store.create(ctx, record); err != nil {
		m.logger.Warn("サブエージェント実行の作成に失敗しました",
			"session_id", child.ID(), "error", err)
		return false
	}
	return true
}

// runmgrStatus は Outcome.Status を run.Outcome.Status へ変換する。
func runmgrStatus(status string) string {
	if status == StatusCompleted {
		return "completed"
	}
	return runmgr.StatusError
}

// excerptText は 1 行要約用に本文を詰める（chat.excerpt と同等。attach 参照を除く）。
func excerptText(text string) string {
	fields := strings.Fields(text)
	kept := fields[:0]
	for _, field := range fields {
		if strings.HasPrefix(field, "attachment://") {
			continue
		}
		kept = append(kept, field)
	}
	joined := strings.Join(kept, " ")
	runes := []rune(joined)
	if len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return joined
}

// notifyFinished は async 子の完了通知を試みる（第2期計画書 §6.5）。
//
// 通知失敗は子の実行結果を変えない。対象セッションが実行中でなければ何もしない
// （DB に NULL のまま残り、次のターンで drain される、§6.6）。
func (m *Manager) notifyFinished(parentID, runID string, task preparedTask, res Outcome) {
	fn := m.notifier.Load()
	if fn == nil {
		return
	}
	// 空ステータスは failed として扱う（result.go の既存規則と揃える）。
	status := displayStatus(res.Status)
	// 表示名は drain 経路（runTitle）と揃えるため、task の見出し規則を使う。
	// task は preparedTask なので、label→preset→【無題】ではなく runTitle 相当の
	// 見出し（label→preset→task先頭）を displayName の代わりに使う。
	title := task.title
	if title == "" {
		title = displayName(task)
	}
	// taskTitle は "subagent: " 接頭辞付きのため剥がす。
	title = strings.TrimPrefix(title, "subagent: ")
	text := fmt.Sprintf("subagent %s (%s) %s in %s.\nOutput: sessions/%s/transcript.json\nInspect with the subagent tool: {\"action\":\"status\",\"id\":\"%s\"}",
		runID, title, status, formatSeconds(res.Elapsed), res.ChildSessionID, runID)
	defer func() {
		if r := recover(); r != nil {
			m.logger.Warn("サブエージェント完了通知に失敗しました", "run_id", runID, "panic", r)
		}
	}()
	(*fn)(parentID, Notification{RunID: runID, ParentSessionID: parentID, Text: text})
}

// acquire はセマフォを取得する（R-SUB-7）。
//
// スロットが空いていれば待たずに取得する。select は ctx.Done とセマフォの両方が
// ready になりうるため、待っていないタスクに待機の文面が付くのを避ける（§4.3.3）。
// ctx が終わった後は 3 番目の非ブロッキング取得だけを試す。空きスロットがあれば
// 取得して true を返すため、ctx 終了後もタスクは起動しうる（子セッションの作成は
// ctx で失敗し、後片付けされる）。
// tryAcquire はセマフォをブロックせずに取得を試みる。
func tryAcquire(sem chan struct{}) bool {
	select {
	case sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func acquire(ctx context.Context, sem chan struct{}) bool {
	select {
	case sem <- struct{}{}:
		return true
	default:
	}
	select {
	case sem <- struct{}{}:
		return true
	case <-ctx.Done():
	}
	// ctx が終わっていてもスロットが空いていれば、待っていない扱いで取得する。
	select {
	case sem <- struct{}{}:
		return true
	default:
		return false
	}
}

// waitFailure はスロット待ちで親 ctx が終わったときの Outcome を返す（§4.3.3）。
//
// セマフォ待ちは無進捗期限に含めないため、待ちで終わるのは親の停止だけである
// （R-SUB-7 / R-SUB-8）。子セッションも subagent_runs も作らない。
func (c *call) waitFailure(outcome Outcome) Outcome {
	return fail(outcome, StatusInterrupted, "subagent interrupted while waiting")
}

// turnRun は子ターンの実行結果。
type turnRun struct {
	outcome *agent.TurnOutcome
	err     error
}

// runTurn は子ターンを実行し、停止しない場合の猶予付きで待つ（R-SUB-9）。
//
// 戻り値の abandoned が true なら、子は猶予内に戻らなかった。子ターンは起動時回復で確定する。
func (m *Manager) runTurn(
	ctx context.Context, c *call, ag *agent.Agent, turn *repository.Turn, reporter *progress,
) (turnRun, bool) {
	done := make(chan turnRun, 1)
	go func() {
		outcome, err := ag.RunExistingTurn(ctx, turn)
		done <- turnRun{outcome: outcome, err: err}
	}()

	select {
	case result := <-done:
		return result, false
	case <-ctx.Done():
	}
	stopTimer := time.NewTimer(c.stopTimeout)
	defer stopTimer.Stop()
	select {
	case result := <-done:
		return result, false
	case <-stopTimer.C:
		// 親ターン終了後に SSE へ書かないよう、この子の進捗を止める。
		reporter.mute()
		return turnRun{}, true
	}
}

// report は子の進捗を親の subagent 行へ 1 行に縮約して流す（R-SUB-19）。
//
// immediate が false の更新は 500ms 以上間隔を空ける。間引き状態と完了数は call の
// mutex で守る（並列タスクから同時に呼ばれる）。
func (c *call) report(task preparedTask, detail string, immediate bool) {
	if c.onTool == nil {
		return
	}
	c.mu.Lock()
	if !immediate && time.Since(c.lastSent) < progressInterval {
		c.mu.Unlock()
		return
	}
	c.lastSent = time.Now()
	summary := progressSummary(task, detail, c.done, c.total)
	c.mu.Unlock()

	c.onTool(agent.ToolEvent{
		Phase:   agent.ToolStarted,
		Name:    Name,
		Summary: summary,
		Kind:    agent.ToolKindRun,
	})
}

// progressSummary は親の subagent 行に出す 1 行を作る（R-SUB-19）。
//
// 並列は完了数を名前の代わりに出す（例: 2/3 — bash: ...）。単一は表示名を冠する。
func progressSummary(task preparedTask, detail string, done, total int) string {
	if total > 1 {
		return fmt.Sprintf("%d/%d — %s", done, total, detail)
	}
	return displayName(task) + " — " + detail
}

// progress は 1 タスク分の進捗の縮約。停止しなかった子の進捗を以後無効化する（R-SUB-9）。
type progress struct {
	call *call
	task preparedTask
	// muted は子が猶予内に戻らなかったときに立てる。以後のイベントは親へ流さない。
	muted atomic.Bool
}

// send は子の進捗を親の subagent 行へ 1 行に縮約して流す。
func (p *progress) send(detail string, immediate bool) {
	if p == nil || p.muted.Load() {
		return
	}
	p.call.report(p.task, detail, immediate)
}

// mute は以後の進捗を無効化する。
func (p *progress) mute() {
	if p == nil {
		return
	}
	p.muted.Store(true)
}

// displayName は進捗行に出す名前を返す（label → preset → 【無題】）。
func displayName(task preparedTask) string {
	if task.label != "" {
		return task.label
	}
	if task.preset != "" {
		return task.preset
	}
	return unnamedLabel
}

// taskTitle は子セッションのタイトルを返す（§4.4.1）。
func taskTitle(task preparedTask) string {
	name := task.label
	if name == "" {
		name = task.preset
	}
	if name == "" {
		name = truncateRunes(strings.Join(strings.Fields(task.task), " "), titleTaskRunes)
	}
	return "subagent: " + name
}

// sanitizeLabel は label を 20 ルーンに整える（§4.2.2）。
//
// 改行・制御文字は空白へ置き換え、先頭の # を落とす。
func sanitizeLabel(raw string) string {
	replaced := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	label := strings.TrimSpace(replaced)
	label = strings.TrimSpace(strings.TrimLeft(label, "#"))
	return truncateRunes(label, labelMaxRunes)
}

// truncateRunes はルーン数で切り詰める。
func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

// resolveCWD は子の作業ディレクトリを解決する（R-SUB-24）。
//
// 空なら親の cwd。相対パスは親の cwd 基準で解決する（プロセスの cwd ではない）。
// 配置の制限はしない。存在とディレクトリであることだけを確認する。
func resolveCWD(parentCWD, raw string) (string, error) {
	cwd := strings.TrimSpace(raw)
	if cwd == "" {
		return parentCWD, nil
	}
	if !filepath.IsAbs(cwd) {
		cwd = filepath.Join(parentCWD, cwd)
	}
	abs, err := filepath.Abs(cwd)
	if err == nil {
		if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
			return abs, nil
		}
	}
	return "", fmt.Errorf("cwd is not a directory: %s", strings.TrimSpace(raw))
}

// childConfigs は子用の実行設定と保存用スナップショットを作る（§4.4.1）。
//
// どちらも親の設定（sessionCfg 解決済み）の複製に、子の上限とネスト禁止を適用する。
// childConfigsWithEffort はプリセットの Thinking Level を子の両設定へ反映する。
// effort が空なら親を引き継ぐ（従来動作）。
func childConfigsWithEffort(parentCfg *config.Config, effort string) (*config.Config, *config.Snapshot) {
	enabled := false
	child := *parentCfg
	child.Agent.MaxCostUSD = parentCfg.Subagent.MaxCostUSD
	if effort != "" {
		child.Agent.ReasoningEffort = effort
	}
	// 子の進捗ノートは親に届かず、コンテキストを食うだけ（§4.4.3）。
	child.Agent.ProgressUpdates = false
	child.Subagent = parentCfg.Subagent
	child.Subagent.Enabled = &enabled

	snapshot := parentCfg.Snapshot()
	snapshot.Agent.MaxCostUSD = child.Agent.MaxCostUSD
	if effort != "" {
		snapshot.Agent.ReasoningEffort = effort
	}
	snapshot.Agent.ProgressUpdates = false
	if snapshot.Subagent != nil {
		snapshot.Subagent.Enabled = &enabled
	}
	return &child, &snapshot
}

// retryPolicy は親と同じリトライ方針を子へ渡す。
func retryPolicy(cfg *config.Config) *provider.RetryPolicy {
	return &provider.RetryPolicy{
		RequestMaxRetries:          cfg.Agent.RequestMaxRetries,
		StreamMaxRetries:           cfg.Agent.StreamMaxRetries,
		IdleTimeout:                time.Duration(cfg.Agent.StreamIdleTimeoutMS) * time.Millisecond,
		StreamRetryablePatterns:    cfg.Agent.StreamRetryablePatterns,
		StreamNonRetryablePatterns: cfg.Agent.StreamNonRetryablePatterns,
	}
}

// outcomeStatus は子ターンのステータスを Outcome.Status へ変換する。
func outcomeStatus(status repository.TurnStatus) string {
	switch status {
	case repository.TurnReplied, repository.TurnDone:
		return StatusCompleted
	case repository.TurnStoppedMaxDuration:
		return StatusStoppedMaxDuration
	case repository.TurnStoppedMaxCost:
		return StatusStoppedMaxCost
	default:
		return StatusFailed
	}
}

// fail は失敗の Outcome を返す。
func fail(outcome Outcome, status, reason string) Outcome {
	outcome.Status = status
	outcome.Error = reason
	outcome.Failed = true
	return outcome
}

// allFailed は全タスクが失敗したかを返す（§4.3.2）。
func allFailed(outcomes []Outcome) bool {
	if len(outcomes) == 0 {
		return false
	}
	for _, outcome := range outcomes {
		if !outcome.Failed {
			return false
		}
	}
	return true
}

// lastAssistantText は transcript の最後のアシスタント本文を返す。
//
// tool_calls だけのメッセージ（本文が空）は除く。ハーネスノートは user ロールなので
// ここには現れない。
func lastAssistantText(messages []transcript.Message) string {
	for _, message := range slices.Backward(messages) {
		if message.Role != transcript.RoleAssistant {
			continue
		}
		if text := strings.TrimSpace(message.Content.Text()); text != "" {
			return text
		}
	}
	return ""
}
