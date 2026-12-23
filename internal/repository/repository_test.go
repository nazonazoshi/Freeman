package repository_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"freeman/internal/db"
	"freeman/internal/repository"
)

// newRepos は一時 DB にマイグレーションを適用したリポジトリを返す。
func newRepos(t *testing.T) *repository.Repos {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "freeman.sqlite"))
	if err != nil {
		t.Fatalf("DB のオープンに失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatalf("マイグレーションに失敗しました: %v", err)
	}
	return repository.New(database)
}

// seedSession はセッションを 1 行入れる。
func seedSession(t *testing.T, repos *repository.Repos, id string, updatedAt time.Time) {
	t.Helper()
	if err := repos.Sessions.Create(t.Context(), repository.Session{
		ID:        id,
		CWD:       "/tmp/" + id,
		Provider:  "opencode-go",
		Model:     "kimi-k3",
		CreatedAt: updatedAt,
		UpdatedAt: updatedAt,
	}); err != nil {
		t.Fatalf("セッションの作成に失敗しました: %v", err)
	}
}

func TestSessionsNULLRoundTripAndOrdering(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "20261212-010101-aaaaaaaa", now)
	seedSession(t, repos, "20261212-010102-bbbbbbbb", now.Add(time.Second))

	sessions, err := repos.Sessions.List(ctx, repository.ListOptions{})
	if err != nil {
		t.Fatalf("List が失敗しました: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("一覧の件数 = %d, want 2", len(sessions))
	}
	if sessions[0].ID != "20261212-010102-bbbbbbbb" {
		t.Errorf("並び順が更新日時の降順ではありません: %+v", sessions)
	}
	if sessions[0].Title != nil || sessions[0].TranscriptSHA256 != nil || sessions[0].DeletedAt != nil {
		t.Errorf("NULL 列が nil になっていません: %+v", sessions[0])
	}

	title := "タイトル"
	if err := repos.Sessions.Rename(ctx, sessions[0].ID, title, now); err != nil {
		t.Fatalf("Rename が失敗しました: %v", err)
	}
	stored, err := repos.Sessions.Get(ctx, sessions[0].ID)
	if err != nil {
		t.Fatalf("Get が失敗しました: %v", err)
	}
	if stored.Title == nil || *stored.Title != title {
		t.Errorf("タイトル = %v", stored.Title)
	}
	if err := repos.Sessions.Rename(ctx, "missing", title, now); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("存在しない Rename の err = %v, want ErrNotFound", err)
	}
}

func TestTurnsAndMessagesRoundTrip(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "s1", now)

	turn := repository.Turn{
		ID:        "turn-1",
		SessionID: "s1",
		Seq:       1,
		UserText:  "依頼",
		Status:    repository.TurnRunning,
		CostKnown: true,
		StartedAt: now,
	}
	if err := repos.Turns.Create(ctx, turn); err != nil {
		t.Fatalf("ターンの作成に失敗しました: %v", err)
	}
	if seq, err := repos.Turns.NextSeq(ctx, "s1"); err != nil || seq != 2 {
		t.Errorf("NextSeq = %d, %v, want 2", seq, err)
	}

	cost := 0.5
	if err := repos.Turns.Finish(ctx, "turn-1", repository.TurnFinish{
		Status:       repository.TurnReplied,
		PromptTokens: 1, CompletionTokens: 2, CachedTokens: 3, CacheWriteTokens: 4,
		ContextTokens: 5, LastPromptTokens: 6, LastCachedTokens: 7,
		CostUSD: &cost, CostKnown: true, EndedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatalf("ターンの確定に失敗しました: %v", err)
	}
	stored, err := repos.Turns.Get(ctx, "turn-1")
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if stored.Status != repository.TurnReplied || stored.PromptTokens != 1 || stored.CompletionTokens != 2 ||
		stored.CachedTokens != 3 || stored.CacheWriteTokens != 4 || stored.ContextTokens != 5 ||
		stored.LastPromptTokens != 6 || stored.LastCachedTokens != 7 ||
		stored.CostUSD == nil || *stored.CostUSD != 0.5 || stored.EndedAt == nil {
		t.Errorf("ターンの往復 = %+v", stored)
	}

	parts := `[{"type":"text","text":"見て"}]`
	toolCalls := `[{"id":"call_1","type":"function","function":{"name":"bash","arguments":"{}"}}]`
	turnID := "turn-1"
	if _, err := repos.Messages.Create(ctx, repository.Message{
		SessionID: "s1", TurnID: &turnID, Seq: 0, Role: "user", Content: "見て",
		PartsJSON: &parts, CreatedAt: now,
	}); err != nil {
		t.Fatalf("メッセージの作成に失敗しました: %v", err)
	}
	if _, err := repos.Messages.Create(ctx, repository.Message{
		SessionID: "s1", TurnID: &turnID, Seq: 1, Role: "assistant", Content: "",
		ToolCallsJSON: &toolCalls, CreatedAt: now,
	}); err != nil {
		t.Fatalf("メッセージの作成に失敗しました: %v", err)
	}
	messages, err := repos.Messages.ListBySession(ctx, "s1")
	if err != nil {
		t.Fatalf("メッセージの取得に失敗しました: %v", err)
	}
	if len(messages) != 2 || messages[0].PartsJSON == nil || messages[1].ToolCallsJSON == nil {
		t.Errorf("メッセージの往復 = %+v", messages)
	}
	if messages[0].TurnID == nil || *messages[0].TurnID != "turn-1" {
		t.Errorf("turn_id = %v", messages[0].TurnID)
	}

	// duration_ms / started_at / ended_at は NULL と値の両方を往復できる。
	callID := "call_1"
	duration := int64(850)
	startedAt := now
	endedAt := now.Add(time.Second)
	if _, err := repos.Messages.Create(ctx, repository.Message{
		SessionID: "s1", TurnID: &turnID, Seq: 2, Role: "tool", ToolCallID: &callID,
		Content: "ok", DurationMS: &duration, StartedAt: &startedAt, EndedAt: &endedAt, CreatedAt: now,
	}); err != nil {
		t.Fatalf("時間付きメッセージの作成に失敗しました: %v", err)
	}
	callID2 := "call_2"
	if _, err := repos.Messages.Create(ctx, repository.Message{
		SessionID: "s1", TurnID: &turnID, Seq: 3, Role: "tool", ToolCallID: &callID2,
		Content: "ok", CreatedAt: now,
	}); err != nil {
		t.Fatalf("時間なしメッセージの作成に失敗しました: %v", err)
	}
	messages, err = repos.Messages.ListBySession(ctx, "s1")
	if err != nil {
		t.Fatalf("メッセージの再取得に失敗しました: %v", err)
	}
	if len(messages) != 4 {
		t.Fatalf("メッセージ数 = %d, want 4", len(messages))
	}
	if messages[2].DurationMS == nil || *messages[2].DurationMS != 850 {
		t.Errorf("duration_ms = %v, want 850", messages[2].DurationMS)
	}
	if messages[2].StartedAt == nil || !messages[2].StartedAt.Equal(now) {
		t.Errorf("started_at = %v, want %v", messages[2].StartedAt, now)
	}
	if messages[2].EndedAt == nil || !messages[2].EndedAt.Equal(endedAt) {
		t.Errorf("ended_at = %v, want %v", messages[2].EndedAt, endedAt)
	}
	if messages[3].DurationMS != nil {
		t.Errorf("duration_ms = %v, want nil", messages[3].DurationMS)
	}
	if messages[3].StartedAt != nil || messages[3].EndedAt != nil {
		t.Errorf("started_at/ended_at = %v/%v, want nil/nil", messages[3].StartedAt, messages[3].EndedAt)
	}
}

func TestAttachmentsAndCascade(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedSession(t, repos, "s1", now)

	messageID, err := repos.Messages.Create(ctx, repository.Message{
		SessionID: "s1", Seq: 0, Role: "user", Content: "画像", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("メッセージの作成に失敗しました: %v", err)
	}
	secondMessageID, err := repos.Messages.Create(ctx, repository.Message{
		SessionID: "s1", Seq: 1, Role: "assistant", Content: "説明", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("メッセージの作成に失敗しました: %v", err)
	}
	attachment := repository.Attachment{
		ID: "att-1", SessionID: "s1", MessageID: &messageID, Kind: "image",
		Filename: "a.png", MIME: "image/png", SizeBytes: 10, SHA256: "x",
		StorageKey: "attachments/a.png", CreatedAt: now,
	}
	if err := repos.Attachments.Create(ctx, attachment); err != nil {
		t.Fatalf("添付の作成に失敗しました: %v", err)
	}
	if err := repos.Attachments.SetMessageID(ctx, "att-1", "s1", secondMessageID); err != nil {
		t.Fatalf("再対応付けに失敗しました: %v", err)
	}
	stored, err := repos.Attachments.Get(ctx, "att-1")
	if err != nil {
		t.Fatalf("添付の取得に失敗しました: %v", err)
	}
	if stored.MessageID == nil || *stored.MessageID != secondMessageID {
		t.Errorf("message_id = %v, want %d", stored.MessageID, secondMessageID)
	}

	// 他セッションからは再対応付けできない。
	if err := repos.Attachments.SetMessageID(ctx, "att-1", "other", messageID); err != nil {
		t.Fatalf("他セッションの再対応付けでエラーになりました: %v", err)
	}
	stored, err = repos.Attachments.Get(ctx, "att-1")
	if err != nil {
		t.Fatalf("添付の取得に失敗しました: %v", err)
	}
	if stored.MessageID == nil || *stored.MessageID != secondMessageID {
		t.Errorf("他セッションの再対応付けで message_id が変わりました: %v", stored.MessageID)
	}

	// セッション削除で添付も消える。
	if _, err := repos.DB.ExecContext(ctx, "DELETE FROM sessions WHERE id = 's1'"); err != nil {
		t.Fatalf("セッションの削除に失敗しました: %v", err)
	}
	if _, err := repos.Attachments.Get(ctx, "att-1"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("削除後の添付取得 err = %v, want ErrNotFound", err)
	}
}

// TestSessionsListCursor は (updated_at, id) カーソルの続き条件と limit を確認する（§5.3）。
func TestSessionsListCursor(t *testing.T) {
	repos := newRepos(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	// 同じ updated_at の行を複数作り、id 降順のTie-breakも確認する。
	seedSession(t, repos, "s-003", base)
	seedSession(t, repos, "s-002", base)
	seedSession(t, repos, "s-001", base.Add(-time.Second))
	seedSession(t, repos, "s-004", base.Add(time.Second))

	first, err := repos.Sessions.List(ctx, repository.ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("初ページの取得に失敗しました: %v", err)
	}
	if len(first) != 2 || first[0].ID != "s-004" || first[1].ID != "s-003" {
		t.Fatalf("初ページ = %+v, want [s-004 s-003]", first)
	}
	cursor := repository.EncodeSessionCursor(repository.SessionCursor{
		UpdatedAt: first[1].UpdatedAt, ID: first[1].ID,
	})
	decoded, err := repository.DecodeSessionCursor(cursor)
	if err != nil {
		t.Fatalf("カーソルの復号に失敗しました: %v", err)
	}
	if decoded.ID != first[1].ID || !decoded.UpdatedAt.Equal(first[1].UpdatedAt) {
		t.Fatalf("復号結果 = %+v", decoded)
	}
	second, err := repos.Sessions.List(ctx, repository.ListOptions{
		Limit:  2,
		Cursor: &decoded,
	})
	if err != nil {
		t.Fatalf("次ページの取得に失敗しました: %v", err)
	}
	if len(second) != 2 || second[0].ID != "s-002" || second[1].ID != "s-001" {
		t.Fatalf("次ページ = %+v, want [s-002 s-001]", second)
	}
	// 不正カーソルはエラーになる。
	if _, err := repository.DecodeSessionCursor("!!!不正"); err == nil {
		t.Error("不正カーソルでエラーになっていません")
	}
	if _, err := repository.DecodeSessionCursor("aGVsbG8"); err == nil { // "hello"（区切り無し）
		t.Error("区切り無しカーソルでエラーになっていません")
	}
	// limit=0 は従来通り全件（後方互換）。
	all, err := repos.Sessions.List(ctx, repository.ListOptions{})
	if err != nil {
		t.Fatalf("全件取得に失敗しました: %v", err)
	}
	if len(all) != 4 {
		t.Errorf("全件 = %d 件, want 4", len(all))
	}
}

// TestIdempotencyBeginAndExpiry は冪等行の確保・再読・期限切れ後の再確保を固定する（§5.5）。
func TestIdempotencyBeginAndExpiry(t *testing.T) {
	repos := newRepos(t)
	now := time.Now()
	row := repository.Idempotency{
		Scope: "create_session", Key: "k1", RequestHash: "hash-1",
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
	}
	got, created, err := repos.Idempotency.Begin(t.Context(), row)
	if err != nil || !created {
		t.Fatalf("Begin = %+v, created=%v, err=%v", got, created, err)
	}
	// 同じキーの再確保は既存行を返す。
	got, created, err = repos.Idempotency.Begin(t.Context(), row)
	if err != nil || created {
		t.Fatalf("再 Begin = created=%v, err=%v", created, err)
	}
	if got.RequestHash != "hash-1" {
		t.Errorf("RequestHash = %q, want hash-1", got.RequestHash)
	}
	// 既存行の期限を過ぎた時刻からの再確保は、新しい行で置き換わる。
	got, created, err = repos.Idempotency.Begin(t.Context(), repository.Idempotency{
		Scope: "create_session", Key: "k1", RequestHash: "hash-3",
		CreatedAt: now.Add(25 * time.Hour), ExpiresAt: now.Add(49 * time.Hour),
	})
	if err != nil || !created {
		t.Fatalf("期限切れ後の Begin = created=%v, err=%v", created, err)
	}
	if got.RequestHash != "hash-3" {
		t.Errorf("期限切れ後の RequestHash = %q, want hash-3", got.RequestHash)
	}
	// DeleteExpired は期限切れだけを消す。
	if _, err := repos.Idempotency.DeleteExpired(t.Context(), now.Add(-30*time.Minute)); err != nil {
		t.Fatalf("DeleteExpired が失敗しました: %v", err)
	}
	if _, err := repos.Idempotency.Get(t.Context(), "create_session", "k1"); err != nil {
		t.Errorf("期限内の行が消えました: %v", err)
	}
	if _, err := repos.Idempotency.DeleteExpired(t.Context(), now.Add(50*time.Hour)); err != nil {
		t.Fatalf("DeleteExpired が失敗しました: %v", err)
	}
	if _, err := repos.Idempotency.Get(t.Context(), "create_session", "k1"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("期限切れの行が残っています: %v", err)
	}
}

// TestIdempotencyFailKeepsDone は done の行を失敗経路が上書きしないことを固定する。
func TestIdempotencyFailKeepsDone(t *testing.T) {
	repos := newRepos(t)
	now := time.Now()
	if _, _, err := repos.Idempotency.Begin(t.Context(), repository.Idempotency{
		Scope: "s", Key: "k", RequestHash: "h", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("Begin が失敗しました: %v", err)
	}
	turnID := "turn-1"
	if err := repos.Idempotency.Complete(t.Context(), repository.Idempotency{
		Scope: "s", Key: "k", Status: repository.IdempotencyDone, TurnID: &turnID,
	}); err != nil {
		t.Fatalf("Complete が失敗しました: %v", err)
	}
	// 失敗経路（セッションあり・なし両方）で done が消えない。
	if err := repos.Idempotency.Fail(t.Context(), "s", "k", "session-1", true); err != nil {
		t.Fatalf("Fail が失敗しました: %v", err)
	}
	if err := repos.Idempotency.Fail(t.Context(), "s", "k", "", false); err != nil {
		t.Fatalf("Fail が失敗しました: %v", err)
	}
	got, err := repos.Idempotency.Get(t.Context(), "s", "k")
	if err != nil {
		t.Fatalf("Get が失敗しました: %v", err)
	}
	if got.Status != repository.IdempotencyDone || got.TurnID == nil || *got.TurnID != turnID {
		t.Errorf("done の行が上書きされました: %+v", got)
	}
}
