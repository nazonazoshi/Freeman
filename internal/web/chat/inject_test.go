package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"freeman/internal/apperr"
	"freeman/internal/run"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
)

// TestInjectAppendsAfterRunningTurn は実行中の差し込みがターンを増やさずに
// 次のモデル呼び出しの直前へ追記されることを固定する（R-AGT-9）。
func TestInjectAppendsAfterRunningTurn(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"最初の応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()

	// 生成中に差し込む。受け付けは 204 相当（エラーなし）で、ターンは継続する。
	if _, err := f.service.InjectWithID(t.Context(), sess.ID(), "追加の指示", nil, "once"); err != nil {
		t.Fatalf("Inject が失敗しました: %v", err)
	}
	var appErr *apperr.Error
	if _, err := f.service.InjectWithID(t.Context(), sess.ID(), "重複", nil, "once"); !errors.As(err, &appErr) || appErr.Kind != apperr.KindConflict {
		t.Fatalf("同一差込IDの再送 = %v, want conflict", err)
	}
	if _, err := f.service.InjectWithID(t.Context(), sess.ID(), "追加の指示", nil, "once"); !errors.As(err, &appErr) || appErr.Kind != apperr.KindConflict {
		t.Fatalf("同じ本文・IDの再送 = %v, want conflict", err)
	}
	close(gate)
	event := waitTerminal(t, sub)
	if event.Name != run.EventDone {
		t.Fatalf("終端イベント = %q, want done: %+v", event.Name, event.Payload)
	}

	messages, err := f.service.Messages(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("メッセージの取得に失敗しました: %v", err)
	}
	found := false
	for _, message := range messages {
		if strings.Contains(message.Content, "追加の指示") {
			found = true
			if !strings.HasPrefix(message.Content, transcript.InjectPrefix) {
				t.Errorf("差し込みの接頭辞がありません: %q", message.Content)
			}
		}
	}
	if !found {
		t.Fatalf("差し込みが会話に残っていません: %+v", messages)
	}
	duplicate := false
	for _, message := range messages {
		if strings.Contains(message.Content, "重複") {
			duplicate = true
		}
	}
	if duplicate {
		t.Fatalf("再送された差込が会話に重複しています: %+v", messages)
	}
	turns, err := f.service.Turns(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("ターンの取得に失敗しました: %v", err)
	}
	if len(turns) != 1 {
		t.Errorf("ターン数 = %d, want 1（差し込みは新しいターンを作らない）", len(turns))
	}
}

// TestInjectWithAttachments はセッションの添付を差し込みcontentへ含める。
func TestInjectWithAttachments(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"前半", "応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")
	started, err := f.service.Start(t.Context(), sess.ID(), "先行")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()

	files := multipartFiles(t,
		uploadFile{name: "note.txt", content: []byte("添付内容")},
		uploadFile{name: "picture.png", content: pngUpload(t, 2, 3)},
	)
	rows, err := f.service.UploadAttachments(t.Context(), sess.ID(), files)
	if err != nil || len(rows) != 2 {
		t.Fatalf("添付アップロード = %d, %v", len(rows), err)
	}
	other := f.createSession("model-a")
	if _, err := f.service.Inject(t.Context(), other.ID(), "", []string{rows[0].ID}); err == nil {
		t.Fatal("別セッションの添付が差込として受理されました")
	}
	turnID, err := f.service.Inject(t.Context(), sess.ID(), "", []string{rows[0].ID, rows[1].ID})
	if err != nil {
		t.Fatalf("添付付き差込に失敗しました: %v", err)
	}
	if turnID != started.Turn.ID {
		t.Fatalf("Inject turnID = %q, want %q", turnID, started.Turn.ID)
	}
	close(gate)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.runs.WaitTurn(ctx, started.Turn.ID); err != nil {
		t.Fatalf("ターン完了待ちに失敗しました: %v", err)
	}

	messages, err := f.service.Messages(t.Context(), sess.ID())
	if err != nil {
		t.Fatalf("Messages が失敗しました: %v", err)
	}
	found := false
	for _, message := range messages {
		if message.Role == "user" && message.PartsJSON != nil && strings.Contains(*message.PartsJSON, rows[0].ID) && strings.Contains(*message.PartsJSON, rows[1].ID) {
			found = strings.Contains(*message.PartsJSON, "attachment://"+rows[0].ID) &&
				strings.Contains(*message.PartsJSON, "attachment://"+rows[1].ID)
		}
	}
	if !found {
		t.Fatalf("添付参照を含む差込がありません: %+v", messages)
	}
}

// TestInjectValidatesStateAndText は差し込みの前提条件を固定する。
func TestInjectValidatesStateAndText(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"応答"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")
	ctx := t.Context()

	// 実行中のターンが無ければ 409。
	_, err := f.service.Inject(ctx, sess.ID(), "追加", nil)
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Kind != apperr.KindConflict {
		t.Fatalf("実行中でない差し込み = %v, want 409", err)
	}
	// 空の本文は 422。
	if _, err := f.service.Inject(ctx, sess.ID(), "  \n", nil); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindValidation {
		t.Fatalf("空の差し込み = %v, want 422", err)
	}
	// 長すぎるクライアントIDは422。
	if _, err := f.service.InjectWithID(ctx, sess.ID(), "追加", nil, strings.Repeat("x", 129)); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindValidation {
		t.Fatalf("長い差込ID = %v, want 422", err)
	}

	// 存在しないセッションは 404。
	if _, err := f.service.Inject(ctx, "missing", "追加", nil); !errors.As(err, &appErr) ||
		appErr.Kind != apperr.KindNotFound {
		t.Fatalf("存在しないセッションへの差し込み = %v, want 404", err)
	}
}

// TestInjectBroadcastsEvent は受け付けた差し込みが SSE の inject で配信されることを固定する。
func TestInjectBroadcastsEvent(t *testing.T) {
	f := newFixture(t, 2)
	gate := make(chan struct{})
	server := sseServer(t, []string{"応答"}, gate, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	if _, err := f.service.InjectWithID(t.Context(), sess.ID(), "差し込み本文", nil, "inject-broadcast-id"); err != nil {
		t.Fatalf("Inject が失敗しました: %v", err)
	}
	close(gate)

	injected := false
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		event, ok := sub.Next(ctx)
		cancel()
		if !ok {
			break
		}
		if event.Name == run.EventInject {
			payload, _ := event.Payload.(run.Injected)
			if payload.Text != "差し込み本文" || payload.InjectID != "inject-broadcast-id" {
				t.Errorf("inject payload = %+v", payload)
			}
			if len(payload.Attachments) != 0 {
				t.Errorf("添付なしのイベントに添付があります: %+v", payload.Attachments)
			}
			if payload.EventSeq == 0 {
				t.Error("inject event_seq が設定されていません")
			}
			injected = true
		}
		if event.Name == run.EventDone || event.Name == run.EventError {
			break
		}
	}
	if !injected {
		t.Error("inject イベントが配信されていません")
	}
}

// keep chat import を使う（Service の型を参照する）。
var _ = chat.TurnTokenHeader
