// Package agent は 1 ターンのエージェントループを実装する（docs/機能仕様書.md §4.3）。
//
// ループは「ステータス行を末尾へ追記 → モデル呼び出し → アシスタント応答を追記 →
// tool_calls を順次実行して結果を追記」を繰り返し、ツール呼び出しの無い応答で終了する。
// transcript の正は session.Session が保持し、このパッケージは Web や SSE に依存しない。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"freeman/internal/attachment"
	"freeman/internal/config"
	"freeman/internal/logx"
	"freeman/internal/prompt"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/shell"
	"freeman/internal/skill"
	"freeman/internal/tool"
	"freeman/internal/trace"
	"freeman/internal/transcript"
)

const (
	// maxEmptyResponses は空応答をエラーにするまでの連続回数（R-AGT-6）。
	maxEmptyResponses = 3
	// interruptTimeout は中断時の後片付け（ツール結果補完とターン確定）の上限。
	interruptTimeout = 30 * time.Second
	// interruptedReason は利用者の停止操作でターンを中断した理由。
	interruptedReason = "利用者が停止しました"
	// interruptedNote は中断時に末尾へ追記するハーネスノート（R-STS-2）。
	interruptedNote = "利用者の停止操作でターンを中断しました。"
	// compactionFallbackThresholdTokens は文脈長不明・threshold_tokens 未指定時の緊急圧縮閾値。
	compactionFallbackThresholdTokens = 120_000
	// emergencyCompactCooldownTokens は緊急圧縮後に次の緊急圧縮を許可するまでの増加トークン幅。
	emergencyCompactCooldownTokens = 20_000
	// emergencyCompactRatioPercent は文脈長に対する緊急圧縮の既定割合（%）。
	emergencyCompactRatioPercent = 80
	// emergencyHighRatioPercent は即座に強圧縮へ切り替える文脈使用率（%）。
	emergencyHighRatioPercent = 90
	// emergencyMinKeepRecentTokens は強圧縮（高使用率時・オーバーフロー回復時）で残す直近トークン数の下限。
	emergencyMinKeepRecentTokens = 4_000
	// emergencyMinCooldownTokens は適応クールダウンの下限トークン幅。
	emergencyMinCooldownTokens = 4_000
	// emergencyOverflowNoToolNote はツール出力の省略で縮められないときの警告ノート。
	emergencyOverflowNoToolNote = "コンテキスト使用量が上限に近づいていますが、省略可能な古いツール出力がありません。" + session.HistoryEditName + " で古い履歴を整理するか、一度ユーザーへ中間報告してターンを区切ってください。"
	// emergencyOverflowDisabledNote は自動コンパクション無効時に上限へ近づいたときの警告ノート。
	emergencyOverflowDisabledNote = "コンテキスト使用量が上限に近づいています（自動コンパクションは無効です）。" + session.HistoryEditName + " で古い履歴を整理するか、一度ユーザーへ中間報告してターンを区切ってください。"
	// overflowDisabledReason は自動コンパクション無効時のオーバーフロー停止理由。
	overflowDisabledReason = "コンテキスト上限に達したため停止しました（自動コンパクションは無効です）。新しいセッションで続けるか、" + session.HistoryEditName + " で古い履歴を整理してください。"
	// overflowNoKeepRecentReason は keep_recent_tokens <= 0 により圧縮を実行できない場合のオーバーフロー停止理由。
	overflowNoKeepRecentReason = "コンテキスト上限に達したため停止しました（keep_recent_tokens が 0 以下のため自動コンパクションは実行されません）。新しいセッションで続けるか、" + session.HistoryEditName + " で古い履歴を整理してください。"
	// overflowNoToolReason は省略可能なツール出力が無い場合のオーバーフロー停止理由。
	overflowNoToolReason = "コンテキスト上限に達し、省略可能な古いツール出力が無いため停止しました。新しいセッションで続けるか、" + session.HistoryEditName + " で古い履歴を整理してください。"
	// overflowRetryFailedReason は圧縮後の再試行でも回復しなかった場合のオーバーフロー停止理由。
	overflowRetryFailedReason = "コンテキスト上限に達したため圧縮して再試行しましたが、回復できなかったため停止しました。新しいセッションで続けるか、" + session.HistoryEditName + " で古い履歴を整理してください。"
)

// Streamer はモデル呼び出しの境界。利用側の agent が必要とするメソッドだけを置く。
//
// 実装は provider.Client。モデル一覧の取得（Models）は agent では使わないため含めない。
type Streamer interface {
	// Stream は Chat Completions を SSE で実行し、イベントを順に返す。
	// 戻り値のチャネルは必ず close される。送信前の検証エラーだけを戻り値で返す。
	Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error)
}

// Options はエージェントの生成入力。
type Options struct {
	// Session は対象セッション。必須。
	Session *session.Session
	// Chat はモデル呼び出しの境界。必須。
	Chat Streamer
	// Config はセッション開始時の設定。必須。
	Config *config.Config
	// Tools は使用するツール。nil なら bash / edit / write を登録する（D8）。
	Tools *tool.Registry
	// ExtraTools は既定ツール（bash / edit / write）の後に続けて登録するツール。
	// MCP ツールのように agent が実装を知らないツールを配線側から渡す（§12.13）。
	// Tools が nil のときだけ使う。
	ExtraTools []tool.Tool
	// SessionManager は session_new が新しいセッションを作るための Manager。nil なら session_new は登録されない。
	SessionManager *session.Manager
	// NewSessionRunner は session_new の run モードの実行境界。nil なら run は使えない。
	// 配線側（internal/web/chat）が渡す。agent は実体を知らない。
	NewSessionRunner session.NewSessionRunner
	// ExtraInvokeOnly は tool_invoke 経由でのみ実行できるツール名（例: subagent）。
	// Tools が非 nil のときは使わない（呼び出し側がレジストリを確定している）。
	ExtraInvokeOnly []string
	// SystemPrompt はセッションの system プロンプト。空なら prompt.System で組み立てる。
	// サブエージェントの子は境界文を足したプロンプトをここへ渡す（§4.4.4）。
	SystemPrompt string
	// Context は初回の <context> ブロックの入力。nil ならセッションの値から作る。
	// サブエージェントの子は親セッションの行を足した入力をここへ渡す（R-SUB-16）。
	Context *prompt.ContextOptions
	// Attachments は送信直前の添付展開。nil なら attachment://<id> を展開しない。
	Attachments *attachment.Expander
	// Models は models.json のストア。nil ならモデル単価の解決に使わない。
	Models *provider.ModelsStore
	// Events はターン中の通知先。ゼロ値なら何も通知しない。
	Events Events
	// MCPMaxCallsPerTurn は 1 ターンあたりの MCP 呼び出し回数の上限。0 以下なら無制限（R-MCP-17）。
	// 値は配線側（internal/web/chat と internal/subagent）が MCP の設定から読んで渡す。
	// agent は MCP の設定を読まない（D-MCP-11）。
	MCPMaxCallsPerTurn int
	// Logger は警告の出力先。nil なら slog.Default。
	Logger *slog.Logger
	// WrapUpOnMaxDuration が true のとき、時間上限到達時に [harness] のまとめ指示を追記して
	// 1 回だけ最終モデル呼び出し（ラップアップ呼び出し）を行ってから stopped_max_duration で確定する。
	// false（親エージェント）のときは即 stopped_max_duration で停止する。
	WrapUpOnMaxDuration bool
	// MaxDurationMin は prepareIteration() 境界で現在の時間上限（分）を読む getter。
	// nil の場合は Config.Agent.MaxDurationMin を参照する。
	MaxDurationMin func() int
	// now は経過時間計測に使う時刻関数（テスト注入用）。nil なら time.Now。
	now func() time.Time
	// OnHarnessNotesDelivered はハーネスノートを transcript へ追記できたときに
	// 通知元の run ID 一覧で呼ばれる（第2期の完了通知の確定用）。nil なら何もしない。
	OnHarnessNotesDelivered func(runIDs []string)
}

// Agent は 1 セッション分のエージェント。
//
// system プロンプトは生成時に 1 回だけ組み立て、以降は再構築しない（R-PRM-5）。
// ターンは直列に実行する（同一セッションの同時実行は M4 の RunManager が排他する）。
type Agent struct {
	session *session.Session
	chat    Streamer
	cfg     *config.Config
	tools   *tool.Registry
	attach  *attachment.Expander
	models  *provider.ModelsStore
	events  Events
	logger  *slog.Logger
	tracer  *Tracer
	system  string
	// context は初回 <context> の入力。nil ならセッションの値から作る。
	context *prompt.ContextOptions
	// mcpMaxCallsPerTurn は 1 ターンあたりの MCP 呼び出し回数の上限。0 以下なら無制限。
	mcpMaxCallsPerTurn int
	// wrapUpOnMaxDuration は時間上限到達時に 1 回だけ最終報告のモデル呼び出しを行うか。
	wrapUpOnMaxDuration bool
	// getMaxDurationMin は時間上限（分）のライブ getter。nil なら a.cfg.Agent.MaxDurationMin。
	getMaxDurationMin func() int
	// now は現在時刻関数。nil なら time.Now。
	now func() time.Time
	// onHarnessNotesDelivered はノート追記の確定通知（第2期）。nil なら何もしない。
	onHarnessNotesDelivered func(runIDs []string)

	mu      sync.Mutex
	toolSeq int
	// prefixHash は直前のモデル呼び出しのキャッシュ対象プレフィックスの SHA-256（A6）。
	prefixHash string
	// toolsHash は直前のモデル呼び出しの tools だけの SHA-256。プレフィックスが変わった
	// 理由が MCP のツール更新かどうかの判定に使う（R-CCH-5）。
	toolsHash string
}

// fixedTools はスナップショットの固定定義を tool.FixedTool へ変換する（D-TS-11）。
func fixedTools(pinned []config.PinnedTool) []tool.FixedTool {
	if len(pinned) == 0 {
		return nil
	}
	fixed := make([]tool.FixedTool, 0, len(pinned))
	for _, item := range pinned {
		fixed = append(fixed, tool.FixedTool{
			Definition: tool.Definition{
				Name:        item.Name,
				Description: item.Description,
				Parameters:  append(json.RawMessage(nil), item.Parameters...),
			},
			Origin: tool.Origin{MCP: &tool.MCPOrigin{
				Server:    item.Origin.Server,
				Transport: item.Origin.Transport,
				Tool:      item.Origin.Tool,
			}},
		})
	}
	return fixed
}

// New はエージェントを作る。
//
// システムプロンプトはここで 1 回だけプレースホルダを置換する（R-PRM-1）。<context> ブロックは
// 最初のターンでだけ前置する（R-PRM-3）。
func New(opts Options) (*Agent, error) {
	if opts.Session == nil {
		return nil, errors.New("セッションが nil です")
	}
	if opts.Chat == nil {
		return nil, errors.New("プロバイダが nil です")
	}
	if opts.Config == nil {
		return nil, errors.New("設定が nil です")
	}
	logger := logx.Or(opts.Logger)
	registry := opts.Tools
	if registry == nil {
		// tools 節に応じた共通の構築経路を使う（§13.2 / §13.13.3）。
		// 履歴ツールはセッションに束ねるため、子のレジストリにも自動で入る。
		// 公開一覧には載せず、tool_search → tool_invoke でのみ辿る。
		inspectTool := session.NewHistoryInspectTool(opts.Session).WithHome(opts.Config.Home)
		if opts.SessionManager != nil {
			inspectTool.WithRunningChecker(opts.SessionManager.IsRunning)
		}
		sessionTools := []tool.Tool{
			inspectTool,
			session.NewHistoryEditTool(opts.Session),
			session.NewHistoryAttachTool(opts.Session),
			session.NewCompactContextTool(
				opts.Session,
				opts.Config.Agent.Compaction.Enabled,
				opts.Config.Agent.Compaction.KeepRecentTokens,
			),
		}
		// session_new は Manager が要るため、配線側が Runner と一緒に渡したときだけ登録する。
		// Runner は run モードの実行境界も兼ねる。未登録の InvokeOnly は Build がエラーにするため、
		// 登録したときだけ名を足す。
		invokeOnly := []string{
			session.HistoryInspectName,
			session.HistoryEditName,
			session.HistoryAttachName,
			session.CompactContextName,
		}
		if opts.NewSessionRunner != nil && opts.SessionManager != nil {
			sessionTools = append(sessionTools, session.NewSessionNewTool(opts.SessionManager, opts.Session, opts.NewSessionRunner))
			invokeOnly = append(invokeOnly, session.SessionNewName)
		}
		// スキル（$FREEMAN_HOME/skills 配下の md）も検索索引からだけ辿る。
		// 読み込みに失敗してもエージェントは作れる（スキルが索引に載らないだけ）。
		// main の Deploy と同じ縮退動作にする。
		skillTools, skillWarnings, err := skill.Load(opts.Config.Home)
		if err != nil {
			logger.Warn("スキルの読み込みに失敗しました", "error", err)
		}
		for _, warning := range skillWarnings {
			logger.Warn("スキルをスキップしました", "detail", warning)
		}
		for _, item := range skillTools {
			sessionTools = append(sessionTools, item)
			invokeOnly = append(invokeOnly, item.Definition().Name)
		}
		// environment_info もスキルと同じく InvokeOnly で辿る。
		// 値は解決済み設定（Home / ConfigPath）とセッションからスナップショットを作るため、
		// バイナリ配布されたエージェントでもホーム構成を推測なしに取得できる。
		// 返す項目を増やすときは許可リスト（EnvironmentInfoValues）の更新も行うこと。
		cfg := opts.Config
		environmentInfo := tool.NewEnvironmentInfo(tool.EnvironmentInfoValues{
			Home:           cfg.Home,
			SkillsDir:      filepath.Join(cfg.Home, skill.DirName),
			ConfigPath:     cfg.ConfigPath,
			SessionsDir:    filepath.Join(cfg.Home, "sessions"),
			DBPath:         cfg.DB.Path,
			MCPCacheFile:   cfg.MCP.CacheFile,
			CWD:            opts.Session.CWD(),
			SessionDir:     opts.Session.Dir(),
			TranscriptPath: opts.Session.TranscriptPath(),
		})
		sessionTools = append(sessionTools, environmentInfo)
		invokeOnly = append(invokeOnly, tool.EnvironmentInfoName)
		allExtra := append(append([]tool.Tool{}, sessionTools...), opts.ExtraTools...)
		shellSpec, err := shell.Resolve(opts.Config.Agent.Shell)
		if err != nil {
			return nil, err
		}
		built, err := tool.Build(tool.BuildInput{
			BashTimeout:          time.Duration(opts.Config.Agent.BashTimeoutSec) * time.Second,
			Shell:                shellSpec,
			MCP:                  allExtra,
			InvokeOnly:           append(invokeOnly, opts.ExtraInvokeOnly...),
			MaxResults:           opts.Config.Tools.Search.MaxResults,
			DetailSchemaMaxChars: opts.Config.Tools.Search.DetailSchemaMaxChars,
			AlwaysPublic:         opts.Config.Tools.Search.AlwaysPublic,
			Fixed:                fixedTools(opts.Config.Tools.Search.Pinned),
			FixedResolved:        opts.Config.Tools.Search.PinnedResolved,
		})
		if err != nil {
			return nil, err
		}
		for _, name := range built.Missing {
			// 一覧に無い always_public は公開せず、警告だけを残す（R-TS-10）。
			logger.Warn("always_public のツールが見つかりません", "session_id", opts.Session.ID(), "tool", name)
		}
		registry = built.Registry
	}
	system := opts.SystemPrompt
	if strings.TrimSpace(system) == "" {
		built, err := prompt.System(prompt.Options{
			TranscriptPath: opts.Session.TranscriptPath(),
			AppendPrompt:   opts.Config.Agent.SystemPromptAppend,
		})
		if err != nil {
			return nil, fmt.Errorf("システムプロンプトの組み立てに失敗しました: %w", err)
		}
		system = built
	}
	tracePath := opts.Session.Dir() + "/" + trace.FileName
	return &Agent{
		session:                 opts.Session,
		chat:                    opts.Chat,
		cfg:                     opts.Config,
		tools:                   registry,
		attach:                  opts.Attachments,
		models:                  opts.Models,
		events:                  opts.Events,
		onHarnessNotesDelivered: opts.OnHarnessNotesDelivered,
		logger:                  logger,
		tracer:                  NewTracer(tracePath),
		system:                  system,
		context:                 opts.Context,
		toolSeq:                 countToolMessages(opts.Session.Messages()),
		// 予算の上限は配線側が渡す設定値。ターンごとにこの値でカウンタを作る。
		mcpMaxCallsPerTurn:  opts.MCPMaxCallsPerTurn,
		wrapUpOnMaxDuration: opts.WrapUpOnMaxDuration,
		getMaxDurationMin:   opts.MaxDurationMin,
		now:                 opts.now,
		// 直前ターンのプレフィックスと tools はトレースから引き継ぐ。エージェントはターンごとに
		// 作り直されるため、外部編集とツール更新によるキャッシュ断をまたいで検出する（R-CCH-5）。
		prefixHash: lastTracePrefixHash(tracePath),
		toolsHash:  lastTraceToolsHash(tracePath),
	}, nil
}

// maxDurationMin は現在の実行時間上限（分）を返す。0 以下は無制限。
func (a *Agent) maxDurationMin() int {
	if a.getMaxDurationMin != nil {
		return a.getMaxDurationMin()
	}
	return a.cfg.Agent.MaxDurationMin
}

// nowTime は現在時刻を返す（テストで注入された場合はそれを呼ぶ）。
func (a *Agent) nowTime() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// SetEvents はターン中の通知先を差し替える。生成を開始する前に呼ぶ。
func (a *Agent) SetEvents(events Events) { a.events = events }

// SystemPrompt はセッション開始時に固定したシステムプロンプトを返す。
func (a *Agent) SystemPrompt() string { return a.system }

// TurnOutcome は 1 ターンの結果。
type TurnOutcome struct {
	// TurnID は確定したターンの ID。
	TurnID string
	// Seq はセッション内のターン番号。
	Seq int
	// Status は確定したターンステータス。
	Status repository.TurnStatus
	// Error は失敗・停止の理由。空なら成功。
	Error string
	// Text は最後のアシスタント本文。UI の要約に使う。
	Text string
	// Calls はターン全体のモデル呼び出し回数。
	Calls int
	// Usage はターン全体の合算利用量。
	Usage session.Usage
}

// loopResult はループの結果。finished はループ内でターンを確定済みかを表す。
type loopResult struct {
	Status   repository.TurnStatus
	Error    string
	Text     string
	Usage    turnUsage
	finished bool
}

// StartTurn はユーザーメッセージを追記し、running のターンを作る。
//
// Web の POST /turns は、生成を始める前にターン ID を確定させたいのでこれを単独で使う。
// 最初のターンだけ <context> ブロックを前置する（R-PRM-3）。
func (a *Agent) StartTurn(ctx context.Context, content transcript.Content) (*repository.Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	message := content
	if a.isFirstTurn() {
		message = combineContext(prompt.Context(a.contextOptions()), content)
	}
	turn, err := a.session.StartTurn(ctx, message)
	if err != nil {
		return nil, fmt.Errorf("ターンの開始に失敗しました: %w", err)
	}
	return turn, nil
}

// RunTurn は 1 ターンを実行し、ユーザーメッセージを追記してから確定する。
func (a *Agent) RunTurn(ctx context.Context, content transcript.Content) (*TurnOutcome, error) {
	turn, err := a.StartTurn(ctx, content)
	if err != nil {
		return nil, err
	}
	return a.RunExistingTurn(ctx, turn)
}

// RunExistingTurn は StartTurn で作成済みのターンを実行し、確定する。
func (a *Agent) RunExistingTurn(ctx context.Context, turn *repository.Turn) (*TurnOutcome, error) {
	// 新しいターンの差込受付を開く。未通知ノートがあればServiceが先に取り込んでいる。
	if a.session.CurrentInjectionTurn() != turn.ID {
		a.session.OpenInjectionFor(turn.ID)
	}
	// 予算はターンに 1 つ。差し込みで loop を呼び直してもリセットしない（R-MCP-17）。
	state := &loopState{
		elapsed: a.nowTime(),
		budget:  tool.NewCallBudget(a.mcpMaxCallsPerTurn),
	}
	// 文脈長はターン中に変わらないため、1 回だけ解決して使い回す。
	state.usage.contextWindow = a.contextWindow()
	result := a.loop(ctx, turn, state)
	// ターン確定直前に差し込まれたメッセージを原子的に確認する。
	// CloseInjection と Inject は同じ mutex を使い、閉じた後の差込は409相当で拒否する。
	for result.Status == repository.TurnReplied && !result.finished && ctx.Err() == nil {
		if a.session.CloseInjection() && !a.session.HasHarnessNotes() {
			// キューを閉じた後に差込が届く隙間を作らず、次ターンの開始時にリセットする。
			break
		}
		a.session.OpenInjection()
		result = a.loop(ctx, turn, state)
	}
	if result.Status != repository.TurnReplied || result.finished || ctx.Err() != nil {
		a.session.CloseInjectionAndDiscard()
	}
	outcome := &TurnOutcome{
		TurnID: turn.ID,
		Seq:    turn.Seq,
		Status: result.Status,
		Error:  result.Error,
		Text:   result.Text,
		Calls:  state.iterations,
		Usage:  result.Usage.session(result.Status != repository.TurnReplied && result.Status != repository.TurnDone),
	}
	if result.finished {
		return outcome, nil
	}

	finishCtx, cancel := detachedContext(ctx)
	defer cancel()
	finish := session.TurnResult{Status: result.Status, Error: result.Error, Usage: outcome.Usage}
	final, err := a.session.FinishTurnResult(finishCtx, turn.ID, finish)
	if err != nil {
		return outcome, fmt.Errorf("ターンの確定に失敗しました: %w", err)
	}
	outcome.Status = final.Status
	outcome.Error = final.Error
	outcome.Usage = final.Usage
	return outcome, nil
}

// loopState は差し込みでループを継続するときに引き継ぐ状態（R-AGT-9）。
//
// 差し込みは同一ターンの追記であり、経過時間・利用量・反復回数をターン開始から数え続ける。
type loopState struct {
	// elapsed はターン開始時刻。
	elapsed time.Time
	// usage はターン開始からの合算利用量。
	usage turnUsage
	// emptyStreak は空応答の連続回数。
	emptyStreak int
	// iterations はモデル呼び出しの回数。
	iterations int
	// budget はターン内の MCP 呼び出し予算。ツール呼び出しの ExecContext へ渡す。
	budget *tool.CallBudget
	// emergencyCompactNextAt は次回、緊急コンパクションを許可するコンテキスト使用量。
	emergencyCompactNextAt int
	// emergencyNotified はターン中の緊急コンパクション通知を transcript へ追記済みか。
	emergencyNotified bool
	// emergencyWarned はターン中の上限接近警告ノートを追記済みか。
	emergencyWarned bool
	// wrapUpAttempted は時間上限到達時の最終報告呼び出しを既に試行したか（差し込みでもリセットしない）。
	wrapUpAttempted bool
}

// loop は停止条件に達するまでモデル呼び出しとツール実行を繰り返す。
func (a *Agent) loop(ctx context.Context, turn *repository.Turn, state *loopState) loopResult {
	if state.elapsed.IsZero() {
		state.elapsed = a.nowTime()
	}
	for {
		// 1 反復ぶんの前処理（同期・差し込み・圧縮・ステータス行）。
		if result, ok := a.prepareIteration(ctx, turn, state); !ok {
			return result
		}

		response, stopReason, recovered, err := a.callModelWithOverflowRecovery(ctx, turn, state)
		if err != nil {
			if ctx.Err() != nil {
				return a.interrupt(ctx, turn.ID, state.usage)
			}
			if stopReason != "" {
				return a.stop(turn, state.usage, repository.TurnError, stopReason)
			}
			return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: state.usage}
		}
		if recovered {
			state.emergencyCompactNextAt = 0
		}
		state.usage.add(response.Usage, a.pricing())
		a.events.Usage(state.usage.session(false))

		if a.cfg.Agent.MaxCostUSD > 0 && state.usage.costKnown && state.usage.cost >= a.cfg.Agent.MaxCostUSD {
			return a.stop(turn, state.usage, repository.TurnStoppedMaxCost, fmt.Sprintf(
				"コスト上限（max_cost_usd=%.2f）に達したため停止しました。", a.cfg.Agent.MaxCostUSD))
		}

		if result, ok := a.handleResponse(ctx, turn, response, state); !ok {
			return result
		}
	}
}

// prepareIteration は 1 反復ぶんの前処理を行い、モデル呼び出しへ進んでよければ ok=true を返す。
//
// 反復回数の加算と上限判定もここで行い、state をそのまま更新する。loop からは
// 1 反復につき 1 回だけ呼ぶ。
func (a *Agent) prepareIteration(ctx context.Context, turn *repository.Turn, state *loopState) (loopResult, bool) {
	// 前処理（同期・取り込み・記録）の間を準備中として表示する。
	a.events.Phase(PhasePreparing)
	if ctx.Err() != nil {
		return a.interrupt(ctx, turn.ID, state.usage), false
	}
	if maxMin := a.maxDurationMin(); maxMin > 0 && a.nowTime().Sub(state.elapsed) >= time.Duration(maxMin)*time.Minute {
		stopNote := fmt.Sprintf("時間上限（max_duration_m=%d）に達したため停止しました。", maxMin)
		if !a.wrapUpOnMaxDuration {
			return a.stop(turn, state.usage, repository.TurnStoppedMaxDuration, stopNote), false
		}
		if state.wrapUpAttempted {
			return loopResult{Status: repository.TurnStoppedMaxDuration, Error: stopNote, Usage: state.usage}, false
		}
		return a.wrapUp(ctx, turn, state, maxMin, stopNote), false
	}
	state.iterations++
	iterations := state.iterations

	// 送信直前に外部編集を採用する（R-AGT-5 / R-SES-3）。
	if _, err := a.session.Sync(ctx); err != nil {
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: state.usage}, false
	}
	// 実行中に差し込まれたメッセージを、この呼び出しの直前で取り込む（R-AGT-9）。
	if result, ok := a.appendInjections(ctx, turn.ID, state.usage); !ok {
		return result, false
	}
	// 第2期の完了通知も同じ境界で取り込む（次のモデル呼び出し直前）。
	if result, ok := a.appendHarnessNotes(ctx, turn.ID, state.usage); !ok {
		return result, false
	}
	// 平時はターン先頭で古いツール結果を省略する（R-AGT-11）。途中で書き換えると
	// 直前に送った内容と食い違い、キャッシュのヒット範囲も短くなるため、ターン中は
	// コンテキスト使用量が閾値を超えた場合のみ緊急コンパクションを行う。
	if iterations == 1 {
		a.compact(ctx, false)
	} else if result, ok := a.maybeEmergencyCompact(ctx, turn.ID, state); !ok {
		return result, false
	}
	if iterations == 1 && a.cfg.Agent.ProgressUpdates {
		if result, ok := a.appendNote(ctx, turn.ID, harnessText(progressNote), state.usage); !ok {
			return result, false
		}
	}
	// ターン開始時の生ユーザー入力に参照セッション ID があれば、history_inspect の案内を追記する。
	if iterations == 1 {
		if result, ok := a.appendSessionRefs(ctx, turn, state.usage); !ok {
			return result, false
		}
	}
	if result, ok := a.appendStatus(ctx, turn.ID, turn.Seq, state.usage, a.nowTime().Sub(state.elapsed)); !ok {
		return result, false
	}
	return loopResult{}, true
}

// handleResponse は 1 回のモデル応答を「本文あり」「tool_calls あり」「空応答」で処理する。
//
// ok=false なら loop を終える。ok=true のときは次の反復へ進む。
func (a *Agent) handleResponse(
	ctx context.Context, turn *repository.Turn, response *modelResponse, state *loopState,
) (loopResult, bool) {
	if len(response.ToolCalls) == 0 {
		if strings.TrimSpace(response.Text) == "" {
			state.emptyStreak++
			if state.emptyStreak >= maxEmptyResponses {
				return loopResult{
					Status: repository.TurnError,
					Error: fmt.Sprintf(
						"モデルの応答が空のまま %d 回連続したため中断しました。", maxEmptyResponses),
					Usage: state.usage,
				}, false
			}
			return loopResult{}, true
		}
		// モデルが出力する末尾改行は保存しない（ユーザー入力側と同じ扱い）。
		text := strings.TrimRight(response.Text, "\n")
		assistant := transcript.Message{
			Role:      transcript.RoleAssistant,
			Content:   transcript.TextContent(text),
			Reasoning: a.reasoningFor(response),
		}
		if _, err := a.session.Append(ctx, turn.ID, assistant); err != nil {
			return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: state.usage}, false
		}
		// 応答中に差し込みが届いていればターンを終えず、次の呼び出しで応答させる（R-AGT-9）。
		// ハーネスノート（第2期の完了通知）も同じ扱いにする。
		if a.session.HasInjected() || a.session.HasHarnessNotes() {
			return loopResult{}, true
		}
		return loopResult{Status: repository.TurnReplied, Text: text, Usage: state.usage}, false
	}

	assistant := transcript.Message{
		Role:      transcript.RoleAssistant,
		Content:   transcript.TextContent(strings.TrimRight(response.Text, "\n")),
		ToolCalls: response.ToolCalls,
		Reasoning: a.reasoningFor(response),
	}
	if _, err := a.session.Append(ctx, turn.ID, assistant); err != nil {
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: state.usage}, false
	}
	return a.runToolCalls(ctx, turn, response.ToolCalls, state)
}

// reasoningFor は応答の推論内容を transcript 用に変換する。無ければ nil。
//
// 同じプロバイダ・モデルへの送信時にだけ再送するため、返したプロバイダとモデルを記録する。
func (a *Agent) reasoningFor(response *modelResponse) *transcript.Reasoning {
	if response.Reasoning == "" {
		return nil
	}
	return &transcript.Reasoning{
		Text:     response.Reasoning,
		Field:    response.ReasoningField,
		Provider: a.session.Provider(),
		Model:    a.session.Model(),
	}
}

// runToolCalls は tool_calls を順に実行し、結果を transcript へ追記する。
//
// ok=false なら loop を終える。ok=true のときは次の反復へ進む。
func (a *Agent) runToolCalls(
	ctx context.Context, turn *repository.Turn, calls []transcript.ToolCall, state *loopState,
) (loopResult, bool) {
	for _, call := range calls {
		content, elapsed, startedAt, endedAt := a.runTool(ctx, turn, state, call)
		if ctx.Err() != nil {
			// 停止操作ではキャンセル済みの ctx で追記せず、未完了分の補完に任せる（R-AGT-3）。
			return a.interrupt(ctx, turn.ID, state.usage), false
		}
		durationMS := elapsed.Milliseconds()
		if _, err := a.session.Append(ctx, turn.ID, transcript.Message{
			Role:       transcript.RoleTool,
			ToolCallID: call.ID,
			Content:    content,
			DurationMS: &durationMS,
			StartedAt:  &startedAt,
			EndedAt:    &endedAt,
		}); err != nil {
			return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: state.usage}, false
		}
	}
	return loopResult{}, true
}

// stop は上限到達を [harness] で追記し、対応するステータスでターンを終える（R-AGT-2）。
func (a *Agent) stop(turn *repository.Turn, usage turnUsage, status repository.TurnStatus, note string) loopResult {
	ctx, cancel := detachedContext(context.Background())
	defer cancel()
	if result, ok := a.appendNote(ctx, turn.ID, harnessText(note), usage); !ok {
		return result
	}
	return loopResult{Status: status, Error: note, Usage: usage}
}

// wrapUp はサブエージェントの時間上限到達時にまとめ報告指示を追記し、
// 1 回だけ最終モデル呼び出しを行ってから stopped_max_duration で確定する。
// ツール呼び出しが返っても実行せず、エラーや空応答でも無限ループさせない。
func (a *Agent) wrapUp(
	ctx context.Context, turn *repository.Turn, state *loopState, maxMin int, stopNote string,
) loopResult {
	state.wrapUpAttempted = true
	wrapUpNote := fmt.Sprintf(
		"時間上限（max_duration_m=%d）に達しました。これ以上ツールは使わず、これまでの調査・作業結果、変更したファイル、未完了の残作業を簡潔にまとめて最終報告してください。",
		maxMin,
	)
	if result, ok := a.appendNote(ctx, turn.ID, harnessText(wrapUpNote), state.usage); !ok {
		return result
	}
	state.iterations++
	response, _, recovered, err := a.callModelWithOverflowRecovery(ctx, turn, state)
	if err != nil {
		if ctx.Err() != nil {
			return a.interrupt(ctx, turn.ID, state.usage)
		}
		a.logger.Warn("時間上限の最終報告呼び出しに失敗しました", "session_id", a.session.ID(), "error", err)
		return loopResult{Status: repository.TurnStoppedMaxDuration, Error: stopNote, Usage: state.usage}
	}
	if recovered {
		state.emergencyCompactNextAt = 0
	}
	state.usage.add(response.Usage, a.pricing())
	a.events.Usage(state.usage.session(false))

	text := strings.TrimRight(response.Text, "\n")
	if strings.TrimSpace(text) != "" {
		assistant := transcript.Message{
			Role:      transcript.RoleAssistant,
			Content:   transcript.TextContent(text),
			Reasoning: a.reasoningFor(response),
		}
		if _, err := a.session.Append(ctx, turn.ID, assistant); err != nil {
			if ctx.Err() != nil {
				return a.interrupt(ctx, turn.ID, state.usage)
			}
			a.logger.Warn("時間上限の最終報告の保存に失敗しました", "session_id", a.session.ID(), "error", err)
		}
	} else {
		text = ""
	}
	return loopResult{Status: repository.TurnStoppedMaxDuration, Error: stopNote, Text: text, Usage: state.usage}
}

// compact は設定に従って古いツール結果を省略し、置き換えた件数を返す（R-AGT-11）。
//
// suppressNote が true のときは transcript への [harness] 通知とステータス通知を省略する。
// 失敗してもログだけ残して 0 を返しターンは続ける（圧縮は最適化であり、止める理由がない）。
func (a *Agent) compact(ctx context.Context, suppressNote bool) int {
	return a.compactWithKeep(ctx, a.cfg.Agent.Compaction.KeepRecentTokens, suppressNote)
}

// compactWithKeep は指定した直近保持トークン数で古いツール結果を省略し、置き換えた件数を返す。
// 失敗時は警告ログだけ残して 0 を返す。
func (a *Agent) compactWithKeep(ctx context.Context, keepRecent int, suppressNote bool) int {
	opts := session.CompactOptions{
		Enabled:          a.cfg.Agent.Compaction.Enabled,
		KeepRecentTokens: keepRecent,
		SuppressNote:     suppressNote,
	}
	replaced, err := a.session.Compact(ctx, opts)
	if err != nil {
		a.logger.Warn("コンパクションに失敗しました", "session_id", a.session.ID(), "error", err)
		return 0
	}
	if replaced > 0 && !suppressNote {
		a.events.Status(session.CompactNote())
	}
	return replaced
}

// callModelWithOverflowRecovery は ErrContextOverflow を受けたときに
// 1 反復あたり最大 1 回だけ強圧縮して再試行する。
//
// stopReason が非空のときは回復不能として安全停止する理由文を表す。
func (a *Agent) callModelWithOverflowRecovery(
	ctx context.Context, turn *repository.Turn, state *loopState,
) (response *modelResponse, stopReason string, recovered bool, err error) {
	response, err = a.callModel(ctx, turn, state.iterations)
	if err == nil || ctx.Err() != nil || !errors.Is(err, provider.ErrContextOverflow) {
		return response, "", false, err
	}
	if !a.cfg.Agent.Compaction.Enabled {
		return nil, overflowDisabledReason, false, err
	}
	configuredKeep := a.cfg.Agent.Compaction.KeepRecentTokens
	if configuredKeep <= 0 {
		return nil, overflowNoKeepRecentReason, false, err
	}
	strongKeep := min(configuredKeep, max(configuredKeep/4, emergencyMinKeepRecentTokens))
	replaced := a.compactWithKeep(ctx, strongKeep, state.emergencyNotified)
	if ctx.Err() != nil {
		return nil, "", false, ctx.Err()
	}
	if replaced == 0 {
		return nil, overflowNoToolReason, false, err
	}
	state.emergencyNotified = true
	a.logger.Warn("コンテキスト上限超過のため強圧縮して再試行します",
		"session_id", a.session.ID(), "replaced", replaced, "keep_recent_tokens", strongKeep)
	a.events.Snapshot("")
	response, err = a.callModel(ctx, turn, state.iterations)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", false, ctx.Err()
		}
		if errors.Is(err, provider.ErrContextOverflow) {
			return nil, overflowRetryFailedReason, false, err
		}
		return nil, "", false, err
	}
	return response, "", true, nil
}

// maybeEmergencyCompact はターン中にコンテキスト使用量が閾値を超えたときの安全弁を実行する。
//
// 高使用率（90% 以上）または通常圧縮で 1 件も省略できなかった場合は、
// 強圧縮（max(keep_recent/4, 4000)）をもう 1 回だけ行う。
// クールダウンは文脈長が分かる場合に残余の半分を上限に clamp して連続破壊と突き抜けの両方を防ぐ。
// 自動コンパクションが無効な場合は置換せず、1 ターン 1 回だけ警告ノートを追記する。
func (a *Agent) maybeEmergencyCompact(ctx context.Context, turnID string, state *loopState) (loopResult, bool) {
	used := state.usage.lastPrompt + state.usage.lastCompletion
	window := state.usage.contextWindow
	threshold := a.compactionThresholdTokens(window)
	if used <= 0 || threshold <= 0 || used < threshold {
		state.emergencyCompactNextAt = 0
		return loopResult{}, true
	}
	if !a.cfg.Agent.Compaction.Enabled {
		if !state.emergencyWarned {
			state.emergencyWarned = true
			return a.appendNote(ctx, turnID, harnessText(emergencyOverflowDisabledNote), state.usage)
		}
		return loopResult{}, true
	}
	if state.emergencyCompactNextAt > 0 && used < state.emergencyCompactNextAt {
		return loopResult{}, true
	}

	replaced := a.compact(ctx, state.emergencyNotified)
	highUsage := window > 0 && used >= window*emergencyHighRatioPercent/100
	if highUsage || replaced == 0 {
		configuredKeep := a.cfg.Agent.Compaction.KeepRecentTokens
		strongKeep := max(min(configuredKeep/4, configuredKeep), emergencyMinKeepRecentTokens)
		if configuredKeep > 0 && strongKeep < configuredKeep {
			replaced += a.compactWithKeep(ctx, strongKeep, state.emergencyNotified || replaced > 0)
		}
	}
	cooldown := max(a.cfg.Agent.Compaction.KeepRecentTokens, emergencyCompactCooldownTokens)
	if window > 0 {
		remaining := max(window-used, 0)
		cooldown = min(cooldown, max(remaining/2, emergencyMinCooldownTokens))
	}
	state.emergencyCompactNextAt = used + cooldown
	if replaced > 0 {
		state.emergencyNotified = true
		return loopResult{}, true
	}
	if !state.emergencyWarned {
		state.emergencyWarned = true
		return a.appendNote(ctx, turnID, harnessText(emergencyOverflowNoToolNote), state.usage)
	}
	return loopResult{}, true
}

// compactionThresholdTokens は緊急コンパクションを発動するコンテキスト使用量の閾値を返す。
func (a *Agent) compactionThresholdTokens(window int) int {
	if a.cfg.Agent.Compaction.ThresholdTokens > 0 {
		return a.cfg.Agent.Compaction.ThresholdTokens
	}
	if window > 0 {
		ratio := window * emergencyCompactRatioPercent / 100
		if reserve := window - a.cfg.Agent.Compaction.ReserveTokens; reserve > 0 && reserve < ratio {
			return reserve
		}
		return ratio
	}
	return compactionFallbackThresholdTokens
}

// appendInjections は実行中に差し込まれたメッセージを transcript へ追記する（R-AGT-9）。
//
// 追記に失敗したときは ok=false と、そのターンの結果を返す。
func (a *Agent) appendInjections(ctx context.Context, turnID string, usage turnUsage) (loopResult, bool) {
	items := a.session.TakeInjectedItems()
	if len(items) == 0 {
		return loopResult{}, true
	}
	messages := make([]transcript.Message, 0, len(items))
	injectIDs := make([]string, 0, len(items))
	for _, item := range items {
		messages = append(messages, session.InjectedMessage(item.Content))
		injectIDs = append(injectIDs, item.ID)
	}
	if _, err := a.session.Append(ctx, turnID, messages...); err != nil {
		if ctx.Err() != nil {
			return a.interrupt(ctx, turnID, usage), false
		}
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: usage}, false
	}
	// 追記成功後に通知する。画面はこれで保留中表示を本編の正しい位置へ確定させる。
	a.events.InjectApplied(injectIDs)
	return loopResult{}, true
}

// appendHarnessNotes は未反映のハーネスノートを transcript へ追記する（第2期 §6.3）。
//
// 追記成功後のみ OnHarnessNotesDelivered を呼ぶ。追記に失敗した場合は
// 既存の appendInjections と同じく中断確定へ迂回する（行は未確定のまま残る）。
func (a *Agent) appendHarnessNotes(ctx context.Context, turnID string, usage turnUsage) (loopResult, bool) {
	notes := a.session.TakeHarnessNotes()
	if len(notes) == 0 {
		return loopResult{}, true
	}
	messages := make([]transcript.Message, 0, len(notes))
	ids := make([]string, 0, len(notes))
	for _, note := range notes {
		messages = append(messages, noteMessage(harnessText(note.Text)))
		if note.RunID != "" {
			ids = append(ids, note.RunID)
		}
	}
	if _, err := a.session.Append(ctx, turnID, messages...); err != nil {
		if ctx.Err() != nil {
			return a.interrupt(ctx, turnID, usage), false
		}
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: usage}, false
	}
	if a.onHarnessNotesDelivered != nil && len(ids) > 0 {
		a.onHarnessNotesDelivered(ids)
	}
	return loopResult{}, true
}

// appendNote は [turn N] / [harness] で始まる user メッセージを末尾へ追記する（R-STS-1 / R-STS-2）。
// 追記に失敗したときは ok=false と、そのターンの結果を返す。
func (a *Agent) appendNote(ctx context.Context, turnID, text string, usage turnUsage) (loopResult, bool) {
	if _, err := a.session.Append(ctx, turnID, noteMessage(text)); err != nil {
		if ctx.Err() != nil {
			// ノート追記中の Stop は中断確定へ迂回し、running を残さない。
			return a.interrupt(ctx, turnID, usage), false
		}
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: usage}, false
	}
	a.events.Status(text)
	return loopResult{}, true
}

// appendStatus はステータス行を追記し、構造化した内容を SSE status 用に通知する（R-STS-4）。
func (a *Agent) appendStatus(
	ctx context.Context, turnID string, turnSeq int, usage turnUsage, elapsed time.Duration,
) (loopResult, bool) {
	line := statusLine(turnSeq, usage, elapsed)
	if _, err := a.session.Append(ctx, turnID, noteMessage(line)); err != nil {
		if ctx.Err() != nil {
			// ノート追記中の Stop は中断確定へ迂回し、running を残さない。
			return a.interrupt(ctx, turnID, usage), false
		}
		return loopResult{Status: repository.TurnError, Error: err.Error(), Usage: usage}, false
	}
	a.events.Status(line)
	a.events.StatusInfo(statusInfo(turnSeq, usage, elapsed, usage.contextWindow))
	return loopResult{}, true
}

// interrupt は中断としてツール結果を補完し、利用量を添えてターンを確定する（R-AGT-3）。
//
// ノートは補完の後に追記する。呼び出しと結果の間に挟めると Responses が 400 になるため。
func (a *Agent) interrupt(ctx context.Context, turnID string, usage turnUsage) loopResult {
	finishCtx, cancel := detachedContext(ctx)
	defer cancel()
	if _, err := a.session.CompleteToolCalls(finishCtx, turnID, session.InterruptedToolResult); err != nil {
		// 補完に失敗してもターン確定は続ける。中断処理の中でもう一度補完を試みる。
		a.logger.Warn("中断時のツール結果補完に失敗しました", "session_id", a.session.ID(), "error", err)
	}
	note := harnessText(interruptedNote)
	if _, err := a.session.Append(finishCtx, turnID, noteMessage(note)); err != nil {
		// ノートの追記に失敗してもターン確定は続ける。
		a.logger.Warn("中断ノートの追記に失敗しました", "session_id", a.session.ID(), "error", err)
	} else {
		a.events.Status(note)
	}
	if err := a.session.InterruptWithUsage(finishCtx, turnID, interruptedReason, usage.session(true)); err != nil {
		return loopResult{
			Status: repository.TurnError,
			Error:  fmt.Errorf("%s（中断の確定にも失敗しました: %w）", interruptedReason, err).Error(),
			Usage:  usage,
		}
	}
	return loopResult{Status: repository.TurnError, Error: interruptedReason, Usage: usage, finished: true}
}

// modelResponse は 1 回のモデル呼び出しの結果。
type modelResponse struct {
	Text           string
	ToolCalls      []transcript.ToolCall
	Usage          *provider.Usage
	Reasoning      string
	ReasoningField string
}

// modelCall は 1 回のモデル呼び出しの入力と、トレースに使う開始時刻・接頭辞。
type modelCall struct {
	request     provider.Request
	prefix      cachePrefixTrace
	started     time.Time
	imageTokens int
}

// newModelCall はリクエストを組み立て、添付参照を送信直前に展開する。
// 展開に失敗したときはトレースを残してエラーを返す。
func (a *Agent) newModelCall(ctx context.Context, turn *repository.Turn, iteration int) (*modelCall, error) {
	call := &modelCall{
		request: provider.Request{
			Model:           a.session.Model(),
			System:          a.system,
			Messages:        a.session.Messages(),
			Tools:           a.toolDefinitions(),
			ReasoningEffort: a.cfg.Agent.ReasoningEffort,
		},
		started: time.Now(),
		prefix:  a.cachePrefix(),
	}
	if a.attach == nil {
		return call, nil
	}
	// attachment://<id> は送信直前にだけ data URL / 前置き付き本文へ展開する（R-WEB-13）。
	expanded, err := a.attach.Expand(ctx, call.request.Messages)
	if err != nil {
		a.traceModel(turn, iteration, call.request, call.prefix, call.started, nil, 0, err)
		return nil, err
	}
	call.request.Messages = expanded.Messages
	call.imageTokens = expanded.ImageTokens
	for _, id := range expanded.MissingReferences {
		// 本文に残した参照は黙って無視せず、警告として残す（R-WEB-13）。
		a.logger.Warn("添付参照を解決できませんでした",
			"session_id", a.session.ID(), "attachment_id", id)
	}
	// 画像を含むリクエストで、モデルが vision 非対応なら送信前に止める（R-PRV-13）。
	// 対応が不明（一覧に情報が無い）場合は送ってプロバイダの判定に任せる。
	// 画像 part の有無でも判定する。添付展開は attachment:// 参照を data URL へ
	// 展開して imageTokens を加算するが、同期前に埋め込まれた data URL 等は
	// imageTokens を加算せずにそのまま通るため（R-SES-13 の旧メッセージ）。
	if call.imageTokens > 0 || provider.MessagesHaveImage(expanded.Messages) {
		if err := a.checkVisionSupport(call.request.Model); err != nil {
			a.traceModel(turn, iteration, call.request, call.prefix, call.started, nil, call.imageTokens, err)
			return nil, err
		}
	}
	return call, nil
}

// checkVisionSupport は画像を含むリクエストのモデルが vision 非対応でないか確認する。
//
// モデル一覧（models.json / DB）に vision 非対応の記録があるときだけ拒否する。
// 情報が無ければ不明として送信を許可する（推論対応と同じ扱い）。
func (a *Agent) checkVisionSupport(modelID string) error {
	if a.models == nil {
		return nil
	}
	vision, ok := a.models.ModelVision(a.session.Provider(), modelID)
	if !ok || vision == nil {
		return nil
	}
	if *vision {
		return nil
	}
	return fmt.Errorf("モデル %s は画像入力に対応していません。画像を添付しないか、画像対応のモデルに切り替えてください", modelID)
}

// applyEvent はストリームのイベント 1 つを応答へ反映する。
// プロバイダのエラーはその場でエラーとして返す。
func (a *Agent) applyEvent(response *modelResponse, event provider.Event) error {
	switch event.Kind {
	case provider.EventSnapshot:
		// 再試行の表示再基準化。古い delta と利用量を混ぜない。
		response.Text = event.Text
		response.Usage = nil
		a.events.Snapshot(response.Text)
	case provider.EventDelta:
		response.Text += event.Text
		a.events.Delta(event.Text)
	case provider.EventUsage:
		if event.Usage != nil {
			usage := *event.Usage
			response.Usage = &usage
		}
	case provider.EventDone:
		response.Text = event.Text
		response.ToolCalls = event.ToolCalls
		response.Reasoning = event.Reasoning
		response.ReasoningField = event.ReasoningField
		// 最終応答の利用量だけを採用し、再試行前の EventUsage を残さない。
		response.Usage = nil
		if event.Usage != nil {
			usage := *event.Usage
			response.Usage = &usage
		}
	case provider.EventError:
		if event.Err == nil {
			return errors.New("プロバイダが理由の無いエラーを返しました")
		}
		return event.Err
	}
	return nil
}

// callModel はストリームを購読して本文とツール呼び出しを集める。
//
// snapshot は表示の再基準化として扱い、それ以前の delta を混ぜない（R-PRV-3）。
func (a *Agent) callModel(ctx context.Context, turn *repository.Turn, iteration int) (*modelResponse, error) {
	// 準備は newModelCall、通信は Stream 呼び出しから応答完了までを段階として知らせる。
	// 前処理の準備中とは別に、リクエスト組み立て（添付展開など）も準備中として送る。
	a.events.Phase(PhasePreparing)
	call, err := a.newModelCall(ctx, turn, iteration)
	if err != nil {
		return nil, err
	}
	a.events.Phase(PhaseModel)
	events, err := a.chat.Stream(ctx, call.request)
	if err != nil {
		a.traceModel(turn, iteration, call.request, call.prefix, call.started, nil, call.imageTokens, err)
		return nil, err
	}

	response := &modelResponse{}
	for event := range events {
		if err := a.applyEvent(response, event); err != nil {
			a.traceModel(turn, iteration, call.request, call.prefix, call.started, response, call.imageTokens, err)
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		a.traceModel(turn, iteration, call.request, call.prefix, call.started, response, call.imageTokens, err)
		return nil, err
	}
	a.traceModel(turn, iteration, call.request, call.prefix, call.started, response, call.imageTokens, nil)
	return response, nil
}

// runTool は 1 つのツール呼び出しを実行し、モデルへ返す本文と実行時間を返す。
func (a *Agent) runTool(ctx context.Context, turn *repository.Turn, state *loopState, call transcript.ToolCall) (transcript.Content, time.Duration, time.Time, time.Time) {
	seq := a.nextToolSeq()
	execCtx := tool.ExecContext{
		CWD:            a.session.CWD(),
		SessionDir:     a.session.Dir(),
		Turn:           turn.Seq,
		TurnID:         turn.ID,
		Seq:            seq,
		OutputMaxChars: a.cfg.Agent.ToolOutputMaxChars,
		// ターンの予算を共有する。差し込みをまたいでも消費した回数は戻さない。
		Budget: state.budget,
	}
	summary := ToolSummary(call.Function.Name, call.Function.Arguments)
	kind := ToolKind(call.Function.Name, call.Function.Arguments)
	displayName := DisplayToolName(call.Function.Name, call.Function.Arguments)
	started := time.Now()
	a.events.Phase(PhaseTool)
	a.events.Tool(ToolEvent{
		Phase:      ToolStarted,
		ToolCallID: call.ID,
		Name:       displayName,
		Summary:    summary,
		Kind:       kind,
		StartedAt:  started,
	})

	result, err := a.tools.Execute(ctx, call.Function.Name, call.Function.Arguments, execCtx)
	if err != nil {
		result = tool.Result{Text: "ERROR: " + err.Error(), Failed: true}
	}
	text := result.Text
	if ctx.Err() != nil {
		// 停止操作では未完了の結果を定型文にそろえる（R-AGT-3）。
		text = session.InterruptedToolResult
		result.Failed = true
		result.Images = nil
	}
	// ツールが生成した画像は添付として保存し、ツール結果へ参照として載せる。
	// 保存に失敗した画像は本文を壊さず捨てる（本文のプレースホルダは MCP 側で残る）。
	var stored []repository.Attachment
	if len(result.Images) > 0 {
		saved, storeErr := a.session.StoreToolImages(ctx, result.Images)
		if storeErr != nil {
			a.logger.Warn("ツール画像の保存に失敗しました", "session_id", a.session.ID(), "error", storeErr)
		} else {
			stored = saved
		}
	}
	content := transcript.TextContent(text)
	if len(stored) > 0 {
		var parts []transcript.Part
		if text != "" {
			parts = append(parts, transcript.Part{Type: "text", Text: text})
		}
		for _, att := range stored {
			parts = append(parts, transcript.Part{
				Type:     "image_url",
				ImageURL: &transcript.ImageURL{URL: transcript.AttachmentScheme + att.ID, Detail: "auto"},
			})
		}
		content = transcript.PartsContent(parts...)
	}
	completedName := displayName
	if result.Target != "" {
		completedName = result.Target
	}
	ended := time.Now()
	elapsed := ended.Sub(started)
	a.events.Tool(ToolEvent{
		Phase:          ToolCompleted,
		ToolCallID:     call.ID,
		Name:           completedName,
		Summary:        summary,
		Kind:           kind,
		ExitCode:       result.ExitCode,
		Failed:         result.Failed,
		Truncated:      result.Truncated,
		FullOutputPath: result.FullOutputPath,
		Duration:       elapsed,
		StartedAt:      ended,
		Output:         text,
		Attachments:    toolAttachments(stored),
	})
	a.traceTool(turn, state.iterations, call, seq, result, text, started, elapsed)
	// session_new の作成通知。ツール結果の機械可読行から新しいセッション ID を拾う。
	// run でタスク開始に失敗してもセッションは作られているため、Failed でも拾う。
	if completedName == session.SessionNewName {
		if id := sessionCreatedID(text); id != "" {
			a.events.SessionCreated(id)
		}
		if id := sessionDeleteRequestedID(text); id != "" {
			a.events.SessionDeleteRequested(id)
		}
	}
	return content, elapsed, started, ended
}

// toolAttachments は保存済み添付を表示用メタデータへ変換する。
func toolAttachments(stored []repository.Attachment) []ToolAttachment {
	if len(stored) == 0 {
		return nil
	}
	out := make([]ToolAttachment, 0, len(stored))
	for _, att := range stored {
		item := ToolAttachment{ID: att.ID, Kind: att.Kind, Filename: att.Filename}
		if att.Width != nil {
			item.Width = *att.Width
		}
		if att.Height != nil {
			item.Height = *att.Height
		}
		out = append(out, item)
	}
	return out
}

// sessionCreatedID はツール結果から [session_created] session_id=... を取り出す。
func sessionCreatedID(text string) string {
	return markerSessionID(text, "[session_created] session_id=")
}

// sessionDeleteRequestedID はツール結果から現在セッションの削除予約を表す
// [session_delete_requested] session_id=... を取り出す。予約が無ければ空。
func sessionDeleteRequestedID(text string) string {
	return markerSessionID(text, session.SessionDeleteMarker+" session_id=")
}

// markerSessionID は marker の直後の空白区切りトークンを取り出す。
func markerSessionID(text, marker string) string {
	_, after, ok := strings.Cut(text, marker)
	if !ok {
		return ""
	}
	rest := after
	end := strings.IndexAny(rest, " \t\r\n")
	if end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// nextToolSeq はセッション内で一意なツール呼び出し連番を返す（R-TOL-10）。
func (a *Agent) nextToolSeq() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.toolSeq++
	return a.toolSeq
}

// toolDefinitions は登録済みツールをプロバイダのツール定義へ変換する。
func (a *Agent) toolDefinitions() []provider.Tool {
	definitions := a.tools.Definitions()
	if len(definitions) == 0 {
		return nil
	}
	converted := make([]provider.Tool, 0, len(definitions))
	for _, definition := range definitions {
		converted = append(converted, provider.Tool{
			Type: "function",
			Function: provider.ToolFunction{
				Name:        definition.Name,
				Description: definition.Description,
				Parameters:  definition.Parameters,
			},
		})
	}
	return converted
}

// pricing はセッションのモデルの単価を返す。未定義なら nil（コストは不明・UI は $?）。
//
// 解決順は model_overrides（セッション開始時のスナップショット）→ models.json → 不明（R-CST-2）。
func (a *Agent) pricing() *config.Pricing {
	model := a.session.Model()
	if override, ok := a.cfg.ModelOverrides[model]; ok && override.Pricing != (config.Pricing{}) {
		pricing := override.Pricing
		return &pricing
	}
	if a.models != nil {
		if pricing, ok := a.models.Pricing(a.session.Provider(), model); ok {
			return &config.Pricing{
				Input:       pricing.Input,
				CachedInput: pricing.CachedInput,
				CacheWrite:  pricing.CacheWrite,
				Output:      pricing.Output,
			}
		}
	}
	return nil
}

// contextWindow はセッションのモデルの文脈長を返す。不明なら 0（使用率は表示しない）。
//
// 解決順は model_overrides（セッション開始時のスナップショット）→ models.json の
// context_length / context_window → 不明。
//
// 画面描画時の同じ解決は internal/web/chat の SessionContextWindow が担う。
// 片方を変えたらもう片方も合わせること。
func (a *Agent) contextWindow() int {
	model := a.session.Model()
	if override, ok := a.cfg.ModelOverrides[model]; ok && override.ContextWindow > 0 {
		return override.ContextWindow
	}
	if a.models != nil {
		if length, ok := a.models.ContextLength(a.session.Provider(), model); ok {
			return length
		}
	}
	return 0
}

// isFirstTurn はセッションに実ユーザーメッセージがまだ無いかを返す。
func (a *Agent) isFirstTurn() bool {
	for _, message := range a.session.Messages() {
		if message.Role == transcript.RoleUser && !transcript.IsNote(message) {
			return false
		}
	}
	return true
}

// countToolMessages は transcript 内のツール結果メッセージ数を返す。連番の初期値に使う。
func countToolMessages(messages []transcript.Message) int {
	count := 0
	for _, message := range messages {
		if message.Role == transcript.RoleTool {
			count++
		}
	}
	return count
}

// contextOptions は初回 <context> の入力を返す。
//
// Options.Context があればそれをそのまま使う（サブエージェントの子は parent_session を
// 足した入力を渡す）。無ければセッションの値から作る。
func (a *Agent) contextOptions() prompt.ContextOptions {
	if a.context != nil {
		return *a.context
	}
	return prompt.ContextOptions{
		CWD:            a.session.CWD(),
		SessionID:      a.session.ID(),
		Provider:       a.session.Provider(),
		Model:          a.session.Model(),
		TranscriptPath: a.session.TranscriptPath(),
	}
}

// combineContext は <context> ブロックをユーザーメッセージの先頭へ 1 回だけ前置する。
func combineContext(block string, content transcript.Content) transcript.Content {
	if !content.IsParts() {
		return transcript.TextContent(block + "\n\n" + content.Text())
	}
	parts := content.Parts()
	if len(parts) > 0 && parts[0].Type == "text" {
		parts[0].Text = block + "\n\n" + parts[0].Text
		return transcript.PartsContent(parts...)
	}
	prefix := transcript.Part{Type: "text", Text: block + "\n\n"}
	return transcript.PartsContent(append([]transcript.Part{prefix}, parts...)...)
}

// detachedContext はキャンセル済みの ctx から、後片付け用の独立した context を作る。
func detachedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), interruptTimeout)
}

// traceModel はモデル呼び出しをトレースへ記録する。失敗は警告だけにする。
func (a *Agent) traceModel(
	turn *repository.Turn, iteration int, request provider.Request, prefix cachePrefixTrace,
	started time.Time, response *modelResponse, imageTokens int, callErr error,
) {
	entry := ModelTrace{
		ImageTokens:      imageTokens,
		PrefixSHA256:     prefix.Hash,
		ToolsSHA256:      prefix.ToolsHash,
		CacheBreakReason: prefix.BreakReason,
		At:               started,
		TurnID:           turn.ID,
		TurnSeq:          turn.Seq,
		Iteration:        iteration,
		Model:            request.Model,
		SystemChars:      len([]rune(request.System)),
		Messages:         len(request.Messages),
		Tools:            len(request.Tools),
		DurationMS:       time.Since(started).Milliseconds(),
	}
	if response != nil {
		entry.TextChars = len([]rune(response.Text))
		entry.ToolCalls = len(response.ToolCalls)
		entry.Usage = response.Usage
	}
	if callErr != nil {
		entry.Error = callErr.Error()
	}
	if err := a.tracer.Model(entry); err != nil {
		a.logger.Warn("トレースの書き込みに失敗しました", "session_id", a.session.ID(), "error", err)
	}
}

// traceTool はツール実行をトレースへ記録する（R-TRC-1）。失敗は警告だけにする。
func (a *Agent) traceTool(
	turn *repository.Turn, iteration int, call transcript.ToolCall, seq int,
	result tool.Result, text string, started time.Time, elapsed time.Duration,
) {
	name, command := traceToolTarget(call, result)
	// 提供元（MCP）はトレースにだけ載せる（§12.8）。メタツール経由は対象の由来を使う。
	origin := a.tools.Origin(name)
	if result.Origin.MCP != nil {
		origin = result.Origin
	}
	entry := ToolTrace{
		At:          started,
		TurnID:      turn.ID,
		TurnSeq:     turn.Seq,
		Iteration:   iteration,
		Seq:         seq,
		Name:        name,
		Command:     command,
		ExitCode:    result.ExitCode,
		Failed:      result.Failed,
		Truncated:   result.Truncated,
		OutputChars: len([]rune(text)),
		FullOutput:  result.FullOutputPath,
		DurationMS:  elapsed.Milliseconds(),
		ToolCallID:  call.ID,
		Origin:      origin,
		Via:         result.Via,
		SearchHits:  result.SearchHits,
	}
	if err := a.tracer.Tool(entry); err != nil {
		a.logger.Warn("トレースの書き込みに失敗しました", "session_id", a.session.ID(), "error", err)
	}
}
