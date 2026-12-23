package mcp

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"freeman/internal/config"
	freemandb "freeman/internal/db"
	"freeman/internal/logx"
	"freeman/internal/tool"
)

// State はサーバの状態（§12.3.1）。/options はこの 4 状態を表示する（M10）。
type State string

// サーバの状態。
const (
	// StateNoCache はキャッシュが無く、ツールを公開していない状態。
	StateNoCache State = "no_cache"
	// StateCached はキャッシュからツールを公開している状態（未接続）。
	StateCached State = "cached"
	// StateConnected は接続済みのセッションを保持している状態。
	StateConnected State = "connected"
	// StateUnavailable は接続に失敗した状態。次回の呼び出しで再試行する。
	StateUnavailable State = "unavailable"
)

// stateLabelStale は起動ログだけで使う「キャッシュが古い」の表示（§12.8）。
const stateLabelStale = "cached_stale"

// serverState はサーバ 1 台の実行時状態。
type serverState struct {
	// server は起動時のスナップショットの定義。
	server Server
	// state は現在の状態。
	state State
	// tools はキャッシュにあるツール数（公開数ではない）。
	tools int
	// published は max_tools で打ち切った後に公開しているツール数。
	published int
	// cached はキャッシュがあるかを表す。
	cached bool
	// stale はキャッシュの config_sha256 が現在の設定と一致しないことを表す。
	stale bool
	// session は接続済みのセッション。未接続なら nil。
	session *connection
	// lastErr は直近の接続失敗の理由。秘密情報は含めない。
	lastErr string
}

// Manager は MCP サーバの状態・ツール定義・接続を保持する。
//
// 起動時のスナップショット（settings）と、キャッシュから確定したツール定義は
// プロセスの寿命のあいだ変えない（D-MCP-1）。変更できるのは接続状態だけである。
type Manager struct {
	logger *slog.Logger
	// home は起動時に解決した保存先。Refresh の config.json 再読み込みは
	// 環境変数ではなくこの値を使う（--home 起動との混線を防ぐ）。
	home string
	// cachePath はツール定義キャッシュの絶対パス（mcp.cache_file）。DB 経路では使わない。
	cachePath string
	// db はキャッシュの DB 保存先。nil ならファイル版（tools.json）で動作する。
	db *sql.DB

	mu sync.Mutex
	// settings は起動時のスナップショット。生成後は変更しない。
	settings settings
	// maxCallsPerTurn は 1 ターンあたりの MCP 呼び出し回数の上限。0 以下なら無制限（R-MCP-17）。
	// settings には含まれないが、同じく Refresh で書き換わるため、読み書きは mu の下で行う（D-MCP-6）。
	maxCallsPerTurn int
	// states はサーバ名をキーにした実行時状態。
	states map[string]*serverState
	// names は正規化したツール名の一覧と逆引き。
	names *nameIndex
	// tools はキャッシュから作ったツールのアダプタ（max_tools で打ち切り済み）。
	tools []tool.Tool
	// lastRefresh は直近の「接続して更新」の結果。/options の表示に使う（§12.14）。
	lastRefresh *RefreshResult

	// connectMu は遅延接続を直列化する。MCP のツールは順次実行なので（R-AGT-4）、
	// サーバをまたいで 1 本ずつ接続すれば足りる。
	connectMu sync.Mutex
}

// New は Manager を生成する。キャッシュの読み込みは Load で行う。
//
// キャッシュの保存先は mcp.cache_file（既定 $FREEMAN_HOME/mcp/tools.json）。
func New(cfg *config.Config, logger *slog.Logger) *Manager {
	return NewWithDB(cfg, logger, nil)
}

// NewWithDB は DB を使う Manager を生成する。db が nil なら New と同じくファイル版で動く。
//
// db が非 nil ならキャッシュの読み書きを SQLite テーブルへ切り替える。
// 前提としてマイグレーション適用済みの DB を渡す。
func NewWithDB(cfg *config.Config, logger *slog.Logger, db *sql.DB) *Manager {
	path := ""
	limit := 0
	home := ""
	if cfg != nil {
		home = cfg.Home
		path = cfg.MCP.CacheFile
		if path == "" {
			// config.Load を通していない設定でも既定の保存先に落とす。
			path = config.DefaultMCPCacheFile(cfg.Home)
		}
		limit = cfg.MCP.MaxCallsPerTurn
	}
	return &Manager{
		logger:          logx.Or(logger),
		home:            home,
		cachePath:       path,
		db:              db,
		settings:        newSettings(cfg),
		maxCallsPerTurn: limit,
		states:          map[string]*serverState{},
	}
}

// dbAppConfigStore は config テーブルへの読み書きをする AppConfigStore のアダプタ。
type dbAppConfigStore struct {
	db *sql.DB
}

// Get はキーの値を返す。存在しなければ ok=false。
func (s dbAppConfigStore) Get(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM config WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("設定 %s の取得に失敗しました: %w", key, err)
	}
	return value, true, nil
}

// Set はキーの値を上書き（無ければ挿入）する。
func (s dbAppConfigStore) Set(ctx context.Context, key, value string, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO config (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, freemandb.FormatTime(updatedAt))
	if err != nil {
		return fmt.Errorf("設定 %s の保存に失敗しました: %w", key, err)
	}
	return nil
}

// Delete はキーを削除する。存在しなければ成功として扱う。
func (s dbAppConfigStore) Delete(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM config WHERE key = ?", key)
	if err != nil {
		return fmt.Errorf("設定 %s の削除に失敗しました: %w", key, err)
	}
	return nil
}

// Load は起動時にキャッシュだけを読み、ツール定義と状態を確定する。
//
// ネットワークへは一切アクセスしない（A41 / D-MCP-2）。キャッシュが無い・壊れている
// サーバはツール 0 件になり、Freeman の起動は止めない（R-MCP-10）。
// ツール名の衝突だけは設定ミスとして起動エラーにする（R-MCP-4）。
func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var cache *cacheFile
	var err error
	if m.db != nil {
		cache, err = readCacheDB(context.Background(), m.db)
	} else {
		cache, err = readCache(m.cachePath)
	}
	if err != nil {
		m.logger.Warn("MCP のキャッシュを無視して続行します", "error", err)
		cache = newCacheFile()
	}

	m.states = make(map[string]*serverState, len(m.settings.servers))
	for _, server := range m.settings.servers {
		m.states[server.Name] = &serverState{server: server, state: StateNoCache}
	}
	if err := m.install(m.settings.servers, *cache); err != nil {
		return err
	}

	// 起動ログは 1 サーバ 1 行（§12.8）。接続はしない。
	for _, server := range m.settings.servers {
		state := m.states[server.Name]
		label := string(state.state)
		if state.stale {
			label = stateLabelStale
		}
		m.logger.Info("mcp server",
			"server", server.Name, "transport", server.Transport, "state", label, "tools", state.tools)
		if state.stale {
			m.logger.Warn("MCP のキャッシュが現在の設定と一致しません。「最新の状態に更新」で作り直してください",
				"server", server.Name)
		}
	}
	return nil
}

// install はキャッシュから名前索引とツール定義を組み立て、状態へ反映する。
//
// Load（起動時）と Refresh（ホット反映）の両方から呼ぶ。states は呼び出し前に
// 作られていることを前提とする。接続済みセッションはそのまま残す。
func (m *Manager) install(servers []Server, cache cacheFile) error {
	prepared, err := prepareInstall(servers, cache)
	if err != nil {
		return err
	}
	m.applyInstall(servers, prepared)
	return nil
}

// preparedInstall はキャッシュから組み立てた名前索引とツールの材料。
//
// ツール名の衝突は設定ミスなので、状態を書き換える前に検証を済ませる。
type preparedInstall struct {
	names         *nameIndex
	toolsBySource map[string]cacheTool
	cachedTools   map[string][]cacheTool
	// entries はキャッシュにあるサーバのエントリ。無いサーバは含まない。
	entries map[string]cacheServer
}

// prepareInstall はキャッシュから名前索引を組み立てる。衝突があればエラーを返し、
// 呼び出し元の状態には触れない（Refresh の失敗で状態が混在しないようにする）。
func prepareInstall(servers []Server, cache cacheFile) (preparedInstall, error) {
	cachedTools := make(map[string][]cacheTool, len(servers))
	for _, server := range servers {
		entry, ok := cache.Servers[server.Name]
		if !ok {
			continue
		}
		tools := make([]cacheTool, len(entry.Tools))
		copy(tools, entry.Tools)
		slices.SortFunc(tools, func(a, b cacheTool) int { return cmp.Compare(a.Name, b.Name) })
		cachedTools[server.Name] = tools
	}

	sources := make([]nameSource, 0, len(cachedTools))
	toolsBySource := make(map[string]cacheTool, len(cachedTools))
	for _, server := range servers {
		for _, item := range cachedTools[server.Name] {
			sources = append(sources, nameSource{server: server.Name, prefix: server.ToolPrefix, tool: item.Name})
			toolsBySource[sourceKey(server.Name, item.Name)] = item
		}
	}
	names, err := newNameIndex(sources)
	if err != nil {
		return preparedInstall{}, err
	}
	entries := make(map[string]cacheServer, len(servers))
	for _, server := range servers {
		if entry, ok := cache.Servers[server.Name]; ok {
			entries[server.Name] = entry
		}
	}
	return preparedInstall{
		names:         names,
		toolsBySource: toolsBySource,
		cachedTools:   cachedTools,
		entries:       entries,
	}, nil
}

// applyInstall は prepareInstall の結果を状態とツール定義へ反映する。
func (m *Manager) applyInstall(servers []Server, prepared preparedInstall) {
	cachedTools := prepared.cachedTools
	m.names = prepared.names
	for _, server := range servers {
		state, ok := m.states[server.Name]
		if !ok {
			continue
		}
		state.tools = len(cachedTools[server.Name])
		state.published = 0
		entry, cached := prepared.entries[server.Name]
		state.cached = cached
		state.stale = cached && entry.ConfigSHA256 != server.fingerprint
		// 状態はキャッシュの有無に合わせる。接続済み（connected）でもキャッシュが
		// 無ければツールを公開できないので、no_cache へ戻す（接続自体は残す）。
		switch {
		case !cached:
			state.state = StateNoCache
		case state.state == StateNoCache:
			state.state = StateCached
		}
	}
	byName := make(map[string]Server, len(servers))
	for _, server := range servers {
		byName[server.Name] = server
	}
	m.tools = m.buildTools(byName, prepared.names, prepared.toolsBySource)
	for _, item := range m.tools {
		// 公開中のツール数をサーバごとに数える（/options の表示用）。
		if adapter, ok := item.(*toolAdapter); ok {
			if state, ok := m.states[adapter.name.Server]; ok {
				state.published++
			}
		}
	}
}

// buildTools は names の昇順でツールのアダプタを作る。max_tools を超えた分は切り捨てる。
func (m *Manager) buildTools(servers map[string]Server, names *nameIndex, toolsBySource map[string]cacheTool) []tool.Tool {
	tools := make([]tool.Tool, 0, len(names.all))
	for _, name := range names.all {
		item := toolsBySource[sourceKey(name.Server, name.Tool)]
		tools = append(tools, &toolAdapter{
			manager: m,
			name:    name,
			server:  servers[name.Server],
			definition: tool.Definition{
				Name:        name.Full,
				Description: toolDescription(name, item.Description),
				Parameters:  normalizeInputSchema(item.InputSchema),
			},
		})
	}
	if limit := m.settings.maxTools; limit > 0 && len(tools) > limit {
		// max_tools は「検索対象の上限」として働く（§13.2.2 / R-TS-16）。
		m.logger.Warn("MCP のツール数が max_tools を超えたため、残りは検索対象から外れます。"+
			"mcp.max_tools を引き上げるか、サーバの引数でツールを絞ってください",
			"max_tools", limit, "total", len(tools), "dropped", len(tools)-limit)
		tools = tools[:limit]
	}
	return tools
}

// Tools は起動時に確定した MCP ツールのアダプタを §12.5 の順で返す（§12.13）。
//
// 登録は配線側（internal/web/chat）が行う。定義は起動時に確定し、以後変えない（D-MCP-1）。
func (m *Manager) Tools() []tool.Tool {
	if m == nil {
		return nil
	}
	// Refresh がツール定義を差し替える（D-MCP-5）ため、読み取りもロックの下で行う。
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.tools) == 0 {
		return nil
	}
	tools := make([]tool.Tool, len(m.tools))
	copy(tools, m.tools)
	return tools
}

// Definitions は Tools の定義を §12.5 の順で返す。
func (m *Manager) Definitions() []tool.Definition {
	tools := m.Tools()
	if len(tools) == 0 {
		return nil
	}
	definitions := make([]tool.Definition, 0, len(tools))
	for _, item := range tools {
		definitions = append(definitions, item.Definition())
	}
	return definitions
}

// Lookup は正規化済みのツール名から、サーバ名と元のツール名を引く（§12.5 の逆引き）。
func (m *Manager) Lookup(name string) (Name, bool) {
	if m == nil {
		return Name{}, false
	}
	// Refresh が名前索引を差し替える（D-MCP-5）ため、読み取りもロックの下で行う。
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.names.Lookup(name)
}

// ServerStatus は /options の表示に使うサーバ 1 台の状態（§12.14）。
//
// 秘密情報は含めない（command / url もここでは扱わない。R-MCP-8）。
type ServerStatus struct {
	// Name はサーバ名。
	Name string
	// Transport は "stdio" または "http"。
	Transport string
	// State は no_cache / cached / connected / unavailable。
	State State
	// CachedTools はキャッシュにあるツール数。
	CachedTools int
	// PublishedTools は max_tools で打ち切った後に公開しているツール数。
	PublishedTools int
	// Cached はキャッシュがあるか。
	Cached bool
	// Stale は「キャッシュが古い」（config_sha256 の不一致）。
	Stale bool
	// LastError は直近の接続失敗の理由。秘密情報は含まない。
	LastError string
}

// Statuses は起動時スナップショットのサーバ状態を名前昇順で返す（§12.14）。
//
// 起動時に無効だったサーバは含まない（config.json 側の enabled は MCPSettings が見る）。
func (m *Manager) Statuses() []ServerStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	statuses := make([]ServerStatus, 0, len(m.settings.servers))
	for _, server := range m.settings.servers {
		state, ok := m.states[server.Name]
		if !ok {
			continue
		}
		statuses = append(statuses, ServerStatus{
			Name:           server.Name,
			Transport:      server.Transport,
			State:          state.state,
			CachedTools:    state.tools,
			PublishedTools: state.published,
			Cached:         state.cached,
			Stale:          state.stale,
			LastError:      state.lastErr,
		})
	}
	return statuses
}

// ToolCounts はツール数の内訳（§12.14 の max_tools 打ち切り表示に使う）。
type ToolCounts struct {
	// Cached はキャッシュにある全ツール数。
	Cached int
	// Published は公開しているツール数。
	Published int
	// Dropped は max_tools で打ち切ったツール数。
	Dropped int
}

// ToolCounts は起動時に確定したツール数の内訳を返す。
func (m *Manager) ToolCounts() ToolCounts {
	if m == nil {
		return ToolCounts{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	counts := ToolCounts{Published: len(m.tools)}
	for _, state := range m.states {
		counts.Cached += state.tools
	}
	counts.Dropped = counts.Cached - counts.Published
	return counts
}

// Close は接続済みのセッションだけを閉じる（§12.3.2）。未接続のサーバには何もしない。
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	type opened struct {
		server string
		conn   *connection
	}
	connections := make([]opened, 0, len(m.states))
	for name, state := range m.states {
		if state.session == nil {
			continue
		}
		connections = append(connections, opened{server: name, conn: state.session})
		state.session = nil
	}
	m.mu.Unlock()

	for _, item := range connections {
		if err := item.conn.Close(); err != nil {
			m.logger.Warn("MCP サーバの切断に失敗しました", "server", item.server, "error", err)
		}
	}
}

// connect はサーバへ遅延接続する（§12.3.2）。
//
// 成功したセッションは保持して再利用し、2 回目以降の initialize はしない（A47）。
// 失敗は unavailable にしてエラーを返し、次回の呼び出しで再試行する（R-MCP-13）。
// 再接続の対象は起動時のスナップショットであり、Refresh で読み直した設定は使わない。
//
// cwd はセッションの作業ディレクトリ。接続済みのセッションにも roots として反映する
// （未接続なら接続直後に設定する）。空なら何もしない。
func (m *Manager) connect(ctx context.Context, name, cwd string) (*connection, error) {
	if conn, ok := m.session(name); ok {
		conn.setRoot(cwd)
		return conn, nil
	}

	m.connectMu.Lock()
	defer m.connectMu.Unlock()
	if conn, ok := m.session(name); ok {
		conn.setRoot(cwd)
		return conn, nil
	}

	m.mu.Lock()
	state, ok := m.states[name]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("MCP サーバが設定されていません: %s", name)
	}
	server := state.server
	// settings は Refresh で書き換わるため、ロックの下で読む（D-MCP-6）。
	st := m.settings
	m.mu.Unlock()

	conn, err := m.dial(ctx, server, st)
	if err != nil {
		m.mu.Lock()
		state.state = StateUnavailable
		state.lastErr = err.Error()
		m.mu.Unlock()
		m.logger.Warn("mcp connect", "server", name, "state", string(StateUnavailable), "reason", err)
		return nil, err
	}
	conn.setRoot(cwd)
	m.mu.Lock()
	state.session = conn
	state.state = StateConnected
	state.lastErr = ""
	m.mu.Unlock()
	m.logger.Info("mcp connect", "server", name, "state", string(StateConnected))
	return conn, nil
}

// maxMessageBytes は受信上限（mcp.max_message_bytes）を返す。
//
// Refresh で書き換わるためロックの下で読む。
func (m *Manager) maxMessageBytes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings.maxMessageBytes
}

// MaxCallsPerTurn は 1 ターンあたりの MCP 呼び出し回数の上限を返す（R-MCP-17）。
//
// 0 以下なら無制限。値は起動時に確定し、Refresh で書き換わるためロックの下で読む。
// ターンの予算は配線側（internal/web/chat と internal/subagent）がこの値で作り、
// ターンごとに読むため Refresh の次のターンから新しい値が効く（D-MCP-6）。
func (m *Manager) MaxCallsPerTurn() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maxCallsPerTurn
}

// Discard は異常系で接続を破棄し、そのサーバを unavailable にする（R-MCP-14 / R-MCP-15）。
//
// state.session が conn のままのときだけ取り出す（compare-and-remove）。並列呼び出しや
// Refresh と競合しても、再接続済み・差し替え済みの新しい接続は巻き込まない。
// 取り出せたら m.mu を離してから abort() → session.Close() の順で止める（D-MCP-15）。
// 逆順だと、同じ接続を共有する他セッションの in-flight 呼び出しの完了を待ってしまう。
// reason はログと /options に出すため、サーバ名・理由・数値以外を含めない（R-MCP-8）。
func (m *Manager) Discard(serverName string, conn *connection, reason string) {
	if m == nil || conn == nil {
		return
	}
	m.mu.Lock()
	state, ok := m.states[serverName]
	if !ok || state.session != conn {
		m.mu.Unlock()
		return
	}
	state.session = nil
	state.state = StateUnavailable
	state.lastErr = reason
	m.mu.Unlock()

	// 破棄したことと理由だけを残す（R-MCP-18）。理由はサーバ名・数値以外を含まない固定文。
	m.logger.Warn("mcp connection discarded", "server", serverName, "reason", reason,
		"state", string(StateUnavailable))
	conn.abort()
	if err := conn.Close(); err != nil {
		m.logger.Warn("MCP サーバの切断に失敗しました", "server", serverName, "error", err)
	}
}

// session は保持している接続済みセッションを返す。
func (m *Manager) session(name string) (*connection, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, ok := m.states[name]
	if !ok || state.session == nil {
		return nil, false
	}
	return state.session, true
}

// callContext は tools/call のタイムアウトを適用した context を返す（§12.7）。
//
// 呼び出し元の期限が先ならそちらが優先される（context.WithTimeout の仕様）。
func (m *Manager) callContext(ctx context.Context, server string) (context.Context, context.CancelFunc) {
	m.mu.Lock()
	timeout := time.Duration(0)
	if state, ok := m.states[server]; ok {
		timeout = state.server.CallTimeout
	}
	m.mu.Unlock()
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// RefreshResult は「接続して更新」の結果（§12.14）。/options の表示に使う。
type RefreshResult struct {
	// At は実行時刻。
	At time.Time
	// Servers は接続したサーバの結果（名前昇順）。
	Servers []RefreshServer
}

// RefreshServer はサーバ 1 台の更新結果。
type RefreshServer struct {
	// Name はサーバ名。
	Name string
	// Tools は取得したツール数。失敗したときは 0。
	Tools int
	// Err は接続・tools/list の失敗理由。秘密情報は含めない。空なら成功。
	Err string
}

// Failed は 1 台でも失敗したかを返す。
func (r RefreshResult) Failed() bool {
	for _, server := range r.Servers {
		if server.Err != "" {
			return true
		}
	}
	return false
}

// LastRefresh は直近の「接続して更新」の結果を返す。未実行なら ok=false。
func (m *Manager) LastRefresh() (RefreshResult, bool) {
	if m == nil {
		return RefreshResult{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastRefresh == nil {
		return RefreshResult{}, false
	}
	result := *m.lastRefresh
	result.Servers = append([]RefreshServer(nil), m.lastRefresh.Servers...)
	return result, true
}

// Refresh は config.json を読み直し、各サーバへ接続して tools/list でキャッシュを作り直す（§12.3.2）。
//
// 成功したサーバのキャッシュはその場でツール定義へ反映する（D-MCP-5）。実行中のターンは
// 呼び出し側（/options）が 409 で断るため、差し替えはターンとターンのあいだに起きる。
// config.json の検証に失敗したときは何も更新せずにエラーを返す。
// 接続できなかったサーバは LastRefresh の結果に残し、キャッシュとエラーは変えない
// （他のサーバの更新は続ける）。
func (m *Manager) Refresh(ctx context.Context) error {
	cfg, err := config.LoadWithOptions(m.logger, config.LoadOptions{Home: m.home})
	if err != nil {
		return fmt.Errorf("config.json を読み直せませんでした: %w", err)
	}
	if m.db != nil {
		if err := cfg.ApplyAppConfig(ctx, dbAppConfigStore{db: m.db}); err != nil {
			return fmt.Errorf("DB の設定を読み直せませんでした: %w", err)
		}
		if err := cfg.ValidateForUse(); err != nil {
			return fmt.Errorf("DB の設定の検証に失敗しました: %w", err)
		}
	}
	current := newSettings(cfg)

	var cache *cacheFile
	if m.db != nil {
		cache, err = readCacheDB(ctx, m.db)
	} else {
		cache, err = readCache(m.cachePath)
	}
	if err != nil {
		m.logger.Warn("MCP のキャッシュを無視して作り直します", "error", err)
		cache = newCacheFile()
	}
	// 接続できたサーバだけを更新し、失敗したサーバのキャッシュは残す。
	// 全部落とすと、使えていたツールまで消えてしまう。
	result := RefreshResult{At: time.Now()}
	for _, server := range current.servers {
		entry, err := m.fetch(ctx, current, server)
		if err != nil {
			result.Servers = append(result.Servers, RefreshServer{Name: server.Name, Err: err.Error()})
			continue
		}
		cache.Servers[server.Name] = entry
		result.Servers = append(result.Servers, RefreshServer{Name: server.Name, Tools: len(entry.Tools)})
	}
	// config.json から消えたサーバのキャッシュは捨てる（残すと次回起動で不要な定義を読む）。
	for name := range cache.Servers {
		if !slices.ContainsFunc(current.servers, func(server Server) bool { return server.Name == name }) {
			delete(cache.Servers, name)
		}
	}
	if m.db != nil {
		if err := writeCacheDB(ctx, m.db, cache); err != nil {
			return err
		}
	} else if err := writeCache(m.cachePath, cache); err != nil {
		return err
	}

	m.mu.Lock()
	removed, err := m.applyRefresh(current, *cache)
	if err == nil {
		// 上限は settings と同じく、更新が適用されたときだけ新しい値にする（D-MCP-6）。
		m.maxCallsPerTurn = cfg.MCP.MaxCallsPerTurn
	}
	m.lastRefresh = &result
	m.mu.Unlock()

	// 使わなくなった接続はロックの外で閉じる（stdio の子プロセス待ちで他を止めない）。
	for _, conn := range removed {
		if closeErr := conn.Close(); closeErr != nil {
			m.logger.Warn("MCP サーバの切断に失敗しました", "error", closeErr)
		}
	}
	return err
}

// applyRefresh は更新後の設定でスナップショットと状態を作り直し、ツール定義へ反映する（D-MCP-5）。
//
// サーバの追加・削除・有効化も config.json の再読み込み結果へ追従する。残すサーバの
// 接続はそのまま使い回し、config.json から消えたサーバの接続は戻り値として返す
// （呼び出し側がロックを外してから閉じる。呼び出し側が m.mu を保持していること）。
func (m *Manager) applyRefresh(current settings, cache cacheFile) ([]*connection, error) {
	// ツール名の衝突は適用前に検証する。ここで失敗したら m.settings / m.states /
	// m.tools / m.names のどれも変えない（状態が混在しないようにする）。
	prepared, err := prepareInstall(current.servers, cache)
	if err != nil {
		return nil, err
	}

	m.settings = current
	next := make(map[string]*serverState, len(current.servers))
	for _, server := range current.servers {
		if state, ok := m.states[server.Name]; ok {
			state.server = server
			next[server.Name] = state
			continue
		}
		next[server.Name] = &serverState{server: server, state: StateNoCache}
	}
	var removed []*connection
	for name, state := range m.states {
		if _, ok := next[name]; ok {
			continue
		}
		if state.session != nil {
			removed = append(removed, state.session)
		}
	}
	m.states = next
	m.applyInstall(current.servers, prepared)
	return removed, nil
}

// fetch はサーバへ接続して tools/list を取り、キャッシュ 1 件分にまとめる。
//
// Refresh は呼び出しごとに接続を閉じる。起動時スナップショットの遅延接続を使い回すと、
// 設定を変えた直後の更新で実行中プロセスのセッションを差し替えてしまうため。
// st は読み直した設定（適用前の current）のスナップショットで、受信上限とタイムアウトに使う。
func (m *Manager) fetch(ctx context.Context, st settings, server Server) (cacheServer, error) {
	conn, err := m.dial(ctx, server, st)
	if err != nil {
		m.logger.Warn("mcp connect", "server", server.Name, "state", string(StateUnavailable), "reason", err)
		return cacheServer{}, err
	}
	defer func() {
		if err := conn.Close(); err != nil {
			m.logger.Debug("MCP サーバの切断に失敗しました", "server", server.Name, "error", err)
		}
	}()
	m.logger.Info("mcp connect", "server", server.Name, "state", string(StateConnected))

	listCtx, cancel := context.WithTimeout(ctx, st.timeout)
	defer cancel()
	tools, err := listTools(listCtx, conn)
	if err != nil {
		return cacheServer{}, err
	}
	return cacheServer{
		FetchedAt:       freemandb.FormatTime(time.Now()),
		ConfigSHA256:    server.fingerprint,
		ProtocolVersion: conn.protocolVersion(),
		ServerInfo:      conn.serverInfo(),
		Tools:           cacheTools(tools),
	}, nil
}

// sourceKey は (サーバ名, 元ツール名) の引き当てキーを返す。
func sourceKey(server, toolName string) string {
	return server + "\x00" + toolName
}

// toolDescription はモデル向けの説明を返す。空なら MCP tool <server>/<tool>（§12.6）。
func toolDescription(name Name, description string) string {
	if description != "" {
		return description
	}
	return fmt.Sprintf("MCP tool %s/%s", name.Server, name.Tool)
}
