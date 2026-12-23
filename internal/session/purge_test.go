package session_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"freeman/internal/db"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// TestPurgeTrashRemovesTree は親を削除したあとの Purge で、親子とも DB とディスクから
// 消えることを確認する（R-SES-9）。
func TestPurgeTrashRemovesTree(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	parent := f.createSession()
	parentTurn, err := parent.StartTurn(ctx, transcript.TextContent("サブエージェントを起動して"))
	if err != nil {
		t.Fatalf("親ターンの開始に失敗しました: %v", err)
	}
	child := f.createChildSession(parent, parentTurn.ID, "subagent: backend")
	grandchild := f.createChildSession(child, "", "subagent: frontend")
	other := f.createSession()

	if _, err := f.manager.Trash(ctx, parent.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}

	result, err := f.manager.PurgeTrash(ctx, session.AllTrashBefore(time.Now()))
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if result.Sessions != 1 {
		t.Errorf("削除したセッション数 = %d, want 1（親のみ。子は CASCADE）", result.Sessions)
	}
	if len(result.Warnings) != 0 {
		t.Errorf("警告 = %v", result.Warnings)
	}

	// 親を消すと子・孫は CASCADE で消える。
	for _, target := range []*session.Session{parent, child, grandchild} {
		if _, err := f.repos.Sessions.Get(ctx, target.ID()); !errors.Is(err, repository.ErrNotFound) {
			t.Errorf("セッション %s の行が残っています: %v", target.ID(), err)
		}
		if _, err := os.Stat(filepath.Join(f.cfg.Home, "trash", target.ID())); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("セッション %s の trash が残っています: %v", target.ID(), err)
		}
	}

	// 削除していないセッションは残る。
	if _, err := f.repos.Sessions.Get(ctx, other.ID()); err != nil {
		t.Errorf("無関係なセッションが消えています: %v", err)
	}
	if _, err := os.Stat(other.Dir()); err != nil {
		t.Errorf("無関係なセッションのディレクトリが消えています: %v", err)
	}
}

// TestPurgeTrashRemovesAttachmentsAndOutputs は添付とツール出力も一緒に消えることを確認する。
func TestPurgeTrashRemovesAttachmentsAndOutputs(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.createSession()

	attachmentDir := filepath.Join(sess.Dir(), "attachments")
	outputsDir := filepath.Join(sess.Dir(), "outputs")
	for _, dir := range []string{attachmentDir, outputsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
		}
	}
	files := []string{
		filepath.Join(attachmentDir, "0123456789abcdef"),
		filepath.Join(outputsDir, "1-1-bash.txt"),
	}
	for _, path := range files {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatalf("ファイルの作成に失敗しました: %v", err)
		}
	}

	if _, err := f.manager.Trash(ctx, sess.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	if _, err := f.manager.PurgeTrash(ctx, session.AllTrashBefore(time.Now())); err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}

	for _, path := range files {
		trashed := filepath.Join(f.cfg.Home, "trash", sess.ID(), filepath.Base(filepath.Dir(path)), filepath.Base(path))
		if _, err := os.Stat(trashed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s が残っています: %v", trashed, err)
		}
	}
}

// TestPurgeTrashRemovesOrphans は DB に行の無い trash のディレクトリを回収することを確認する。
//
// 猶予より新しいディレクトリは、進行中の Trash と競合しないよう残す。
func TestPurgeTrashRemovesOrphans(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	trashRoot := filepath.Join(f.cfg.Home, "trash")
	old := filepath.Join(trashRoot, "20200101-000000-deadbeef")
	recent := filepath.Join(trashRoot, "20200101-000000-feedface")
	for _, dir := range []string{old, recent} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.json"), []byte("[]"), 0o600); err != nil {
			t.Fatalf("ファイルの作成に失敗しました: %v", err)
		}
	}
	// old だけを猶予より前にする。
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatalf("更新日時の変更に失敗しました: %v", err)
	}

	result, err := f.manager.PurgeTrash(ctx, session.AllTrashBefore(time.Now()))
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if result.Orphans != 1 {
		t.Errorf("回収した孤児 = %d, want 1", result.Orphans)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("古い孤児が残っています: %v", err)
	}
	if _, err := os.Stat(recent); err != nil {
		t.Errorf("新しいディレクトリまで消えています: %v", err)
	}
}

// TestPurgeTrashShrinksDB は Purge 後の VACUUM で DB ファイルが詰まることを確認する。
func TestPurgeTrashShrinksDB(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.createSession()
	// 大きな本文を持つメッセージで DB を膨らませる。
	big := make([]byte, 4096)
	for index := range big {
		big[index] = 'x'
	}
	messages := make([]transcript.Message, 0, 200)
	for index := range 200 {
		messages = append(messages, transcript.Message{
			Role:    transcript.RoleUser,
			Content: transcript.TextContent(fmt.Sprintf("%d:%s", index, big)),
		})
	}
	if _, err := sess.Append(ctx, "", messages...); err != nil {
		t.Fatalf("メッセージの追記に失敗しました: %v", err)
	}

	before, err := db.ReadStats(ctx, f.database)
	if err != nil {
		t.Fatalf("統計の取得に失敗しました: %v", err)
	}
	if _, err := f.manager.Trash(ctx, sess.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	if _, err := f.manager.PurgeTrash(ctx, session.AllTrashBefore(time.Now())); err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if err := db.Checkpoint(ctx, f.database); err != nil {
		t.Fatalf("チェックポイントに失敗しました: %v", err)
	}
	if err := db.Compact(ctx, f.database); err != nil {
		t.Fatalf("コンパクションに失敗しました: %v", err)
	}
	after, err := db.ReadStats(ctx, f.database)
	if err != nil {
		t.Fatalf("統計の取得に失敗しました: %v", err)
	}
	if after.FileBytes() >= before.FileBytes() {
		t.Errorf("DB ファイルが小さくなっていません: before=%d after=%d",
			before.FileBytes(), after.FileBytes())
	}
	if after.FreePages != 0 {
		t.Errorf("未使用ページ = %d, want 0", after.FreePages)
	}
}

// TestPurgeTrashRejectsInvalidIDs は trash の外を指す ID を消さないことを確認する。
func TestPurgeTrashRejectsInvalidIDs(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	// DB に親を持たない削除済みの行を直接入れ、ID にパス区切りを含める。
	outside := filepath.Join(f.cfg.Home, "keep")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatalf("ディレクトリの作成に失敗しました: %v", err)
	}
	now := time.Now()
	if err := f.repos.Sessions.Create(ctx, repository.Session{
		ID:        "../keep",
		CWD:       f.t.TempDir(),
		Provider:  "p",
		Model:     "m",
		CreatedAt: now,
		UpdatedAt: now,
		DeletedAt: &now,
	}); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}

	result, err := f.manager.PurgeTrash(ctx, session.AllTrashBefore(time.Now()))
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if len(result.Warnings) == 0 {
		t.Error("不正な ID の警告がありません")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("trash の外のディレクトリが消えています: %v", err)
	}
	// DB の行は消える（ディレクトリだけを残す）。
	if _, err := f.repos.Sessions.Get(ctx, "../keep"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("行が残っています: %v", err)
	}
}

// TestPurgeTrashFiltersByBefore は before より前の deleted_at だけが対象になることを固定する。
//
// 古い（40 日前）と新しい（1 日前）の 2 件を用意し、30 日前を基準にすると
// 古い方だけが消え、新しい方は残る。
func TestPurgeTrashFiltersByBefore(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	oldSession := f.createSession()
	recentSession := f.createSession()

	now := time.Now()
	if err := f.repos.Sessions.Trash(ctx, oldSession.ID(), now.Add(-40*24*time.Hour)); err != nil {
		t.Fatalf("古いセッションの Trash に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.Trash(ctx, recentSession.ID(), now.Add(-24*time.Hour)); err != nil {
		t.Fatalf("新しいセッションの Trash に失敗しました: %v", err)
	}

	before := now.Add(-30 * 24 * time.Hour)
	result, err := f.manager.PurgeTrash(ctx, before)
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if result.Sessions != 1 {
		t.Errorf("削除したセッション数 = %d, want 1（期限切れの古い方のみ）", result.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, oldSession.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("期限切れの古いセッションが残っています: %v", err)
	}
	if _, err := f.repos.Sessions.Get(ctx, recentSession.ID()); err != nil {
		t.Errorf("期限内の新しいセッションが消えています: %v", err)
	}
}

// TestPurgeTrashZeroBeforeDoesNothing は before がゼロ値ならセッションを消さず、
// 孤児回収だけを行う（安全側の既定）ことを固定する。
func TestPurgeTrashZeroBeforeDoesNothing(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	sess := f.createSession()
	if _, err := f.manager.Trash(ctx, sess.ID()); err != nil {
		t.Fatalf("Trash が失敗しました: %v", err)
	}
	orphan := filepath.Join(f.cfg.Home, "trash", "20200101-000000-0badf00d")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatalf("孤児ディレクトリの作成に失敗しました: %v", err)
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(orphan, past, past); err != nil {
		t.Fatalf("更新日時の変更に失敗しました: %v", err)
	}

	result, err := f.manager.PurgeTrash(ctx, time.Time{})
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if result.Sessions != 0 {
		t.Errorf("削除したセッション数 = %d, want 0（ゼロ値では何もしない）", result.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, sess.ID()); err != nil {
		t.Errorf("ゼロ値の PurgeTrash でセッションの行が消えています: %v", err)
	}
	// 孤児回収はゼロ値でも実行する。
	if result.Orphans != 1 {
		t.Errorf("回収した孤児 = %d, want 1", result.Orphans)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("孤児ディレクトリが残っています: %v", err)
	}
}

// TestPurgeTrashBoundaryIsExclusive は deleted_at が before とちょうど同じなら
// 対象にならない（deleted_at < before のみ対象）ことを固定する。
func TestPurgeTrashBoundaryIsExclusive(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	atCutoff := f.createSession()
	beforeCutoff := f.createSession()

	cutoff := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Millisecond)
	if err := f.repos.Sessions.Trash(ctx, atCutoff.ID(), cutoff); err != nil {
		t.Fatalf("境界セッションの Trash に失敗しました: %v", err)
	}
	if err := f.repos.Sessions.Trash(ctx, beforeCutoff.ID(), cutoff.Add(-time.Second)); err != nil {
		t.Fatalf("期限前セッションの Trash に失敗しました: %v", err)
	}

	result, err := f.manager.PurgeTrash(ctx, cutoff)
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if result.Sessions != 1 {
		t.Errorf("削除したセッション数 = %d, want 1（ちょうど境界は残る）", result.Sessions)
	}
	if _, err := f.repos.Sessions.Get(ctx, atCutoff.ID()); err != nil {
		t.Errorf("境界ちょうどのセッションが消えています: %v", err)
	}
	if _, err := f.repos.Sessions.Get(ctx, beforeCutoff.ID()); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("期限前のセッションが残っています: %v", err)
	}
}

// TestPurgeTrashOrphansWithPastBefore は過去の before でも孤児回収が効くことを固定する。
func TestPurgeTrashOrphansWithPastBefore(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	orphan := filepath.Join(f.cfg.Home, "trash", "20200101-000000-0badf00d")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatalf("孤児ディレクトリの作成に失敗しました: %v", err)
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(orphan, past, past); err != nil {
		t.Fatalf("更新日時の変更に失敗しました: %v", err)
	}

	result, err := f.manager.PurgeTrash(ctx, time.Now().Add(-30*24*time.Hour))
	if err != nil {
		t.Fatalf("PurgeTrash が失敗しました: %v", err)
	}
	if result.Orphans != 1 {
		t.Errorf("回収した孤児 = %d, want 1", result.Orphans)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("孤児ディレクトリが残っています: %v", err)
	}
}
