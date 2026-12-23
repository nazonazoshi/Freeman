// Package chat は Web の会話操作を、セッション・エージェント・RunManager の間で調整する。
//
// ターン開始は 2 段階にする（R-WEB-11）。POST /turns がターンを作成して生成を始め、
// 予約トークンを返す。GET /events がそのトークンを消費して購読する。生成は RunManager が
// アプリ寿命 context で所有するため、SSE を切断しても継続する（R-WEB-7）。
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"freeman/internal/agent"
	"freeman/internal/apperr"
	"freeman/internal/attachment"
	"freeman/internal/config"
	"freeman/internal/format"
	"freeman/internal/logx"
	"freeman/internal/mcp"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// Service は Web の会話操作をまとめる。

// TurnTokenHeader は予約トークンを運ぶヘッダ（R-WEB-6）。クエリ文字列には置かない。
const TurnTokenHeader = "X-Freeman-Turn-Token"

// summaryMaxRunes は done の summary に載せる本文の長さ。
const summaryMaxRunes = 200

// 利用者向けメッセージ。
const (
	// msgSessionNotFound はセッションが見つからないときの文言。
	msgSessionNotFound = "セッションが見つかりません。"
	// msgSessionTrashed は削除済みセッションの文言。
	msgSessionTrashed = "セッションは削除済みです。"
	// msgEmptyMessage は本文が空のときの文言。
	msgEmptyMessage = "メッセージを入力してください。"
	// msgModelNotConfigured はモデル未設定のときの文言。
	msgModelNotConfigured = "モデルが設定されていません。「モデルを更新」でモデル一覧を取得し、モデルを選択してください。"
	// msgTurnNotFound はターンが見つからないときの文言。
	msgTurnNotFound = "ターンが見つかりません。"
	// msgTurnNotRunning は実行中でないターンを停止しようとしたときの文言。
	msgTurnNotRunning = "このターンは実行中ではありません。"
	// msgTurnRunning は終了していないターンの終端を問い合わせたときの文言。
	msgTurnRunning = "ターンは実行中です。ページを再読み込みしてください。"
	// msgTitleRequired はタイトルが空のときの文言。
	msgTitleRequired = "タイトルを入力してください。"
	// msgStartFailed は生成を開始できなかったときの文言。
	msgStartFailed = "ターンを開始できませんでした。"
	// msgSubagentReadOnly は子セッションへの書き込みを拒否するときの文言。
	msgSubagentReadOnly = "サブエージェントのセッションは閲覧のみです。"
	// msgSubagentRunning は実行中の子がいる親を削除しようとしたときの文言。
	msgSubagentRunning = "サブエージェントが実行中です。実行が終わってから削除してください。"
)

// ErrTurnFinished は対象のターンが既に終了していることを表す。
var ErrTurnFinished = errors.New("ターンは終了しています")

// ErrTurnNotRunning は実行中のターンが無い状態を表す sentinel error。
// 文言ではなく sentinel で API エラーコード（turn_not_running）を判定する。
var ErrTurnNotRunning = errors.New("実行中のターンがありません")

// Options は Service の生成入力。
type Options struct {
	// Config はユーザー設定。必須。
	Config *config.Config
	// Sessions はセッション管理。必須。
	Sessions *session.Manager
	// Repos は DB のリポジトリ。必須。
	Repos *repository.Repos
	// Models は models.json のストア。必須。
	Models *provider.ModelsStore
	// Runs は RunManager。必須。
	Runs *run.Manager
	// Tokens はターン予約トークン。nil なら既定 TTL で作る。期限切れの解放は
	// 生成側で Tokens.StartPurge をアプリ寿命 context に接続する。
	Tokens *run.Tokens
	// MCP は MCP ツールの提供元。nil なら MCP ツールを公開しない（R-MCP-1）。
	MCP *mcp.Manager
	// Subagents はサブエージェントの実行器。nil なら subagent ツールを公開しない。
	Subagents *subagent.Manager
	// SubagentRuns は子セッション専用の RunManager。子画面の実行中判定・
	// ターン購読・実行中一覧への合流に使う。nil なら子は引けない。
	SubagentRuns *run.Manager
	// APIToken は起動時に解決済みの有効な API トークン（環境変数優先で解決した値）。
	// 空なら Config.Server.APIToken を使う。発行・無効化時は Service が保持値を更新し、
	// 認証ミドルウェアが毎リクエスト引くため再起動なしで反映される。
	APIToken string
	// APITokenFromEnv は起動時の解決で環境変数 FREEMAN_API_TOKEN が優先されたかどうか。
	// 画面表示用。環境変数由来の間は画面での発行・無効化が有効値に反映されない。
	APITokenFromEnv bool
	// Logger は警告の出力先。nil なら slog.Default。
	Logger *slog.Logger
}

// Service は Web の会話操作をまとめる。
type Service struct {
	cfg       *config.Config
	sessions  *session.Manager
	repos     *repository.Repos
	models    *provider.ModelsStore
	runs      *run.Manager
	tokens    *run.Tokens
	mcp       *mcp.Manager
	subagents *subagent.Manager
	// subagentRuns は子の実行枠。子ターンの解決と実行中一覧の合流に使う。
	subagentRuns *run.Manager
	// apiToken は現在の有効な API トークン。空なら API は無効（404）。
	// 環境変数由来の場合は解決値を保持し、画面での発行・無効化では更新しない。
	apiToken string
	// apiTokenFromEnv は起動解決で環境変数が優先されたか（画面表示用）。
	apiTokenFromEnv bool
	logger          *slog.Logger
	// configSHA256 は設定再読み込み画面で使う、config.json の SHA-256。
	// 空なら起動時に読めなかった（比較しない）。
	configSHA256 string
	// mcpConfigSHA256 は MCP 更新画面で使う、最後に認識した config.json の SHA-256。
	// MCP 更新が成功したら更新し、設定再読み込み用の configSHA256 とは独立して保持する。
	mcpConfigSHA256 string
	// mu は cfg.Providers の読み書きを直列化する。オプション画面の API キー保存と
	// ターン開始時の読み取りが競合しないようにする。
	mu sync.RWMutex
	// injecting は差し込みを受け付けた実行中セッション。中継用の RunManager を使う。
	injectMu      sync.Mutex
	injectEventMu sync.Mutex
	inject        map[string]*session.Session
	injectTurn    map[string]string
	// followups はターン終了後に実行する追記キュー（R-AGT-10）。
	followups followupQueue
	// deleteMu は deletes を守る。
	deleteMu sync.Mutex
	// deletes は session_new の delete_current でターン確定後の削除を予約された
	// セッション ID。OnRunFinish が取り出して trash へ移す。
	deletes map[string]struct{}
	// actionDeleteRetrying は一時セッションの結果確定・削除再試行が動作中かを表す。
	actionDeleteRetrying map[string]struct{}
	// actionRetryBaseDelay は結果確定の再試行間隔。テストだけ短くするために分ける。
	actionRetryBaseDelay time.Duration
}

// New は Service を生成する。
func New(opts Options) (*Service, error) {
	if opts.Config == nil {
		return nil, errors.New("設定が nil です")
	}
	if opts.Sessions == nil || opts.Repos == nil || opts.Models == nil || opts.Runs == nil {
		return nil, errors.New("会話サービスの依存が不足しています")
	}
	tokens := opts.Tokens
	if tokens == nil {
		tokens = run.NewTokens(run.DefaultTokenTTL)
	}
	service := &Service{
		cfg:          opts.Config,
		sessions:     opts.Sessions,
		repos:        opts.Repos,
		models:       opts.Models,
		runs:         opts.Runs,
		tokens:       tokens,
		mcp:          opts.MCP,
		subagents:    opts.Subagents,
		subagentRuns: opts.SubagentRuns,
		// 起動解決の由来を画面へ渡す。Options 未指定のテスト構築では false のまま。
		apiTokenFromEnv: opts.APITokenFromEnv,
		apiToken:        effectiveAPIToken(opts.APIToken, opts.Config.Server.APIToken),
		logger:          logx.Or(opts.Logger),
		// 設定再読み込み画面と MCP 画面は、それぞれ独立した変更検知基準を持つ。
		configSHA256:         configFileSHA256(configPath(opts.Config)),
		mcpConfigSHA256:      configFileSHA256(configPath(opts.Config)),
		deletes:              map[string]struct{}{},
		actionRetryBaseDelay: 250 * time.Millisecond,
	}
	// 別経路から chat.New を呼んでもライブ時間上限が黙って外れないよう、生成時に配線する。
	service.SetSubagentMaxDurationResolver()
	// 復元の押し出し選定（実行中判定）と保持上限の getter を Manager へ注入する（M1・M2）。
	service.SetRestoreResolvers()
	return service, nil
}

// SetSubagentConfigResolver は resume 時の子設定解決を subagent.Manager へ注入する。
//
// subagent パッケージから chat を import できないため、配線側（wiring.go）が
// service 生成直後に1回だけ呼ぶ（第2期計画書 §7.4 4）。
func (s *Service) SetSubagentConfigResolver() {
	if s.subagents == nil {
		return
	}
	s.subagents.SetConfigResolver(func(sess *session.Session) (*config.Config, error) {
		return s.sessionConfigStrict(sess), nil
	})
}

// SetRestoreResolvers は復元時の実行中判定と保持上限の getter を Manager へ注入する。
// Manager がロック内で選定・再検証できるよう、Service 側の判定をコールバックで渡す（M1・M2）。
func (s *Service) SetRestoreResolvers() {
	if s.sessions == nil {
		return
	}
	s.sessions.SetRetentionLimitResolver(s.SessionRetentionLimit)
	s.sessions.SetRunningChecker(s.sessionRunningForEviction)
}

// SetSubagentMaxDurationResolver はサブエージェント実行時間上限（分）のライブ getter を
// subagent.Manager へ注入する。
func (s *Service) SetSubagentMaxDurationResolver() {
	if s.subagents == nil {
		return
	}
	s.subagents.SetMaxDurationResolver(s.SubagentMaxDurationMin)
}

// sessionConfigStrict は resume 用の厳密解決。スナップショットを読めなかったら
// エラーにし、現在の設定へのフォールバックはしない（第2期計画書 §7.4 手順4）。
func (s *Service) sessionConfigStrict(sess *session.Session) *config.Config {
	snapshot := sess.Snapshot()
	if snapshot == nil {
		// 呼び出し側（Manager.Resume）がエラーハンドリングできるよう、
		// ここでは nil を返し、Resume 側で「解決できませんでした」として扱う。
		// ただし本関数のシグネチャは無エラー型であるため、失敗時は現在の設定を
		// 返さず nil を返すことで、Resume がフォールバックを検知できる。
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.ForSession(snapshot)
}

// SetSubagentNotifier は async 子の完了通知の受け渡し先を subagent.Manager へ登録する。
//
// service 生成直後に wiring.go が1回だけ呼ぶ（第2期計画書 §6.5）。
func (s *Service) SetSubagentNotifier() {
	if s.subagents == nil {
		return
	}
	s.subagents.SetNotifier(s.notifySubagentFinished)
}

// SetSubagentRunSnapshot は子 run 横断購読の snapshot 供給関数を subagent.Manager へ登録する。
//
// 配線側（wiring.go）が service 生成直後に1回だけ呼ぶ（SSE 化計画書 §5.3）。
func (s *Service) SetSubagentRunSnapshot() {
	if s.subagents == nil {
		return
	}
	s.subagents.SetRunSnapshotFunc(func(ctx context.Context, parentID string) (subagent.RunSnapshot, error) {
		view, err := s.SubagentRuns(ctx, parentID)
		if err != nil {
			return subagent.RunSnapshot{}, err
		}
		return view.ToRunSnapshot(), nil
	})
}

// subagentsMarkNotified は subagent.Manager 経由で notified_at を確定する。
func (s *Service) subagentsMarkNotified(ctx context.Context, ids []string) (int, error) {
	if s.subagents == nil {
		return 0, nil
	}
	return s.subagents.MarkNotified(ctx, ids)
}

// OnRunFinish はターン終了時の追記キュー起動を RunManager へ登録する（R-AGT-10）。
//
// RunManager の生成後に呼ぶ。追記キューはターンの終了を待って次のターンを開始するため、
// 終了通知は RunManager 側から受け取る。
func (s *Service) OnRunFinish() func(sessionID string) {
	return func(sessionID string) {
		isEphemeralAction := s.finishActionRunForSession(sessionID)
		deletePending := s.hasDeleteRequest(sessionID)
		if deletePending && isEphemeralAction {
			// ターン終了通知は RunManager の別 goroutine から呼ばれ、要求の文脈を持たない。
			// 削除予約の確定・再試行は通知と独立して完了させるため、分離した文脈に上限を付ける。
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			run, err := s.repos.ActionRuns.GetBySessionID(ctx, sessionID)
			cancel()
			if err == nil && run.Status == repository.ActionRunRunning {
				// 結果を保存する前にセッションを消さない。予約を残して確定を再試行する。
				s.retryEphemeralActionDelete(sessionID)
				return
			}
			s.attemptRequestedDelete(sessionID)
			if s.hasDeleteRequest(sessionID) {
				// 結果は確定済みでも Trash 失敗なら予約を保持して再試行する。
				s.retryEphemeralActionDelete(sessionID)
			}
			return
		}
		if deletePending {
			// session_new の delete_current による削除は、ターン確定後に実行する。
			// 終了通知は別 goroutine で、ターンは既に確定済み。
			s.attemptRequestedDelete(sessionID)
			return
		}
		if !isEphemeralAction {
			// session.create の永続セッションは通常どおり追記キューを使う。
			_ = s.StartFollowup(sessionID)
		}
	}
}

// retryEphemeralActionDelete は結果確定に失敗した一時セッションの削除を再試行する。
// 予約は保持する。一定回数失敗しても起動時回収で再試行できるよう、goroutine は終了する。
func (s *Service) retryEphemeralActionDelete(sessionID string) {
	s.deleteMu.Lock()
	if s.actionDeleteRetrying == nil {
		s.actionDeleteRetrying = map[string]struct{}{}
	}
	if _, ok := s.actionDeleteRetrying[sessionID]; ok {
		s.deleteMu.Unlock()
		return
	}
	s.actionDeleteRetrying[sessionID] = struct{}{}
	baseDelay := s.actionRetryBaseDelay
	s.deleteMu.Unlock()
	if baseDelay <= 0 {
		baseDelay = 250 * time.Millisecond
	}
	const attempts = 3
	go func() {
		defer func() {
			s.deleteMu.Lock()
			delete(s.actionDeleteRetrying, sessionID)
			s.deleteMu.Unlock()
		}()
		for attempt := 1; attempt <= attempts; attempt++ {
			timer := time.NewTimer(time.Duration(attempt) * baseDelay)
			<-timer.C
			if !s.hasDeleteRequest(sessionID) {
				return
			}
			s.finishActionRunForSession(sessionID)
			// 再試行は独立した goroutine で動き、呼び出し元の文脈を継承しない。
			// 1 回の DB 取得に上限を付けて完了を試みる。
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			run, err := s.repos.ActionRuns.GetBySessionID(ctx, sessionID)
			cancel()
			if err == nil && run.Status != repository.ActionRunRunning {
				s.attemptRequestedDelete(sessionID)
				// Trash 自体が失敗した場合も予約は残るため、次の attempt で再試行する。
				if !s.hasDeleteRequest(sessionID) {
					return
				}
				continue
			}
			if err != nil && !errors.Is(err, repository.ErrNotFound) {
				s.logger.Warn("アクション結果の再取得に失敗しました", "session_id", sessionID, "error", err)
			}
		}
		s.logger.Warn("アクション結果を確定できないため削除を保留しました。次回起動時に回収します", "session_id", sessionID)
	}()
}

// RequestSessionDelete はターン確定後の削除を予約する（session_new の delete_current）。
func (s *Service) RequestSessionDelete(sessionID string) {
	s.deleteMu.Lock()
	defer s.deleteMu.Unlock()
	if s.deletes == nil {
		s.deletes = map[string]struct{}{}
	}
	s.deletes[sessionID] = struct{}{}
	logx.Or(s.logger).Info("セッションの削除を予約しました", "session_id", sessionID)
}

// hasDeleteRequest は削除予約があるかを返す。
func (s *Service) hasDeleteRequest(sessionID string) bool {
	s.deleteMu.Lock()
	defer s.deleteMu.Unlock()
	_, ok := s.deletes[sessionID]
	return ok
}

// clearDeleteRequest は削除予約を消す（削除成功時）。
func (s *Service) clearDeleteRequest(sessionID string) {
	s.deleteMu.Lock()
	defer s.deleteMu.Unlock()
	delete(s.deletes, sessionID)
}

// attemptRequestedDelete は削除予約されたセッションの削除を試みる。
//
// 失敗しても予約は残す。子セッションが実行中で 409 になる場合は、子の完了通知や
// 次回の終了通知で再試行する。既に削除済み（二重予約）なら予約を閉じる。
func (s *Service) attemptRequestedDelete(sessionID string) {
	// 終了通知や再試行 goroutine から呼ばれ、要求の文脈を持たない。
	// 削除予約の処理は通知と独立して完了させるため、分離した文脈に上限を付ける。
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if record, err := s.repos.Sessions.Get(ctx, sessionID); err == nil && record.Ephemeral {
		// 一時セッションは通常画面へ公開しないため、内部削除経路を使う。
		if _, err := s.sessions.Trash(ctx, sessionID); err != nil {
			if errors.Is(err, session.ErrNotFound) || errors.Is(err, session.ErrTrashed) {
				s.clearDeleteRequest(sessionID)
				return
			}
			s.logger.Warn("削除予約した一時セッションの削除に失敗しました", "session_id", sessionID, "error", err)
			return
		}
		s.clearDeleteRequest(sessionID)
		s.logger.Info("削除予約した一時セッションをゴミ箱へ移しました", "session_id", sessionID)
		return
	}
	if _, err := s.trashRequestedSession(ctx, sessionID); err != nil {
		if appErr, ok := errors.AsType[*apperr.Error](err); ok && appErr.Kind == apperr.KindNotFound {
			// 既に削除済み。予約を閉じる。
			s.clearDeleteRequest(sessionID)
			return
		}
		if errors.Is(err, run.ErrSessionBusy) {
			// 実行中は削除できない。予約は残し、ターン終了通知で再試行する。
			return
		}
		logx.Or(s.logger).Warn("削除予約したセッションの削除に失敗しました",
			"session_id", sessionID, "error", err)
		return
	}
	s.clearDeleteRequest(sessionID)
	logx.Or(s.logger).Info("削除予約したセッションをゴミ箱へ移しました", "session_id", sessionID)
}

// Config はサービスが使う設定を返す。
func (s *Service) Config() *config.Config { return s.cfg }

// ActiveRuns は実行中のターン数を返す。MCP の接続更新の可否判定に使う（§12.3.2）。
func (s *Service) ActiveRuns() int { return s.runs.ActiveCount() }

// mcpTools は登録する MCP ツールを返す。MCP 未設定なら空。
//
// ツール定義は起動時に確定しているため、ここで作るのはアダプタの一覧だけである（D-MCP-1）。
func (s *Service) mcpTools() []tool.Tool {
	if s.mcp == nil {
		return nil
	}
	return s.mcp.Tools()
}

// Started はターン開始の結果。
type Started struct {
	Session *session.Session
	Turn    *repository.Turn
	Token   string
	// FollowupID は追記キューへ積んだ 1 件の ID。積んだときだけ入る（R-AGT-10）。
	FollowupID string
}

// Start は添付のないユーザーメッセージでターンを開始する。
func (s *Service) Start(ctx context.Context, sessionID, text string) (*Started, error) {
	return s.StartWithAttachments(ctx, sessionID, text, nil)
}

// StartWithAttachments はユーザーメッセージと添付を受け付け、ターンを作成して生成を開始する。
//
// 入力長・セッションの存在・添付の所属・同一セッションの実行中・同時実行上限を検証し、
// 生成は RunManager に引き渡す。戻り値のトークンは GET /events の 1 回だけ使える。
// 添付は transcript へ attachment://<id> として入り、送信直前に展開される（R-WEB-13）。
func (s *Service) StartWithAttachments(
	ctx context.Context, sessionID, text string, attachmentIDs []string,
) (*Started, error) {
	return s.startWithAttachments(ctx, sessionID, text, attachmentIDs, false)
}

// startWithAttachments はターンを開始する。actionInternal はアクション配線から
// 一時セッションを起動するときだけ true にする。公開 API は false の入口だけを使う。
func (s *Service) startWithAttachments(
	ctx context.Context, sessionID, text string, attachmentIDs []string, actionInternal bool,
) (*Started, error) {
	text = strings.TrimRight(text, "\n")
	if strings.TrimSpace(text) == "" && len(attachmentIDs) == 0 {
		return nil, apperr.New(apperr.KindValidation, msgEmptyMessage, nil)
	}
	if limit := s.cfg.Limits.MessageMaxRunes; limit > 0 && utf8.RuneCountInString(text) > limit {
		return nil, apperr.New(apperr.KindValidation,
			fmt.Sprintf("メッセージが長すぎます（上限 %s 文字）。", formatInt(limit)), nil)
	}

	// 実行中のセッションは開く前に 409 で返す。transcript の再同期を走らせない。
	exists, err := s.sessions.Exists(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	if _, busy := s.runs.ActiveSession(sessionID); busy {
		return nil, run.ErrSessionBusy
	}
	sess, err := s.sessions.Open(ctx, sessionID)
	if err != nil {
		return nil, sessionError(err)
	}
	if !actionInternal || !sess.Ephemeral() {
		if err := s.requireWritable(ctx, sess.ID()); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(sess.Model()) == "" {
		return nil, apperrKey(apperr.KindValidation, "session.error.model_not_configured", msgModelNotConfigured, nil)
	}
	if _, busy := s.runs.ActiveSession(sess.ID()); busy {
		return nil, run.ErrSessionBusy
	}
	attachments, err := s.resolveAttachments(ctx, sess.ID(), attachmentIDs)
	if err != nil {
		return nil, err
	}
	// キャッシュ・コストに関わる設定はセッション開始時のスナップショットから固定する
	// （R-CFG-2 / R-CCH-4）。途中のユーザー設定変更では変わらない。
	sessionCfg := s.sessionConfig(sess)
	// always_public は最初のターンで固定し、以後変えない（D-TS-11）。
	sessionCfg = s.pinAlwaysPublic(ctx, sess, sessionCfg)
	chatClient, err := s.newChat(sess, sessionCfg)
	if err != nil {
		return nil, err
	}
	// subagent はスナップショットの enabled が true のときだけ登録する（R-SUB-3 / R-SUB-22）。
	// tools へは公開せず（MCP と同じく tool_search 経由でのみ発見させ）、
	// tool_invoke 経由でのみ実行できるよう ExtraInvokeOnly を渡す（子のレジストリには入れない）。
	extraTools := s.mcpTools()
	var subagentTool *subagent.Tool
	var extraInvokeOnly []string
	if s.subagents != nil && sessionCfg.Subagent.IsEnabled() && !sess.Ephemeral() {
		subagentTool = subagent.NewTool(s.subagents, sess, sessionCfg)
		extraTools = append(extraTools, subagentTool)
		extraInvokeOnly = []string{subagent.Name}
	}
	// session_new は root セッションでのみ登録する（subagent の子からは作れない）。
	var sessionManager *session.Manager
	if sess.Kind() != repository.KindSubagent && !sess.Ephemeral() {
		sessionManager = s.sessions
	}
	ag, err := agent.New(agent.Options{
		Session:          sess,
		Chat:             chatClient,
		Config:           sessionCfg,
		Models:           s.models,
		Attachments:      s.expander(),
		ExtraTools:       extraTools,
		ExtraInvokeOnly:  extraInvokeOnly,
		SessionManager:   sessionManager,
		NewSessionRunner: s,
		// 1 ターンの MCP 呼び出し回数の上限は毎ターン読む（D-MCP-6）。
		MCPMaxCallsPerTurn: s.mcp.MaxCallsPerTurn(),
		// 実行時間上限は毎反復境界でライブ設定から読む。
		MaxDurationMin: s.AgentMaxDurationMin,
		Logger:         s.logger,
		// ハーネスノートの追記成功で notified_at を確定する（第2期 §6.5）。
		OnHarnessNotesDelivered: func(runIDs []string) {
			markCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := s.subagentsMarkNotified(markCtx, runIDs); err != nil {
				s.logger.Warn("サブエージェント完了通知の確定に失敗しました", "error", err)
			}
		},
	})
	if err != nil {
		return nil, err
	}

	turn, err := ag.StartTurn(ctx, attachment.ComposeUserContent(text, attachments))
	if err != nil {
		return nil, err
	}
	token, err := s.tokens.Issue(turn.ID)
	if err != nil {
		s.abort(ctx, sess, turn.ID, msgStartFailed)
		return nil, err
	}

	// 新ターンの差込受付を開く。idle時に積んだ未通知分はこの後同じキューへ取り込む。
	s.injectEventMu.Lock()
	sess.OpenInjectionFor(turn.ID)
	s.injectEventMu.Unlock()
	// idle 時の未通知分を次のターンの先頭で drain する（第2期 §6.6）。
	// enqueue だけでは notified_at を書かない。agent が追記して初めて確定する。
	if s.subagents != nil {
		for _, n := range s.subagents.PendingNotifications(ctx, sess.ID()) {
			if err := sess.InjectHarnessNote(n.RunID, n.Text); err != nil {
				s.logger.Warn("未通知サブエージェントの取り込みに失敗しました",
					"run_id", n.RunID, "error", err)
			}
		}
	}

	started := &Started{Session: sess, Turn: turn, Token: token}
	input := run.StartInput{
		TurnID:    turn.ID,
		SessionID: sess.ID(),
		Meta: run.Meta{
			TurnID:    turn.ID,
			Model:     sess.Model(),
			Provider:  sess.Provider(),
			Title:     sess.Title(),
			StartedAt: turn.StartedAt,
		},
		Turn: run.TurnState{ID: turn.ID, Seq: turn.Seq, Status: run.StatusRunning},
		SavePartial: func(saveCtx context.Context, text string) error {
			return sess.SaveAssistantPartial(saveCtx, turn.ID, text)
		},
		Exec: func(runCtx context.Context, emitter *run.Emitter) run.Outcome {
			// 子の進捗は親の subagent 行へ 1 行に縮約して流す（R-SUB-19）。
			if subagentTool != nil {
				subagentTool.SetProgress(func(event agent.ToolEvent) {
					emitter.Tool(run.ToolStateFromEvent(event))
				})
				defer subagentTool.SetProgress(nil)
			}
			return s.execute(runCtx, emitter, ag, sess, turn)
		},
	}
	// 実行中のセッションを差し込みの受け付け先として登録する（R-AGT-9）。
	s.registerInjection(sess, turn.ID)
	if err := s.runs.Start(input); err != nil {
		s.unregisterInjection(sess.ID(), turn.ID)
		sess.CloseInjectionAndDiscard()
		s.abort(ctx, sess, turn.ID, err.Error())
		return nil, err
	}
	return started, nil
}

// StartDetachedTurn は session_new の run モード用に、新しいセッションで
// タスクのターンを切り離して開始する（session.NewSessionRunner の実装）。
//
// 親ターンのキャンセルを引き継がず、結果は返さない（ターン ID だけ）。
// 同時実行枠の事前チェックは StartWithAttachments の前に行うが、
// 枠取得直後の競合で失敗する場合は中断確定したターン行が残ることがある。
func (s *Service) StartDetachedTurn(ctx context.Context, sess *session.Session, task string) (string, error) {
	// 親ターンのキャンセルを引き継がない。実行自体は RunManager が
	// アプリ寿命 context から派生するため、開始後も親に影響されない。
	ctx = context.WithoutCancel(ctx)
	if !s.runs.Available(sess.ID()) {
		return "", run.ErrRunLimit
	}
	started, err := s.StartWithAttachments(ctx, sess.ID(), task, nil)
	if err != nil {
		return "", err
	}
	return started.Turn.ID, nil
}

// sessionCostBefore は指定ターンより前（ターン番号順）のセッション累計コストを返す。
// 集計規則はフッター（buildFooter）と共有し、消費トークン 0 の失敗ターンはコスト 0 として扱う。
// 対象ターンより後ろのターンは含めない（途中表示が確定表示とずれないようにする）。
func (s *Service) sessionCostBefore(ctx context.Context, sessionID, turnID string) (float64, bool) {
	turns, err := s.repos.Turns.ListBySession(ctx, sessionID)
	if err != nil {
		s.logger.Warn("セッション累計コストの集計に失敗しました", "session_id", sessionID, "error", err)
		return 0, false
	}
	if idx := slices.IndexFunc(turns, func(t repository.Turn) bool { return t.ID == turnID }); idx >= 0 {
		turns = turns[:idx]
	}
	return repository.SessionCost(turns)
}

// sessionCostLabel は過去ターン＋当該ターンの累計をフッター表示文字列へ整形する。
func sessionCostLabel(pastCost float64, pastKnown bool, turnCost *float64, turnKnown bool) string {
	known := pastKnown && turnKnown
	cost := pastCost
	if turnCost != nil {
		cost += *turnCost
	} else if !turnKnown {
		// 不明な当該ターンがある間は累計も不明（$?）として扱う。
		known = false
	}
	return format.FormatCost(cost, known)
}

// execute は 1 ターンを実行し、エージェントのイベントを RunManager のイベントへ写す。
func (s *Service) execute(
	ctx context.Context, emitter *run.Emitter, ag *agent.Agent, sess *session.Session, turn *repository.Turn,
) run.Outcome {
	// セッション累計コストの途中更新用に、当該ターンより前の累計を先に集計しておく。
	pastCost, pastKnown := s.sessionCostBefore(ctx, sess.ID(), turn.ID)
	ag.SetEvents(agent.Events{
		OnPhase:    emitter.Phase,
		OnDelta:    emitter.Delta,
		OnSnapshot: emitter.Snapshot,
		OnTool: func(event agent.ToolEvent) {
			emitter.Tool(run.ToolStateFromEvent(event))
		},
		OnStatusInfo: func(info agent.StatusInfo) {
			status := run.StatusFromInfo(info)
			// モデルを呼ぶ前（消費なし・不明）はラベルを付けない。過去ターンの表示を壊さないため。
			if info.CostKnown || info.PromptTokens > 0 || info.CompletionTokens > 0 || info.CachedTokens > 0 {
				var turnCost *float64
				if info.CostKnown {
					c := info.CostUSD
					turnCost = &c
				}
				status.CostLabel = sessionCostLabel(pastCost, pastKnown, turnCost, info.CostKnown)
			}
			emitter.Status(status)
		},
		OnUsage: func(usage session.Usage) {
			out := run.UsageFromSession(usage)
			if usage.CostKnown || usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.CachedTokens > 0 {
				out.SessionCostLabel = sessionCostLabel(pastCost, pastKnown, usage.CostUSD, usage.CostKnown)
			}
			emitter.Usage(out)
		},
		OnInjectApplied: emitter.InjectApplied,
		OnSessionCreated: func(sessionID string) {
			// session_new の完了通知。mode はツール結果側の機械可読行にも載るため、
			// ここではセッション ID だけを送る（フロントは切り替えに使う）。
			emitter.SessionCreated(sessionID, "")
		},
		OnSessionDeleteRequested: func(sessionID string) {
			// 削除できるのはこのターンのセッション自身だけ。抽出した ID が
			// 食い違う結果は無視する（ツール結果の改ざん・取り違え対策）。
			if sessionID != sess.ID() {
				logx.Or(s.logger).Warn("削除予約のセッション ID が現在のセッションと一致しません",
					"session_id", sess.ID(), "requested", sessionID)
				return
			}
			// 現在のセッションの削除予約。実削除はターン確定後に OnRunFinish が行う。
			s.RequestSessionDelete(sessionID)
		},
	})

	outcome, err := ag.RunExistingTurn(ctx, turn)
	// inject 配信を先に完了させてから受付解除するため、doneより後にinjectが届かない。
	s.injectEventMu.Lock()
	s.unregisterInjection(sess.ID(), turn.ID)
	s.injectEventMu.Unlock()
	// 親ターン終了時に未完了の async 子 run を残さず停止する（制御忘れによる暴走・課金防止）。
	s.stopSubagentsForTurn(ctx, sess.ID(), turn.ID)
	if err != nil {
		return run.Outcome{Status: run.StatusError, Error: err.Error()}
	}
	resultUsage := run.UsageFromSession(outcome.Usage)
	// 終端 usage / done にもセッション累計ラベルを載せ、途中表示から確定値へ滑らかに繋ぐ。
	// 消費なし・不明のエラーターンはラベルを付けず、過去表示を $? へ落とさない。
	if outcome.Usage.CostKnown || outcome.Usage.PromptTokens > 0 || outcome.Usage.CompletionTokens > 0 || outcome.Usage.CachedTokens > 0 {
		resultUsage.SessionCostLabel = sessionCostLabel(pastCost, pastKnown, outcome.Usage.CostUSD, outcome.Usage.CostKnown)
	}
	result := run.Outcome{
		Status:  string(outcome.Status),
		Summary: excerpt(outcome.Text),
		Usage:   resultUsage,
	}
	if outcome.Error != "" {
		result.Error = outcome.Error
	}
	return result
}

// stopSubagentsForTurn は親ターン終了時に残っている実行中の子 run を停止する。
// 通常（handle あり・ActiveSession あり）はキャンセル要求を送るだけで即座に戻る。
// DB 参照（ListRunningByParentTurn）を親ターンの ctx キャンセル後でも通すため WithoutCancel を使い、
// 終了応答（done）を過度に遅らせないよう期限は 5 秒に絞る。
// なお実行登録に無い孤児行は finalizeOrphanRun 側で 1 行あたり最大 5 秒の期限を持つ。
func (s *Service) stopSubagentsForTurn(ctx context.Context, sessionID, turnID string) {
	if s.subagents == nil || turnID == "" {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if stopped := s.subagents.StopByParentTurn(stopCtx, turnID); stopped > 0 {
		s.logger.Info("親ターンの終了に伴い実行中のサブエージェントを自動停止しました",
			"session_id", sessionID, "turn_id", turnID, "count", stopped)
	}
}

// abort は生成を開始できなかったターンを中断として確定する。
func (s *Service) abort(ctx context.Context, sess *session.Session, turnID, reason string) {
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := sess.Interrupt(abortCtx, turnID, reason); err != nil {
		s.logger.Warn("開始できなかったターンの確定に失敗しました", "turn_id", turnID, "error", err)
	}
}

// sessionConfig はセッション開始時の設定スナップショットを優先した実行用の設定を返す。
//
// providers（base_url・session_header・user_agent・headers・request_extra）と agent・
// model_overrides はスナップショットの値を使い、API キーだけは現在の設定から補う
// （R-CFG-2 / R-CFG-3 / R-CCH-4）。スナップショットを読めない場合だけ現在の設定を使う。
func (s *Service) sessionConfig(sess *session.Session) *config.Config {
	snapshot := sess.Snapshot()
	if snapshot == nil {
		s.logger.Warn("セッション設定のスナップショットが無いため、現在の設定を使います",
			"session_id", sess.ID())
		return s.cfg
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.ForSession(snapshot)
}

// pinAlwaysPublic は always_public を MCP 一覧から解決して固定する（D-TS-11）。
//
// セッション開始時の解決がまだなら（PinnedResolved が false かつ固定定義が空）、その時点の
// MCP ツールで解決して DB のスナップショットへ保存する。解決結果が 0 件でも解決済みにして、
// 2 ターン目以降は再解決・再書き込み・警告をしない（P2-4）。解決できない名前は警告して
// 無視し、ターンは継続する（R-TS-10 / A-TS-10）。
//
// 固定定義が既にあるセッション（PinnedResolved 追加前に作られたもの）は、現在の MCP 定義で
// 上書きしない（D-TS-11 / R-TS-11）。
func (s *Service) pinAlwaysPublic(ctx context.Context, sess *session.Session, cfg *config.Config) *config.Config {
	if cfg.Tools.Search.PinnedResolved || len(cfg.Tools.Search.Pinned) > 0 {
		return cfg
	}
	pinned, missing := resolvePinnedTools(s.mcpTools(), cfg.Tools.Search.AlwaysPublic)
	for _, name := range missing {
		s.logger.Warn("always_public のツールが見つかりません",
			"session_id", sess.ID(), "tool", name)
	}
	pinnedCfg := *cfg
	pinnedCfg.Tools = cfg.Tools
	pinnedCfg.Tools.Search.Pinned = pinned
	pinnedCfg.Tools.Search.PinnedResolved = true
	if err := sess.SetToolsConfig(ctx, pinnedCfg.Tools); err != nil {
		s.logger.Warn("always_public の固定定義を保存できませんでした",
			"session_id", sess.ID(), "error", err)
	}
	return &pinnedCfg
}

// resolvePinnedTools は MCP ツール一覧から always_public の定義と Origin を写し取る。
//
// 一覧に無い名前は missing に集める。公開しない（R-TS-10）。
func resolvePinnedTools(tools []tool.Tool, names []string) ([]config.PinnedTool, []string) {
	var pinned []config.PinnedTool
	var missing []string
	for _, name := range names {
		resolved := false
		for _, item := range tools {
			definition := item.Definition()
			if definition.Name != name {
				continue
			}
			provider, ok := item.(tool.OriginProvider)
			if !ok {
				break
			}
			origin := provider.Origin()
			if origin.MCP == nil {
				break
			}
			pinned = append(pinned, config.PinnedTool{
				Name:        name,
				Description: definition.Description,
				Parameters:  append(json.RawMessage(nil), definition.Parameters...),
				Origin: config.PinnedOrigin{
					Server:    origin.MCP.Server,
					Transport: origin.MCP.Transport,
					Tool:      origin.MCP.Tool,
				},
			})
			resolved = true
			break
		}
		if !resolved {
			missing = append(missing, name)
		}
	}
	return pinned, missing
}

// newChat はセッションのプロファイル・モデル・セッション ID でプロバイダ client を作る。
func (s *Service) newChat(sess *session.Session, cfg *config.Config) (*provider.Client, error) {
	s.mu.RLock()
	profile, ok := cfg.Providers[sess.Provider()]
	s.mu.RUnlock()
	if !ok {
		return nil, apperrKeyArgs(apperr.KindValidation, "session.error.profile_not_found",
			fmt.Sprintf("プロファイルが見つかりません: %s", sess.Provider()), map[string]any{"provider": sess.Provider()}, nil)
	}
	retry := &provider.RetryPolicy{
		RequestMaxRetries:          cfg.Agent.RequestMaxRetries,
		StreamMaxRetries:           cfg.Agent.StreamMaxRetries,
		IdleTimeout:                time.Duration(cfg.Agent.StreamIdleTimeoutMS) * time.Millisecond,
		StreamRetryablePatterns:    cfg.Agent.StreamRetryablePatterns,
		StreamNonRetryablePatterns: cfg.Agent.StreamNonRetryablePatterns,
	}
	client, err := provider.NewClient(sess.Provider(), profile, provider.Options{
		SessionID:      sess.ID(),
		Logger:         s.logger,
		Retry:          retry,
		ModelProtocols: s.models.ModelProtocols(sess.Provider()),
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

// Subscribe は予約トークンを消費し、実行中のターンへ購読する。
//
// トークンが空の場合は再接続として扱う（R-WEB-8）。対象が既に終了していれば
// ErrTurnFinished を返すので、呼び出し側は終端イベントを 1 つ返す。
func (s *Service) Subscribe(turnID, token string) (*run.Subscription, error) {
	return s.SubscribeAfter(turnID, token, -1)
}

// SubscribeAfter は after より後のイベントを replay して購読する（§4.7）。
// after が負なら従来どおり snapshot からの購読になる。
func (s *Service) SubscribeAfter(turnID, token string, after int64) (*run.Subscription, error) {
	if token != "" {
		reserved, err := s.tokens.Consume(token)
		if err != nil {
			return nil, err
		}
		if reserved != turnID {
			return nil, run.ErrTokenInvalid
		}
	}
	sub, ok := s.runs.SubscribeAfter(turnID, after)
	if !ok && s.subagentRuns != nil {
		// 子ターンは子専用 Manager で走るため、親側に見つからなければ子側を引く。
		// これが無いと子画面は購読できず、409「ターンは実行中です」になる。
		sub, ok = s.subagentRuns.SubscribeAfter(turnID, after)
	}
	if !ok {
		return nil, ErrTurnFinished
	}
	return sub, nil
}

// SubscribeActiveTurns は親マネージャの実行中ターン横断購読を返す薄い委譲。
func (s *Service) SubscribeActiveTurns() *run.ActiveSubscription {
	return s.runs.SubscribeActive()
}

// SubscribeSubagentRuns は親セッションの子 run 横断購読を返す薄い委譲（SSE 化計画書 §5.3）。
//
// subagents 未注入時は即終了購読を返す（既存 subagentsMarkNotified の nil ガード流儀）。
func (s *Service) SubscribeSubagentRuns(sessionID string) *subagent.RunSubscription {
	if s.subagents == nil {
		return subagent.NewClosedRunSubscription()
	}
	return s.subagents.SubscribeRuns(sessionID)
}

// Stop は実行中のターンを停止する。
//
// 停止する前に、そのターンが起動した非同期の子 run も止める（R-SUB-9）。
// 非同期の子は親の context から切り離されて動くため、親だけを止めると子が残る。
func (s *Service) Stop(ctx context.Context, turnID string) error {
	if s.subagents != nil && s.runs.Has(turnID) {
		s.subagents.StopByParentTurn(ctx, turnID)
	}
	if s.runs.Stop(turnID) {
		return nil
	}
	turn, err := s.repos.Turns.Get(ctx, turnID)
	if err != nil {
		return turnError(err)
	}
	if turn.Status != repository.TurnRunning {
		return apperr.New(apperr.KindConflict, msgTurnNotRunning, nil)
	}
	return apperr.New(apperr.KindConflict, msgTurnRunning, nil)
}

// Terminal は終了済みターンの終端イベントを組み立てる。
//
// SSE の再接続で実行が既に終わっていた場合に、done / error を 1 イベントだけ返すために使う。
func (s *Service) Terminal(ctx context.Context, turnID string) (run.Event, error) {
	turn, err := s.repos.Turns.Get(ctx, turnID)
	if err != nil {
		return run.Event{}, turnError(err)
	}
	if turn.Status == repository.TurnRunning {
		return run.Event{}, apperr.New(apperr.KindConflict, msgTurnRunning, nil)
	}
	status := string(turn.Status)
	if status == string(repository.TurnError) || strings.HasPrefix(status, "stopped_") {
		message := "ターンは中断しました。"
		if turn.Error != nil && *turn.Error != "" {
			message = *turn.Error
		}
		return run.Event{Name: run.EventError, Payload: run.Failed{Status: status, Message: message}}, nil
	}
	messages, err := s.repos.Messages.ListBySession(ctx, turn.SessionID)
	if err != nil {
		return run.Event{}, err
	}
	usage := usageFromTurn(turn)
	// 再送 done にもセッション累計ラベルを載せ、再接続画面のフッターを確定値へ揃える。
	// 消費なし・不明のターンは付けず、過去ターンの表示を壊さない。
	if turn.CostKnown || turn.PromptTokens > 0 || turn.CompletionTokens > 0 || turn.CachedTokens > 0 {
		pastCost, pastKnown := s.sessionCostBefore(ctx, turn.SessionID, turn.ID)
		usage.SessionCostLabel = sessionCostLabel(pastCost, pastKnown, turn.CostUSD, turn.CostKnown)
	}
	return run.Event{
		Name: run.EventDone,
		Payload: run.Done{
			Status:  status,
			Summary: excerpt(lastAssistantText(messages)),
			Usage:   usage,
		},
	}, nil
}

// ActiveTurn はセッションで実行中のターン ID を返す。再読込時の自動再接続に使う。
// 子セッションは子専用 Manager で走るため、親側に無ければ子側も引く。
// これが無いと子画面の初期データが active_turn_id を持たず、自動購読が始まらない。
func (s *Service) ActiveTurn(sessionID string) (string, bool) {
	if turnID, ok := s.runs.ActiveSession(sessionID); ok {
		return turnID, true
	}
	if s.subagentRuns != nil {
		return s.subagentRuns.ActiveSession(sessionID)
	}
	return "", false
}

// Finalize は実行中のターンを中断し、ctx の期限まで終端確定を待つ（R-CLI-4）。
// 冒頭で子 run 横断ハブを閉じてから親ターンの確定を待つ（SSE 化計画書 §5.3）。
//
// 親ターンの中断より前に、実行中の子 run をすべて止める（R-SUB-9）。
// 非同期の子は親の context から切り離され、親ターン終了後も動き続けるため、
// 活性な親ターンだけでなく running の子 run 全体を対象にする。
// 親・子それぞれの RunManager の終端確定を待ってから返す。
func (s *Service) Finalize(ctx context.Context) error {
	if s.subagents != nil {
		s.subagents.StopRunning(ctx)
		if err := s.subagents.Finalize(ctx); err != nil {
			return err
		}
	}
	parentErr := s.runs.Finalize(ctx)
	var childErr error
	if s.subagentRuns != nil {
		childErr = s.subagentRuns.Finalize(ctx)
	}
	if parentErr != nil {
		return parentErr
	}
	return childErr
}

// OpenSession はセッションを開く。
func (s *Service) OpenSession(ctx context.Context, id string) (*session.Session, error) {
	// ディレクトリ移動と競合しても一時セッションを内部エラーにしないため、
	// transcript を開く前に DB の属性で拒否する。
	record, err := s.repos.Sessions.Get(ctx, id)
	if err == nil && record.Ephemeral {
		return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	var sess *session.Session
	if _, busy := s.runs.ActiveSession(id); busy {
		// 実行中ターンの Session と別インスタンスの Sync が競合しないよう、
		// 画面表示などの読み取りでは同期を走らせない。
		sess, err = s.sessions.OpenWithoutSync(ctx, id)
	} else {
		sess, err = s.sessions.Open(ctx, id)
	}
	if err != nil {
		return nil, sessionError(err)
	}
	if sess.Ephemeral() {
		return nil, apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	return sess, nil
}

// CreateSessionInput はセッション作成の入力。
type CreateSessionInput struct {
	CWD      string
	Provider string
	Model    string
}

// CreateSession はセッションを作る。プロファイルとモデルは省略時に既定へ解決する。
func (s *Service) CreateSession(ctx context.Context, in CreateSessionInput) (*session.Session, error) {
	providerName := strings.TrimSpace(in.Provider)
	s.mu.RLock()
	if providerName == "" {
		providerName = s.cfg.DefaultProvider
	}
	profile, ok := s.cfg.Providers[providerName]
	s.mu.RUnlock()
	if !ok {
		return nil, apperrKeyArgs(apperr.KindValidation, "session.error.profile_not_found",
			fmt.Sprintf("プロファイルが見つかりません: %s", providerName), map[string]any{"provider": providerName}, nil)
	}
	model := strings.TrimSpace(in.Model)
	if model == "" {
		model = s.defaultModel(providerName, profile)
	}
	if model == "" {
		return nil, apperrKey(apperr.KindValidation, "session.error.model_not_configured", msgModelNotConfigured, nil)
	}
	sess, err := s.sessions.Create(ctx, session.CreateInput{
		CWD:      in.CWD,
		Provider: providerName,
		Model:    model,
	})
	if err != nil {
		return nil, apperr.New(apperr.KindValidation, fmt.Sprintf("セッションを作成できませんでした: %v", err), err)
	}
	return sess, nil
}

// defaultModel は models.json の既定 → プロファイルの default_model の順で解決する。
func (s *Service) defaultModel(providerName string, profile config.ProviderConfig) string {
	if model, ok := s.models.DefaultModel(providerName); ok {
		return model
	}
	return strings.TrimSpace(profile.DefaultModel)
}

// RenameSession はタイトルを変更する。
//
// 上限（TitleMaxRunes）を超えた分は自動で切り詰める。手動リネームでエラーにすると
// フォーム送信が汎用エラーページへ遷移してチャット画面から離れてしまうためである。
//
// 確認時点で実行中なら 409 で拒否する。実行中のターンが保持する Session オブジェクトの
// タイトルは DB 更新で追従せず、次ターンの meta イベント（開始時点のタイトル）で
// 画面のタイトルが古い値へ戻ってしまうためである。
// 確認後 DB 書き込みまでの間にターンが開始されるわずかな窓は残る（既存の
// UpdateSessionSettings と同型の TOCTOU）。
func (s *Service) RenameSession(ctx context.Context, id, title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", apperrKey(apperr.KindValidation, "session.error.title_required", msgTitleRequired, nil)
	}
	if runes := []rune(title); len(runes) > session.TitleMaxRunes {
		title = string(runes[:session.TitleMaxRunes])
	}
	if err := s.requireWritable(ctx, id); err != nil {
		return "", err
	}
	if _, busy := s.runs.ActiveSession(id); busy {
		return "", run.ErrSessionBusy
	}
	if _, err := s.sessions.Rename(ctx, id, title); err != nil {
		return "", sessionError(err)
	}
	return id, nil
}

// TrashSession はセッションを trash/ へ移す（R-SES-8）。画面と API の削除はこれを使う。
//
// 実行中（自分のターンまたは子セッション）なら ErrSessionBusy で拒否する。
// 停止は利用者が先に行う。実行中のまま移すと、確定処理が旧パスへ書けず running が残る。
// 子セッション単体の削除は提供しない（R-SUB-17）。
func (s *Service) TrashSession(ctx context.Context, id string) (string, error) {
	return s.trashSession(ctx, id, false)
}

// TrashSessionsByCWD は指定した作業ディレクトリの通常セッションをすべて trash へ移す。
//
// 実行中（子セッションを含む）のものが 1 件でもあれば、部分削除を避けるため
// 1 件も削除せず 409 を返す。
func (s *Service) TrashSessionsByCWD(ctx context.Context, cwd string) error {
	roots, err := s.sessions.ListRootsByCWD(ctx, cwd)
	if err != nil {
		return err
	}
	if len(roots) == 0 {
		return nil
	}
	ids := make([]string, 0, len(roots))
	for _, root := range roots {
		if _, busy := s.runs.ActiveSession(root.ID); busy {
			return run.ErrSessionBusy
		}
		runningChild, err := s.hasRunningChild(ctx, root.ID)
		if err != nil {
			return err
		}
		if runningChild {
			return apperr.New(apperr.KindConflict, msgSubagentRunning, nil)
		}
		ids = append(ids, root.ID)
	}
	if err := s.sessions.TrashRoots(ctx, ids); err != nil {
		return sessionError(err)
	}
	return nil
}

// trashRequestedSession は削除予約されたセッションを、ターン確定後に内部経路から移す。
//
// 予約中の追記キューは削除と一緒に破棄する（R-SES-8a）。実行中なら拒否し、
// 予約を残して次の終了通知で再試行させる。
func (s *Service) trashRequestedSession(ctx context.Context, id string) (string, error) {
	return s.trashSession(ctx, id, true)
}

// trashSession は削除の共通処理。requested は削除予約経路かどうか。
func (s *Service) trashSession(ctx context.Context, id string, requested bool) (string, error) {
	if err := s.requireWritable(ctx, id); err != nil {
		return "", err
	}
	// 放棄された子（§4.3.5 の did-not-stop）が残っている場合は削除を拒否する。
	// 子は run.Manager に居ないため、DB の turns.status で判定する。
	// これは親自身のターン状態に依存しないため、キューを空にする前に行う。
	childRunning, err := s.hasRunningChild(ctx, id)
	if err != nil {
		return "", err
	}
	if childRunning {
		return "", apperr.New(apperr.KindConflict, msgSubagentRunning, nil)
	}
	// 実行中は削除しない。実行中のまま移すと running が DB に残る。
	// 予約経路はターン確定後の終了通知から呼ばれるので、通常はここを通らない。
	if _, busy := s.runs.ActiveSession(id); busy {
		return "", run.ErrSessionBusy
	}
	if requested {
		// 削除予約中は追記キューを次ターンとして開始せず、削除と一緒に破棄する。
		s.followups.clear(id)
	}
	if _, err := s.sessions.Trash(ctx, id); err != nil {
		return "", sessionError(err)
	}
	return id, nil
}

// Messages はセッションの会話を DB から読む（R-SES-10）。
// 呼び出し側で OpenSession / APISnapshotFor / requireVisibleSession により
// 一時セッションを拒否済みであること。内部アクションの結果取得では repository を直接使う。
func (s *Service) Messages(ctx context.Context, sessionID string) ([]repository.Message, error) {
	return s.repos.Messages.ListBySession(ctx, sessionID)
}

// Turns はセッションのターンを DB から読む。
// Messages と同じく、公開経路の呼び出し側で一時セッションの可視性を確認済みであること。
func (s *Service) Turns(ctx context.Context, sessionID string) ([]repository.Turn, error) {
	return s.repos.Turns.ListBySession(ctx, sessionID)
}

// sessionError はセッション操作のエラーを利用者向けの種別へ変換する。
func sessionError(err error) error {
	switch {
	case errors.Is(err, session.ErrNotFound):
		return apperr.New(apperr.KindNotFound, msgSessionNotFound, err)
	case errors.Is(err, session.ErrTrashed):
		return apperr.New(apperr.KindNotFound, msgSessionTrashed, err)
	default:
		return err
	}
}

// turnError はターン取得のエラーを利用者向けの種別へ変換する。
func turnError(err error) error {
	if errors.Is(err, repository.ErrNotFound) {
		return apperr.New(apperr.KindNotFound, msgTurnNotFound, err)
	}
	return err
}

// usageFromTurn は DB のターンに保存した合算利用量を SSE の usage ペイロードへ変換する。
func usageFromTurn(turn *repository.Turn) run.Usage {
	return run.Usage{
		PromptTokens:     turn.PromptTokens,
		CompletionTokens: turn.CompletionTokens,
		CachedTokens:     turn.CachedTokens,
		CacheWriteTokens: turn.CacheWriteTokens,
		Cost:             turn.CostUSD,
		CostKnown:        turn.CostKnown,
		ContextTokens:    turn.ContextTokens,
		ContextWindow:    turn.ContextWindow,
	}
}

// lastAssistantText は最後のアシスタント本文を返す。
func lastAssistantText(messages []repository.Message) string {
	for _, message := range slices.Backward(messages) {
		if message.Role == transcript.RoleAssistant && message.Content != "" {
			return message.Content
		}
	}
	return ""
}

// excerpt は 1 行要約用に本文を詰める。添付参照（attachment://<id>）は表示しない。
func excerpt(text string) string {
	fields := strings.Fields(text)
	kept := fields[:0]
	for _, field := range fields {
		if strings.HasPrefix(field, transcript.AttachmentScheme) {
			continue
		}
		kept = append(kept, field)
	}
	text = strings.Join(kept, " ")
	runes := []rune(text)
	if len(runes) > summaryMaxRunes {
		return string(runes[:summaryMaxRunes]) + "…"
	}
	return text
}

// formatInt は整数を 3 桁区切りにする。
func formatInt(value int) string {
	digits := fmt.Sprintf("%d", value)
	var out strings.Builder
	for index, digit := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			out.WriteString(",")
		}
		out.WriteRune(digit)
	}
	return out.String()
}

// listLimit は一覧に出すセッション数の上限。
const listLimit = 100

// SessionRow は一覧と画面で使うセッションの表示情報。
type SessionRow struct {
	ID        string
	Title     string
	CWD       string
	Provider  string
	Model     string
	CreatedAt time.Time
	UpdatedAt time.Time
	// Kind は root / subagent。
	Kind string
	// ParentID は子セッションの親 ID。通常のセッションは空。
	ParentID string
	// Preset は子セッションが使ったプリセット名。無ければ空。
	Preset string
	// Label は子セッションの subagent_runs.label。無ければ空。
	Label string
	// Running は実行中のターンがあるかを表す。
	Running bool
	// RunningSince は実行中のターンの開始時刻。実行中でなければゼロ値。
	RunningSince time.Time
	// Excerpt は最終メッセージの 1 行要約。子セッションは持たない。
	Excerpt string
	// Children は子セッション。親の行だけが持つ（R-SUB-20）。
	Children []SessionRow
}

// Subagent は子セッション（閲覧専用）かを返す（R-SUB-21）。
func (r SessionRow) Subagent() bool { return r.Kind == repository.KindSubagent }

// DisplayTitle は一覧に出す名前を返す（R-SUB-20）。
//
// 子セッションはラベル、無ければプリセット名、それも無ければタイトルを使う。
func (r SessionRow) DisplayTitle() string {
	if r.Subagent() {
		if r.Label != "" {
			return r.Label
		}
		if r.Preset != "" {
			return r.Preset
		}
	}
	return r.Title
}

// DefaultCWD は新規セッションの作業ディレクトリの初期値を返す。
//
// 直近に作成された親セッションの CWD を使い、無ければユーザーのホームディレクトリへ戻す。
// セッション一覧は更新順のため、作成日時の新しい順に探す。
func DefaultCWD(rows []SessionRow) string {
	latest := time.Time{}
	cwd := ""
	for _, row := range rows {
		if row.Subagent() || row.CWD == "" {
			continue
		}
		if row.CreatedAt.After(latest) {
			latest = row.CreatedAt
			cwd = row.CWD
		}
	}
	if cwd != "" {
		return cwd
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// ListSessions は親子に分けた一覧を返す（R-SUB-20）。
//
// 親は updated_at の新しい順に最大 listLimit 件、子は created_at の古い順。
// 上限は kind=root で絞った後に適用する（子を混ぜたまま切ると親が押し出される）。
// 子は親 ID の集合で 1 クエリだけ引いてグループ化し、ラベルも 1 クエリで引く。
// 本文の抜粋は親だけに使う（子ごとにメッセージを引かない）。
func (s *Service) ListSessions(ctx context.Context) ([]SessionRow, error) {
	summaries, err := s.sessions.List(ctx)
	if err != nil {
		return nil, err
	}
	parents := make([]session.Summary, 0, len(summaries))
	for _, summary := range summaries {
		if summary.Kind != repository.KindRoot {
			continue
		}
		if len(parents) >= listLimit {
			break
		}
		parents = append(parents, summary)
	}
	parentIDs := make([]string, 0, len(parents))
	for _, parent := range parents {
		parentIDs = append(parentIDs, parent.ID)
	}
	children, err := s.sessions.Children(ctx, parentIDs...)
	if err != nil {
		return nil, err
	}
	childIDs := make([]string, 0, len(children))
	for _, child := range children {
		childIDs = append(childIDs, child.ID)
	}
	labels, err := s.repos.SubagentRuns.LabelsByChildSessions(ctx, childIDs)
	if err != nil {
		return nil, err
	}
	running, err := s.runningSessions(ctx)
	if err != nil {
		return nil, err
	}
	// 親行の実行中判定は Manager 基準（DB 基準の子行とは分ける）。親ループの外で1回だけ取る。
	activeBySession := make(map[string]run.ActiveTurn)
	for _, turn := range s.runs.ActiveTurns() {
		activeBySession[turn.SessionID] = turn
	}
	childrenByParent := make(map[string][]SessionRow, len(parents))
	for _, child := range children {
		row := s.sessionRowOf(child)
		row.Label = labels[child.ID]
		if turn, ok := running[child.ID]; ok {
			row.Running = true
			row.RunningSince = turn.StartedAt
		}
		childrenByParent[child.ParentID] = append(childrenByParent[child.ParentID], row)
	}
	rows := make([]SessionRow, 0, len(parents))
	for _, parent := range parents {
		row := s.sessionRowOf(parent)
		messages, err := s.repos.Messages.ListBySession(ctx, parent.ID)
		if err != nil {
			return nil, err
		}
		row.Excerpt = excerpt(lastMessageText(messages))
		if turn, ok := activeBySession[parent.ID]; ok {
			row.Running = true
			row.RunningSince = turn.StartedAt
		}
		row.Children = childrenByParent[parent.ID]
		rows = append(rows, row)
	}
	return rows, nil
}

// sessionRowOf は一覧の 1 行を DB の要約から作る。
func (s *Service) sessionRowOf(summary session.Summary) SessionRow {
	row := SessionRow{
		ID:        summary.ID,
		Title:     summary.Title,
		CWD:       summary.CWD,
		Provider:  summary.Provider,
		Model:     summary.Model,
		CreatedAt: summary.CreatedAt,
		UpdatedAt: summary.UpdatedAt,
		Kind:      summary.Kind,
		ParentID:  summary.ParentID,
		Preset:    summary.Preset,
	}
	if row.Title == "" {
		row.Title = s.untitledTitle()
	}
	return row
}

// SessionRowOf は 1 セッションの表示情報を作る。
func (s *Service) SessionRowOf(ctx context.Context, sess *session.Session, turns []repository.Turn) SessionRow {
	row := SessionRow{
		ID:       sess.ID(),
		Title:    sess.Title(),
		CWD:      sess.CWD(),
		Provider: sess.Provider(),
		Model:    sess.Model(),
		Kind:     sess.Kind(),
		ParentID: sess.ParentID(),
		Preset:   sess.Preset(),
	}
	if row.Title == "" {
		row.Title = s.untitledTitle()
	}
	if row.Subagent() {
		// ヘッダの subagent バッジにラベルを併記する（R-SUB-21）。一覧と同じ 1 クエリの
		// 関数を子 1 件ぶんだけ引く。ラベルは表示の補助なので、読めなくてもページは描く。
		labels, err := s.repos.SubagentRuns.LabelsByChildSessions(ctx, []string{sess.ID()})
		if err != nil {
			s.logger.Warn("子セッションのラベルを読めませんでした",
				"session_id", sess.ID(), "error", err)
		}
		row.Label = labels[sess.ID()]
	}
	if len(turns) > 0 {
		row.UpdatedAt = turns[len(turns)-1].StartedAt
	}
	for _, turn := range turns {
		if turn.Status == repository.TurnRunning {
			row.Running = true
			row.RunningSince = turn.StartedAt
			break
		}
	}
	return row
}

// requireVisibleSession は通常画面・補助 API で開けるセッションかを確認する。
// 一時セッションは ID を知っていても存在しないものとして扱う。
func (s *Service) requireVisibleSession(ctx context.Context, sessionID string) error {
	record, err := s.repos.Sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return apperr.New(apperr.KindNotFound, msgSessionNotFound, err)
		}
		return err
	}
	if record.DeletedAt != nil {
		return apperr.New(apperr.KindNotFound, msgSessionTrashed, nil)
	}
	if record.Ephemeral {
		return apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	return nil
}

// requireWritable はセッションが書き込みを受け付けるかを確認する（R-SUB-21a）。
//
// 子セッションは閲覧専用。エンドポイントごとに列挙せず、書き込み系の入口で共通に
// 呼ぶことで、将来の追加時に判定を忘れないようにする。
func (s *Service) requireWritable(ctx context.Context, sessionID string) error {
	record, err := s.repos.Sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return apperr.New(apperr.KindNotFound, msgSessionNotFound, err)
		}
		return err
	}
	if record.DeletedAt != nil {
		return apperr.New(apperr.KindNotFound, msgSessionTrashed, nil)
	}
	if record.Ephemeral {
		return apperr.New(apperr.KindNotFound, msgSessionNotFound, nil)
	}
	if record.Kind == repository.KindSubagent {
		return apperr.New(apperr.KindConflict, msgSubagentReadOnly, nil)
	}
	return nil
}

// runningSessions は実行中のターンをセッション ID で引ける形にまとめて返す（R-SUB-20）。
//
// 子は run.Manager に居ないため、一覧と削除の判定は DB の turns.status から取る。
func (s *Service) runningSessions(ctx context.Context) (map[string]repository.Turn, error) {
	turns, err := s.repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		return nil, err
	}
	running := make(map[string]repository.Turn, len(turns))
	for _, turn := range turns {
		running[turn.SessionID] = turn
	}
	return running, nil
}

// hasRunningChild は子セッションに実行中のターンが残っているかを返す（§4.3.5）。
func (s *Service) hasRunningChild(ctx context.Context, parentID string) (bool, error) {
	children, err := s.sessions.Children(ctx, parentID)
	if err != nil {
		return false, err
	}
	if len(children) == 0 {
		return false, nil
	}
	running, err := s.runningSessions(ctx)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		if _, ok := running[child.ID]; ok {
			return true, nil
		}
	}
	return false, nil
}

// lastMessageText は最後の空でないメッセージ本文を返す。
func lastMessageText(messages []repository.Message) string {
	for _, message := range slices.Backward(messages) {
		if message.Content != "" {
			return message.Content
		}
	}
	return ""
}
