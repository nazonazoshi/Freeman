package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"freeman/internal/agent"
	"freeman/internal/attachment"
	"freeman/internal/provider"
	"freeman/internal/repository"
	"freeman/internal/tool"
	"freeman/internal/transcript"
)

// attachmentID はテストで使う添付 ID。
const attachmentID = "0b6f9d3e-2f4a-4c7b-9f1d-6a1c2b3d4e5f"

// staticResolver は固定の添付メタを返す Resolver。
type staticResolver map[string]attachment.Meta

// Attachment は ID に対応するメタを返す。未登録は存在しない添付として扱う。
func (r staticResolver) Attachment(_ context.Context, id string) (*attachment.Meta, error) {
	meta, ok := r[id]
	if !ok {
		return nil, attachment.ErrNotFound
	}
	return &meta, nil
}

// writeAttachment はセッションの添付原本を書き、メタを返す。
func writeAttachment(t *testing.T, f *fixture) attachment.Meta {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 3, 2))
	picture.Set(0, 0, color.RGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xFF})
	var encoded strings.Builder
	if err := png.Encode(&encoded, picture); err != nil {
		t.Fatalf("PNG の生成に失敗しました: %v", err)
	}
	directory := filepath.Join(f.session.Dir(), attachment.DirectoryName)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatalf("添付ディレクトリの作成に失敗しました: %v", err)
	}
	storageKey := strings.Repeat("ab", 16)
	if err := os.WriteFile(filepath.Join(directory, storageKey), []byte(encoded.String()), 0o600); err != nil {
		t.Fatalf("原本の書き込みに失敗しました: %v", err)
	}
	width, height := 3, 2
	return attachment.Meta{
		ID:         attachmentID,
		SessionID:  f.session.ID(),
		Kind:       attachment.KindImage,
		Filename:   "picture.png",
		MIME:       "image/png",
		SizeBytes:  int64(len(encoded.String())),
		Width:      &width,
		Height:     &height,
		StorageKey: storageKey,
	}
}

// newAttachmentAgent は添付展開を有効にした Agent を作る。
func newAttachmentAgent(t *testing.T, f *fixture, metas staticResolver) *agent.Agent {
	t.Helper()
	created, err := agent.New(agent.Options{
		Session:     f.session,
		Chat:        f.chat,
		Config:      f.cfg,
		Events:      f.events.events(),
		Attachments: attachment.NewExpander(filepath.Dir(f.session.Dir()), metas),
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	return created
}

// TestRunTurnExpandsAttachmentsWithoutPersistingBase64 は画像添付が送信直前にだけ
// data URL へ展開され、transcript・DB・トレースに base64 が残らないことを確認する（A15）。
func TestRunTurnExpandsAttachmentsWithoutPersistingBase64(t *testing.T) {
	f := newFixture(t)
	meta := writeAttachment(t, f)
	f.textStep("画像を説明しました")

	a := newAttachmentAgent(t, f, staticResolver{meta.ID: meta})
	content := attachment.ComposeUserContent("この画像を説明して", []attachment.Meta{meta})
	outcome, err := a.RunTurn(t.Context(), content)
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("ステータス = %q, want replied", outcome.Status)
	}

	// 送信内容: user メッセージの画像 part が data URL になっている。
	requests := f.chat.Requests()
	if len(requests) != 1 {
		t.Fatalf("モデル呼び出し回数 = %d, want 1", len(requests))
	}
	parts := lastUserParts(t, requests[0].Messages)
	if len(parts) != 2 {
		t.Fatalf("user メッセージの part 数 = %d, want 2", len(parts))
	}
	// 最初のターンは <context> ブロックが同じ text part の先頭に付く（R-PRM-3）。
	if parts[0].Type != "text" || !strings.HasSuffix(parts[0].Text, "この画像を説明して") {
		t.Fatalf("本文 part が不正です: %+v", parts[0])
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil ||
		!strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Fatalf("画像が data URL へ展開されていません: %+v", parts[1])
	}

	// transcript には attachment://<id> だけを残す。
	transcriptData, err := os.ReadFile(f.session.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(transcriptData), "attachment://"+meta.ID) {
		t.Fatalf("transcript に添付参照がありません: %s", transcriptData)
	}
	assertNoBase64(t, "transcript", string(transcriptData))

	// DB の messages にも base64 を残さない。
	messages, err := f.repos.Messages.ListBySession(t.Context(), f.session.ID())
	if err != nil {
		t.Fatalf("メッセージの読み込みに失敗しました: %v", err)
	}
	for _, message := range messages {
		content := message.Content
		if message.PartsJSON != nil {
			content += *message.PartsJSON
		}
		assertNoBase64(t, "messages", content)
	}

	// トレースには画像トークンの見積りだけを残す。
	traceData, err := os.ReadFile(filepath.Join(f.session.Dir(), "trace.jsonl"))
	if err != nil {
		t.Fatalf("トレースの読み込みに失敗しました: %v", err)
	}
	assertNoBase64(t, "trace", string(traceData))
	if !strings.Contains(string(traceData), `"image_tokens":1600`) {
		t.Fatalf("トレースに画像トークンの見積りがありません: %s", traceData)
	}
}

// lastUserParts は最後の user メッセージの content part を返す。
func lastUserParts(t *testing.T, messages []transcript.Message) []transcript.Part {
	t.Helper()
	for _, message := range slices.Backward(messages) {
		if message.Role != transcript.RoleUser {
			continue
		}
		if parts := message.Content.Parts(); parts != nil {
			return parts
		}
	}
	t.Fatal("content part を持つ user メッセージがありません")
	return nil
}

// writeModelVision は models.json にモデルの vision 対応を書き込む。
//
// newAttachmentAgent と同じく provider は opencode-go、モデルは fixture の
// セッションのもの（kimi-k3）を使う。
func writeModelVision(t *testing.T, f *fixture, modelID string, vision *bool) {
	t.Helper()
	store := provider.NewModelsStore(f.home)
	file := &provider.ModelsFile{
		Version:   1,
		UpdatedAt: time.Now(),
		Providers: map[string]provider.ProviderModels{
			"opencode-go": {
				Models: []provider.Model{{ID: modelID, VisionSupported: vision}},
			},
		},
	}
	if err := store.Save(t.Context(), file); err != nil {
		t.Fatalf("models.json の書き込みに失敗しました: %v", err)
	}
}

// newAttachmentAgentWithModels は添付展開とモデル一覧を有効にした Agent を作る。
func newAttachmentAgentWithModels(t *testing.T, f *fixture, metas staticResolver) *agent.Agent {
	t.Helper()
	created, err := agent.New(agent.Options{
		Session:     f.session,
		Chat:        f.chat,
		Config:      f.cfg,
		Events:      f.events.events(),
		Attachments: attachment.NewExpander(filepath.Dir(f.session.Dir()), metas),
		Models:      provider.NewModelsStore(f.home),
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	return created
}

// TestRunTurnRejectsImageForVisionUnsupportedModel は、モデル一覧に vision 非対応の
// 記録があるとき、画像添付メッセージを送信前に拒否することを確認する（R-PRV-13）。
func TestRunTurnRejectsImageForVisionUnsupportedModel(t *testing.T) {
	f := newFixture(t)
	meta := writeAttachment(t, f)
	notVision := false
	writeModelVision(t, f, f.session.Model(), &notVision)

	a := newAttachmentAgentWithModels(t, f, staticResolver{meta.ID: meta})
	content := attachment.ComposeUserContent("この画像を説明して", []attachment.Meta{meta})
	outcome, err := a.RunTurn(t.Context(), content)
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnError {
		t.Fatalf("ステータス = %q, want error", outcome.Status)
	}
	if !strings.Contains(outcome.Error, "画像入力に対応していません") {
		t.Fatalf("エラーメッセージに画像非対応の説明がありません: %q", outcome.Error)
	}

	// 拒否したのでプロバイダには送らない。
	if requests := f.chat.Requests(); len(requests) != 0 {
		t.Fatalf("モデル呼び出し回数 = %d, want 0", len(requests))
	}

	// トレースへ拒否の記録が残る。
	traceData, err := os.ReadFile(filepath.Join(f.session.Dir(), "trace.jsonl"))
	if err != nil {
		t.Fatalf("トレースの読み込みに失敗しました: %v", err)
	}
	if !strings.Contains(string(traceData), "画像入力に対応していません") {
		t.Fatalf("トレースに拒否の記録がありません: %s", traceData)
	}
}

// TestRunTurnAllowsImageWhenVisionUnknown は、モデル一覧に vision 情報が無いとき
// （不明）は画像添付を送信することを確認する（R-PRV-13）。
func TestRunTurnAllowsImageWhenVisionUnknown(t *testing.T) {
	f := newFixture(t)
	meta := writeAttachment(t, f)
	f.textStep("画像を説明しました")

	a := newAttachmentAgentWithModels(t, f, staticResolver{meta.ID: meta})
	content := attachment.ComposeUserContent("この画像を説明して", []attachment.Meta{meta})
	outcome, err := a.RunTurn(t.Context(), content)
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("ステータス = %q, want replied", outcome.Status)
	}
	if requests := f.chat.Requests(); len(requests) != 1 {
		t.Fatalf("モデル呼び出し回数 = %d, want 1", len(requests))
	}
}

// TestRunTurnRejectsDataURLImageForVisionUnsupportedModel は、添附参照を経ない
// data URL を直接埋めた画像 part（imageTokens が 0 の旧メッセージ相当）でも、
// vision 非対応モデルへ送信前に拒否することを確認する（R-PRV-13）。
//
// 画像トークンは attachment:// 参照の展開時しか加算されないため、data URL を
// そのまま通した場合は imageTokens=0 になる。part の有無でもゲート判定する。
func TestRunTurnRejectsDataURLImageForVisionUnsupportedModel(t *testing.T) {
	f := newFixture(t)
	notVision := false
	writeModelVision(t, f, f.session.Model(), &notVision)

	a := newAttachmentAgentWithModels(t, f, staticResolver{})
	// data URL を直接埋めた user メッセージ（展開対象の attachment:// は含まない）。
	content := transcript.PartsContent(
		transcript.Part{Type: "text", Text: "この画像を説明して"},
		transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
			URL:    "data:image/png;base64,iVBORw0KGgo=",
			Detail: "auto",
		}},
	)
	outcome, err := a.RunTurn(t.Context(), content)
	if err != nil {
		t.Fatalf("RunTurn に失敗しました: %v", err)
	}
	if outcome.Status != repository.TurnError {
		t.Fatalf("ステータス = %q, want error", outcome.Status)
	}
	if !strings.Contains(outcome.Error, "画像入力に対応していません") {
		t.Fatalf("エラーメッセージに画像非対応の説明がありません: %q", outcome.Error)
	}
	// 拒否したのでプロバイダには送らない。
	if requests := f.chat.Requests(); len(requests) != 0 {
		t.Fatalf("モデル呼び出し回数 = %d, want 0", len(requests))
	}
}

// assertNoBase64 は base64 の data URL が含まれないことを確認する。
func assertNoBase64(t *testing.T, label, content string) {
	t.Helper()
	if strings.Contains(content, "base64") {
		t.Fatalf("%s に base64 が残っています: %s", label, content)
	}
}

// dbAttachmentResolver は DB の添付メタを Expander へ渡す Resolver。
type dbAttachmentResolver struct{ repos *repository.Repos }

// Attachment は DB から添付メタを引く。
func (r dbAttachmentResolver) Attachment(ctx context.Context, id string) (*attachment.Meta, error) {
	row, err := r.repos.Attachments.Get(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, attachment.ErrNotFound
		}
		return nil, err
	}
	return &attachment.Meta{
		ID: row.ID, SessionID: row.SessionID, Kind: row.Kind, Filename: row.Filename,
		MIME: row.MIME, SizeBytes: row.SizeBytes, SHA256: row.SHA256,
		Width: row.Width, Height: row.Height, StorageKey: row.StorageKey,
	}, nil
}

// fakeImageTool は MCP 画像ツール（take_screenshot）の代役。
type fakeImageTool struct{ png []byte }

// Definition はツール定義を返す。
func (f fakeImageTool) Definition() tool.Definition {
	return tool.Definition{
		Name:        "mcp__chrome__take_screenshot",
		Description: "Take a screenshot",
		Parameters:  json.RawMessage(`{"type":"object","properties":{}}`),
	}
}

// Execute は本文プレースホルダと実画像を返す。
func (f fakeImageTool) Execute(context.Context, json.RawMessage, tool.ExecContext) (tool.Outcome, error) {
	return tool.Outcome{
		Text:   fmt.Sprintf("[image: image/png, %d bytes]", len(f.png)),
		Images: []tool.Image{{MIMEType: "image/png", Data: f.png}},
	}, nil
}

// TestRunTurnToolImageIsVisibleToModelAndUser はツール画像が保存され、
// 次のモデル呼び出しへ合成 user として渡り、完了イベントにも載ることを確認する。
func TestRunTurnToolImageIsVisibleToModelAndUser(t *testing.T) {
	f := newFixture(t)
	picture := image.NewRGBA(image.Rect(0, 0, 3, 2))
	var buf strings.Builder
	if err := png.Encode(&buf, picture); err != nil {
		t.Fatalf("PNG の生成に失敗しました: %v", err)
	}
	f.cfg.Tools.Search.AlwaysPublic = []string{"mcp__chrome__take_screenshot"}
	f.toolStep("", transcript.ToolCall{
		ID: "call_1", Type: "function",
		Function: transcript.ToolFunction{Name: "mcp__chrome__take_screenshot", Arguments: "{}"},
	})
	f.textStep("画像を確認しました")

	created, err := agent.New(agent.Options{
		Session:    f.session,
		Chat:       f.chat,
		Config:     f.cfg,
		Events:     f.events.events(),
		ExtraTools: []tool.Tool{fakeImageTool{png: []byte(buf.String())}},
		Attachments: attachment.NewExpander(
			filepath.Dir(f.session.Dir()), dbAttachmentResolver{repos: f.repos}),
	})
	if err != nil {
		t.Fatalf("Agent の作成に失敗しました: %v", err)
	}
	outcome := f.runTurn(t.Context(), created, "撮って")
	if outcome.Status != repository.TurnReplied {
		t.Fatalf("ステータス = %q, want replied", outcome.Status)
	}

	// 2 回目のモデル呼び出し: tool の直後に合成 user の画像がある。
	requests := f.chat.Requests()
	if len(requests) != 2 {
		t.Fatalf("モデル呼び出し回数 = %d, want 2", len(requests))
	}
	msgs := requests[1].Messages
	toolIdx := -1
	for i, m := range msgs {
		if m.Role == transcript.RoleTool {
			toolIdx = i
		}
	}
	if toolIdx < 0 || toolIdx+1 >= len(msgs) || msgs[toolIdx+1].Role != transcript.RoleUser {
		t.Fatalf("tool の直後に合成 user がありません: %+v", msgs)
	}
	foundDataURL := false
	for _, part := range msgs[toolIdx+1].Content.Parts() {
		if part.Type == "image_url" && part.ImageURL != nil &&
			strings.HasPrefix(part.ImageURL.URL, "data:image/png;base64,") {
			foundDataURL = true
		}
	}
	if !foundDataURL {
		t.Fatalf("合成 user に data URL 画像がありません: %+v", msgs[toolIdx+1].Content.Parts())
	}

	// transcript: tool が attachment 参照を持ち、base64 は残らない。
	toolResults := toolMessagesOf(readMessages(t, f.session))
	if len(toolResults) != 1 {
		t.Fatalf("ツール結果数 = %d, want 1", len(toolResults))
	}
	parts := toolResults[0].Content.Parts()
	if len(parts) != 2 || parts[1].Type != "image_url" || parts[1].ImageURL == nil ||
		!strings.HasPrefix(parts[1].ImageURL.URL, "attachment://") {
		t.Fatalf("tool の画像参照がありません: %+v", parts)
	}
	attID := strings.TrimPrefix(parts[1].ImageURL.URL, "attachment://")
	row, err := f.repos.Attachments.Get(t.Context(), attID)
	if err != nil {
		t.Fatalf("添付の取得に失敗しました: %v", err)
	}
	if row.SessionID != f.session.ID() {
		t.Errorf("添付のセッション = %q, want %q", row.SessionID, f.session.ID())
	}
	transcriptData, err := os.ReadFile(f.session.TranscriptPath())
	if err != nil {
		t.Fatalf("transcript の読み込みに失敗しました: %v", err)
	}
	assertNoBase64(t, "transcript", string(transcriptData))

	// ライブ表示: 完了イベントに添付メタが載る。
	var completed *agent.ToolEvent
	for _, ev := range f.events.Tools() {
		if ev.Phase == agent.ToolCompleted {
			e := ev
			completed = &e
		}
	}
	if completed == nil || len(completed.Attachments) != 1 || completed.Attachments[0].ID != attID {
		t.Fatalf("完了イベントの添付 = %+v, want id %s", completed, attID)
	}
}
