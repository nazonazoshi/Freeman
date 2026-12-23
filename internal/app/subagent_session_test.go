package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"freeman/internal/app"
	"freeman/internal/config"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/run"
	"freeman/internal/session"
	"freeman/internal/subagent"
	"freeman/internal/web/chat"
)

// subagentEnv は親セッションと子セッションを 1 つずつ持つ環境。
type subagentEnv struct {
	server   *httptest.Server
	browser  *browser
	service  *chat.Service
	store    *app.Store
	parentID string
	childID  string
}

// newSubagentEnv は subagent を配線したサーバと、親子 1 組のセッションを用意する。
//
// 子は subagent.Manager を通さず DB に直接作る（閲覧専用の確認だけなら実行は不要）。
func newSubagentEnv(t *testing.T, cfg *config.Config, chatURL string) *subagentEnv {
	t.Helper()
	useFakeProvider(cfg, chatURL)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store, err := app.OpenStore(t.Context(), cfg, logger)
	if err != nil {
		t.Fatalf("永続化基盤の準備に失敗しました: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runs := run.New(run.Options{
		Base:          context.Background(),
		MaxConcurrent: cfg.Server.MaxConcurrentRuns,
		Logger:        logger,
	})
	models := provider.NewModelsStoreDB(store.DB)
	subagents, err := subagent.NewManager(subagent.Options{
		Startup: subagent.StartupLimits{
			MaxTasks:      cfg.Subagent.MaxTasks,
			TaskMaxChars:  cfg.Subagent.TaskMaxChars,
			MaxConcurrent: cfg.Subagent.MaxConcurrent,
		},
		Sessions: store.Sessions,
		Repos:    store.Repos,
		Models:   models,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("サブエージェント実行器の作成に失敗しました: %v", err)
	}
	service, err := chat.New(chat.Options{
		Config:    cfg,
		Sessions:  store.Sessions,
		Repos:     store.Repos,
		Models:    models,
		Runs:      runs,
		Subagents: subagents,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("会話サービスの作成に失敗しました: %v", err)
	}
	runs.SetOnFinish(service.OnRunFinish())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Finalize(ctx)
	})
	server, err := app.New(cfg, logger, app.Options{
		Store:        store,
		Chat:         service,
		FinalizeRuns: service.Finalize,
		OpenBrowser:  func(string) error { return nil },
		Stderr:       io.Discard,
	})
	if err != nil {
		t.Fatalf("サーバの構築に失敗しました: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	b := newBrowser(t, httpServer, cfg.Server.BasePath)
	b.load()
	parent, err := store.Sessions.Create(t.Context(), session.CreateInput{
		CWD:      t.TempDir(),
		Provider: "fake",
		Model:    "model-a",
		Title:    "親セッション",
	})
	if err != nil {
		t.Fatalf("親セッションの作成に失敗しました: %v", err)
	}
	label := "調査"
	child, err := store.Sessions.Create(t.Context(), session.CreateInput{
		CWD:      parent.CWD(),
		Provider: "fake",
		Model:    "model-a",
		Kind:     repository.KindSubagent,
		ParentID: parent.ID(),
		Preset:   "上位サブ",
		Title:    "subagent: 調査",
	})
	if err != nil {
		t.Fatalf("子セッションの作成に失敗しました: %v", err)
	}
	if err := store.Repos.SubagentRuns.Create(t.Context(), repository.Run{
		ID:              "sub_readonly",
		ParentSessionID: parent.ID(),
		ChildSessionID:  child.ID(),
		Label:           &label,
		Task:            "調べてください",
		Provider:        "fake",
		Model:           "model-a",
		Status:          repository.RunCompleted,
		StartedAt:       time.Now(),
	}); err != nil {
		t.Fatalf("subagent_runs の作成に失敗しました: %v", err)
	}
	return &subagentEnv{
		server:   httpServer,
		browser:  b,
		service:  service,
		store:    store,
		parentID: parent.ID(),
		childID:  child.ID(),
	}
}

// TestSubagentSessionIsReadOnly は子セッションが閲覧専用で、書き込み系が 409 になることを
// 確認する（A60 / R-SUB-21a）。
func TestSubagentSessionIsReadOnly(t *testing.T) {
	cfg := newTestConfig(t)
	env := newSubagentEnv(t, cfg, "http://127.0.0.1:1")
	b := env.browser

	posts := []struct {
		name string
		path string
		send func() (*http.Response, []byte)
	}{
		{
			name: "ターン開始",
			path: "/sessions/" + env.childID + "/turns",
			send: func() (*http.Response, []byte) {
				resp, body := b.postJSON("/sessions/"+env.childID+"/turns",
					map[string]string{"text": "続きを実行して"})
				return resp, body
			},
		},
		{
			name: "差し込み",
			path: "/sessions/" + env.childID + "/inject",
			send: func() (*http.Response, []byte) {
				resp, body := b.postJSON("/sessions/"+env.childID+"/inject",
					map[string]string{"text": "差し込み"})
				return resp, body
			},
		},
		{
			name: "追記",
			path: "/sessions/" + env.childID + "/followup",
			send: func() (*http.Response, []byte) {
				resp, body := b.postJSON("/sessions/"+env.childID+"/followup",
					map[string]string{"text": "追記"})
				return resp, body
			},
		},
		{
			name: "名前変更",
			path: "/sessions/" + env.childID + "/rename",
			send: func() (*http.Response, []byte) {
				return readResponse(b.postForm("/sessions/"+env.childID+"/rename",
					url.Values{"title": {"書き換え"}}))
			},
		},
		{
			name: "モデル変更",
			path: "/sessions/" + env.childID + "/settings",
			send: func() (*http.Response, []byte) {
				return readResponse(b.postForm("/sessions/"+env.childID+"/settings",
					url.Values{"model_index": {"0"}, "reasoning_effort": {"off"}}))
			},
		},
		{
			name: "削除",
			path: "/sessions/" + env.childID + "/delete",
			send: func() (*http.Response, []byte) {
				return readResponse(b.postForm("/sessions/"+env.childID+"/delete", url.Values{}))
			},
		},
		{
			name: "添付",
			path: "/sessions/" + env.childID + "/attachments",
			send: func() (*http.Response, []byte) {
				return b.uploadAttachment("/sessions/"+env.childID+"/attachments",
					"note.txt", []byte("添付"))
			},
		},
	}
	for _, post := range posts {
		t.Run(post.name, func(t *testing.T) {
			resp, body := post.send()
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("POST %s のステータス = %d, want 409: %s", post.path, resp.StatusCode, body)
			}
			var payload struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
			}
			if !strings.Contains(payload.Error, "閲覧のみ") {
				t.Fatalf("エラー本文 = %q, want 閲覧専用の文言", payload.Error)
			}
		})
	}

	// 追記はキューにも積まれていない（Followup は独立した入口のため、ガードが要る）。
	if followups := env.service.Followups(env.childID); len(followups) != 0 {
		t.Fatalf("子の追記キュー = %+v, want 空", followups)
	}
	// 名前変更も削除も効いていない。
	record, err := env.store.Repos.Sessions.Get(t.Context(), env.childID)
	if err != nil {
		t.Fatalf("子セッションの取得に失敗しました: %v", err)
	}
	if record.DeletedAt != nil {
		t.Fatalf("子セッションが削除されています: %+v", record)
	}
	if record.Title == nil || *record.Title != "subagent: 調査" {
		t.Fatalf("子セッションのタイトル = %v, want 変更されていない", record.Title)
	}
}

// readResponse は応答の本文を読み、閉じる。
func readResponse(resp *http.Response) (*http.Response, []byte) {
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

// TestSessionListGroupsSubagentSessions は一覧の親子表示と子ページの閲覧専用表示を
// 確認する（R-SUB-20 / R-SUB-21）。
func TestSessionListGroupsSubagentSessions(t *testing.T) {
	cfg := newTestConfig(t)
	env := newSubagentEnv(t, cfg, "http://127.0.0.1:1")
	b := env.browser

	status, page := b.get("/")
	if status != http.StatusOK {
		t.Fatalf("GET / のステータス = %d, want 200", status)
	}
	// P1-2: 一覧は初期データ DTO で検証する。子は親行の children に入る。
	data := extractTopData(t, page)
	var child *struct {
		ID             string `json:"id"`
		DisplayTitle   string `json:"display_title"`
		Preset         string `json:"preset"`
		UpdatedAtLabel string `json:"updated_at_label"`
		Running        bool   `json:"running"`
	}
	foundParent := false
	for _, g := range data.Groups {
		for _, row := range g.Rows {
			if row.ID != env.parentID {
				continue
			}
			foundParent = true
			for i := range row.Children {
				if row.Children[i].ID == env.childID {
					child = &row.Children[i]
				}
			}
		}
	}
	if !foundParent {
		t.Fatal("初期データに親セッションがありません")
	}
	if child == nil {
		t.Fatal("親の children に子セッションがありません")
	}
	if child.DisplayTitle != "調査" || child.Preset != "上位サブ" {
		t.Errorf("子の表示 = display_title=%q preset=%q, want 調査 / 上位サブ", child.DisplayTitle, child.Preset)
	}
	// 子の行構造（data 属性・バッジ）は Svelte ソース側で固定する。
	svelte := readTopSvelteSources(t)
	for _, want := range []string{
		`"data-subagent-children": row.id`,
		`"data-subagent-session": child.id`,
		`data-subagent-badge`,
		`data-subagent-preset`,
	} {
		if !strings.Contains(svelte, want) {
			t.Errorf("Top.svelte に %q がありません", want)
		}
	}
	// 子の行に削除ボタンは出さない（子ブロック内に /delete を含まない）。
	if idx := strings.Index(svelte, `data-subagent-session`); idx >= 0 {
		end := min(idx+1200, len(svelte))
		if strings.Contains(svelte[idx:end], "/delete") {
			t.Error("子の行に削除ボタンのフォームがあります")
		}
	}
	if strings.Contains(page, "/sessions/"+env.childID+"/delete") {
		t.Error("子の行に削除ボタンがあります")
	}

	status, childPage := b.get("/sessions/" + env.childID)
	if status != http.StatusOK {
		t.Fatalf("子セッション画面のステータス = %d, want 200", status)
	}
	for _, want := range []string{
		`data-subagent-badge`,
		`data-parent-link`,
		`href="/sessions/` + env.parentID + `"`,
		"親セッションへ戻る",
	} {
		if !strings.Contains(childPage, want) {
			t.Errorf("子ページに %q がありません", want)
		}
	}
	// ヘッダの subagent バッジにプリセット名とラベルを併記する（R-SUB-21）。
	for _, want := range []string{
		`data-subagent-preset>上位サブ<`,
		`data-subagent-label>調査<`,
	} {
		if !strings.Contains(childPage, want) {
			t.Errorf("子ページのヘッダに %q がありません", want)
		}
	}
	// サブエージェント画面のヘッダでは TOP へ戻る・オプション・タイトルを出さず、
	// 「親セッションへ戻る」を左端（バッジより前）に置く。
	for _, unwanted := range []string{
		`aria-label="一覧へ戻る"`,
		`aria-label="オプション"`,
		`id="session-title"`,
	} {
		if strings.Contains(childPage, unwanted) {
			t.Errorf("子ページのヘッダに不要な %q があります", unwanted)
		}
	}
	if strings.Index(childPage, `data-parent-link`) > strings.Index(childPage, `data-subagent-badge`) {
		t.Error("「親セッションへ戻る」が subagent バッジより後ろにあります（左端に配置する）")
	}
	// S1-3: 子は閲覧専用（settings=null, subagent=true）。HTML には composer 等の
	// 静的マークアップは無く、初期データ JSON で閲覧専用であることを固定する。
	if !strings.Contains(childPage, `"subagent":true`) {
		t.Error("子ページの初期データに subagent=true がありません（閲覧専用のはず）")
	}
	if strings.Contains(childPage, `"settings":{`) {
		t.Error("子ページの初期データに settings があります（閲覧専用のはず）")
	}
	if strings.Contains(childPage, `/sessions/`+env.childID+`/delete`) {
		t.Error("子ページに削除リンクがあります（閲覧専用のはず）")
	}

	// 親ページは入力欄と設定を持つ（初期データ JSON で固定する。S1-3）。
	status, parentPage := b.get("/sessions/" + env.parentID)
	if status != http.StatusOK {
		t.Fatalf("親セッション画面のステータス = %d, want 200", status)
	}
	for _, want := range []string{`id="chat-root"`, `id="initial-data"`, `"subagent":false`} {
		if !strings.Contains(parentPage, want) {
			t.Errorf("親ページに %q がありません", want)
		}
	}
}

// subagentProvider は親が subagent を呼び、子が bash を 1 回呼んで終わる SSE スタブ。
// 親の呼び出しには progressTestPreset のハッシュを付け、preset 必須化に合わせる。
func subagentProvider(t *testing.T) *httptest.Server {
	presetArg := fmt.Sprintf(`{"name":"subagent","arguments":{"task":"調べてください","preset":"%s"}}`, presetHashForAppTest(progressTestPreset))
	t.Helper()
	var mu sync.Mutex
	step := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		index := step
		step++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("Flusher が必要です")
			return
		}
		write := func(payload string) {
			if _, err := io.WriteString(w, "data: "+payload+"\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
		switch index {
		case 0:
			// presetArg は preset ハッシュを含む tool_invoke 引数 JSON。
			payload, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
					"index": 0, "id": "call_sub", "type": "function",
					"function": map[string]any{"name": "tool_invoke", "arguments": presetArg},
				}}}}},
			})
			write(string(payload))
			write(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
		case 1:
			write(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_bash","type":"function","function":{"name":"bash","arguments":"{\"command\":\"echo hi\",\"description\":\"hi を表示\"}"}}]}}]}`)
			write(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":2}}`)
		case 2:
			write(`{"choices":[{"index":0,"delta":{"content":"子の完了"}}]}`)
			write(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":4}}`)
		default:
			write(`{"choices":[{"index":0,"delta":{"content":"親の完了"}}]}`)
			write(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":5}}`)
		}
		write("[DONE]")
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server
}

// TestSubagentProgressReachesParentToolRow は親の subagent 行が子の進捗を運ぶことを
// 確認する（R-SUB-19 / §9.3 の HTTP・UI テスト）。
// progressTestPreset は進捗テスト用のプリセット（名前は進捗行の期待値に使う）。
var progressTestPreset = config.SubagentPreset{
	Name: "進捗テスト", Provider: "fake", Model: "model-a", Description: "進捗テスト用",
}

// presetHashForAppTest は実装側 presetHash と同じ入力（説明・名前）でハッシュ先頭8桁を作る。
func presetHashForAppTest(preset config.SubagentPreset) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(preset.Description) + "\x00" + strings.TrimSpace(preset.Name)))
	return hex.EncodeToString(sum[:])[:8]
}

func TestSubagentProgressReachesParentToolRow(t *testing.T) {
	cfg := newTestConfig(t)
	// preset 必須化（927db82）以降、子は preset 指定でしか起動しない。
	// テスト用プリセットを足し、親の呼び出しへそのハッシュを渡す。
	cfg.Subagent.Presets = []config.SubagentPreset{progressTestPreset}
	providerServer := subagentProvider(t)
	env := newSubagentEnv(t, cfg, providerServer.URL)
	b := env.browser

	resp, body := b.postJSON("/sessions/"+env.parentID+"/turns",
		map[string]string{"text": "調べてください"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ターン開始のステータス = %d: %s", resp.StatusCode, body)
	}
	var started struct {
		TurnID string `json:"turn_id"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("応答の JSON が不正です: %v: %s", err, body)
	}

	req, err := http.NewRequest(http.MethodGet, env.server.URL+"/turns/"+started.TurnID+"/events", nil)
	if err != nil {
		t.Fatalf("リクエストの作成に失敗しました: %v", err)
	}
	req.Header.Set("X-Freeman-Turn-Token", started.Token)
	eventsResp, err := b.http.Do(req)
	if err != nil {
		t.Fatalf("SSE の購読に失敗しました: %v", err)
	}
	events := readSSE(t, eventsResp)

	summaries := map[string][]string{}
	for _, event := range events {
		if event.Name != "tool" {
			continue
		}
		name, _ := event.Data["name"].(string)
		message, _ := event.Data["message"].(string)
		summaries[name] = append(summaries[name], message)
	}
	messages := summaries["subagent"]
	if len(messages) == 0 {
		t.Fatalf("subagent のツール行がありません: %+v", events)
	}
	// 子の bash は「進捗テスト — bash: hi を表示」に縮約される（R-SUB-19）。
	// 表示名は label→preset→【無題】で、preset 指定時は解決後のプリセット名になる。
	found := false
	for _, message := range messages {
		if message == "進捗テスト — bash: hi を表示" {
			found = true
		}
	}
	if !found {
		for _, e := range events {
			t.Logf("event %s %+v", e.Name, e.Data)
		}
		t.Fatalf("縮約された子の進捗行がありません: %v", messages)
	}

	// 会話欄には subagent の 1 行要約が出る（M4-3 の ToolSummary）。
	_, page := b.get("/sessions/" + env.parentID)
	if !strings.Contains(page, "subagent") || !strings.Contains(page, "【無題】") {
		t.Fatalf("会話欄に subagent の行がありません")
	}
}
