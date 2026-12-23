package chat

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"freeman/internal/config"
	"freeman/internal/db"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
)

// expiredTrashFixture は起動時期限切れ purge のテスト用に Service を組み立てる。
type expiredTrashFixture struct {
	t        *testing.T
	cfg      *config.Config
	database *sql.DB
	repos    *repository.Repos
	sessions *session.Manager
	service  *Service
	cwd      string
}

func newExpiredTrashFixture(t *testing.T) *expiredTrashFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfgValue := config.Defaults(home)
	cfg := &cfgValue
	cfg.ConfigPath = filepath.Join(home, config.ConfigFileName)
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
	models := provider.NewModelsStoreDB(database)
	runs := run.New(run.Options{Base: context.Background(), MaxConcurrent: 1, Logger: logger})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = runs.Finalize(ctx)
	})
	service := &Service{
		cfg: cfg, sessions: manager, repos: repos, models: models, runs: runs, logger: logger,
	}
	return &expiredTrashFixture{
		t: t, cfg: cfg, database: database, repos: repos, sessions: manager, service: service,
		cwd: t.TempDir(),
	}
}

// writeActionRun は一時セッションに紐づく実行レコードを 1 件作る。
func (f *expiredTrashFixture) writeActionRun(parentID, ephemeralID string) string {
	f.t.Helper()
	id := "act_" + ephemeralID[len(ephemeralID)-8:]
	if err := f.repos.ActionRuns.Create(f.t.Context(), repository.ActionRun{
		ID: id, ParentSessionID: parentID, EphemeralSessionID: ephemeralID,
		Action: "git_status", Title: "実行結果", Status: repository.ActionRunCompleted,
		ResultText: "ok", CostKnown: true, CreatedAt: time.Now(),
	}); err != nil {
		f.t.Fatalf("実行レコードの作成に失敗しました: %v", err)
	}
	return id
}

// TestSweepExpiredTrashPurgesExpiredAndKeepsRecent は期限切れだけが消え、期限内は残ることを固定する。
func TestSweepExpiredTrashPurgesExpiredAndKeepsRecent(t *testing.T) {
	f := newExpiredTrashFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.TrashRetentionDays = 30

	oldSession, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("古いセッションの作成に失敗しました: %v", err)
	}
	recentSession, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("新しいセッションの作成に失敗しました: %v", err)
	}
	now := time.Now()
	if err := f.repos.Sessions.Trash(ctx, oldSession.ID(), now.Add(-40*24*time.Hour)); err != nil {
		t.Fatalf("古いセッションの Trash に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.Trash(ctx, recentSession.ID(), now.Add(-24*time.Hour)); err != nil {
		t.Fatalf("新しいセッションの Trash に失敗しました: %v", err)
	}

	purged, err := f.service.SweepExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("SweepExpiredTrash が失敗しました: %v", err)
	}
	if purged.Sessions != 1 {
		t.Errorf("purge 件数 = %d, want 1（期限切れの古い方のみ）", purged.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, oldSession.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("期限切れの古いセッションが残っています: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", oldSession.ID())); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("期限切れの古いセッションの trash が残っています: %v", err)
	}
	if _, err := f.repos.Sessions.Get(ctx, recentSession.ID()); err != nil {
		t.Errorf("期限内の新しいセッションが消えています: %v", err)
	}
}

// TestSweepExpiredTrashDisabledWhenDaysZero は保持日数 0 では何もしないことを固定する。
func TestSweepExpiredTrashDisabledWhenDaysZero(t *testing.T) {
	f := newExpiredTrashFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.TrashRetentionDays = 0

	sess, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	if _, err := f.sessions.Trash(ctx, sess.ID()); err != nil {
		t.Fatalf("Trash に失敗しました: %v", err)
	}

	purged, err := f.service.SweepExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("SweepExpiredTrash が失敗しました: %v", err)
	}
	if purged.Sessions != 0 {
		t.Errorf("purge 件数 = %d, want 0（保持日数 0 は無効）", purged.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, sess.ID()); err != nil {
		t.Errorf("保持日数 0 なのにセッションが消えています: %v", err)
	}
}

// TestSweepExpiredTrashRemovesEphemeralAndActionRuns は一時セッションの物理削除で
// 紐づく action_runs も CASCADE で消えることを固定する（決定事項 8）。
func TestSweepExpiredTrashRemovesEphemeralAndActionRuns(t *testing.T) {
	f := newExpiredTrashFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.TrashRetentionDays = 30

	parent, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	ephemeral, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	runID := f.writeActionRun(parent.ID(), ephemeral.ID())
	if err := f.repos.Sessions.Trash(ctx, ephemeral.ID(), time.Now().Add(-40*24*time.Hour)); err != nil {
		t.Fatalf("一時セッションの Trash に失敗しました: %v", err)
	}

	purged, err := f.service.SweepExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("SweepExpiredTrash が失敗しました: %v", err)
	}
	if purged.Sessions != 1 {
		t.Errorf("purge 件数 = %d, want 1（期限切れの一時セッション）", purged.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, ephemeral.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("一時セッションの行が残っています: %v", err)
	}
	if _, err := f.repos.ActionRuns.Get(ctx, runID); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("action_runs の行が残っています（CASCADE で消えるはず）: %v", err)
	}
}

// TestSweepExpiredTrashCompactsOnlyWhenPurged は物理削除 0 件の回では VACUUM を呼ばず、
// 1 件以上の回は呼ぶことを固定する（決定事項 10）。
func TestSweepExpiredTrashCompactsOnlyWhenPurged(t *testing.T) {
	f := newExpiredTrashFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.TrashRetentionDays = 30

	calls := 0
	original := compactDB
	compactDB = func(ctx context.Context, database *sql.DB) error {
		calls++
		return nil
	}
	t.Cleanup(func() { compactDB = original })

	// 物理削除 0 件の回。
	if _, err := f.service.SweepExpiredTrash(ctx); err != nil {
		t.Fatalf("SweepExpiredTrash（0 件）が失敗しました: %v", err)
	}
	if calls != 0 {
		t.Errorf("物理削除 0 件で VACUUM が %d 回呼ばれています", calls)
	}

	// 期限切れを 1 件作って再実行。
	sess, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.Trash(ctx, sess.ID(), time.Now().Add(-40*24*time.Hour)); err != nil {
		t.Fatalf("Trash に失敗しました: %v", err)
	}
	purged, err := f.service.SweepExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("SweepExpiredTrash（1 件）が失敗しました: %v", err)
	}
	if purged.Sessions != 1 {
		t.Fatalf("purge 件数 = %d, want 1", purged.Sessions)
	}
	if calls != 1 {
		t.Errorf("物理削除 1 件の回の VACUUM 呼び出し = %d, want 1", calls)
	}
}

// TestClampTrashRetentionDays は保持日数の頭打ちで期間計算がオーバーフローしないことを固定する。
//
// time.Duration の積算は約 10.6 万日で溢れ、基準日時が未来になって全件が消えうる。
func TestClampTrashRetentionDays(t *testing.T) {
	tests := []struct {
		name string
		in   int
		want int
	}{
		{name: "0 は無効のまま", in: 0, want: 0},
		{name: "負数は 0", in: -5, want: 0},
		{name: "通常値はそのまま", in: 30, want: 30},
		{name: "上限ちょうど", in: maxTrashRetentionDays, want: maxTrashRetentionDays},
		{name: "上限超過はクランプ", in: 1_000_000, want: maxTrashRetentionDays},
	}
	for _, tt := range tests {
		if got := clampTrashRetentionDays(tt.in); got != tt.want {
			t.Errorf("%s: clamp=%d, want %d", tt.name, got, tt.want)
		}
	}
	// 固定時刻で、上限ちょうどの日数が基準より前になることを確かめる（実時間非依存）。
	fixed := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if got := trashRetentionCutoff(fixed, maxTrashRetentionDays); !got.Before(fixed) {
		t.Errorf("上限ちょうどの基準日時 = %v, 固定時刻より前ではありません", got)
	}
	// 極端な日数でもクランプされ、基準は必ず過去になる。
	if got := trashRetentionCutoff(fixed, 1_000_000); !got.Before(fixed) {
		t.Errorf("極端な日数の基準日時 = %v, 固定時刻より前ではありません", got)
	}
}

// TestSweepExpiredTrashKeepsAlmostExpired は期限直前（29 日 23 時間）は
// まだ残ることを固定する。
func TestSweepExpiredTrashKeepsAlmostExpired(t *testing.T) {
	f := newExpiredTrashFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.TrashRetentionDays = 30

	recent, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.Trash(ctx, recent.ID(), time.Now().Add(-(30*24-1)*time.Hour)); err != nil {
		t.Fatalf("Trash に失敗しました: %v", err)
	}
	purged, err := f.service.SweepExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("SweepExpiredTrash が失敗しました: %v", err)
	}
	if purged.Sessions != 0 {
		t.Errorf("purge 件数 = %d, want 0（29 日 23 時間は残る）", purged.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, recent.ID()); err != nil {
		t.Errorf("期限内のセッションが消えています: %v", err)
	}
}

// TestSweepExpiredTrashCompactFailureDoesNotFail は VACUUM の失敗が
// 掃除全体の失敗にならないことを固定する（起動を止めない）。
func TestSweepExpiredTrashCompactFailureDoesNotFail(t *testing.T) {
	f := newExpiredTrashFixture(t)
	ctx := t.Context()
	f.cfg.SessionRetention.TrashRetentionDays = 30

	original := compactDB
	compactDB = func(context.Context, *sql.DB) error { return errors.New("VACUUM に失敗しました") }
	t.Cleanup(func() { compactDB = original })

	sess, err := f.sessions.Create(ctx, session.CreateInput{
		CWD: f.cwd, Provider: "opencode-go", Model: "kimi-k3",
	})
	if err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.Trash(ctx, sess.ID(), time.Now().Add(-40*24*time.Hour)); err != nil {
		t.Fatalf("Trash に失敗しました: %v", err)
	}
	purged, err := f.service.SweepExpiredTrash(ctx)
	if err != nil {
		t.Fatalf("VACUUM 失敗で SweepExpiredTrash が error を返しました: %v", err)
	}
	// 物理削除自体は完了している。
	if purged.Sessions != 1 {
		t.Errorf("purge 件数 = %d, want 1", purged.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, sess.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("セッションの行が残っています: %v", err)
	}
}
