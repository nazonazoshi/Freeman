package session

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"

	"freeman/internal/config"
	"freeman/internal/repository"
	"freeman/internal/transcript"
)

// Session は 1 セッションのディレクトリ・DB 行・transcript のメモリ状態を保持する。
//
// items は直近に同期できた transcript、pending はメモリ上にだけ追記された末尾項目。
// pending は Sync のたびに items へ取り込まれ、同時に DB 投影とハッシュが更新される。
type Session struct {
	id    string
	dir   string
	cwd   string
	title *string
	// kind は root / subagent。
	kind string
	// ephemeral は終了後にゴミ箱へ移すアクション実行用セッションかを表す。
	ephemeral bool
	// parentID / parentTurnID / preset は子セッションのときだけ値を持つ。
	parentID     string
	parentTurnID string
	preset       string
	provider     string
	model        string
	file         transcript.File
	repos        *repository.Repos
	// manager はターン開始時の restoreMu 取得に使う。nil なら対象外（テスト構築等）。
	manager *Manager
	logger  *slog.Logger
	// maxAttachmentBytes は data URL 画像を取り込むときの 1 件あたり上限。
	maxAttachmentBytes int64
	// snapshot はこの Session オブジェクトが保持する設定スナップショットの複製。
	// Open 時点の DB の内容であり、別オブジェクトの更新は次回 Open まで見えない。
	snapshot *config.Snapshot

	mu              sync.Mutex
	items           []transcript.Message
	pending         []pendingMessage
	hash            string
	projectionDirty bool // ファイルは更新済みだが DB 投影が未反映の状態。
	// injected は実行中に受け付けた差し込みメッセージの未反映分（R-AGT-9）。
	// クライアントが付けた差込IDを保持し、取り込み完了の通知に対応付ける。
	injected        []InjectedItem
	injectionIDs    map[string]struct{}
	injectionTurnID string
	injectionClosed bool
	// harnessNotes は第2期の完了通知の未反映分。差し込みとはキューを分ける
	// （[harness] 形式で追記し、確定コールバックへ run ID を戻すため。第2期計画書 §6.2）。
	harnessNotes []HarnessNote
	// onTitleChanged は ensureTitle で自動タイトルが付いたときの通知フック。
	// Manager が Open / Create で設定する。
	onTitleChanged func(ChangedInfo)
}

// pendingMessage はハーネスがメモリ上に追記したが、まだファイルと DB へ書いていない項目。
type pendingMessage struct {
	message transcript.Message
	turnID  string
}

// ID はセッション ID を返す。
func (s *Session) ID() string { return s.id }

// Dir はセッションディレクトリの絶対パスを返す。
func (s *Session) Dir() string { return s.dir }

// CWD はツール実行の作業ディレクトリを返す。
func (s *Session) CWD() string { return s.cwd }

// Provider はセッション開始時のプロファイル名を返す。
func (s *Session) Provider() string { return s.provider }

// Kind はセッションの種別（root / subagent）を返す。
func (s *Session) Kind() string { return s.kind }

// Ephemeral はアクション実行用の一時セッションかを返す。
func (s *Session) Ephemeral() bool { return s.ephemeral }

// ParentID は親セッション ID を返す。通常のセッションなら空文字（R-SUB-13）。
func (s *Session) ParentID() string { return s.parentID }

// ParentTurnID は subagent ツールを呼んだ親ターン ID を返す。無ければ空文字。
func (s *Session) ParentTurnID() string { return s.parentTurnID }

// Preset は子セッションが使ったプリセット名を返す。無ければ空文字。
func (s *Session) Preset() string { return s.preset }

// Model はセッション開始時のモデル名を返す。
func (s *Session) Model() string { return s.model }

// Title はタイトルを返す。未設定なら空文字。
func (s *Session) Title() string { return s.currentTitle() }

// TranscriptPath は transcript.json の絶対パスを返す。
func (s *Session) TranscriptPath() string { return s.file.Path }

// LastGoodPath は transcript.last-good.json の絶対パスを返す。
func (s *Session) LastGoodPath() string { return s.file.LastGoodPath }

// Snapshot はこのセッションが保持する設定スナップショットの複製を返す。無ければ nil。
// 別オブジェクトの更新は次回 Open まで反映されない。
func (s *Session) Snapshot() *config.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot.Clone()
}

// SetProviderModel はこのオブジェクトの保持する provider / model を切り替える。
// DB 行の更新は Manager.UpdateProviderModel が先に行う。
func (s *Session) SetProviderModel(provider, model string) {
	s.mu.Lock()
	s.provider = provider
	s.model = model
	s.mu.Unlock()
}

// SetReasoningEffort は agent.reasoning_effort を DB とメモリへ反映する。以後のターンは更新後の Thinking Level を使う。
func (s *Session) SetReasoningEffort(ctx context.Context, effort string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot == nil {
		return errors.New("セッション設定スナップショットがありません")
	}
	updated, err := s.freshSnapshotLocked(ctx)
	if err != nil {
		return err
	}
	updated.Agent.ReasoningEffort = effort
	if err := s.saveSnapshotLocked(ctx, updated); err != nil {
		return err
	}
	s.snapshot = updated
	return nil
}

// SetToolsConfig は tools 節だけを DB とメモリへ反映する。
//
// always_public の固定定義（D-TS-11）を保存するために使う。provider・model など他の設定は保持する。
func (s *Session) SetToolsConfig(ctx context.Context, tools config.ToolsConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshot == nil {
		return errors.New("セッション設定スナップショットがありません")
	}
	updated, err := s.freshSnapshotLocked(ctx)
	if err != nil {
		return err
	}
	updated.Tools = cloneConfigTools(tools)
	if err := s.saveSnapshotLocked(ctx, updated); err != nil {
		return err
	}
	s.snapshot = updated
	return nil
}

// freshSnapshotLocked は DB の最新スナップショットを保持値へ追随させた複製を返す。
// s.mu 保持中であること。DB にスナップショットが無ければ保持値をそのまま複製として使う。
func (s *Session) freshSnapshotLocked(ctx context.Context) (*config.Snapshot, error) {
	data, err := s.repos.Sessions.GetConfigSnapshot(ctx, s.id)
	if err != nil {
		return nil, err
	}
	if data == "" {
		if s.snapshot == nil {
			return nil, errors.New("セッション設定スナップショットがありません")
		}
		return s.snapshot.Clone(), nil
	}
	fresh, err := config.ParseSnapshot(data)
	if err != nil {
		return nil, err
	}
	if fresh == nil {
		if s.snapshot == nil {
			return nil, errors.New("セッション設定スナップショットがありません")
		}
		return s.snapshot.Clone(), nil
	}
	return fresh, nil
}

// cloneConfigTools は tools 節の複製を返す（内部保持時の共有を防ぐ）。
func cloneConfigTools(tools config.ToolsConfig) config.ToolsConfig {
	cloned := tools
	cloned.Search.AlwaysPublic = append([]string(nil), tools.Search.AlwaysPublic...)
	if len(tools.Search.Pinned) > 0 {
		cloned.Search.Pinned = make([]config.PinnedTool, len(tools.Search.Pinned))
		for i, item := range tools.Search.Pinned {
			item.Parameters = append([]byte(nil), item.Parameters...)
			cloned.Search.Pinned[i] = item
		}
	}
	return cloned
}

// saveSnapshotLocked は保持スナップショットの JSON を DB へ書く。s.mu 保持中であること。
func (s *Session) saveSnapshotLocked(ctx context.Context, snapshot *config.Snapshot) error {
	data, err := config.MarshalSnapshot(snapshot)
	if err != nil {
		return err
	}
	return s.repos.Sessions.SetConfigSnapshot(ctx, s.id, data)
}

// Messages は同期済み transcript の複製に未保存の末尾項目を加えて返す。
// 返り値はモデルへ送る内容そのもの（ハーネスノートを含む）。
func (s *Session) Messages() []transcript.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := make([]transcript.Message, 0, len(s.items)+len(s.pending))
	messages = append(messages, s.items...)
	for _, pending := range s.pending {
		messages = append(messages, pending.message)
	}
	return messages
}

// transcriptFile はセッションディレクトリの transcript ファイルを返す。
func transcriptFile(dir string) transcript.File {
	return transcript.File{
		Path:         filepath.Join(dir, transcriptFileName),
		LastGoodPath: filepath.Join(dir, lastGoodFileName),
	}
}

// transcriptBytes はメッセージ配列を JSON バイト列へ変換する。
func transcriptBytes(messages []transcript.Message) ([]byte, error) {
	return transcript.Marshal(messages)
}

// transcriptHash は transcript のバイト列のハッシュを返す。
func transcriptHash(data []byte) string {
	return transcript.Hash(data)
}

// parseTranscript は transcript を検証して返す。
func parseTranscript(data []byte) ([]transcript.Message, error) {
	return transcript.Parse(data)
}
