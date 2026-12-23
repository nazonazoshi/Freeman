package session_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/config"
	"freeman/internal/repository"
	"freeman/internal/session"
	"freeman/internal/transcript"
)

// createChildSession は親のスナップショットを引き継いだ子セッションを作る（§4.4.1）。
//
// 子用のスナップショットは subagent を無効にし、作成時に渡したスナップショットが
// 保存されること（writeConfigSnapshot の差し替え）も確認できるようにする。
func (f *fixture) createChildSession(
	parent *session.Session, parentTurnID, label string,
) *session.Session {
	f.t.Helper()
	snapshot := parent.Snapshot()
	if snapshot == nil {
		f.t.Fatalf("親のスナップショットがありません")
	}
	disabled := false
	if snapshot.Subagent != nil {
		snapshot.Subagent.Enabled = &disabled
	}
	child, err := f.manager.Create(f.t.Context(), session.CreateInput{
		CWD:          parent.CWD(),
		Provider:     parent.Provider(),
		Model:        parent.Model(),
		Kind:         repository.KindSubagent,
		ParentID:     parent.ID(),
		ParentTurnID: parentTurnID,
		Preset:       "上位サブ",
		Title:        label,
		Snapshot:     snapshot,
	})
	if err != nil {
		f.t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	return child
}

// TestTrashMovesChildren は親の Trash で子孫セッションも trash へ移ることを確認する（A61）。
func TestTrashMovesChildren(t *testing.T) {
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

	for _, target := range []*session.Session{parent, child, grandchild} {
		record := f.record(t, target.ID())
		if record.DeletedAt == nil {
			t.Errorf("セッション %s の deleted_at が設定されていません", target.ID())
		}
		if _, err := os.Stat(target.Dir()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("セッション %s のディレクトリが残っています: %v", target.ID(), err)
		}
		trashed := filepath.Join(f.cfg.Home, "trash", target.ID())
		if _, err := os.Stat(trashed); err != nil {
			t.Errorf("セッション %s の trash 先にディレクトリがありません: %v", target.ID(), err)
		}
	}

	// 子セッションの列と getter が往復する（§4.4.1）。
	record := f.record(t, child.ID())
	if record.Kind != repository.KindSubagent {
		t.Errorf("kind = %q, want %q", record.Kind, repository.KindSubagent)
	}
	if record.ParentID == nil || *record.ParentID != parent.ID() {
		t.Errorf("parent_id = %v, want %s", record.ParentID, parent.ID())
	}
	if record.ParentTurnID == nil || *record.ParentTurnID != parentTurn.ID {
		t.Errorf("parent_turn_id = %v, want %s", record.ParentTurnID, parentTurn.ID)
	}
	if record.Preset == nil || *record.Preset != "上位サブ" {
		t.Errorf("preset = %v, want 上位サブ", record.Preset)
	}
	if record.Title == nil || *record.Title != "subagent: backend" {
		t.Errorf("title = %v, want subagent: backend", record.Title)
	}

	if _, err := f.manager.Open(ctx, child.ID()); !errors.Is(err, session.ErrTrashed) {
		t.Errorf("削除済みの子セッションの Open err = %v, want ErrTrashed", err)
	}
	// 削除前の値は Create の戻り値から読める。
	if child.Kind() != repository.KindSubagent || child.ParentID() != parent.ID() ||
		child.ParentTurnID() != parentTurn.ID || child.Preset() != "上位サブ" {
		t.Errorf("子セッションの getter = %s / %s / %s / %s",
			child.Kind(), child.ParentID(), child.ParentTurnID(), child.Preset())
	}
	if parent.Kind() != repository.KindRoot || parent.ParentID() != "" || parent.Preset() != "" {
		t.Errorf("通常セッションの getter = %s / %q / %q", parent.Kind(), parent.ParentID(), parent.Preset())
	}

	// 子用に保存したスナップショットが使われている（親の設定は変わらない）。
	childRecord, err := f.repos.Sessions.Get(t.Context(), child.ID())
	if err != nil {
		t.Fatalf("子の DB 行の取得に失敗しました: %v", err)
	}
	snapshotJSON, err := f.repos.Sessions.GetConfigSnapshot(t.Context(), child.ID())
	if err != nil {
		t.Fatalf("子のスナップショットの読み込みに失敗しました: %v", err)
	}
	childSnapshot, err := config.ParseSnapshot(snapshotJSON)
	if err != nil {
		t.Fatalf("子のスナップショットの解析に失敗しました: %v", err)
	}
	_ = childRecord
	if childSnapshot.Subagent == nil || childSnapshot.Subagent.IsEnabled() {
		t.Errorf("子のスナップショットで subagent が無効になっていません: %+v", childSnapshot.Subagent)
	}
	if !f.cfg.Subagent.IsEnabled() {
		t.Error("子用のスナップショットが現在の設定へ漏れています")
	}

	// 関係ないセッションは残り、一覧にも 1 件だけになる。
	if record := f.record(t, other.ID()); record.DeletedAt != nil {
		t.Error("関係ないセッションが削除されています")
	}
	if _, err := os.Stat(other.Dir()); err != nil {
		t.Errorf("関係ないセッションのディレクトリがありません: %v", err)
	}
	summaries, err := f.manager.List(ctx)
	if err != nil {
		t.Fatalf("List が失敗しました: %v", err)
	}
	if len(summaries) != 1 || summaries[0].ID != other.ID() {
		t.Errorf("削除後の一覧 = %+v", summaries)
	}

	// 削除済みの親は解決できない。
	if _, err := f.manager.Trash(ctx, parent.ID()); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("削除済みの Trash err = %v, want ErrNotFound", err)
	}
}

// TestTrashByIDMovesChildren は ID 直受けの TrashByID でも子孫が移ることを確認する。
func TestTrashByIDMovesChildren(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	parent := f.createSession()
	child := f.createChildSession(parent, "", "subagent: docs")

	if err := f.manager.TrashByID(ctx, parent.ID()); err != nil {
		t.Fatalf("TrashByID が失敗しました: %v", err)
	}
	if record := f.record(t, child.ID()); record.DeletedAt == nil {
		t.Error("子セッションの deleted_at が設定されていません")
	}
	if exists, err := f.manager.Exists(ctx, parent.ID()); err != nil || exists {
		t.Errorf("削除済みの Exists = %v, %v", exists, err)
	}
}

// TestCreateRejectsUnknownKind は root / subagent 以外の kind を拒否することを確認する
// （R-SUB-13）。
func TestCreateRejectsUnknownKind(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()

	_, err := f.manager.Create(ctx, session.CreateInput{
		CWD: t.TempDir(), Provider: "opencode-go", Model: "kimi-k3", Kind: "grandchild",
	})
	if err == nil {
		t.Fatal("未知の kind の Create が成功しました")
	}
	if !strings.Contains(err.Error(), "種別が不正") || !strings.Contains(err.Error(), "grandchild") {
		t.Errorf("未知の kind のエラー = %v", err)
	}

	// 種別の検証はセッションを作る前に行う（行もディレクトリも残らない）。
	summaries, err := f.manager.List(ctx)
	if err != nil {
		t.Fatalf("List が失敗しました: %v", err)
	}
	if len(summaries) != 0 {
		t.Errorf("未知の kind でセッションが作られています: %+v", summaries)
	}
	if entries, err := os.ReadDir(f.manager.SessionsRoot()); err != nil {
		t.Fatalf("sessions ディレクトリの読み込みに失敗しました: %v", err)
	} else if len(entries) != 0 {
		t.Errorf("未知の kind でディレクトリが作られています: %d 件", len(entries))
	}
}
