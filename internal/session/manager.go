// Package session はセッションの作成・一覧・再開・削除と、transcript と SQLite の同期を担う。
//
// transcript.json がモデル入力の正、SQLite は UI 用の投影である（docs/機能仕様書.md §4.2）。
// 同期の手順は §4.2.4 / 実装計画書 M1「同期アルゴリズム」に従う。
package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/logx"
	"freeman/internal/prompt"
	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// セッション操作のエラー。
var (
	// ErrNotFound は ID に一致するセッションが無いことを表す。
	ErrNotFound = errors.New("セッションが見つかりません")
	// ErrTrashed は削除済みセッションを操作しようとしたことを表す。
	ErrTrashed = errors.New("セッションは削除済みです")
)

// 保存先のディレクトリ・ファイル名（§4.2）。
const (
	// sessionsDirName はホーム直下のセッションディレクトリ名。
	sessionsDirName = "sessions"
	// trashDirName は削除済みセッションの移動先。
	trashDirName = "trash"
	// transcriptFileName はモデル入力の正。
	transcriptFileName = "transcript.json"
	// lastGoodFileName は直近に同期できた正常版。
	lastGoodFileName = "transcript.last-good.json"
	// dirPerm はセッションディレクトリの権限。
	dirPerm fs.FileMode = 0o700
)

// Manager はセッションの生成・解決・一覧・削除を担う。
type Manager struct {
	cfg    *config.Config
	repos  *repository.Repos
	logger *slog.Logger
	root   string
	trash  string
	// restoreMu は復元と押し出し候補の選定・実行、ルートセッション作成、
	// 保持対象セッションのターン開始を直列化する（計画書 §5.2 手順2、決定事項13）。
	// 対象cwdの件数確認から押し出しとRestoreTreeまでがこのロック内で完結するため、
	// 選定後に作成やターン開始が割り込んで上限を超えたまま確定しない。
	// 子セッション作成は件数に数えず、Resume（Open）は行を増やさないため対象外。
	// 一時セッションも件数に含めないため対象外（Create・StartTurn のコメント参照）。
	restoreMu sync.Mutex
	// retentionLimitResolver は Service 経由の保持上限のライブ getter。
	// 未設定時は cfg.SessionRetention を直接読む（テスト等の単体利用向け）。
	retentionLimitResolver atomic.Pointer[func() int]
	// runningChecker はセッションが実行中かを確認するコールバック。
	// 未設定時は DB の turns.status = running だけで判定する。
	runningChecker atomic.Pointer[func(ctx context.Context, sessionID string) (bool, error)]
	onCreated      func(CreatedInfo)
	onChanged      func(ChangedInfo)
}

// CreatedInfo はセッション作成成功の通知情報。
type CreatedInfo struct {
	SessionID string
	Kind      string
	ParentID  string
	Ephemeral bool
}

// ChangedInfo はセッション一覧の変化（改名・削除・復元）の通知情報。
// 作成は従来の CreatedInfo で通知する。
type ChangedInfo struct {
	SessionID string
	Kind      string
	ParentID  string
	Change    string
	Ephemeral bool
}

// セッション一覧の変化種別。
const (
	ChangedRenamed  = "renamed"
	ChangedDeleted  = "deleted"
	ChangedRestored = "restored"
)

// NewManager は保存先を解決した Manager を返す。
func NewManager(cfg *config.Config, repos *repository.Repos, logger *slog.Logger) (*Manager, error) {
	if cfg == nil {
		return nil, errors.New("設定が nil です")
	}
	if repos == nil || repos.Sessions == nil {
		return nil, errors.New("リポジトリが nil です")
	}
	if cfg.Home == "" {
		return nil, errors.New("FREEMAN_HOME が解決されていません")
	}
	root := filepath.Join(cfg.Home, sessionsDirName)
	if err := os.MkdirAll(root, dirPerm); err != nil {
		return nil, fmt.Errorf("セッションディレクトリの作成に失敗しました: %s: %w", root, err)
	}
	return &Manager{
		cfg:    cfg,
		repos:  repos,
		logger: logx.Or(logger),
		root:   root,
		trash:  filepath.Join(cfg.Home, trashDirName),
	}, nil
}

// SessionsRoot は sessions/ の絶対パスを返す。
func (m *Manager) SessionsRoot() string { return m.root }

// SessionDir はセッション ID のディレクトリを返す。
func (m *Manager) SessionDir(id string) string { return filepath.Join(m.root, id) }

// CreateInput はセッション作成の入力。
type CreateInput struct {
	// CWD はツール実行の作業ディレクトリ。空ならエラー。
	CWD string
	// Provider はプロファイル名。空なら default_provider。
	Provider string
	// Model はモデル名。空ならプロファイルの default_model（空でもよい）。
	Model string
	// Kind は root / subagent。空なら root。それ以外の値はエラー（R-SUB-13）。
	Kind string
	// ParentID は親セッション ID。子セッションのときだけ指定する。
	ParentID string
	// ParentTurnID は subagent ツールを呼んだ親ターン ID。
	ParentTurnID string
	// Preset は使ったプリセット名。指定が無ければ空。
	Preset string
	// Title は作成時に確定するタイトル。空なら未設定（従来どおり ensureTitle に任せる）。
	Title string
	// Ephemeral はアクション実行後にゴミ箱へ移す一時セッションかを表す。
	Ephemeral bool
	// Snapshot はセッションの設定写し。非 nil なら m.cfg.Snapshot() の代わりに保存する。
	Snapshot *config.Snapshot
	// InitialMessages は作成時の transcript の初期内容。nil なら空。
	// fork の引き継ぎに使う。検証を通らない内容はエラーにする。
	InitialMessages []transcript.Message
	// ForkedFromID は引き継ぎ元のセッション ID。来歴を先頭実ユーザーの
	// <context> の parent_session 行へ載せる。parent_id には入れない
	// （子セッションとして扱われ、子の削除連鎖に巻き込まれるため）。
	ForkedFromID string
}

// Create はセッションディレクトリ・設定スナップショット・空の transcript を作り、
// DB にセッション行を挿入する。
// InitialMessages があれば検証した上で初期内容として書き、投影も作る（fork）。
// 成功時は onCreated フック（設定されていれば）を呼ぶ。
func (m *Manager) SetOnCreated(fn func(CreatedInfo)) { m.onCreated = fn }

// SetOnChanged はリネーム・削除の成功を通知するフックを設定する。
func (m *Manager) SetOnChanged(fn func(ChangedInfo)) { m.onChanged = fn }

// SetRetentionLimitResolver は Service 経由の保持上限のライブ getter を差し替える（M2、
// SetSubagentMaxDurationResolver と同型）。設定の正は Service（s.mu 下）にあるため、
// Manager は直接 cfg を無ロックで読まず、この getter 経由で読む。
func (m *Manager) SetRetentionLimitResolver(fn func() int) {
	if fn == nil {
		m.retentionLimitResolver.Store(nil)
		return
	}
	m.retentionLimitResolver.Store(&fn)
}

// retentionLimit は保持上限（cwd ごとの最大セッション数）を返す。
// getter 未設定時は cfg.SessionRetention.MaxSessionsPerCWD を読む（単体利用向け）。
func (m *Manager) retentionLimit() int {
	if ptr := m.retentionLimitResolver.Load(); ptr != nil {
		return (*ptr)()
	}
	return m.cfg.SessionRetention.MaxSessionsPerCWD
}

// SetRunningChecker はセッションの実行中判定を差し替える。
// Service 層が run.Manager の実行中も含めた判定を渡すために使う（M1）。
// 未設定時は DB の turns.status だけで判定する。
func (m *Manager) SetRunningChecker(fn func(ctx context.Context, sessionID string) (bool, error)) {
	if fn == nil {
		m.runningChecker.Store(nil)
		return
	}
	m.runningChecker.Store(&fn)
}

// IsRunning は対象セッション（とその子）で実行中ターンがあるかを返す。
func (m *Manager) IsRunning(ctx context.Context, sessionID string) (bool, error) {
	return m.isRunning(ctx, sessionID)
}

// isRunning は対象セッション（とその子）で実行中ターンがあるかを返す。
func (m *Manager) isRunning(ctx context.Context, sessionID string) (bool, error) {
	if ptr := m.runningChecker.Load(); ptr != nil {
		if running, err := (*ptr)(ctx, sessionID); err == nil {
			return running, nil
		} else {
			return false, err
		}
	}
	return m.isRunningInDB(ctx, sessionID)
}

// isRunningInDB は DB の running ターンだけで実行中を判定する（フォールバック）。
func (m *Manager) isRunningInDB(ctx context.Context, sessionID string) (bool, error) {
	turns, err := m.repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		return false, err
	}
	for _, turn := range turns {
		if turn.SessionID == sessionID {
			return true, nil
		}
	}
	children, err := m.repos.Sessions.Children(ctx, sessionID)
	if err != nil {
		return false, err
	}
	for _, child := range children {
		for _, turn := range turns {
			if turn.SessionID == child.ID {
				return true, nil
			}
		}
	}
	return false, nil
}

func (m *Manager) Create(ctx context.Context, in CreateInput) (*Session, error) {
	resolved, err := m.resolveCreateInput(in)
	if err != nil {
		return nil, err
	}
	// 保持件数に数えるルート通常セッション（フォーク作成含む）は restoreMu を取る。
	// 復元の件数確認・選定・押し出しと直列化することで、選定後に作成が割り込んで
	// 上限を超えたまま確定しない（M1、計画書 §5.2 手順2）。
	// 子セッションは件数に数えず頻度も高いため対象外とし、一時セッションも
	// 件数に含めないため対象外とする。Resume（Open）は行を増やさないため対象外。
	if resolved.kind == repository.KindRoot && !in.Ephemeral {
		m.restoreMu.Lock()
		defer m.restoreMu.Unlock()
	}
	sess, err := m.createWithResolved(ctx, in, resolved)
	if err != nil {
		return nil, err
	}
	// 第2期: 通常セッション作成直後の自動ゴミ箱行き（ベストエフォート）。
	// Manager.Create は画面作成・session_new ツール・フォークの共通経路であり、
	// ここなら全経路に効き、restoreMu 保持中で復元・別作成と直列化できる。
	// 新セッション自体は除外する（他が全て実行中なら新規だけが選ばれるため）。
	// 失敗しても作成自体は成功させ、Warn に残して次回掃除で再試行する。
	// 一時セッション・子セッションでは走らせない。
	if resolved.kind == repository.KindRoot && !in.Ephemeral {
		if _, serr := m.sweepRetentionForCWDLocked(ctx, resolved.cwd, sess.ID()); serr != nil {
			m.logger.Warn("セッション作成直後の保持掃除に失敗しました", "cwd", resolved.cwd, "session_id", sess.ID(), "error", serr)
		}
	}
	return sess, nil
}

func (m *Manager) createWithResolved(ctx context.Context, in CreateInput, resolved resolvedCreateInput) (*Session, error) {
	initial := cloneMessages(in.InitialMessages)
	if len(initial) > 0 {
		if err := transcript.Validate(initial); err != nil {
			return nil, fmt.Errorf("引き継ぎ履歴が不正です: %w", err)
		}
		if ids := unansweredIDs(initial); len(ids) > 0 {
			return nil, fmt.Errorf("引き継ぎ履歴に未回答のツール呼び出しがあります: %v", ids)
		}
	}

	id, err := newSessionID(time.Now())
	if err != nil {
		return nil, err
	}
	snapshotForCreate := in.Snapshot.Clone()
	if snapshotForCreate == nil {
		current := m.cfg.Snapshot()
		snapshotForCreate = &current
	}
	snapshotJSON, err := config.MarshalSnapshot(snapshotForCreate)
	if err != nil {
		return nil, err
	}
	dir := m.SessionDir(id)
	// fork では先頭の実ユーザー発言へ新しい <context> を付け直す。
	// 古いブロック（旧セッションID・transcript パス）を残さないため。
	// 範囲引き継ぎで先頭が途中ターンの発言でも、新セッションでは
	// これが初回実発言になるため、ブロックが無ければ前置する。
	if len(initial) > 0 {
		ensureForkContext(initial, prompt.ContextOptions{
			CWD:            resolved.cwd,
			SessionID:      id,
			Provider:       resolved.provider,
			Model:          resolved.model,
			TranscriptPath: filepath.Join(dir, transcriptFileName),
			ParentSession:  strings.TrimSpace(in.ForkedFromID),
		})
		if err := transcript.Validate(initial); err != nil {
			return nil, fmt.Errorf("引き継ぎ履歴の文脈付け直しに失敗しました: %w", err)
		}
	}
	file, hash, err := m.initSessionDir(dir, resolved, initial)
	if err != nil {
		return nil, err
	}
	// DB 登録に失敗した場合は作ったディレクトリを片付ける。
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(dir)
		}
	}()

	now := time.Now()
	record := repository.Session{
		ID:               id,
		CWD:              resolved.cwd,
		Provider:         resolved.provider,
		Model:            resolved.model,
		Kind:             resolved.kind,
		Ephemeral:        in.Ephemeral,
		TranscriptSHA256: &hash,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if title := strings.TrimSpace(in.Title); title != "" {
		record.Title = &title
	}
	if parentID := strings.TrimSpace(in.ParentID); parentID != "" {
		record.ParentID = &parentID
	}
	if parentTurnID := strings.TrimSpace(in.ParentTurnID); parentTurnID != "" {
		record.ParentTurnID = &parentTurnID
	}
	if preset := strings.TrimSpace(in.Preset); preset != "" {
		record.Preset = &preset
	}
	// セッション行と初期投影は同一トランザクションで作る。
	// 投影を遅らせると再オープン時の高速パス（ハッシュ一致）で
	// 投影が空のまま固定されてしまうため。
	if err := db.WithTx(ctx, m.repos.DB, func(tx *sql.Tx) error {
		txRepos := m.repos.WithTx(tx)
		if err := txRepos.Sessions.Create(ctx, record); err != nil {
			return err
		}
		if err := txRepos.Sessions.SetConfigSnapshot(ctx, id, snapshotJSON); err != nil {
			return err
		}
		if len(initial) > 0 {
			return rebuildProjection(ctx, txRepos, id, initial, now)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	cleanup = false

	if len(initial) > 0 {
		// タイトルは初回実発言から寄せる。
		if idx := firstRealUserIndex(initial); idx >= 0 {
			if strings.TrimSpace(in.Title) == "" {
				if title := titleFromUserText(initial[idx].Content.Text()); title != "" {
					// DB への保存に成功したときだけメモリへ反映する（ensureTitle と同じ規則）。
					if applied, err := m.repos.Sessions.SetTitleIfEmpty(ctx, id, title, now); err == nil && applied {
						record.Title = &title
					} else if err != nil {
						m.logger.Warn("引き継ぎセッションのタイトル保存に失敗しました", "session_id", id, "error", err)
					}
				}
			}
		}
		items := initial
		if items == nil {
			items = []transcript.Message{}
		}
		sess := &Session{
			id:                 id,
			dir:                dir,
			cwd:                resolved.cwd,
			title:              record.Title,
			kind:               resolved.kind,
			ephemeral:          record.Ephemeral,
			parentID:           deref(record.ParentID),
			parentTurnID:       deref(record.ParentTurnID),
			preset:             deref(record.Preset),
			provider:           resolved.provider,
			model:              resolved.model,
			file:               file,
			repos:              m.repos,
			manager:            m,
			logger:             m.logger,
			maxAttachmentBytes: int64(m.cfg.Limits.AttachmentMaxBytes),
			snapshot:           snapshotForCreate.Clone(),
			hash:               hash,
			items:              items,
			onTitleChanged:     m.notifyChangedFromSession,
		}
		m.notifyCreated(sess)
		return sess, nil
	}

	sess := &Session{
		id:                 id,
		dir:                dir,
		cwd:                resolved.cwd,
		title:              record.Title,
		kind:               resolved.kind,
		ephemeral:          record.Ephemeral,
		parentID:           deref(record.ParentID),
		parentTurnID:       deref(record.ParentTurnID),
		preset:             deref(record.Preset),
		provider:           resolved.provider,
		model:              resolved.model,
		file:               file,
		repos:              m.repos,
		manager:            m,
		logger:             m.logger,
		maxAttachmentBytes: int64(m.cfg.Limits.AttachmentMaxBytes),
		snapshot:           snapshotForCreate.Clone(),
		hash:               hash,
		items:              []transcript.Message{},
		onTitleChanged:     m.notifyChangedFromSession,
	}
	m.notifyCreated(sess)
	return sess, nil
}

// notifyCreated は作成成功を onCreated フックへ通知する。
func (m *Manager) notifyCreated(sess *Session) {
	if m.onCreated != nil {
		m.onCreated(CreatedInfo{SessionID: sess.id, Kind: sess.kind, ParentID: sess.parentID, Ephemeral: sess.ephemeral})
	}
}

// notifyChangedFromSession は Session から直接、onChanged フックへ通知する。
// 自動タイトル（ensureTitle）のとき DB を読み直さずに通知できる。
func (m *Manager) notifyChangedFromSession(info ChangedInfo) {
	if m.onChanged != nil {
		m.onChanged(info)
	}
}

// notifyChanged は改名・削除の成功を onChanged フックへ通知する。
// 対象行を DB から読み、kind / parent_id を付ける。読みに失敗しても通知は出す
// （呼び出し元の ctx がキャンセル済みの場合も、属性が空のまま通知する）。
func (m *Manager) notifyChanged(ctx context.Context, id, change string) {
	if m.onChanged == nil {
		return
	}
	info := ChangedInfo{SessionID: id, Change: change}
	if record, err := m.repos.Sessions.Get(ctx, id); err == nil {
		info.Kind = record.Kind
		info.Ephemeral = record.Ephemeral
		if record.ParentID != nil {
			info.ParentID = *record.ParentID
		}
	}
	m.onChanged(info)
}

// resolvedCreateInput は既定値の補完と検証を終えた CreateInput。
type resolvedCreateInput struct {
	cwd      string
	provider string
	model    string
	kind     string
}

// resolveCreateInput は CWD を解決し、プロファイル名とモデル名の既定値を補完する。
//
// Snapshot が非 nil なら provider の存在と既定値もスナップショットで判定する。
// スナップショットにあって現在設定から消えた provider の子セッションを作れるようにするため。
func (m *Manager) resolveCreateInput(in CreateInput) (resolvedCreateInput, error) {
	cwd, err := resolveCWD(in.CWD)
	if err != nil {
		return resolvedCreateInput{}, err
	}
	defaultProvider := m.cfg.DefaultProvider
	providers := m.cfg.Providers
	if in.Snapshot != nil {
		if in.Snapshot.DefaultProvider != "" {
			defaultProvider = in.Snapshot.DefaultProvider
		}
		providers = in.Snapshot.Providers
	}
	provider := strings.TrimSpace(in.Provider)
	if provider == "" {
		provider = defaultProvider
	}
	profile, ok := providers[provider]
	if !ok {
		return resolvedCreateInput{}, fmt.Errorf("プロファイルが存在しません: %s", provider)
	}
	model := strings.TrimSpace(in.Model)
	if model == "" {
		model = profile.DefaultModel
	}
	kind := strings.TrimSpace(in.Kind)
	switch kind {
	case "":
		kind = repository.KindRoot
	case repository.KindRoot, repository.KindSubagent:
	default:
		return resolvedCreateInput{}, fmt.Errorf("セッションの種別が不正です: %s", kind)
	}
	return resolvedCreateInput{cwd: cwd, provider: provider, model: model, kind: kind}, nil
}

// initSessionDir はセッションディレクトリと空の transcript を書く（設定スナップショットは DB へ保存する）。
// 途中で失敗した場合は作ったディレクトリを片付ける。
func (m *Manager) initSessionDir(
	dir string, in resolvedCreateInput, initial []transcript.Message,
) (transcript.File, string, error) {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return transcript.File{}, "", fmt.Errorf("セッションディレクトリの作成に失敗しました: %s: %w", dir, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(dir)
		}
	}()

	// 初期内容があればそれを書く（fork）。無ければ空。
	body, err := transcriptBytes(initial)
	if err != nil {
		return transcript.File{}, "", err
	}
	file := transcriptFile(dir)
	if err := file.Write(body); err != nil {
		return transcript.File{}, "", err
	}
	if err := file.WriteLastGood(body); err != nil {
		return transcript.File{}, "", err
	}
	cleanup = false
	return file, transcriptHash(body), nil
}

// cloneMessages は transcript の複製を返す（裏配列を共有しない）。
func cloneMessages(messages []transcript.Message) []transcript.Message {
	if messages == nil {
		return nil
	}
	out := make([]transcript.Message, len(messages))
	for i, message := range messages {
		copied := message
		if message.Content.IsParts() {
			parts := message.Content.Parts()
			for j := range parts {
				if parts[j].ImageURL != nil {
					url := *parts[j].ImageURL
					parts[j].ImageURL = &url
				}
			}
			copied.Content = transcript.PartsContent(parts...)
		}
		if message.ToolCalls != nil {
			copied.ToolCalls = append([]transcript.ToolCall(nil), message.ToolCalls...)
		}
		if message.DurationMS != nil {
			v := *message.DurationMS
			copied.DurationMS = &v
		}
		if message.StartedAt != nil {
			v := *message.StartedAt
			copied.StartedAt = &v
		}
		if message.EndedAt != nil {
			v := *message.EndedAt
			copied.EndedAt = &v
		}
		out[i] = copied
	}
	return out
}

// firstRealUserIndex は初期履歴の先頭の実ユーザー発言の位置を返す。無ければ -1。
func firstRealUserIndex(messages []transcript.Message) int {
	for i, message := range messages {
		if message.Role == transcript.RoleUser && !transcript.IsNote(message) {
			return i
		}
	}
	return -1
}

// ensureForkContext は先頭の実ユーザー発言へ新しいセッション用 <context> を付ける。
//
// 先頭の <context>...</context> だけを対象にする（本文途中の引用や
// AGENTS.md 内の同名文字列で誤爆しないため）。本文がブロックだけでも
// 新しいブロックへ置換する（旧セッションの ID・パスを残さないため）。
func ensureForkContext(messages []transcript.Message, opts prompt.ContextOptions) {
	i := firstRealUserIndex(messages)
	if i < 0 {
		return
	}
	message := &messages[i]
	block := prompt.Context(opts)
	if message.Content.IsParts() {
		parts := message.Content.Parts()
		if len(parts) == 0 || parts[0].Type != "text" {
			// 先頭が text でない場合は前置する（combineContext と同じ規則）。
			message.Content = transcript.PartsContent(append([]transcript.Part{{Type: "text", Text: block + "\n\n"}}, parts...)...)
			return
		}
		parts[0].Text = replaceLeadingContext(parts[0].Text, block)
		message.Content = transcript.PartsContent(parts...)
		return
	}
	text := replaceLeadingContext(message.Content.Text(), block)
	message.Content = transcript.TextContent(text)
}

// replaceLeadingContext は先頭の <context>...</context> を新しいブロックへ置換する。
//
// 先頭がブロックで始まらなければブロックを前置する。本文が無い場合は
// ブロックだけを返す（呼び出し側の Validate は通るが、タイトル等は空になる）。
func replaceLeadingContext(text, block string) string {
	trimmed := strings.TrimLeft(text, " \t\r\n")
	if !strings.HasPrefix(trimmed, "<context>") {
		return block + "\n\n" + text
	}
	_, after, ok := strings.Cut(trimmed, "</context>")
	if !ok {
		return block + "\n\n" + trimmed
	}
	rest := strings.TrimLeft(after, " \t\r\n")
	if rest == "" {
		return block
	}
	return block + "\n\n" + rest
}

// Exists は完全一致する ID のセッションが削除されていないかを確認する。
func (m *Manager) Exists(ctx context.Context, id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	record, err := m.repos.Sessions.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	return record.DeletedAt == nil, nil
}

// requireLive は完全一致する ID のセッションが存在し削除されていないことを要求する。
func (m *Manager) requireLive(ctx context.Context, id string) error {
	record, err := m.repos.Sessions.Get(ctx, strings.TrimSpace(id))
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return err
	}
	if record.DeletedAt != nil {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return nil
}

// OpenWithoutSync はセッションを DB の属性と設定スナップショットから復元する。
// transcript.json の読み込みと Sync（外部編集の採用・投影再構築）は行わない。
// 実行中ターンの Session と競合させたくない読み取り専用経路（画面表示など）で使う。
func (m *Manager) OpenWithoutSync(ctx context.Context, id string) (*Session, error) {
	return m.loadSession(ctx, id)
}

// Open はセッションを DB とディスクから復元する。
// transcript が外部編集されていれば §4.2.4 の同期を行い、投影を作り直す。
func (m *Manager) Open(ctx context.Context, id string) (*Session, error) {
	s, err := m.loadSession(ctx, id)
	if err != nil {
		return nil, err
	}

	needSync := false
	data, readErr := s.file.Read()
	switch {
	case readErr == nil:
		messages, parseErr := parseTranscript(data)
		if parseErr == nil && s.hash != "" && transcriptHash(data) == s.hash {
			s.items = messages
			// ツール呼び出しと結果の間に挟まったメッセージがあれば直す。
			// Responses はこの並びを 400 で拒否するため、送信前に整えておく。
			if normalized, moved := transcript.NormalizeToolOrder(messages); moved > 0 {
				s.items = normalized
				s.projectionDirty = true
				needSync = true
			}
			// 投影だけが壊れている場合は再構築する（高速パスでは直らないため）。
			if m.projectionBroken(ctx, id, s.items) {
				s.projectionDirty = true
				needSync = true
			}
		} else {
			if parseErr != nil {
				// 破損した内容のハッシュが DB に残っていても復元経路へ入れる。
				s.hash = ""
			}
			needSync = true
		}
	case errors.Is(readErr, fs.ErrNotExist):
		needSync = true
	default:
		return nil, readErr
	}
	if needSync {
		if _, err := s.Sync(ctx); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// loadSession は DB レコード・ディレクトリ・設定スナップショットを読み、未同期の Session を返す。
func (m *Manager) loadSession(ctx context.Context, id string) (*Session, error) {
	record, err := m.repos.Sessions.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, err
	}
	if record.DeletedAt != nil {
		return nil, fmt.Errorf("%w: %s", ErrTrashed, id)
	}

	dir := m.SessionDir(id)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("セッションディレクトリの確認に失敗しました: %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("セッションディレクトリがディレクトリではありません: %s", dir)
	}

	snapshotJSON, err := m.repos.Sessions.GetConfigSnapshot(ctx, record.ID)
	if err != nil {
		return nil, err
	}
	snapshot, err := config.ParseSnapshot(snapshotJSON)
	if err != nil {
		return nil, err
	}

	return &Session{
		id:                 record.ID,
		dir:                dir,
		cwd:                record.CWD,
		title:              record.Title,
		kind:               record.Kind,
		ephemeral:          record.Ephemeral,
		parentID:           deref(record.ParentID),
		parentTurnID:       deref(record.ParentTurnID),
		preset:             deref(record.Preset),
		provider:           record.Provider,
		model:              record.Model,
		file:               transcriptFile(dir),
		repos:              m.repos,
		manager:            m,
		logger:             m.logger,
		maxAttachmentBytes: int64(m.cfg.Limits.AttachmentMaxBytes),
		snapshot:           snapshot,
		hash:               deref(record.TranscriptSHA256),
		onTitleChanged:     m.notifyChangedFromSession,
	}, nil
}

// projectionBroken は DB 投影が transcript と食い違っているかを返す。
//
// 高速パス（ハッシュ一致）では投影を作り直さないため、履歴編集で壊れた
// 投影（seq の欠落・重複・幽霊行）が残り続けてしまう。先頭 len(messages) 件が
// transcript と一致しないときに壊れていると判断し、通常の同期で再構築する。
// 実行中ターンの部分保存（末尾以降）は壊れとして扱わない。
func (m *Manager) projectionBroken(ctx context.Context, sessionID string, messages []transcript.Message) bool {
	rows, err := m.repos.Messages.ListBySession(ctx, sessionID)
	if err != nil {
		m.logger.Warn("投影の確認に失敗しました", "session_id", sessionID, "error", err)
		return true
	}
	if len(rows) < len(messages) {
		return true
	}
	for i, message := range messages {
		row := rows[i]
		if row.Seq != i || row.Role != message.Role || row.Content != message.Content.Text() {
			return true
		}
	}
	return false
}

// Summary はセッション一覧の 1 行。
type Summary struct {
	ID       string
	CWD      string
	Title    string
	Provider string
	Model    string
	// Kind は root / subagent。
	Kind string
	// ParentID は親セッション ID。通常のセッションなら空文字。
	ParentID string
	// Preset は使ったプリセット名。無ければ空文字。
	Preset    string
	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
	// Ephemeral はアクション実行用の一時セッションかを表す。
	Ephemeral bool
}

// List は削除されていないセッションを更新日時の新しい順に返す。DB だけを読む（R-SES-10）。
func (m *Manager) List(ctx context.Context) ([]Summary, error) {
	records, err := m.repos.Sessions.List(ctx, repository.ListOptions{ExcludeEphemeral: true})
	if err != nil {
		return nil, err
	}
	return summariesOf(records), nil
}

// ListRootsByCWD は指定した作業ディレクトリの通常セッション（root・非一時・未削除）を
// 更新日時の新しい順に返す。cwd が空の場合は空 cwd のセッションを返す。
func (m *Manager) ListRootsByCWD(ctx context.Context, cwd string) ([]Summary, error) {
	records, err := m.repos.Sessions.List(ctx, repository.ListOptions{
		Kind: repository.KindRoot, CWD: &cwd, ExcludeEphemeral: true,
	})
	if err != nil {
		return nil, err
	}
	return summariesOf(records), nil
}

// Children は親セッションの子セッションを古い順に返す（R-SUB-20）。
//
// 親 ID を複数渡すと 1 クエリでまとめて引く。
func (m *Manager) Children(ctx context.Context, parentIDs ...string) ([]Summary, error) {
	records, err := m.repos.Sessions.Children(ctx, parentIDs...)
	if err != nil {
		return nil, err
	}
	return summariesOf(records), nil
}

// summariesOf は DB の行を一覧の行へ変換する。
func summariesOf(records []repository.Session) []Summary {
	summaries := make([]Summary, 0, len(records))
	for _, record := range records {
		summaries = append(summaries, Summary{
			ID:        record.ID,
			CWD:       record.CWD,
			Title:     deref(record.Title),
			Provider:  record.Provider,
			Model:     record.Model,
			Kind:      record.Kind,
			ParentID:  deref(record.ParentID),
			Preset:    deref(record.Preset),
			CreatedAt: record.CreatedAt,
			UpdatedAt: record.UpdatedAt,
			DeletedAt: record.DeletedAt,
			Ephemeral: record.Ephemeral,
		})
	}
	return summaries
}

// Rename はセッションのタイトルを更新する。
func (m *Manager) Rename(ctx context.Context, id, title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", errors.New("タイトルが空です")
	}
	if err := m.requireLive(ctx, id); err != nil {
		return "", err
	}
	if err := m.repos.Sessions.Rename(ctx, id, title, time.Now()); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return "", err
	}
	m.notifyChanged(ctx, id, ChangedRenamed)
	return id, nil
}

// UpdateModel はセッションのモデルを更新する。実行中のターンがあっても呼べるが、
// 呼び出し側（chat.Service）が実行中を拒否する。
func (m *Manager) UpdateModel(ctx context.Context, id, model string) error {
	model = strings.TrimSpace(model)
	if model == "" {
		return errors.New("モデルが空です")
	}
	if err := m.requireLive(ctx, id); err != nil {
		return err
	}
	if err := m.repos.Sessions.SetModel(ctx, id, model, time.Now()); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

// UpdateProviderModel はセッションのプロバイダとモデルを更新する。
// スナップショット側に provider / model は保持しないため、保持値の切替えは
// このメソッドの内部で行い、次ターン（再 Open）で DB の値が効く。
func (m *Manager) UpdateProviderModel(ctx context.Context, id, provider, model string) error {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" {
		return errors.New("プロバイダが空です")
	}
	if model == "" {
		return errors.New("モデルが空です")
	}
	sess, err := m.Open(ctx, id)
	if err != nil {
		return err
	}
	if err := m.repos.Sessions.SetProviderModel(ctx, sess.ID(), provider, model, time.Now()); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return err
	}
	sess.SetProviderModel(provider, model)
	return nil
}

// RefreshSubagentPresets は削除されていない全セッションのスナップショットへ
// プリセット一覧を反映する（R-SUB-22）。
//
// プリセット一覧はツール説明（ハッシュと用途説明）と preset の解決に使う。次のターンで
// セッションを Open し直すと DB のスナップショットが読まれるため、tool_search /
// tool_invoke の時点から新しい一覧が見える。enabled など他の subagent キーと、
// tools・agent などの他節は保持する。
//
// config_snapshot が無い（Subagent が nil の）古いセッションは、ForSession が現在の設定へ
// フォールバックするため書き換えない。1 セッションの読み直しと書き戻しは 1 トランザクションで
// 行い、並行するスナップショット更新（SetToolsConfig / SetReasoningEffort）との
// 更新漏れを防ぐ。更新できなかったセッションは警告を出して続行し、残りを反映する。
func (m *Manager) RefreshSubagentPresets(ctx context.Context, presets []config.SubagentPreset) error {
	records, err := m.repos.Sessions.List(ctx, repository.ListOptions{ExcludeEphemeral: true})
	if err != nil {
		return err
	}
	for _, record := range records {
		if err := m.refreshSubagentPresetsOne(ctx, record.ID, presets); err != nil {
			m.logger.Warn("サブエージェントのプリセットを反映できませんでした",
				"session_id", record.ID, "error", err)
		}
	}
	return nil
}

// refreshSubagentPresetsOne は 1 セッションのスナップショットへプリセット一覧を反映する。
//
// 読み直しと書き戻しを 1 トランザクションにまとめ、他経路のスナップショット更新と
// 競合しても変更を失わないようにする。Subagent 節が無いスナップショットは何もしない。
func (m *Manager) refreshSubagentPresetsOne(ctx context.Context, id string, presets []config.SubagentPreset) error {
	if m.repos.DB == nil {
		return errors.New("DB がありません")
	}
	return db.WithTx(ctx, m.repos.DB, func(tx *sql.Tx) error {
		txRepos := m.repos.WithTx(tx)
		data, err := txRepos.Sessions.GetConfigSnapshot(ctx, id)
		if err != nil {
			return err
		}
		snapshot, err := config.ParseSnapshot(data)
		if err != nil {
			return err
		}
		if snapshot == nil || snapshot.Subagent == nil {
			return nil
		}
		snapshot.Subagent.Presets = append([]config.SubagentPreset(nil), presets...)
		updated, err := config.MarshalSnapshot(snapshot)
		if err != nil {
			return err
		}
		return txRepos.Sessions.SetConfigSnapshot(ctx, id, updated)
	})
}

// Trash は deleted_at を立ててディレクトリを trash/ へ移す（R-SES-8）。
// 子セッション（R-SUB-17）も再帰的に trash へ移す。
func (m *Manager) Trash(ctx context.Context, id string) (string, error) {
	if err := m.requireLive(ctx, id); err != nil {
		return "", err
	}
	if err := m.TrashByID(ctx, id); err != nil {
		return "", err
	}
	return id, nil
}

// TrashByID は ID 直受けでセッションと子孫を trash へ移す（R-SUB-17）。
//
// 手順は「対象ツリーを収集 → 全ディレクトリを移動 → 1 文で全行に deleted_at →
// 失敗したらディレクトリを逆順で戻す」の順にする。ディレクトリ移動だけを戻しても
// deleted_at は戻らないため、DB 更新は部分的な成功を起こさない 1 文にまとめる。
func (m *Manager) TrashByID(ctx context.Context, id string) error {
	targets, err := m.trashTargets(ctx, id)
	if err != nil {
		return err
	}
	return m.trashCollected(ctx, targets)
}

// TrashRoots は複数のルート ID とその子孫をまとめて trash へ移す。
//
// 全ルートの対象を先に収集し、全ディレクトリの移動に成功してから 1 文で
// deleted_at を付ける。途中で失敗してもディレクトリは戻り、DB は変更されない。
func (m *Manager) TrashRoots(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	targets := make([]string, 0, len(ids))
	visited := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		rootTargets, err := m.trashTargets(ctx, id)
		if err != nil {
			return err
		}
		for _, target := range rootTargets {
			if _, ok := visited[target]; ok {
				continue
			}
			visited[target] = struct{}{}
			targets = append(targets, target)
		}
	}
	return m.trashCollected(ctx, targets)
}

// trashCollected は収集済みの対象ツリーを移動し、1 文で deleted_at を付ける。
// 手順は「全ディレクトリを移動 → 1 文で全行に deleted_at → 失敗したら逆順で戻す」。
func (m *Manager) trashCollected(ctx context.Context, targets []string) error {
	if err := os.MkdirAll(m.trash, dirPerm); err != nil {
		return fmt.Errorf("trash ディレクトリの作成に失敗しました: %s: %w", m.trash, err)
	}
	moved := make([]string, 0, len(targets))
	for _, target := range targets {
		source := m.SessionDir(target)
		dest := filepath.Join(m.trash, target)
		_, statErr := os.Stat(source)
		switch {
		case statErr == nil:
			if err := os.Rename(source, dest); err != nil {
				restoreErr := m.restoreTrashDirs(moved)
				return errors.Join(
					fmt.Errorf("セッションディレクトリの移動に失敗しました: %s: %w", source, err),
					restoreErr)
			}
			moved = append(moved, target)
		case errors.Is(statErr, fs.ErrNotExist):
			// ディレクトリの無いセッションは DB の行だけを消す。
		default:
			restoreErr := m.restoreTrashDirs(moved)
			return errors.Join(
				fmt.Errorf("セッションディレクトリの確認に失敗しました: %s: %w", source, statErr),
				restoreErr)
		}
	}

	if err := m.repos.Sessions.TrashTree(ctx, targets, time.Now()); err != nil {
		return errors.Join(err, m.restoreTrashDirs(moved))
	}
	for _, target := range targets {
		m.notifyChanged(ctx, target, ChangedDeleted)
	}
	return nil
}

// trashTargets は id とその子孫（削除済みを除く）を親→子の順で重複なく返す。
func (m *Manager) trashTargets(ctx context.Context, id string) ([]string, error) {
	record, err := m.repos.Sessions.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		return nil, err
	}
	if record.DeletedAt != nil {
		return nil, fmt.Errorf("%w: %s", ErrTrashed, id)
	}

	targets := []string{id}
	visited := map[string]struct{}{id: {}}
	for index := 0; index < len(targets); index++ {
		children, err := m.repos.Sessions.Children(ctx, targets[index])
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if _, ok := visited[child.ID]; ok {
				continue
			}
			visited[child.ID] = struct{}{}
			targets = append(targets, child.ID)
		}
	}
	return targets, nil
}

// restoreTrashDirs は移動したディレクトリを逆順で sessions/ へ戻す。
func (m *Manager) restoreTrashDirs(moved []string) error {
	var errs []error
	for _, id := range slices.Backward(moved) {

		if err := os.Rename(filepath.Join(m.trash, id), m.SessionDir(id)); err != nil {
			errs = append(errs, fmt.Errorf("セッションディレクトリの復元に失敗しました: %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// RecoverRunning は DB に残った running ターンを中断として確定する（R-SES-5）。
func (m *Manager) RecoverRunning(ctx context.Context) (RecoveryReport, error) {
	report := RecoveryReport{}
	turns, err := m.repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		return report, err
	}
	if len(turns) == 0 {
		return report, nil
	}

	grouped := make(map[string][]repository.Turn)
	for _, turn := range turns {
		grouped[turn.SessionID] = append(grouped[turn.SessionID], turn)
	}
	sessionIDs := make([]string, 0, len(grouped))
	for id := range grouped {
		sessionIDs = append(sessionIDs, id)
	}
	slices.Sort(sessionIDs)

	for _, sessionID := range sessionIDs {
		s, err := m.Open(ctx, sessionID)
		if err != nil {
			// セッションディレクトリが無い等でも DB の running は残さない。
			for _, turn := range grouped[sessionID] {
				reason := interruptedByRestart
				if finishErr := m.repos.Turns.Finish(ctx, turn.ID, repository.TurnFinish{
					Status:  repository.TurnError,
					Error:   &reason,
					EndedAt: time.Now(),
				}); finishErr != nil {
					report.Warnings = append(report.Warnings,
						fmt.Sprintf("セッション %s のターン %d を確定できませんでした: %v", sessionID, turn.Seq, finishErr))
					continue
				}
				report.Turns++
			}
			report.Warnings = append(report.Warnings, fmt.Sprintf("セッション %s を開けませんでした: %v", sessionID, err))
			continue
		}
		for _, turn := range grouped[sessionID] {
			completed, err := s.interrupt(
				ctx, turn.ID, interruptedByRestart, interruptedByRestartToolResult, Usage{})
			if err != nil {
				report.Warnings = append(report.Warnings,
					fmt.Sprintf("セッション %s のターン %d を中断確定できませんでした: %v", sessionID, turn.Seq, err))
				continue
			}
			// 復旧内容を trace.jsonl へ残す（R-TRC-1）。
			s.recordRecovery(recoveryEntry{
				TurnID:             turn.ID,
				TurnSeq:            turn.Seq,
				Action:             recoveryRunningTurn,
				Reason:             interruptedByRestart,
				CompletedToolCalls: completed,
				Messages:           len(s.Messages()),
			})
			report.Turns++
		}
		report.Sessions++
	}
	return report, nil
}

// RecoveryReport は起動時の中断確定の結果。
type RecoveryReport struct {
	// Sessions は中断確定したセッション数。
	Sessions int
	// Turns は中断確定したターン数。
	Turns int
	// Warnings は個別の失敗理由。
	Warnings []string
}

// resolveCWD は作業ディレクトリを絶対パスへ解決し、存在を確認する。
func resolveCWD(cwd string) (string, error) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return "", errors.New("作業ディレクトリが空です")
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", fmt.Errorf("作業ディレクトリの解決に失敗しました: %s: %w", cwd, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("作業ディレクトリの確認に失敗しました: %s: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("作業ディレクトリがディレクトリではありません: %s", abs)
	}
	return abs, nil
}

// deref は *string の値を返し、nil なら空文字を返す。
func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
