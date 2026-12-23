package chat_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"freeman/internal/repository"
	"freeman/internal/run"
)

// collectUntilTerminal は終端イベントまでをすべて集める。
func collectUntilTerminal(t *testing.T, sub *run.Subscription) []run.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	events := make([]run.Event, 0, 16)
	for {
		event, ok := sub.Next(ctx)
		if !ok {
			return events
		}
		events = append(events, event)
		if event.Name == run.EventDone || event.Name == run.EventError {
			return events
		}
	}
}

// TestCacheConfigFixedAtSessionStart は R-CFG-2 / R-CCH-4 を確認する。
//
// セッション開始後にユーザー設定のプロファイル（base_url・session_header・user_agent）を
// 変えても、実行中のセッションは開始時のスナップショットを使う。
func TestCacheConfigFixedAtSessionStart(t *testing.T) {
	f := newFixture(t, 2)
	var header http.Header
	server := sseServer(t, []string{"ok"}, nil, &header)
	f.useProvider(server.URL, "", "x-opencode-session")
	sess := f.createSession("model-a")

	// 途中でユーザー設定を変える。base_url は到達できない先へ向ける。
	changed := f.cfg.Providers["fake"]
	changed.BaseURL = "http://127.0.0.1:1"
	changed.SessionHeader = "x-changed-session"
	changed.UserAgent = "freeman/changed"
	f.cfg.Providers["fake"] = changed

	started, err := f.service.Start(t.Context(), sess.ID(), "テスト")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	events := collectUntilTerminal(t, sub)
	last := events[len(events)-1]
	if last.Name != run.EventDone {
		t.Fatalf("終端イベント = %+v, want done", last)
	}

	if got := header.Get("x-opencode-session"); got != sess.ID() {
		t.Errorf("x-opencode-session = %q, want %q", got, sess.ID())
	}
	if got := header.Get("x-changed-session"); got != "" {
		t.Errorf("変更後の session_header が送られています: %q", got)
	}
	if got := header.Get("User-Agent"); got != "freeman/test" {
		t.Errorf("User-Agent = %q, want 開始時の値", got)
	}
}

// TestDoneCarriesTurnUsage は R-CST-4 を確認する。
//
// opencode の付帯情報があっても list_cost / allowance は載せず、
// usage.cost が 0 でも判明として残し、ターン終了時には DB に保存した合計を done へ格納する。
func TestDoneCarriesTurnUsage(t *testing.T) {
	f := newFixture(t, 2)
	var header http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		payloads := []string{
			`{"choices":[{"index":0,"delta":{"content":"完了"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30,` +
				`"cost":0,"opencode":{"list_cost":0.42,"allowance":{"used":1.5,"limit":10},` +
				`"tokens":{"input":120,"output":30}}}}`,
			`[DONE]`,
		}
		for _, payload := range payloads {
			if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	f.useProvider(server.URL, "", "x-opencode-session")
	sess := f.createSession("model-a")

	started, err := f.service.Start(t.Context(), sess.ID(), "集計して")
	if err != nil {
		t.Fatalf("Start が失敗しました: %v", err)
	}
	sub, err := f.service.Subscribe(started.Turn.ID, started.Token)
	if err != nil {
		t.Fatalf("Subscribe が失敗しました: %v", err)
	}
	defer sub.Cancel()
	events := collectUntilTerminal(t, sub)

	var usage *run.Usage
	for index := range events {
		if events[index].Name != run.EventUsage {
			continue
		}
		if payload, ok := events[index].Payload.(run.Usage); ok {
			usage = &payload
		}
	}
	if usage == nil {
		t.Fatal("usage イベントがありません")
	}
	if !usage.CostKnown || usage.Cost == nil || *usage.Cost != 0 {
		t.Errorf("usage.cost = %+v, want 0 で判明", usage)
	}
	if usage.SessionCostLabel != "$0.000000" {
		t.Errorf("usage.session_cost_label = %q, want $0.000000（セッション累計）", usage.SessionCostLabel)
	}
	done, ok := events[len(events)-1].Payload.(run.Done)
	if !ok {
		t.Fatalf("done のペイロード = %+v", events[len(events)-1].Payload)
	}
	if done.Usage.PromptTokens != 120 || done.Usage.CompletionTokens != 30 {
		t.Errorf("done の合計 = %+v", done.Usage)
	}
	// 再接続（既に終了）でも DB に保存した合計を done で返す。
	terminal, err := f.service.Terminal(t.Context(), started.Turn.ID)
	if err != nil {
		t.Fatalf("Terminal が失敗しました: %v", err)
	}
	replayed, ok := terminal.Payload.(run.Done)
	if !ok {
		t.Fatalf("再送 done のペイロード = %+v", terminal.Payload)
	}
	if replayed.Usage.PromptTokens != 120 || replayed.Usage.CompletionTokens != 30 ||
		!replayed.Usage.CostKnown || replayed.Usage.Cost == nil || *replayed.Usage.Cost != 0 {
		t.Errorf("再送 done の利用量 = %+v", replayed.Usage)
	}
	// 設定のスナップショットに session_header が残っている（実行時の参照元）。
	snapshot := sess.Snapshot()
	if snapshot == nil {
		t.Fatal("スナップショットがありません")
	}
	if snapshot.Providers["fake"].SessionHeader != "x-opencode-session" {
		t.Errorf("スナップショットの session_header = %q", snapshot.Providers["fake"].SessionHeader)
	}
	if got := header.Get("x-opencode-session"); got != sess.ID() {
		t.Errorf("x-opencode-session = %q", got)
	}
}

// TestTerminalSessionCostExcludesLaterTurns は対象ターンより後のターンを含めない集計を固定する。
func TestTerminalSessionCostExcludesLaterTurns(t *testing.T) {
	f := newFixture(t, 2)
	server := sseServer(t, []string{"ok"}, nil, nil)
	f.useProvider(server.URL, "", "")
	sess := f.createSession("model-a")
	cost := func(v float64) *float64 { return &v }
	base := repository.Turn{SessionID: sess.ID(), Status: repository.TurnReplied, CostKnown: true, StartedAt: time.Now()}
	mk := func(id string, seq int, c float64) repository.Turn {
		tr := base
		tr.ID = id
		tr.Seq = seq
		tr.UserText = id
		tr.PromptTokens = 10
		tr.CostUSD = cost(c)
		return tr
	}
	for _, tr := range []repository.Turn{
		mk("cost-t1", 1, 0.10),
		mk("cost-t2", 2, 0.20),
		mk("cost-t3", 3, 0.30),
	} {
		if err := f.repos.Turns.Create(t.Context(), tr); err != nil {
			t.Fatalf("ターンの作成に失敗しました: %v", err)
		}
	}
	event, err := f.service.Terminal(t.Context(), "cost-t2")
	if err != nil {
		t.Fatalf("Terminal が失敗しました: %v", err)
	}
	done, ok := event.Payload.(run.Done)
	if !ok {
		t.Fatalf("done のペイロード = %+v", event.Payload)
	}
	if done.Usage.SessionCostLabel != "$0.300000" {
		t.Fatalf("session_cost_label = %q, want $0.300000（t1+t2のみ。t3を含めない）", done.Usage.SessionCostLabel)
	}
}
