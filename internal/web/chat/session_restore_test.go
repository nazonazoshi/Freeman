package chat_test

import (
	"errors"
	"testing"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/config"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/web/chat"
)

// TestRestoreSessionEvictsOldest は上限超過時に最古（実行中を除く）が押し出されることを固定する。
func TestRestoreSessionEvictsOldest(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()

	// cwd は fixture 共通。タイトルを付けておき一覧でも確認できるようにする。
	oldest := f.createSession("model-a")
	middle := f.createSession("model-a")
	if err := f.repos.Sessions.Rename(ctx, oldest.ID(), "最古のセッション", time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if err := f.repos.Sessions.Rename(ctx, middle.ID(), "真ん中のセッション", time.Now().Add(-1*time.Hour)); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	// updated_at は Rename の now で揃ってしまうため、古い順を確定させる。
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}

	// 実行中ターン行を最古へ付け、押し出しから除外されることを確認する。
	if err := f.repos.Turns.Create(ctx, repository.Turn{
		ID: "turn-running-oldest", SessionID: oldest.ID(), Seq: 1,
		UserText: "テスト", Status: repository.TurnRunning, StartedAt: time.Now(),
	}); err != nil {
		t.Fatalf("Turns.Create: %v", err)
	}

	target := f.createSession("model-a")
	if err := f.repos.Sessions.Rename(ctx, target.ID(), "復元対象", time.Now()); err != nil {
		t.Fatalf("Rename target: %v", err)
	}
	if _, err := f.sessions.Trash(ctx, target.ID()); err != nil {
		t.Fatalf("Trash: %v", err)
	}

	// 上限 2（保持中 2 件）で復元すると 1 件押し出されるはずだが、
	// 最古は実行中のためスキップされ、真ん中が押し出される。
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2

	preview, err := f.service.RestorePreview(ctx, target.ID())
	if err != nil {
		t.Fatalf("RestorePreview: %v", err)
	}
	if preview.EvictCount != 1 {
		t.Errorf("プレビューの押し出し件数 = %d, want 1", preview.EvictCount)
	}
	if preview.TargetCWD != f.cwd {
		t.Errorf("プレビューの target_cwd = %q, want %q", preview.TargetCWD, f.cwd)
	}

	result, err := f.service.RestoreSession(ctx, target.ID())
	if err != nil {
		t.Fatalf("RestoreSession: %v", err)
	}
	if result.Evicted != 1 {
		t.Errorf("押し出し件数 = %d, want 1", result.Evicted)
	}
	for id, wantTrashed := range map[string]bool{
		target.ID(): false,
		middle.ID(): true,
		oldest.ID(): false, // 実行中のため押し出されない
	} {
		record, err := f.repos.Sessions.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if (record.DeletedAt != nil) != wantTrashed {
			t.Errorf("セッション %s の deleted_at = %v, want trashed=%v", id, record.DeletedAt, wantTrashed)
		}
	}
}

// TestRestoreSessionLimitZero は上限 0 では押し出されないことを固定する。
func TestRestoreSessionLimitZero(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()

	live := f.createSession("model-a")
	target := f.createSession("model-a")
	if _, err := f.sessions.Trash(ctx, target.ID()); err != nil {
		t.Fatalf("Trash: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0

	preview, err := f.service.RestorePreview(ctx, target.ID())
	if err != nil {
		t.Fatalf("RestorePreview: %v", err)
	}
	if preview.EvictCount != 0 {
		t.Errorf("プレビューの押し出し件数 = %d, want 0", preview.EvictCount)
	}
	result, err := f.service.RestoreSession(ctx, target.ID())
	if err != nil {
		t.Fatalf("RestoreSession: %v", err)
	}
	if result.Evicted != 0 {
		t.Errorf("押し出し件数 = %d, want 0", result.Evicted)
	}
	record, err := f.repos.Sessions.Get(ctx, live.ID())
	if err != nil {
		t.Fatalf("Get live: %v", err)
	}
	if record.DeletedAt != nil {
		t.Error("上限 0 で保持中セッションが押し出されています")
	}
	record, err = f.repos.Sessions.Get(ctx, target.ID())
	if err != nil {
		t.Fatalf("Get target: %v", err)
	}
	if record.DeletedAt != nil {
		t.Error("復元対象がゴミ箱に残っています")
	}
}

// TestRestoreSessionNotTrashed はゴミ箱に無いセッションの復元が検証エラーになることを固定する。
func TestRestoreSessionNotTrashed(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	live := f.createSession("model-a")
	_, err := f.service.RestoreSession(t.Context(), live.ID())
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
		t.Errorf("err = %v, want KindValidation（すでにゴミ箱にありません）", err)
	}
}

// TestTrashedSessionsPagination はゴミ箱一覧のページネーションを固定する。
func TestTrashedSessionsPagination(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()
	for range 3 {
		sess := f.createSession("model-a")
		if _, err := f.sessions.Trash(ctx, sess.ID()); err != nil {
			t.Fatalf("Trash: %v", err)
		}
	}

	first, err := f.service.TrashedSessions(ctx, 2, 0)
	if err != nil {
		t.Fatalf("TrashedSessions: %v", err)
	}
	if first.Total != 3 || len(first.Items) != 2 {
		t.Errorf("1 ページ目 = total %d, items %d, want 3/2", first.Total, len(first.Items))
	}
	second, err := f.service.TrashedSessions(ctx, 2, 2)
	if err != nil {
		t.Fatalf("TrashedSessions 2 ページ目: %v", err)
	}
	if len(second.Items) != 1 || second.Items[0].ID == first.Items[0].ID {
		t.Errorf("2 ページ目 = %+v", second.Items)
	}
	// 既定値（limit<=0 は 20）と負 offset（0）を確認する。
	all, err := f.service.TrashedSessions(ctx, 0, -5)
	if err != nil {
		t.Fatalf("TrashedSessions 既定: %v", err)
	}
	if len(all.Items) != 3 {
		t.Errorf("既定ページネーションの件数 = %d, want 3", len(all.Items))
	}
}

// TestTrashedSessionsAutoDeleteAt は予定日が deleted_at + trash_retention_days で
// 計算され、設定変更に追従し、0 で無効になるところを固定する（第3期タスクC）。
func TestTrashedSessionsAutoDeleteAt(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()

	sess := f.createSession("model-a")
	deletedAt := time.Date(2026, 1, 2, 6, 4, 0, 0, time.UTC)
	if err := f.repos.Sessions.Trash(ctx, sess.ID(), deletedAt); err != nil {
		t.Fatalf("Trash: %v", err)
	}

	// 既定 30 日（config.Defaults の値）で計算される。
	f.cfg.SessionRetention.TrashRetentionDays = config.DefaultTrashRetentionDays
	list, err := f.service.TrashedSessions(ctx, 20, 0)
	if err != nil {
		t.Fatalf("TrashedSessions: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("ゴミ箱の件数 = %d, want 1", len(list.Items))
	}
	want := deletedAt.Add(30 * 24 * time.Hour)
	if !list.Items[0].AutoDeleteAt.Equal(want) {
		t.Errorf("AutoDeleteAt = %v, want %v", list.Items[0].AutoDeleteAt, want)
	}

	// 保存で 7 日へ変えると、同じ行の予定日が 7 日に追従する。
	if _, err := f.service.UpdateSessionRetention(ctx, 50, 7); err != nil {
		t.Fatalf("UpdateSessionRetention: %v", err)
	}
	list, err = f.service.TrashedSessions(ctx, 20, 0)
	if err != nil {
		t.Fatalf("TrashedSessions（7 日後）: %v", err)
	}
	if got := list.Items[0].AutoDeleteAt; !got.Equal(deletedAt.Add(7 * 24 * time.Hour)) {
		t.Errorf("7 日設定後の AutoDeleteAt = %v, want %v", got, deletedAt.Add(7*24*time.Hour))
	}

	// 0 は無効（ゼロ値）になる。
	if _, err := f.service.UpdateSessionRetention(ctx, 50, 0); err != nil {
		t.Fatalf("UpdateSessionRetention（0）: %v", err)
	}
	list, err = f.service.TrashedSessions(ctx, 20, 0)
	if err != nil {
		t.Fatalf("TrashedSessions（0 日後）: %v", err)
	}
	if !list.Items[0].AutoDeleteAt.IsZero() {
		t.Errorf("0 日設定後の AutoDeleteAt = %v, want ゼロ値", list.Items[0].AutoDeleteAt)
	}
}

// TestUpdateSessionRetention は保存→即時反映と負値拒否を固定する。
func TestUpdateSessionRetention(t *testing.T) {
	f := newFixture(t, 0)
	ctx := t.Context()

	// 負値は拒否され、設定は変わらない。
	_, err := f.service.UpdateSessionRetention(ctx, -1, 30)
	if err == nil {
		t.Fatal("負値で保存できてしまいました")
	}
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindValidation {
		t.Errorf("負値の err = %v, want KindValidation", err)
	}
	if got := f.cfg.SessionRetention.MaxSessionsPerCWD; got != config.DefaultSessionRetentionMaxPerCWD {
		t.Errorf("負値拒否後のメモリ値 = %d, want %d", got, config.DefaultSessionRetentionMaxPerCWD)
	}

	// 保存するとメモリとファイルの両方が変わる。
	saved, err := f.service.UpdateSessionRetention(ctx, 7, 14)
	if err != nil {
		t.Fatalf("UpdateSessionRetention: %v", err)
	}
	if saved.MaxSessionsPerCWD != 7 || saved.TrashRetentionDays != 14 {
		t.Errorf("保存結果 = %+v, want 7/14", saved)
	}
	if got := f.cfg.SessionRetention; got.MaxSessionsPerCWD != 7 || got.TrashRetentionDays != 14 {
		t.Errorf("即時反映後の設定 = %+v, want 7/14", got)
	}
	if f.service.ConfigChanged() {
		t.Error("保存後に変更ありと判定されています")
	}
	fresh, err := config.ReloadWithOptions(nil, config.LoadOptions{Home: f.cfg.Home})
	if err != nil {
		t.Fatalf("ReloadWithOptions: %v", err)
	}
	if got := fresh.SessionRetention; got.MaxSessionsPerCWD != 7 || got.TrashRetentionDays != 14 {
		t.Errorf("ファイルへ書かれた設定 = %+v, want 7/14", got)
	}

	stats, err := f.service.MaintenanceStats(ctx)
	if err != nil {
		t.Fatalf("MaintenanceStats: %v", err)
	}
	if stats.Retention.MaxSessionsPerCWD != 7 || stats.Retention.TrashRetentionDays != 14 {
		t.Errorf("MaintenanceStats.Retention = %+v, want 7/14", stats.Retention)
	}
}

// TestSweepSessionRetention は Service.SweepSessionRetention で超過分がゴミ箱へ行き件数が返ることを固定する（第2期）。
func TestSweepSessionRetention(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSession("model-a")
	middle := f.createSession("model-a")
	newest := f.createSession("model-a")
	base := time.Now().Add(-3 * time.Hour)
	for i, sess := range []*session.Session{oldest, middle, newest} {
		if err := f.repos.Sessions.Touch(ctx, sess.ID(), base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("Touch: %v", err)
		}
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2
	sent, err := f.service.SweepSessionRetention(ctx)
	if err != nil {
		t.Fatalf("SweepSessionRetention: %v", err)
	}
	if sent != 1 {
		t.Errorf("送った件数 = %d, want 1", sent)
	}
	for id, wantTrashed := range map[string]bool{oldest.ID(): true, middle.ID(): false, newest.ID(): false} {
		record, err := f.repos.Sessions.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if (record.DeletedAt != nil) != wantTrashed {
			t.Errorf("セッション %s の deleted_at = %v, want trashed=%v", id, record.DeletedAt, wantTrashed)
		}
	}
}

// TestUpdateSessionRetentionSweeps は上限を下げると即時掃除され、デッドロックしないことを固定する（第2期）。
func TestUpdateSessionRetentionSweeps(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSession("model-a")
	middle := f.createSession("model-a")
	newest := f.createSession("model-a")
	base := time.Now().Add(-3 * time.Hour)
	for i, sess := range []*session.Session{oldest, middle, newest} {
		if err := f.repos.Sessions.Touch(ctx, sess.ID(), base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("Touch: %v", err)
		}
	}
	saved, err := f.service.UpdateSessionRetention(ctx, 2, 30)
	if err != nil {
		t.Fatalf("UpdateSessionRetention: %v", err)
	}
	if saved.MaxSessionsPerCWD != 2 {
		t.Errorf("保存結果 = %+v, want max=2", saved)
	}
	for id, wantTrashed := range map[string]bool{oldest.ID(): true, middle.ID(): false, newest.ID(): false} {
		record, err := f.repos.Sessions.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if (record.DeletedAt != nil) != wantTrashed {
			t.Errorf("セッション %s の deleted_at = %v, want trashed=%v", id, record.DeletedAt, wantTrashed)
		}
	}
}

// TestCreateSessionSweeps は Service.CreateSession 経由の作成直後掃除が効くことを固定する（第2期）。
func TestCreateSessionSweeps(t *testing.T) {
	f := newFixture(t, 0)
	f.useProvider("http://127.0.0.1:1", "", "")
	ctx := t.Context()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSession("model-a")
	middle := f.createSession("model-a")
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2
	newest, err := f.service.CreateSession(ctx, chat.CreateSessionInput{CWD: f.cwd, Provider: "fake", Model: "model-a"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	for id, wantTrashed := range map[string]bool{oldest.ID(): true, middle.ID(): false, newest.ID(): false} {
		record, err := f.repos.Sessions.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if (record.DeletedAt != nil) != wantTrashed {
			t.Errorf("セッション %s の deleted_at = %v, want trashed=%v", id, record.DeletedAt, wantTrashed)
		}
	}
}
