package session_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/session"
)

// TestRestoreRoundTrip は親子セッションの Trash→Restore でディレクトリと行が戻ることを確認する（計画書 §5.2）。
func TestRestoreRoundTrip(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	parent := f.createSession()
	child := f.createChildSession(parent, "", "subagent: restore")

	parentBefore := f.record(t, parent.ID())
	childBefore := f.record(t, child.ID())

	if _, err := f.manager.Trash(ctx, parent.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}

	var got []session.ChangedInfo
	f.manager.SetOnChanged(func(info session.ChangedInfo) {
		got = append(got, info)
	})

	before := time.Now()
	if err := f.manager.Restore(ctx, parent.ID()); err != nil {
		t.Fatalf("Restore が失敗しました: %v", err)
	}

	for _, target := range []*session.Session{parent, child} {
		if _, err := os.Stat(target.Dir()); err != nil {
			t.Errorf("セッション %s のディレクトリが戻っていません: %v", target.ID(), err)
		}
		if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", target.ID())); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("セッション %s の trash ディレクトリが残っています: %v", target.ID(), err)
		}
		record := f.record(t, target.ID())
		if record.DeletedAt != nil {
			t.Errorf("セッション %s の deleted_at が残っています: %v", target.ID(), record.DeletedAt)
		}
	}

	parentAfter := f.record(t, parent.ID())
	if parentAfter.UpdatedAt.Before(before.Add(-time.Second)) {
		t.Errorf("ルートの updated_at = %v, want now 以降（Trash 前は %v）", parentAfter.UpdatedAt, parentBefore.UpdatedAt)
	}
	childAfter := f.record(t, child.ID())
	if !childAfter.UpdatedAt.Equal(childBefore.UpdatedAt) {
		t.Errorf("子の updated_at = %v, want 据え置き %v", childAfter.UpdatedAt, childBefore.UpdatedAt)
	}

	// 復元で親子それぞれ ChangedRestored 通知が届く。
	if len(got) != 2 {
		t.Fatalf("復元通知数 = %d, want 2: %+v", len(got), got)
	}
	for _, info := range got {
		if info.Change != session.ChangedRestored {
			t.Errorf("通知の Change = %q, want %q", info.Change, session.ChangedRestored)
		}
	}

	if _, err := f.manager.Open(ctx, parent.ID()); err != nil {
		t.Errorf("復元後に Open が失敗しました: %v", err)
	}
}

// TestRestoreWithoutDir はディレクトリの無い行（DB 行だけ）の復元を確認する。
func TestRestoreWithoutDir(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.createSession()

	if _, err := f.manager.Trash(ctx, sess.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(f.cfg.Home, "trash", sess.ID())); err != nil {
		t.Fatalf("trash ディレクトリの除去に失敗しました: %v", err)
	}

	if err := f.manager.Restore(ctx, sess.ID()); err != nil {
		t.Fatalf("Restore が失敗しました: %v", err)
	}
	if record := f.record(t, sess.ID()); record.DeletedAt != nil {
		t.Errorf("deleted_at が残っています: %v", record.DeletedAt)
	}
	if _, err := os.Stat(sess.Dir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ディレクトリが作られています（行だけ戻す仕様）: %v", err)
	}
}

// TestRestoreCollisionRollsBack は移動先衝突でエラーになり、移動済み分が trash/ へ戻ることを確認する。
func TestRestoreCollisionRollsBack(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	parent := f.createSession()
	child := f.createChildSession(parent, "", "subagent: collision")

	if _, err := f.manager.Trash(ctx, parent.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	// 子の移動先に既存ディレクトリを置く。親の移動後に衝突させ、ロールバックを見る。
	if err := os.MkdirAll(child.Dir(), 0o700); err != nil {
		t.Fatalf("衝突先ディレクトリの作成に失敗しました: %v", err)
	}

	err := f.manager.Restore(ctx, parent.ID())
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("Restore err = %v, want fs.ErrExist を含む", err)
	}

	for _, target := range []*session.Session{parent, child} {
		if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", target.ID())); err != nil {
			t.Errorf("セッション %s の trash ディレクトリが戻っていません: %v", target.ID(), err)
		}
		if record := f.record(t, target.ID()); record.DeletedAt == nil {
			t.Errorf("セッション %s の deleted_at が消えています（復元されつづけ）", target.ID())
		}
	}
	// 衝突先の既存ディレクトリは上書きされず残る。
	if _, err := os.Stat(child.Dir()); err != nil {
		t.Errorf("衝突先ディレクトリが消えています: %v", err)
	}
}

// TestRestoreErrorClassification は復元のエラー分類を確認する。
func TestRestoreErrorClassification(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	live := f.createSession()
	parent := f.createSession()
	child := f.createChildSession(parent, "", "subagent: classification")
	cwd := t.TempDir()
	ephemeral, err := f.manager.Create(ctx, session.CreateInput{
		CWD: cwd, Provider: "opencode-go", Model: "kimi-k3", Ephemeral: true,
	})
	if err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	if _, err := f.manager.Trash(ctx, parent.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	if err := f.manager.TrashByID(ctx, ephemeral.ID()); err != nil {
		t.Fatalf("一時セッションの TrashByID が失敗しました: %v", err)
	}

	if err := f.manager.Restore(ctx, "20990101-000000-ffffffff"); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("不存在の Restore err = %v, want ErrNotFound", err)
	}
	if err := f.manager.Restore(ctx, child.ID()); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("子の Restore err = %v, want ErrNotFound", err)
	}
	if err := f.manager.Restore(ctx, live.ID()); !errors.Is(err, session.ErrNotTrashed) {
		t.Errorf("復元済み（保持中）の Restore err = %v, want ErrNotTrashed", err)
	}
	if err := f.manager.Restore(ctx, ephemeral.ID()); !errors.Is(err, session.ErrEphemeralRestore) {
		t.Errorf("一時セッションの Restore err = %v, want ErrEphemeralRestore", err)
	} else if errors.Is(err, session.ErrNotTrashed) {
		t.Errorf("一時セッションの Restore err = %v, ErrNotTrashed と区別されること", err)
	}

	// RestorePreview も同じ分類を返す。
	if _, err := f.manager.RestorePreview(ctx, live.ID()); !errors.Is(err, session.ErrNotTrashed) {
		t.Errorf("保持中の RestorePreview err = %v, want ErrNotTrashed", err)
	}
	if _, err := f.manager.RestorePreview(ctx, ephemeral.ID()); !errors.Is(err, session.ErrEphemeralRestore) {
		t.Errorf("一時セッションの RestorePreview err = %v, want ErrEphemeralRestore", err)
	}
}

// TestRestoreByIDEvicts は RestoreByID の evictIDs が先にゴミ箱へ送られることを確認する。
//
// Manager は渡された evictIDs をそのまま押し出すだけ（候補選定と上限 0 の無効化は
// Service 層の担当）。ここでは既定上限 50 の下でも指定した ID が押し出されることを固定する。
func TestRestoreByIDEvicts(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	oldest := f.createSessionAt(cwd)
	other := f.createSessionAt(cwd)
	target := f.createSessionAt(cwd)

	if _, err := f.manager.Trash(ctx, target.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}

	// 自分自身は押し出し対象から除く（evictIDs に含まれてもスキップされる）。
	if err := f.manager.RestoreByID(ctx, target.ID(), []string{target.ID(), oldest.ID()}); err != nil {
		t.Fatalf("RestoreByID が失敗しました: %v", err)
	}

	if record := f.record(t, oldest.ID()); record.DeletedAt == nil {
		t.Error("押し出された最古セッションの deleted_at が立っていません")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", oldest.ID())); err != nil {
		t.Errorf("押し出された最古セッションの trash ディレクトリがありません: %v", err)
	}
	if record := f.record(t, other.ID()); record.DeletedAt != nil {
		t.Errorf("押し出されなかったセッションの deleted_at が立っています: %v", record.DeletedAt)
	}
	if record := f.record(t, target.ID()); record.DeletedAt != nil {
		t.Errorf("復元対象の deleted_at が残っています: %v", record.DeletedAt)
	}
	if _, err := os.Stat(target.Dir()); err != nil {
		t.Errorf("復元対象のディレクトリがありません: %v", err)
	}
}

// TestRestorePreviewEvictCount は RestorePreview の EvictCount 計算を確認する。
func TestRestorePreviewEvictCount(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.createSessionAt(cwd)
	f.createSessionAt(cwd)
	target := f.createSessionAt(cwd)
	if _, err := f.manager.Trash(ctx, target.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	// 保持中は 2 件（ゴミ箱の対象は数えない）。

	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{"上限未満", 5, 0},
		{"上限ちょうど", 2, 1},
		{"上限超過", 1, 2},
		{"0は無効", 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.cfg.SessionRetention.MaxSessionsPerCWD = tt.limit
			preview, err := f.manager.RestorePreview(ctx, target.ID())
			if err != nil {
				t.Fatalf("RestorePreview が失敗しました: %v", err)
			}
			if preview.EvictCount != tt.want {
				t.Errorf("EvictCount = %d, want %d", preview.EvictCount, tt.want)
			}
			if preview.TargetCWD != cwd {
				t.Errorf("TargetCWD = %q, want %q", preview.TargetCWD, cwd)
			}
		})
	}

	// プレビューでは復元されていない。
	if record := f.record(t, target.ID()); record.DeletedAt == nil {
		t.Error("RestorePreview で復元されています")
	}
}

// TestRestoreSerializedWithCreate は復元の選定中に作成が割り込んでも、
// 復元確定時点で上限を超えていないことを固定する（M1）。
func TestRestoreSerializedWithCreate(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	oldest := f.createSessionAt(cwd)
	other := f.createSessionAt(cwd)
	target := f.createSessionAt(cwd)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, other.ID(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("Touch other: %v", err)
	}
	if _, err := f.manager.Trash(ctx, target.ID()); err != nil {
		t.Fatalf("Trash: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2

	// 復元確定時点の件数を ChangedRestored 通知の時点で記録する（まだロック内）。
	var mu sync.Mutex
	restoredCounts := []int{}
	f.manager.SetOnChanged(func(info session.ChangedInfo) {
		if info.Change != session.ChangedRestored {
			return
		}
		count, err := f.repos.Sessions.CountLiveRootsByCWD(context.Background(), cwd)
		if err != nil {
			t.Errorf("CountLiveRootsByCWD: %v", err)
			return
		}
		mu.Lock()
		restoredCounts = append(restoredCounts, count)
		mu.Unlock()
	})

	// 選定中の実行中判定で復元 goroutine を止め、その間に作成を試みる。
	selectionStarted := make(chan struct{})
	releaseSelection := make(chan struct{})
	var once sync.Once
	f.manager.SetRunningChecker(func(_ context.Context, _ string) (bool, error) {
		once.Do(func() { close(selectionStarted) })
		<-releaseSelection
		return false, nil
	})
	defer f.manager.SetRunningChecker(nil)

	restoreErr := make(chan error, 1)
	go func() { restoreErr <- f.manager.Restore(ctx, target.ID()) }()

	select {
	case <-selectionStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("押し出し候補の選定が始まりませんでした")
	}

	type createResult struct {
		sess *session.Session
		err  error
	}
	createDone := make(chan createResult, 1)
	go func() {
		sess, err := f.manager.Create(ctx, session.CreateInput{CWD: cwd, Provider: "opencode-go", Model: "kimi-k3"})
		createDone <- createResult{sess: sess, err: err}
	}()

	// 選定中は作成がロックで止まること。
	select {
	case res := <-createDone:
		t.Fatalf("選定中に作成が完了してしまいました: %+v", res)
	case <-time.After(200 * time.Millisecond):
	}

	close(releaseSelection)
	if err := <-restoreErr; err != nil {
		t.Fatalf("Restore が失敗しました: %v", err)
	}
	select {
	case res := <-createDone:
		if res.err != nil {
			t.Fatalf("Create が失敗しました: %v", res.err)
		}
		_ = res.sess
	case <-time.After(5 * time.Second):
		t.Fatal("作成が完了しませんでした")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(restoredCounts) == 0 {
		t.Fatal("復元確定時点の件数が記録されていません")
	}
	for _, count := range restoredCounts {
		if count > 2 {
			t.Errorf("復元確定時点の保持件数 = %d, want 上限 2 以下", count)
		}
	}
	if record := f.record(t, oldest.ID()); record.DeletedAt == nil {
		t.Error("最古セッションが押し出されていません")
	}
	if record := f.record(t, target.ID()); record.DeletedAt != nil {
		t.Error("復元対象がゴミ箱に残っています")
	}
}

// TestRestoreByIDDeduplicatesEvictIDs は重複した押し出し ID が 1 回だけ処理されることを固定する。
func TestRestoreByIDDeduplicatesEvictIDs(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	oldest := f.createSessionAt(cwd)
	target := f.createSessionAt(cwd)
	if _, err := f.manager.Trash(ctx, target.ID()); err != nil {
		t.Fatalf("Trash: %v", err)
	}
	if err := f.manager.RestoreByID(ctx, target.ID(), []string{oldest.ID(), oldest.ID()}); err != nil {
		t.Fatalf("重複 ID 付き RestoreByID が失敗しました: %v", err)
	}
	if record := f.record(t, oldest.ID()); record.DeletedAt == nil {
		t.Error("押し出されたセッションの deleted_at が立っていません")
	}
	if record := f.record(t, target.ID()); record.DeletedAt != nil {
		t.Error("復元対象の deleted_at が残っています")
	}
}

// TestCreateSweepsOldest は上限超過時の作成で最古（子も一緒）がゴミ箱へ行くことを確認する（第2期）。
func TestCreateSweepsOldest(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	child := f.createChildSession(oldest, "", "subagent: sweep")
	middle := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2
	// 作成直後の自動掃除で最古が送られる（新規自体は除外）。
	newest := f.createSessionAt(cwd)
	if record := f.record(t, oldest.ID()); record.DeletedAt == nil {
		t.Error("最古セッションがゴミ箱へ送られていません")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", oldest.ID())); err != nil {
		t.Errorf("最古セッションの trash ディレクトリがありません: %v", err)
	}
	if record := f.record(t, child.ID()); record.DeletedAt == nil {
		t.Error("最古の子セッションが一緒にゴミ箱へ送られていません")
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", child.ID())); err != nil {
		t.Errorf("子セッションの trash ディレクトリがありません: %v", err)
	}
	for _, sess := range []*session.Session{middle, newest} {
		if record := f.record(t, sess.ID()); record.DeletedAt != nil {
			t.Errorf("セッション %s がゴミ箱へ送られています", sess.ID())
		}
	}
}

// TestEphemeralCreateDoesNotSweep は一時セッション作成では自動掃除が走らないことを確認する（第2期）。
func TestEphemeralCreateDoesNotSweep(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	middle := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 1
	if _, err := f.manager.Create(ctx, session.CreateInput{
		CWD: cwd, Provider: "opencode-go", Model: "kimi-k3", Ephemeral: true,
	}); err != nil {
		t.Fatalf("一時セッションの作成に失敗しました: %v", err)
	}
	for _, sess := range []*session.Session{oldest, middle} {
		if record := f.record(t, sess.ID()); record.DeletedAt != nil {
			t.Errorf("一時セッション作成で %s が掃除されています", sess.ID())
		}
	}
}

// TestCreateSweepLimitZero は上限 0 では何も起きないことを確認する（第2期）。
func TestCreateSweepLimitZero(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	middle := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	f.createSessionAt(cwd)
	for _, sess := range []*session.Session{oldest, middle} {
		if record := f.record(t, sess.ID()); record.DeletedAt != nil {
			t.Errorf("上限 0 で %s がゴミ箱へ送られています", sess.ID())
		}
	}
	sent, err := f.manager.SweepSessionRetention(ctx)
	if err != nil {
		t.Fatalf("SweepSessionRetention: %v", err)
	}
	if sent != 0 {
		t.Errorf("上限 0 の掃除で送った件数 = %d, want 0", sent)
	}
}

// TestSweepSessionRetentionSkipsRunning は実行中の最古をスキップして次点が送られることを確認する（第2期）。
func TestSweepSessionRetentionSkipsRunning(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	middle := f.createSessionAt(cwd)
	newest := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	for i, sess := range []*session.Session{oldest, middle, newest} {
		if err := f.repos.Sessions.Touch(ctx, sess.ID(), base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("Touch %s: %v", sess.ID(), err)
		}
	}
	// 最古に running ターン行を付け、DB 判定で実行中としてスキップさせる。
	if err := f.repos.Turns.Create(ctx, repository.Turn{
		ID: "turn-running-oldest", SessionID: oldest.ID(), Seq: 1,
		UserText: "テスト", Status: repository.TurnRunning, StartedAt: time.Now(),
	}); err != nil {
		t.Fatalf("Turns.Create: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2
	sent, err := f.manager.SweepSessionRetention(ctx)
	if err != nil {
		t.Fatalf("SweepSessionRetention: %v", err)
	}
	if sent != 1 {
		t.Errorf("送った件数 = %d, want 1", sent)
	}
	for id, wantTrashed := range map[string]bool{
		oldest.ID(): false,
		middle.ID(): true,
		newest.ID(): false,
	} {
		if record := f.record(t, id); (record.DeletedAt != nil) != wantTrashed {
			t.Errorf("セッション %s の deleted_at = %v, want trashed=%v", id, record.DeletedAt, wantTrashed)
		}
	}
}

// TestCreateSucceedsWhenSweepFails は自動掃除が失敗しても作成自体は成功し、
// 超過分がゴミ箱へ送られずに残ることを確認する（第2期・ベストエフォート）。
func TestCreateSucceedsWhenSweepFails(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	middle := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	if err := f.repos.Sessions.Touch(ctx, middle.ID(), base.Add(time.Hour)); err != nil {
		t.Fatalf("Touch middle: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2

	// 実行中判定が常にエラーを返し、掃除の選定を失敗させる。
	f.manager.SetRunningChecker(func(_ context.Context, _ string) (bool, error) {
		return false, errors.New("実行中判定に失敗しました")
	})
	defer f.manager.SetRunningChecker(nil)

	// 作成直後の掃除は失敗するが、作成自体は成功しなければならない。
	created, err := f.manager.Create(ctx, session.CreateInput{CWD: cwd, Provider: "opencode-go", Model: "kimi-k3"})
	if err != nil {
		t.Fatalf("掃除失敗時に Create が失敗しました: %v", err)
	}
	// 新セッションは live で、超過分の最古もゴミ箱行きされずに残る。
	for _, sess := range []*session.Session{oldest, middle, created} {
		if record := f.record(t, sess.ID()); record.DeletedAt != nil {
			t.Errorf("セッション %s がゴミ箱へ送られています（掃除失敗時に送られてはいけない）: %v", sess.ID(), record.DeletedAt)
		}
	}
	if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", oldest.ID())); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("最古セッション %s の trash ディレクトリができています: %v", oldest.ID(), err)
	}
}

// TestSweepSessionRetentionSkipsRunningChild は子のセッションで実行中ターンが
// 動いている親がスキップされ、次点が送られることを確認する（第2期）。
func TestSweepSessionRetentionSkipsRunningChild(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	child := f.createChildSession(oldest, "", "subagent: running child")
	middle := f.createSessionAt(cwd)
	newest := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	for i, sess := range []*session.Session{oldest, middle, newest} {
		if err := f.repos.Sessions.Touch(ctx, sess.ID(), base.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("Touch %s: %v", sess.ID(), err)
		}
	}
	// 実行中ターンは親ではなく子に付ける（session層の DB 判定で子も見ること）。
	if err := f.repos.Turns.Create(ctx, repository.Turn{
		ID: "turn-running-child", SessionID: child.ID(), Seq: 1,
		UserText: "テスト", Status: repository.TurnRunning, StartedAt: time.Now(),
	}); err != nil {
		t.Fatalf("Turns.Create: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2
	sent, err := f.manager.SweepSessionRetention(ctx)
	if err != nil {
		t.Fatalf("SweepSessionRetention: %v", err)
	}
	if sent != 1 {
		t.Errorf("送った件数 = %d, want 1", sent)
	}
	for id, wantTrashed := range map[string]bool{
		oldest.ID(): false,
		child.ID():  false,
		middle.ID(): true,
		newest.ID(): false,
	} {
		if record := f.record(t, id); (record.DeletedAt != nil) != wantTrashed {
			t.Errorf("セッション %s の deleted_at = %v, want trashed=%v", id, record.DeletedAt, wantTrashed)
		}
	}
}

// TestRetentionAtLimitBoundary は保持件数が上限ちょうどで掃除も作成も
// 何もゴミ箱へ送らないことを確認する（第2期の境界）。
func TestRetentionAtLimitBoundary(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	cwd := t.TempDir()
	f.cfg.SessionRetention.MaxSessionsPerCWD = 0
	oldest := f.createSessionAt(cwd)
	base := time.Now().Add(-3 * time.Hour)
	if err := f.repos.Sessions.Touch(ctx, oldest.ID(), base); err != nil {
		t.Fatalf("Touch oldest: %v", err)
	}
	f.cfg.SessionRetention.MaxSessionsPerCWD = 2

	// 作成で件数がちょうど上限になる場合は何も送られない。
	middle := f.createSessionAt(cwd)
	for _, sess := range []*session.Session{oldest, middle} {
		if record := f.record(t, sess.ID()); record.DeletedAt != nil {
			t.Errorf("上限ちょうどになる作成で %s がゴミ箱へ送られています: %v", sess.ID(), record.DeletedAt)
		}
	}

	// 件数==上限の状態で SweepSessionRetention しても何も送られない。
	sent, err := f.manager.SweepSessionRetention(ctx)
	if err != nil {
		t.Fatalf("SweepSessionRetention: %v", err)
	}
	if sent != 0 {
		t.Errorf("上限ちょうどの掃除で送った件数 = %d, want 0", sent)
	}
	for _, sess := range []*session.Session{oldest, middle} {
		if record := f.record(t, sess.ID()); record.DeletedAt != nil {
			t.Errorf("上限ちょうどの掃除で %s がゴミ箱へ送られています: %v", sess.ID(), record.DeletedAt)
		}
	}
	count, err := f.repos.Sessions.CountLiveRootsByCWD(ctx, cwd)
	if err != nil {
		t.Fatalf("CountLiveRootsByCWD: %v", err)
	}
	if count != 2 {
		t.Errorf("保持件数 = %d, want 2（上限ちょうど）", count)
	}
}
