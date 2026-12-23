package session_test

import (
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// regexpSessionID はセッション ID の形式。
var regexpSessionID = regexp.MustCompile(`^ses_\d{8}-\d{6}-[0-9a-f]{8}$`)

// fixture は一時 FREEMAN_HOME に DB とセッション管理を用意する。
type fixture struct {
	t        *testing.T
	cfg      *config.Config
	database *sql.DB
	repos    *repository.Repos
	manager  *session.Manager
}

// newFixture は空の保存先を用意する。
func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv(config.EnvHome, t.TempDir())
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg, err := config.Load(logger)
	if err != nil {
		t.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	database, err := db.Open(cfg.DB.Path)
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	repos := repository.New(database)
	manager, err := session.NewManager(cfg, repos, logger)
	if err != nil {
		t.Fatalf("Manager の作成に失敗しました: %v", err)
	}
	return &fixture{t: t, cfg: cfg, database: database, repos: repos, manager: manager}
}

// createSession は一時 cwd でセッションを作る。
func (f *fixture) createSession() *session.Session {
	f.t.Helper()
	return f.createSessionAt(f.t.TempDir())
}

// createSessionAt は指定 cwd でセッションを作る。
func (f *fixture) createSessionAt(cwd string) *session.Session {
	f.t.Helper()
	created, err := f.manager.Create(f.t.Context(), session.CreateInput{
		CWD:      cwd,
		Provider: "opencode-go",
		Model:    "kimi-k3",
	})
	if err != nil {
		f.t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	return created
}

// readMessages はディスクの transcript を検証して返す。
func readMessages(t *testing.T, s *session.Session) []transcript.Message {
	t.Helper()
	data, err := os.ReadFile(s.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	messages, err := transcript.Parse(data)
	if err != nil {
		t.Fatalf("transcript が破損しています: %v\n%s", err, data)
	}
	return messages
}

// writeMessages はモデルの外部編集を模して transcript を直接書き換える。
func writeMessages(t *testing.T, s *session.Session, messages []transcript.Message) {
	t.Helper()
	data, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatalf("transcript の変換に失敗しました: %v", err)
	}
	if err := os.WriteFile(s.TranscriptPath(), data, 0o600); err != nil {
		t.Fatalf("transcript の書き換えに失敗しました: %v", err)
	}
}

// fileHash は transcript のハッシュを返す。
func fileHash(t *testing.T, s *session.Session) string {
	t.Helper()
	data, err := os.ReadFile(s.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	return transcript.Hash(data)
}

// record はセッション行を読み直す。
func (f *fixture) record(t *testing.T, id string) *repository.Session {
	t.Helper()
	record, err := f.repos.Sessions.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("セッション行の取得に失敗しました: %v", err)
	}
	return record
}

// messages は messages 投影を読む。
func (f *fixture) messages(t *testing.T, id string) []repository.Message {
	t.Helper()
	messages, err := f.repos.Messages.ListBySession(t.Context(), id)
	if err != nil {
		t.Fatalf("messages の取得に失敗しました: %v", err)
	}
	return messages
}

// turns はターンを読む。
func (f *fixture) turns(t *testing.T, id string) []repository.Turn {
	t.Helper()
	turns, err := f.repos.Turns.ListBySession(t.Context(), id)
	if err != nil {
		t.Fatalf("turns の取得に失敗しました: %v", err)
	}
	return turns
}

// userMessage はテキストの user メッセージを返す。
func userMessage(text string) transcript.Message {
	return transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent(text)}
}

// assistantMessage はテキストの assistant メッセージを返す。
func assistantMessage(text string) transcript.Message {
	return transcript.Message{Role: transcript.RoleAssistant, Content: transcript.TextContent(text)}
}

// toolCallMessage は 1 件のツール呼び出しを持つ assistant メッセージを返す。
func toolCallMessage(callID, command string) transcript.Message {
	return transcript.Message{
		Role:    transcript.RoleAssistant,
		Content: transcript.TextContent(""),
		ToolCalls: []transcript.ToolCall{{
			ID:       callID,
			Type:     "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"` + command + `"}`},
		}},
	}
}

// toolResultMessage はツール結果を返す。
func toolResultMessage(callID, content string) transcript.Message {
	return transcript.Message{Role: transcript.RoleTool, ToolCallID: callID, Content: transcript.TextContent(content)}
}

func TestCreateSessionFilesAndHash(t *testing.T) {
	f := newFixture(t)
	f.cfg.Providers["opencode-go"] = config.ProviderConfig{
		Protocol: "openai-chat", BaseURL: "https://example.test/v1", APIKey: "super-secret",
		UserAgent: "freeman/test", TimeoutSeconds: 30,
	}

	s := f.createSession()

	if matched := regexpSessionID.FindString(s.ID()); matched != s.ID() {
		t.Errorf("セッション ID = %q, want ses_YYYYMMDD-HHMMSS-<uuid8>", s.ID())
	}
	for _, path := range []string{s.Dir(), s.TranscriptPath(), s.LastGoodPath()} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s がありません: %v", path, err)
		}
	}
	if got := string(mustRead(t, s.TranscriptPath())); got != "[]\n" {
		t.Errorf("初期 transcript = %q, want []", got)
	}
	if got := string(mustRead(t, s.LastGoodPath())); got != "[]\n" {
		t.Errorf("初期 last-good = %q, want []", got)
	}

	record := f.record(t, s.ID())
	if record.TranscriptSHA256 == nil || *record.TranscriptSHA256 != fileHash(t, s) {
		t.Errorf("DB のハッシュ = %v, want %s", record.TranscriptSHA256, fileHash(t, s))
	}
	if record.Title != nil {
		t.Errorf("初期タイトル = %v, want nil", *record.Title)
	}

	snap := s.Snapshot()
	if snap == nil {
		t.Fatal("設定スナップショットが保持されていません")
	}
	if got := snap.Providers["opencode-go"].APIKey; got != "" {
		t.Errorf("設定スナップショットに API キーが含まれています: %q", got)
	}
	if s.Provider() != "opencode-go" || s.Model() != "kimi-k3" {
		t.Errorf("provider/model = %q/%q", s.Provider(), s.Model())
	}
	if _, err := config.MarshalSnapshot(snap); err != nil {
		t.Errorf("MarshalSnapshot が失敗しました: %v", err)
	}
	// DB 側にも保存されている（再オープンしても同じスナップショットが戻る）。
	reopened, err := f.manager.Open(t.Context(), s.ID())
	if err != nil {
		t.Fatalf("セッションの再オープンに失敗しました: %v", err)
	}
	reopenedSnap := reopened.Snapshot()
	if reopenedSnap == nil {
		t.Fatal("再オープン後にスナップショットが戻っていません")
	}
	if got := reopenedSnap.Providers["opencode-go"].APIKey; got != "" {
		t.Errorf("再オープン後のスナップショットに API キーが含まれています: %q", got)
	}
	if reopenedSnap.DefaultProvider != snap.DefaultProvider || reopenedSnap.Agent.BashTimeoutSec != snap.Agent.BashTimeoutSec {
		t.Errorf("再オープン後のスナップショットが不一致です: %+v", reopenedSnap)
	}
}

func TestTwoSessionsKeepTranscriptPathsApart(t *testing.T) {
	f := newFixture(t)
	first := f.createSessionAt(t.TempDir())
	second := f.createSessionAt(t.TempDir())

	if first.TranscriptPath() == second.TranscriptPath() {
		t.Fatalf("transcript パスが同じです: %s", first.TranscriptPath())
	}
	if !strings.Contains(first.TranscriptPath(), first.ID()) ||
		!strings.Contains(second.TranscriptPath(), second.ID()) {
		t.Errorf("transcript パスにセッション ID が含まれていません: %s / %s",
			first.TranscriptPath(), second.TranscriptPath())
	}
	if filepath.Dir(first.TranscriptPath()) == filepath.Dir(second.TranscriptPath()) {
		t.Error("セッションディレクトリが同じです")
	}

	// 片方への追記が他方へ混ざらない。
	if _, err := first.StartTurn(t.Context(), transcript.TextContent("一つ目")); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if got := len(readMessages(t, second)); got != 0 {
		t.Errorf("他セッションの transcript が %d 件になっています", got)
	}
}

func TestStartTurnSetsTitleAndProjection(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	longText := strings.Repeat("あ", 100)
	turn, err := s.StartTurn(ctx, transcript.TextContent(longText))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if turn.Seq != 1 || turn.Status != repository.TurnRunning {
		t.Errorf("turn = %+v", turn)
	}
	if title := s.Title(); len([]rune(title)) != 80 {
		t.Errorf("タイトルの長さ = %d, want 80 (%q)", len([]rune(title)), title)
	}
	record := f.record(t, s.ID())
	if record.Title == nil || *record.Title != s.Title() {
		t.Errorf("DB のタイトル = %v, want %q", record.Title, s.Title())
	}
	messages := f.messages(t, s.ID())
	if len(messages) != 1 || messages[0].Role != transcript.RoleUser || messages[0].Content != longText {
		t.Fatalf("messages 投影 = %+v", messages)
	}
	if messages[0].TurnID == nil || *messages[0].TurnID != turn.ID {
		t.Errorf("user メッセージの turn_id = %v, want %s", messages[0].TurnID, turn.ID)
	}

	// 2 ターン目はタイトルを上書きしない。
	if _, err := s.StartTurn(ctx, transcript.TextContent("二つ目")); err != nil {
		t.Fatalf("2 回目の StartTurn が失敗しました: %v", err)
	}
	if title := s.Title(); len([]rune(title)) != 80 {
		t.Errorf("2 ターン目でタイトルが変わりました: %q", title)
	}
}

func TestTitleIgnoresContextBlock(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	text := "<context>\n環境情報\n</context>\n\nバグを直す\n詳細は後で"
	if _, err := s.StartTurn(t.Context(), transcript.TextContent(text)); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if title := s.Title(); title != "バグを直す" {
		t.Errorf("タイトル = %q, want バグを直す", title)
	}
}

func TestValidExternalEditRebuildsProjection(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("最初のタスク"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	cost := 0.25
	if err := s.FinishTurn(ctx, turn.ID, session.TurnResult{
		Status: repository.TurnReplied,
		Usage:  session.Usage{PromptTokens: 10, CompletionTokens: 20, CostUSD: &cost, CostKnown: true},
	}); err != nil {
		t.Fatalf("FinishTurn が失敗しました: %v", err)
	}

	edited := []transcript.Message{
		userMessage("最初のタスク"),
		assistantMessage("外部編集で足した応答"),
		userMessage("追加の依頼"),
	}
	writeMessages(t, s, edited)

	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	if !result.Adopted || result.Recovered {
		t.Errorf("SyncResult = %+v, want Adopted のみ", result)
	}
	if result.Messages != len(edited) {
		t.Errorf("同期後の件数 = %d, want %d", result.Messages, len(edited))
	}

	// ファイルと送信内容と DB 投影が一致する（A19）。
	if got, want := mustMarshal(t, s.Messages()), mustMarshal(t, edited); got != want {
		t.Errorf("送信内容が編集版と一致しません:\n got: %s\nwant: %s", got, want)
	}
	rows := f.messages(t, s.ID())
	if len(rows) != len(edited) {
		t.Fatalf("messages 投影の件数 = %d, want %d", len(rows), len(edited))
	}
	for index, row := range rows {
		if row.Seq != index || row.Role != edited[index].Role || row.Content != edited[index].Content.Text() {
			t.Errorf("messages[%d] = %+v, want %+v", index, row, edited[index])
		}
	}

	// 既存ターンの利用量は保持し、新しい user 境界には done のターンを作る（A34）。
	turns := f.turns(t, s.ID())
	if len(turns) != 2 {
		t.Fatalf("ターン数 = %d, want 2", len(turns))
	}
	if turns[0].ID != turn.ID || turns[0].PromptTokens != 10 || turns[0].CompletionTokens != 20 ||
		turns[0].Status != repository.TurnReplied {
		t.Errorf("既存ターンが保持されていません: %+v", turns[0])
	}
	if turns[1].Status != repository.TurnDone || turns[1].Seq != 2 {
		t.Errorf("追加ターン = %+v, want seq=2 done", turns[1])
	}

	// ハッシュが更新され、再同期で再検出しない。
	record := f.record(t, s.ID())
	if record.TranscriptSHA256 == nil || *record.TranscriptSHA256 != fileHash(t, s) {
		t.Errorf("DB のハッシュが更新されていません: %v", record.TranscriptSHA256)
	}
	again, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("2 回目の Sync が失敗しました: %v", err)
	}
	if again.Adopted || again.Recovered {
		t.Errorf("再同期で再検出しました: %+v", again)
	}
}

// TestExternalEditKeepsUnsavedTail は A26 の表駆動テスト。
// モデルの編集と、ハーネスがメモリ上に追記した未保存の末尾項目が両方残ることを確認する。
func TestExternalEditKeepsUnsavedTail(t *testing.T) {
	editedBase := []transcript.Message{
		userMessage("タスク"),
		userMessage("モデルが追加した依頼"),
	}
	tests := []struct {
		name     string
		before   func(t *testing.T, s *session.Session, turnID string)
		edited   []transcript.Message
		after    func(t *testing.T, s *session.Session, turnID string)
		want     []transcript.Message
		adoption bool
	}{
		{
			name: "編集前に応答・編集後にツール結果を追記",
			before: func(t *testing.T, s *session.Session, turnID string) {
				s.Queue(turnID, toolCallMessage("call_1", "ls"))
			},
			edited: editedBase,
			after: func(t *testing.T, s *session.Session, turnID string) {
				s.Queue(turnID, toolResultMessage("call_1", "exit code: 0"))
			},
			want: []transcript.Message{
				editedBase[0], editedBase[1],
				toolCallMessage("call_1", "ls"), toolResultMessage("call_1", "exit code: 0"),
			},
			adoption: true,
		},
		{
			name: "応答とツール結果の両方を編集前に追記",
			before: func(t *testing.T, s *session.Session, turnID string) {
				s.Queue(turnID, toolCallMessage("call_1", "ls"))
				s.Queue(turnID, toolResultMessage("call_1", "exit code: 0"))
			},
			edited: editedBase,
			want: []transcript.Message{
				editedBase[0], editedBase[1],
				toolCallMessage("call_1", "ls"), toolResultMessage("call_1", "exit code: 0"),
			},
			adoption: true,
		},
		{
			name: "同期済み応答を含む編集の後にツール結果だけ追記",
			before: func(t *testing.T, s *session.Session, turnID string) {
				if _, err := s.Append(t.Context(), turnID, toolCallMessage("call_1", "ls")); err != nil {
					t.Fatalf("Append が失敗しました: %v", err)
				}
			},
			edited: []transcript.Message{
				editedBase[0], toolCallMessage("call_1", "ls"), editedBase[1],
			},
			after: func(t *testing.T, s *session.Session, turnID string) {
				s.Queue(turnID, toolResultMessage("call_1", "exit code: 0"))
			},
			want: []transcript.Message{
				editedBase[0], toolCallMessage("call_1", "ls"), editedBase[1],
				toolResultMessage("call_1", "exit code: 0"),
			},
			adoption: true,
		},
		{
			name:   "編集後にハーネスノートだけ追記",
			edited: editedBase,
			after: func(t *testing.T, s *session.Session, turnID string) {
				s.Queue(turnID, transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent("[turn 2] context 1.0k tokens")})
			},
			want: []transcript.Message{
				editedBase[0], editedBase[1],
				{Role: transcript.RoleUser, Content: transcript.TextContent("[turn 2] context 1.0k tokens")},
			},
			adoption: true,
		},
		{
			name:     "未保存末尾項目なしの編集のみ",
			edited:   editedBase,
			want:     editedBase,
			adoption: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			s := f.createSession()
			ctx := t.Context()
			turn, err := s.StartTurn(ctx, transcript.TextContent("タスク"))
			if err != nil {
				t.Fatalf("StartTurn が失敗しました: %v", err)
			}
			if tt.before != nil {
				tt.before(t, s, turn.ID)
			}
			writeMessages(t, s, tt.edited)
			if tt.after != nil {
				tt.after(t, s, turn.ID)
			}

			result, err := s.Sync(ctx)
			if err != nil {
				t.Fatalf("Sync が失敗しました: %v", err)
			}
			if result.Adopted != tt.adoption || result.Recovered || result.Notified {
				t.Errorf("SyncResult = %+v, want Adopted=%v のみ", result, tt.adoption)
			}

			if got, want := mustMarshal(t, readMessages(t, s)), mustMarshal(t, tt.want); got != want {
				t.Errorf("編集内容と未保存末尾項目の両方が残っていません:\n got: %s\nwant: %s", got, want)
			}
			rows := f.messages(t, s.ID())
			if len(rows) != len(tt.want) {
				t.Fatalf("messages 投影の件数 = %d, want %d", len(rows), len(tt.want))
			}
			for index, row := range rows {
				if row.Seq != index || row.Role != tt.want[index].Role {
					t.Errorf("messages[%d] = %+v, want role=%s", index, row, tt.want[index].Role)
				}
			}
		})
	}
}

func TestCorruptJSONRestoresLastGoodAndTail(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("タスク"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	s.Queue(turn.ID, assistantMessage("今ターンの未保存応答"))
	if err := os.WriteFile(s.TranscriptPath(), []byte(`[{"role":"user",`), 0o600); err != nil {
		t.Fatalf("transcript の破損書き込みに失敗しました: %v", err)
	}

	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	if !result.Recovered || !result.Notified || result.Adopted {
		t.Errorf("SyncResult = %+v, want Recovered+Notified", result)
	}

	messages := readMessages(t, s)
	if len(messages) != 3 {
		t.Fatalf("復元後の件数 = %d, want 3: %+v", len(messages), messages)
	}
	if messages[0].Content.Text() != "タスク" || messages[1].Content.Text() != "今ターンの未保存応答" {
		t.Errorf("last-good＋未保存末尾項目になっていません: %+v", messages)
	}
	if !transcript.IsNote(messages[2]) || !strings.HasPrefix(messages[2].Content.Text(), "[harness]") {
		t.Errorf("[harness] 通知がありません: %+v", messages[2])
	}

	// DB 投影とハッシュも復元内容に更新される。
	if rows := f.messages(t, s.ID()); len(rows) != len(messages) {
		t.Errorf("messages 投影の件数 = %d, want %d", len(rows), len(messages))
	}
	if record := f.record(t, s.ID()); record.TranscriptSHA256 == nil || *record.TranscriptSHA256 != fileHash(t, s) {
		t.Errorf("ハッシュが復元内容に更新されていません")
	}

	// 復元後は再検出しない（通知は 1 回だけ）。
	before := mustMarshal(t, readMessages(t, s))
	again, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("2 回目の Sync が失敗しました: %v", err)
	}
	if again.Recovered || again.Notified {
		t.Errorf("復元後に再検出しました: %+v", again)
	}
	if after := mustMarshal(t, readMessages(t, s)); after != before {
		t.Errorf("復元後の再同期でファイルが変わりました:\n before: %s\n after: %s", before, after)
	}
}

func TestMissingTranscriptRestoresFromLastGood(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()
	if _, err := s.StartTurn(ctx, transcript.TextContent("タスク")); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if err := os.Remove(s.TranscriptPath()); err != nil {
		t.Fatalf("transcript の削除に失敗しました: %v", err)
	}

	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	if !result.Recovered || !result.Notified {
		t.Errorf("SyncResult = %+v, want Recovered+Notified", result)
	}
	messages := readMessages(t, s)
	if len(messages) != 2 || messages[0].Content.Text() != "タスク" {
		t.Fatalf("復元内容 = %+v", messages)
	}
	if !strings.Contains(messages[1].Content.Text(), "見つからなかった") {
		t.Errorf("通知文 = %q", messages[1].Content.Text())
	}
	if rows := f.messages(t, s.ID()); len(rows) != 2 {
		t.Errorf("messages 投影の件数 = %d, want 2", len(rows))
	}
}

func TestSchemaInvalidTranscriptRestores(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{name: "トップレベルがオブジェクト", data: `{}`},
		{name: "role 欠落", data: `[{"content":"x"}]`},
		{name: "未知の role", data: `[{"role":"system","content":"x"}]`},
		{name: "tool_call_id 欠落", data: `[{"role":"tool","content":"x"}]`},
		{name: "user の空 content", data: `[{"role":"user","content":""}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			s := f.createSession()
			ctx := t.Context()
			if _, err := s.StartTurn(ctx, transcript.TextContent("タスク")); err != nil {
				t.Fatalf("StartTurn が失敗しました: %v", err)
			}
			if err := os.WriteFile(s.TranscriptPath(), []byte(tt.data), 0o600); err != nil {
				t.Fatalf("transcript の書き換えに失敗しました: %v", err)
			}

			result, err := s.Sync(ctx)
			if err != nil {
				t.Fatalf("Sync が失敗しました: %v", err)
			}
			if !result.Recovered || !result.Notified {
				t.Errorf("SyncResult = %+v, want Recovered+Notified", result)
			}
			messages := readMessages(t, s)
			notes := 0
			for _, message := range messages {
				if transcript.IsNote(message) && strings.HasPrefix(message.Content.Text(), "[harness]") {
					notes++
				}
			}
			if notes != 1 {
				t.Errorf("[harness] 通知の数 = %d, want 1: %+v", notes, messages)
			}
			if len(f.messages(t, s.ID())) != len(messages) {
				t.Errorf("DB 投影が復元内容と一致しません")
			}
		})
	}
}

func TestHarnessNotesAreNotTurnBoundaries(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	first, err := s.StartTurn(ctx, transcript.TextContent("一つ目の依頼"))
	if err != nil {
		t.Fatalf("1 回目の StartTurn が失敗しました: %v", err)
	}
	if err := s.FinishTurn(ctx, first.ID, session.TurnResult{
		Status: repository.TurnReplied,
		Usage:  session.Usage{PromptTokens: 10, CompletionTokens: 20, CostKnown: true},
	}); err != nil {
		t.Fatalf("1 回目の FinishTurn が失敗しました: %v", err)
	}
	second, err := s.StartTurn(ctx, transcript.TextContent("二つ目の依頼"))
	if err != nil {
		t.Fatalf("2 回目の StartTurn が失敗しました: %v", err)
	}
	if err := s.FinishTurn(ctx, second.ID, session.TurnResult{
		Status: repository.TurnReplied,
		Usage:  session.Usage{PromptTokens: 30, CompletionTokens: 40, CostKnown: true},
	}); err != nil {
		t.Fatalf("2 回目の FinishTurn が失敗しました: %v", err)
	}

	// ステータス行とハーネスノートを user メッセージとして挟み込む外部編集。
	writeMessages(t, s, []transcript.Message{
		userMessage("一つ目の依頼"),
		{Role: transcript.RoleUser, Content: transcript.TextContent("[turn 2] context 1.0k tokens")},
		userMessage("二つ目の依頼"),
		{Role: transcript.RoleUser, Content: transcript.TextContent("[harness] 上限に近づいています")},
	})

	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	if !result.Adopted {
		t.Fatalf("外部編集が採用されていません: %+v", result)
	}

	turns := f.turns(t, s.ID())
	if len(turns) != 2 {
		t.Fatalf("ターン数 = %d, want 2（ノートを境界に数えていない）", len(turns))
	}
	if turns[0].ID != first.ID || turns[0].PromptTokens != 10 || turns[0].CompletionTokens != 20 {
		t.Errorf("1 ターン目の利用量がずれています: %+v", turns[0])
	}
	if turns[1].ID != second.ID || turns[1].PromptTokens != 30 || turns[1].CompletionTokens != 40 {
		t.Errorf("2 ターン目の利用量がずれています: %+v", turns[1])
	}

	rows := f.messages(t, s.ID())
	if len(rows) != 4 {
		t.Fatalf("messages 投影の件数 = %d, want 4", len(rows))
	}
	wantTurns := []string{first.ID, first.ID, second.ID, second.ID}
	for index, row := range rows {
		if row.TurnID == nil || *row.TurnID != wantTurns[index] {
			t.Errorf("messages[%d] の turn_id = %v, want %s", index, row.TurnID, wantTurns[index])
		}
	}
}

func TestAttachmentMessageIDIsRelinked(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	attachment := repository.Attachment{
		ID:         "att-1",
		SessionID:  s.ID(),
		Kind:       "image",
		Filename:   "image.png",
		MIME:       "image/png",
		SizeBytes:  128,
		SHA256:     "abc",
		StorageKey: "attachments/image.png",
		CreatedAt:  time.Now(),
	}
	if err := f.repos.Attachments.Create(ctx, attachment); err != nil {
		t.Fatalf("添付の作成に失敗しました: %v", err)
	}

	content := transcript.PartsContent(
		transcript.Part{Type: "text", Text: "この画像を説明して"},
		transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{URL: "attachment://att-1", Detail: "auto"}},
	)
	if _, err := s.StartTurn(ctx, content); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	rows := f.messages(t, s.ID())
	if len(rows) != 1 {
		t.Fatalf("messages 投影の件数 = %d, want 1", len(rows))
	}
	stored, err := f.repos.Attachments.Get(ctx, "att-1")
	if err != nil {
		t.Fatalf("添付の取得に失敗しました: %v", err)
	}
	if stored.MessageID == nil || *stored.MessageID != rows[0].ID {
		t.Fatalf("初回の message_id = %v, want %d", stored.MessageID, rows[0].ID)
	}

	// 外部編集で配列が作り直されても再対応付けされる。
	writeMessages(t, s, []transcript.Message{
		{Role: transcript.RoleUser, Content: content},
		assistantMessage("説明します"),
	})
	if _, err := s.Sync(ctx); err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	rows = f.messages(t, s.ID())
	stored, err = f.repos.Attachments.Get(ctx, "att-1")
	if err != nil {
		t.Fatalf("添付の取得に失敗しました: %v", err)
	}
	if stored.MessageID == nil || *stored.MessageID != rows[0].ID {
		t.Errorf("再構築後の message_id = %v, want %d", stored.MessageID, rows[0].ID)
	}

	// 参照が消えたら NULL に戻る。
	writeMessages(t, s, []transcript.Message{userMessage("テキストだけ"), assistantMessage("はい")})
	if _, err := s.Sync(ctx); err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	stored, err = f.repos.Attachments.Get(ctx, "att-1")
	if err != nil {
		t.Fatalf("添付の取得に失敗しました: %v", err)
	}
	if stored.MessageID != nil {
		t.Errorf("参照の無い添付の message_id = %v, want nil", stored.MessageID)
	}
}

func TestInterruptCompletesToolCalls(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, turn.ID, toolCallMessage("call_1", "sleep 30")); err != nil {
		t.Fatalf("Append が失敗しました: %v", err)
	}

	if err := s.Interrupt(ctx, turn.ID, "利用者が停止しました"); err != nil {
		t.Fatalf("Interrupt が失敗しました: %v", err)
	}

	messages := readMessages(t, s)
	last := messages[len(messages)-1]
	if last.Role != transcript.RoleTool || last.ToolCallID != "call_1" ||
		last.Content.Text() != session.InterruptedToolResult {
		t.Errorf("補完されたツール結果 = %+v", last)
	}

	stored, err := f.repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.EndedAt == nil {
		t.Errorf("中断後のターン = %+v", stored)
	}
	if stored.Error == nil || *stored.Error != "利用者が停止しました" {
		t.Errorf("中断理由 = %v", stored.Error)
	}

	rows := f.messages(t, s.ID())
	if rows[len(rows)-1].Role != transcript.RoleTool || rows[len(rows)-1].TurnID == nil ||
		*rows[len(rows)-1].TurnID != turn.ID {
		t.Errorf("messages 投影のツール結果 = %+v", rows[len(rows)-1])
	}
}

// TestOpenRepairsInterleavedToolResult は、ツール呼び出しと結果の間にノートが
// 挟まった transcript をハッシュ一致の高速パスで開いたときに、結果の後ろへ直すことを確認する。
//
// Open の高速パスの修正を確かめるため、transcript_hash は壊れたファイルのものに
// 合わせておく。外部編集として採用する経路（Sync）を通ると、この修正が無くても
// 正規化されてしまい、テストにならない。
func TestOpenRepairsInterleavedToolResult(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	// 中断ノートが結果より先に入った壊れた並びを作る。
	broken := []transcript.Message{
		{Role: transcript.RoleUser, Content: transcript.TextContent("<context></context>\n\n実行して")},
		toolCallMessage("call_1", "sleep 30"),
		{Role: transcript.RoleUser, Content: transcript.TextContent("[harness] 利用者の停止操作でターンを中断しました。")},
		toolResultMessage("call_1", session.InterruptedToolResult),
	}
	writeMessages(t, s, broken)
	if err := f.repos.Sessions.SetTranscriptHash(ctx, s.ID(), fileHash(t, s), time.Now()); err != nil {
		t.Fatalf("transcript_hash の書き換えに失敗しました: %v", err)
	}

	// 別の接続として開き直す（起動時と同じ読み込み経路）。
	reopened, err := f.manager.Open(ctx, s.ID())
	if err != nil {
		t.Fatalf("再オープンに失敗しました: %v", err)
	}
	assertNoteAfterToolResult(t, "ファイル", readMessages(t, reopened))
	assertNoteAfterToolResult(t, "メモリ上", reopened.Messages())

	// DB 投影も直った並びに作り直されている。
	rows := f.messages(t, s.ID())
	if len(rows) != len(broken) {
		t.Fatalf("投影の件数 = %d, want %d", len(rows), len(broken))
	}
	if rows[2].Role != transcript.RoleTool || rows[3].Role != transcript.RoleUser {
		t.Errorf("投影の並び = %q, %q, want tool, user", rows[2].Role, rows[3].Role)
	}
}

// assertNoteAfterToolResult は、[harness] ノートがツール結果より後ろにあることを確認する。
func assertNoteAfterToolResult(t *testing.T, label string, messages []transcript.Message) {
	t.Helper()
	lastTool := -1
	note := -1
	for index, message := range messages {
		if message.Role == transcript.RoleTool {
			lastTool = index
		}
		if note < 0 && strings.HasPrefix(message.Content.Text(), "[harness] ") {
			note = index
		}
	}
	if note < 0 || lastTool < 0 {
		t.Fatalf("%s: ノートかツール結果がありません: %+v", label, messages)
	}
	if note < lastTool {
		t.Errorf("%s: ノート（%d 番目）がツール結果（%d 番目）より前に残っています", label, note, lastTool)
	}
}

func TestRecoverRunningTurnsAfterRestart(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()

	turn, err := s.StartTurn(ctx, transcript.TextContent("実行して"))
	if err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, turn.ID, toolCallMessage("call_1", "sleep 60")); err != nil {
		t.Fatalf("Append が失敗しました: %v", err)
	}

	// サーバ再起動を模して、同じ DB を新しい接続と Manager で開く。
	restarted, err := db.Open(f.cfg.DB.Path)
	if err != nil {
		t.Fatalf("再起動側の DB オープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	repos := repository.New(restarted)
	manager, err := session.NewManager(f.cfg, repos, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("再起動側の Manager 作成に失敗しました: %v", err)
	}

	report, err := manager.RecoverRunning(ctx)
	if err != nil {
		t.Fatalf("RecoverRunning が失敗しました: %v", err)
	}
	if report.Turns != 1 || report.Sessions != 1 || len(report.Warnings) != 0 {
		t.Errorf("RecoveryReport = %+v", report)
	}

	running, err := repos.Turns.ListByStatus(ctx, repository.TurnRunning)
	if err != nil {
		t.Fatalf("running ターンの取得に失敗しました: %v", err)
	}
	if len(running) != 0 {
		t.Errorf("running ターンが残っています: %+v", running)
	}

	stored, err := repos.Turns.Get(ctx, turn.ID)
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnError || stored.EndedAt == nil {
		t.Errorf("再起動後のターン = %+v", stored)
	}

	messages := readMessages(t, s)
	last := messages[len(messages)-1]
	if last.Role != transcript.RoleTool || last.ToolCallID != "call_1" {
		t.Errorf("再起動後の補完結果 = %+v", last)
	}
	if !strings.Contains(last.Content.Text(), "interrupted") {
		t.Errorf("補完結果の本文 = %q", last.Content.Text())
	}
	rows, err := repos.Messages.ListBySession(ctx, s.ID())
	if err != nil {
		t.Fatalf("messages の取得に失敗しました: %v", err)
	}
	if len(rows) != len(messages) {
		t.Errorf("transcript と DB 投影の件数が違います: %d / %d", len(messages), len(rows))
	}
}

func TestInjectionCloseIsAtomicAndCanReopen(t *testing.T) {
	f := newFixture(t)
	sess := f.createSession()
	sess.OpenInjectionFor("test-turn")
	if err := sess.Inject(transcript.TextContent("queued")); err != nil {
		t.Fatalf("Inject: %v", err)
	}
	if sess.CloseInjection() {
		t.Fatal("未消費の差込があるため CloseInjection は false を返すべきです")
	}
	if err := sess.Inject(transcript.TextContent("closed")); !errors.Is(err, session.ErrInjectionClosed) {
		t.Fatalf("閉鎖後のInject = %v, want ErrInjectionClosed", err)
	}
	if got := sess.TakeInjectedItems(); len(got) != 1 || got[0].Content.Text() != "queued" {
		t.Fatalf("TakeInjectedItems = %+v, want queued のみ", got)
	}
	if !sess.CloseInjection() {
		t.Fatal("差込消費後のCloseInjection は true を返すべきです")
	}
	sess.OpenInjectionFor("test-turn")
	if err := sess.Inject(transcript.TextContent("reopened")); err != nil {
		t.Fatalf("再開後Inject: %v", err)
	}
	sess.CloseInjectionAndDiscard()
	if got := sess.TakeInjectedItems(); len(got) != 0 {
		t.Fatalf("CloseInjectionAndDiscard後に差込が残っています: %+v", got)
	}
	sess.OpenInjectionFor("next-turn")
	if err := sess.InjectWithID("same-id", transcript.TextContent("次ターン")); err != nil {
		t.Fatalf("新ターンでIDを再利用できません: %v", err)
	}
}

func TestListRenameTrashAndExactID(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	first := f.createSessionAt(t.TempDir())
	second := f.createSessionAt(t.TempDir())

	summaries, err := f.manager.List(ctx)
	if err != nil {
		t.Fatalf("List が失敗しました: %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("一覧の件数 = %d, want 2", len(summaries))
	}

	if exists, err := f.manager.Exists(ctx, first.ID()); err != nil || !exists {
		t.Errorf("完全一致の Exists = %v, %v", exists, err)
	}
	// 短縮 ID では解決できない（完全一致のみ）。
	if _, err := f.manager.Rename(ctx, first.ID()[:8], " 新しいタイトル "); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("短縮 ID の Rename err = %v, want ErrNotFound", err)
	}

	if _, err := f.manager.Rename(ctx, first.ID(), " 新しいタイトル "); err != nil {
		t.Fatalf("Rename が失敗しました: %v", err)
	}
	if record := f.record(t, first.ID()); record.Title == nil || *record.Title != "新しいタイトル" {
		t.Errorf("Rename 後のタイトル = %v", record.Title)
	}

	if _, err := f.manager.Trash(ctx, second.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	if _, err := os.Stat(second.Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("削除済みセッションディレクトリが残っています: %v", err)
	}
	trashed := filepath.Join(f.cfg.Home, "trash", second.ID())
	if _, err := os.Stat(trashed); err != nil {
		t.Errorf("trash 先にディレクトリがありません: %v", err)
	}
	if record := f.record(t, second.ID()); record.DeletedAt == nil {
		t.Error("deleted_at が設定されていません")
	}
	summaries, err = f.manager.List(ctx)
	if err != nil {
		t.Fatalf("List が失敗しました: %v", err)
	}
	if len(summaries) != 1 || summaries[0].ID != first.ID() {
		t.Errorf("削除後の一覧 = %+v", summaries)
	}
	if exists, err := f.manager.Exists(ctx, second.ID()); err != nil || exists {
		t.Errorf("削除済みの Exists = %v, %v", exists, err)
	}
	if _, err := f.manager.Open(ctx, second.ID()); !errors.Is(err, session.ErrTrashed) {
		t.Errorf("削除済みの Open err = %v, want ErrTrashed", err)
	}
}

func TestSyncWithoutChangesIsNoop(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()
	if _, err := s.StartTurn(ctx, transcript.TextContent("タスク")); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}

	before := f.messages(t, s.ID())
	hashBefore := fileHash(t, s)
	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("Sync が失敗しました: %v", err)
	}
	if result.Adopted || result.Recovered || result.Messages != 1 {
		t.Errorf("SyncResult = %+v", result)
	}
	after := f.messages(t, s.ID())
	if len(after) != len(before) || after[0].ID != before[0].ID {
		t.Errorf("変化の無い同期で messages が作り直されました: %+v -> %+v", before, after)
	}
	if fileHash(t, s) != hashBefore {
		t.Error("変化の無い同期でハッシュが変わりました")
	}
}

func TestSyncRetriesProjectionWithoutDuplicatingPending(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	ctx := t.Context()
	if _, err := s.StartTurn(ctx, transcript.TextContent("タスク")); err != nil {
		t.Fatalf("StartTurn が失敗しました: %v", err)
	}

	const createTrigger = `CREATE TRIGGER fail_message_insert
		BEFORE INSERT ON messages
		BEGIN SELECT RAISE(ABORT, 'forced projection failure'); END`
	if _, err := f.database.ExecContext(ctx, createTrigger); err != nil {
		t.Fatalf("失敗用トリガーの作成に失敗しました: %v", err)
	}
	if _, err := s.Append(ctx, "", assistantMessage("未保存の応答")); err == nil {
		t.Fatal("DB 投影を失敗させたにもかかわらず Append が成功しました")
	}
	if _, err := f.database.ExecContext(ctx, "DROP TRIGGER fail_message_insert"); err != nil {
		t.Fatalf("失敗用トリガーの削除に失敗しました: %v", err)
	}

	result, err := s.Sync(ctx)
	if err != nil {
		t.Fatalf("投影再試行が失敗しました: %v", err)
	}
	if result.Adopted || result.Messages != 2 {
		t.Errorf("SyncResult = %+v, want Adopted=false Messages=2", result)
	}

	assertSingleAssistant := func(messages []transcript.Message) {
		t.Helper()
		count := 0
		for _, message := range messages {
			if message.Role == transcript.RoleAssistant && message.Content.Text() == "未保存の応答" {
				count++
			}
		}
		if count != 1 {
			t.Errorf("未保存の応答の件数 = %d, want 1", count)
		}
	}
	assertSingleAssistant(readMessages(t, s))

	projected := f.messages(t, s.ID())
	if len(projected) != 2 {
		t.Fatalf("messages 投影の件数 = %d, want 2", len(projected))
	}
	assistantCount := 0
	for _, row := range projected {
		if row.Role == string(transcript.RoleAssistant) && row.Content == "未保存の応答" {
			assistantCount++
		}
	}
	if assistantCount != 1 {
		t.Errorf("messages 投影の未保存の応答の件数 = %d, want 1", assistantCount)
	}

	record := f.record(t, s.ID())
	if record.TranscriptSHA256 == nil || *record.TranscriptSHA256 != fileHash(t, s) {
		t.Error("再同期後に DB の transcript ハッシュが一致していません")
	}
}

func TestExistsExactID(t *testing.T) {
	f := newFixture(t)
	s := f.createSession()
	if exists, err := f.manager.Exists(t.Context(), s.ID()); err != nil || !exists {
		t.Errorf("完全一致の Exists = %v, %v", exists, err)
	}
	// 短縮 ID・空 ID では解決できない（完全一致のみ）。
	if exists, err := f.manager.Exists(t.Context(), s.ID()[:12]); err != nil || exists {
		t.Errorf("短縮 ID の Exists = %v, %v", exists, err)
	}
	if exists, err := f.manager.Exists(t.Context(), ""); err != nil || exists {
		t.Errorf("空 ID の Exists = %v, %v", exists, err)
	}
}

// mustRead はファイルを読む。
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ファイルの読み込みに失敗しました: %s: %v", path, err)
	}
	return data
}

// mustMarshal は比較用にメッセージ配列を JSON 文字列へ変換する。
func mustMarshal(t *testing.T, messages []transcript.Message) string {
	t.Helper()
	data, err := transcript.Marshal(messages)
	if err != nil {
		t.Fatalf("Marshal が失敗しました: %v", err)
	}
	return string(data)
}
