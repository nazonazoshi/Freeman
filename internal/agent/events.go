package agent

import (
	"time"

	"freeman/internal/session"
)

// ツールイベントの段階。
const (
	// ToolStarted はツール実行の開始。
	ToolStarted = "started"
	// ToolCompleted はツール実行の終了。
	ToolCompleted = "completed"
)

// ターンの処理段階。画面の実行中表示を切り替えるために伝える。
const (
	// PhasePreparing はモデル呼び出しの準備中（同期・差し込み取り込み・記録など）。
	PhasePreparing = "preparing"
	// PhaseModel はモデルと通信中（リクエスト送信から応答の受信完了まで）。
	PhaseModel = "model"
	// PhaseTool はツール実行中。
	PhaseTool = "tool"
)

// ToolEvent はツール実行の開始・終了通知。M4 はこれを SSE の tool イベントへ写す。
type ToolEvent struct {
	// Phase は ToolStarted / ToolCompleted。
	Phase string
	// ToolCallID はモデルが付けた呼び出し ID。
	ToolCallID string
	// Name はツール名。
	Name string
	// Summary は引数から作った 1 行要約。
	Summary string
	// Kind は表示用の種別（検索 / 読取 / 実行 / 編集 / 書込）。
	Kind string
	// ExitCode は終了コード。
	ExitCode int
	// Failed は失敗かを表す。
	Failed bool
	// Truncated は結果を切り詰めたかを表す。
	Truncated bool
	// FullOutputPath は切り詰めた全文の保存先。
	FullOutputPath string
	// Duration は実行時間。
	Duration time.Duration
	// StartedAt は実行開始時刻。開始イベントは開始時刻、完了イベントは終了時刻を表す。
	StartedAt time.Time
	// Output は完了イベントのツール結果本文（切り詰め後）。開始イベントでは空。
	// session_new のような機械可読な結果を UI が拾うために使う。
	Output string
	// Attachments は完了イベントでツールが生成し添付へ保存した画像。開始イベントでは空。
	Attachments []ToolAttachment
}

// ToolAttachment はツール結果に添付された画像の表示用メタデータ。
type ToolAttachment struct {
	ID       string
	Kind     string
	Filename string
	Width    int
	Height   int
}

// StatusInfo はステータス行の構造化した内容（R-STS-1 / R-STS-4）。
//
// Web はこれを SSE の status イベントへ写す。cache は直前呼び出し基準で
// フッターの DTO と定義をそろえる。cost はターン累計のためフッターには使わない。
type StatusInfo struct {
	// Turn はターン番号。
	Turn int
	// ContextTokens は直前のモデル呼び出しの入出力合計。
	ContextTokens int
	// CachedTokens は直前のモデル呼び出しのキャッシュ読取トークン。
	CachedTokens int
	// PromptTokens はターン開始からの入力合計。
	PromptTokens int
	// CompletionTokens はターン開始からの出力合計。
	CompletionTokens int
	// CostUSD はターン開始からの累計コスト。CostKnown が false なら不明。
	CostUSD float64
	// CostKnown はコストが判明しているか（R-CST-3）。
	CostKnown bool
	// Elapsed はターン開始からの経過時間。
	Elapsed time.Duration
	// ContextWindow はモデルの文脈長。不明なら 0。
	ContextWindow int
	// ContextLabel は表示用の context 表記（例: 42.1k）。
	ContextLabel string
	// ContextPercentLabel は文脈長に対する使用率の表記（例: 21%）。文脈長が不明なら空。
	ContextPercentLabel string
	// CachedLabel は直前呼び出しのキャッシュ読取の表記（例: 38.4k）。
	CachedLabel string
	// CachedHitLabel は直前呼び出しの入力に対するキャッシュ読取率（例: 91%）。
	// 入力が不明なら空。
	CachedHitLabel string
}

// Events はターン中の通知先。nil の関数は呼ばない。
type Events struct {
	// OnPhase はターンの処理段階（準備中 / モデル通信中 / ツール実行中）を受け取る。
	OnPhase func(phase string)
	// OnDelta はアシスタント本文の差分を受け取る。
	OnDelta func(text string)
	// OnSnapshot は表示の再基準化（それ以前の delta を捨てる）を受け取る。
	OnSnapshot func(text string)
	// OnTool はツール実行の開始・終了を受け取る。
	OnTool func(event ToolEvent)
	// OnStatus はステータス行とハーネスノートを受け取る。
	OnStatus func(line string)
	// OnStatusInfo はステータス行の構造化した内容を受け取る（R-STS-4）。
	OnStatusInfo func(info StatusInfo)
	// OnUsage はモデル呼び出しごとのターン累積利用量を受け取る（R-CST-4）。
	OnUsage func(usage session.Usage)
	// OnInjectApplied は差し込みが transcript へ取り込まれたときに呼ばれる。
	// 引数はクライアントが付けた差込IDの並び（内部差し込みは空文字を含む）。
	// 画面は受け付け時には確定表示せず、取り込み後に本編へ出すために使う。
	OnInjectApplied func(injectIDs []string)
	// OnSessionCreated は session_new で新しいセッションが作られたときに呼ばれる。
	// UI を新しいセッションへ切り替えるための通知。nil の関数は呼ばない。
	OnSessionCreated func(sessionID string)
	// OnSessionDeleteRequested は session_new が現在のセッションの削除を
	// 予約したときに呼ばれる（delete_current=true）。実削除はターン確定後に行う。
	OnSessionDeleteRequested func(sessionID string)
}

// SessionCreated は新しいセッションの作成通知を送る。
func (e Events) SessionCreated(sessionID string) {
	if e.OnSessionCreated != nil {
		e.OnSessionCreated(sessionID)
	}
}

// SessionDeleteRequested は現在のセッションの削除予約を通知する。
func (e Events) SessionDeleteRequested(sessionID string) {
	if e.OnSessionDeleteRequested != nil {
		e.OnSessionDeleteRequested(sessionID)
	}
}

// Phase は処理段階の通知を送る。
func (e Events) Phase(phase string) {
	if e.OnPhase != nil {
		e.OnPhase(phase)
	}
}

// Delta はアシスタント本文の差分を通知する。
func (e Events) Delta(text string) {
	if e.OnDelta != nil {
		e.OnDelta(text)
	}
}

// Snapshot は表示の再基準化を通知する。空文字ならそれまでの差分をすべて捨てる。
func (e Events) Snapshot(text string) {
	if e.OnSnapshot != nil {
		e.OnSnapshot(text)
	}
}

// Tool はツール実行の開始・終了を通知する。
func (e Events) Tool(event ToolEvent) {
	if e.OnTool != nil {
		e.OnTool(event)
	}
}

// Status はステータス行・ハーネスノートを通知する（R-STS-4）。
func (e Events) Status(line string) {
	if e.OnStatus != nil {
		e.OnStatus(line)
	}
}

// StatusInfo はステータス行の構造化した内容を通知する。
func (e Events) StatusInfo(info StatusInfo) {
	if e.OnStatusInfo != nil {
		e.OnStatusInfo(info)
	}
}

// InjectApplied は差し込みの取り込み完了を通知する。
func (e Events) InjectApplied(injectIDs []string) {
	if e.OnInjectApplied != nil {
		e.OnInjectApplied(injectIDs)
	}
}

// Usage はモデル呼び出しごとのターン累積利用量を通知する（R-CST-4）。
func (e Events) Usage(usage session.Usage) {
	if e.OnUsage != nil {
		e.OnUsage(usage)
	}
}
