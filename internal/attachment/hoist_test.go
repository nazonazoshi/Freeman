package attachment_test

import (
	"strings"
	"testing"

	"freeman/internal/attachment"
	"freeman/internal/transcript"
)

// TestExpandHoistsAssistantImageAfterToolResults は assistant の画像がツール結果の
// 後ろへ合成 user メッセージとして移ることを確認する。
func TestExpandHoistsAssistantImageAfterToolResults(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{imageAttachmentID: "picture.png"})
	expander := attachment.NewExpander(f.root, f.resolver)

	messages := []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "確認します"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "attachment://" + imageAttachmentID}},
		), ToolCalls: []transcript.ToolCall{{
			ID: "call_1", Type: "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"},
		}}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("ok")},
	}
	expanded, err := expander.Expand(t.Context(), messages)
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	if len(expanded.Messages) != 3 {
		t.Fatalf("メッセージ数 = %d, want 3", len(expanded.Messages))
	}
	assistant := expanded.Messages[0]
	if assistant.Role != transcript.RoleAssistant {
		t.Fatalf("0 番目の role = %q, want assistant", assistant.Role)
	}
	if parts := assistant.Content.Parts(); len(parts) != 1 || parts[0].Type != "text" {
		t.Fatalf("assistant に画像が残っています: %+v", parts)
	}
	if expanded.Messages[1].Role != transcript.RoleTool {
		t.Fatalf("1 番目の role = %q, want tool", expanded.Messages[1].Role)
	}
	hoisted := expanded.Messages[2]
	if hoisted.Role != transcript.RoleUser {
		t.Fatalf("2 番目の role = %q, want user", hoisted.Role)
	}
	parts := hoisted.Content.Parts()
	if len(parts) != 2 || parts[0].Type != "text" ||
		!strings.Contains(parts[0].Text, "picture.png") {
		t.Fatalf("合成メッセージの本文が不正です: %+v", parts)
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil ||
		!strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Fatalf("合成メッセージの画像が data URL ではありません: %+v", parts[1])
	}
	if expanded.ImageTokens != 1600 {
		t.Errorf("画像トークン = %d, want 1600", expanded.ImageTokens)
	}
}

// TestExpandHoistsAssistantImageImmediatelyWithoutToolCalls はツール呼び出しが無い
// assistant の画像が直後へ移ることを確認する。
func TestExpandHoistsAssistantImageImmediatelyWithoutToolCalls(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{imageAttachmentID: "picture.png"})
	expander := attachment.NewExpander(f.root, f.resolver)

	expanded, err := expander.Expand(t.Context(), []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "attachment://" + imageAttachmentID}},
		)},
	})
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	// 本文もツール呼び出しも無い assistant は送らず、合成 user だけを残す。
	if len(expanded.Messages) != 1 {
		t.Fatalf("メッセージ数 = %d, want 1: %+v", len(expanded.Messages), expanded.Messages)
	}
	if expanded.Messages[0].Role != transcript.RoleUser {
		t.Fatalf("role = %q, want user", expanded.Messages[0].Role)
	}
	if expanded.ImageTokens != 1600 {
		t.Errorf("画像トークン = %d, want 1600", expanded.ImageTokens)
	}
}

// TestExpandHoistsAssistantImagesAfterAllToolResults は複数ツール呼び出しの結果が
// 揃うまで合成メッセージを差し込まないことを確認する。
func TestExpandHoistsAssistantImagesAfterAllToolResults(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{imageAttachmentID: "picture.png"})
	expander := attachment.NewExpander(f.root, f.resolver)

	messages := []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "確認します"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "attachment://" + imageAttachmentID}},
		), ToolCalls: []transcript.ToolCall{
			{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}},
			{ID: "call_2", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}},
		}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("ok")},
		{Role: transcript.RoleTool, ToolCallID: "call_2", Content: transcript.TextContent("ok")},
	}
	expanded, err := expander.Expand(t.Context(), messages)
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	wantRoles := []string{"assistant", "tool", "tool", "user"}
	if len(expanded.Messages) != len(wantRoles) {
		t.Fatalf("メッセージ数 = %d, want %d", len(expanded.Messages), len(wantRoles))
	}
	for index, want := range wantRoles {
		if got := expanded.Messages[index].Role; got != want {
			t.Errorf("%d 番目の role = %q, want %q", index, got, want)
		}
	}
}

// TestExpandMarksMalformedAttachmentURL は形式不正な attachment:// を画像として送らず、
// 欠落の告知に置き換えることを確認する。
func TestExpandMarksMalformedAttachmentURL(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{})
	expander := attachment.NewExpander(f.root, f.resolver)

	expanded, err := expander.Expand(t.Context(), []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "attachment://123"}},
		)},
	})
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	if len(expanded.Messages) != 1 || expanded.Messages[0].Role != transcript.RoleUser {
		t.Fatalf("合成メッセージがありません: %+v", expanded.Messages)
	}
	parts := expanded.Messages[0].Content.Parts()
	for _, part := range parts {
		if part.Type == "image_url" {
			t.Fatalf("不正な URL が画像として送られています: %+v", part)
		}
	}
	if !strings.Contains(expanded.Messages[0].Content.Text(), "添付を読み込めませんでした") {
		t.Fatalf("欠落の告知がありません: %q", expanded.Messages[0].Content.Text())
	}
	if expanded.ImageTokens != 0 {
		t.Errorf("画像トークン = %d, want 0", expanded.ImageTokens)
	}
}

// TestExpandMarksMissingAssistantAttachment は assistant の画像参照が解決できないとき、
// 告知を残して MissingReferences に ID を積むことを確認する。
func TestExpandMarksMissingAssistantAttachment(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{})
	expander := attachment.NewExpander(f.root, f.resolver)

	expanded, err := expander.Expand(t.Context(), []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: transcript.AttachmentScheme + missingAttachmentID}},
		)},
	})
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	if len(expanded.Messages) != 1 {
		t.Fatalf("メッセージ数 = %d, want 1", len(expanded.Messages))
	}
	if !strings.Contains(expanded.Messages[0].Content.Text(), "添付を読み込めませんでした") {
		t.Fatalf("欠落の告知がありません: %q", expanded.Messages[0].Content.Text())
	}
	if len(expanded.MissingReferences) != 1 || expanded.MissingReferences[0] != missingAttachmentID {
		t.Fatalf("未解決の参照 = %v, want [%s]", expanded.MissingReferences, missingAttachmentID)
	}
}

// TestExpandFlushesImageBeforeInterruptionNote は中断時の現在の順序を固定する。
//
// ハーネスは停止時に [harness] ノートを先に追記し、未完了のツール結果を後から補完する。
// そのため合成 user は補完結果より前に置かれる。既存のノート先行パターンと同じ順序で、
// プロバイダが user を挟んだ tool 応答を受け付けるかは未確認。
func TestExpandFlushesImageBeforeInterruptionNote(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{imageAttachmentID: "picture.png"})
	expander := attachment.NewExpander(f.root, f.resolver)

	messages := []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "確認します"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: transcript.AttachmentScheme + imageAttachmentID}},
		), ToolCalls: []transcript.ToolCall{{
			ID: "call_1", Type: "function",
			Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"},
		}}},
		{Role: transcript.RoleUser, Content: transcript.TextContent("[harness] 停止しました")},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.TextContent("[interrupted by the user]")},
	}
	expanded, err := expander.Expand(t.Context(), messages)
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	wantRoles := []string{"assistant", "user", "user", "tool"}
	if len(expanded.Messages) != len(wantRoles) {
		t.Fatalf("メッセージ数 = %d, want %d", len(expanded.Messages), len(wantRoles))
	}
	for index, want := range wantRoles {
		if got := expanded.Messages[index].Role; got != want {
			t.Errorf("%d 番目の role = %q, want %q", index, got, want)
		}
	}
	if !strings.Contains(expanded.Messages[1].Content.Text(), "[image]") {
		t.Errorf("2 番目が合成画像メッセージではありません: %q", expanded.Messages[1].Content.Text())
	}
}

// TestExpandHoistsToolImageAfterToolResults は tool の画像がツール列の直後へ
// 合成 user として移り、tool 間へ挟まらないことを確認する。
func TestExpandHoistsToolImageAfterToolResults(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{imageAttachmentID: "picture.png"})
	expander := attachment.NewExpander(f.root, f.resolver)

	messages := []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "撮ります"},
		), ToolCalls: []transcript.ToolCall{
			{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "mcp__chrome__take_screenshot", Arguments: "{}"}},
			{ID: "call_2", Type: "function", Function: transcript.ToolFunction{Name: "bash", Arguments: "{}"}},
		}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "[image: image/png, 3 bytes]"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "attachment://" + imageAttachmentID}},
		)},
		{Role: transcript.RoleTool, ToolCallID: "call_2", Content: transcript.TextContent("exit code: 0")},
	}
	expanded, err := expander.Expand(t.Context(), messages)
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	wantRoles := []string{"assistant", "tool", "tool", "user"}
	if len(expanded.Messages) != len(wantRoles) {
		t.Fatalf("メッセージ数 = %d, want %d: %+v", len(expanded.Messages), len(wantRoles), expanded.Messages)
	}
	for index, want := range wantRoles {
		if got := expanded.Messages[index].Role; got != want {
			t.Errorf("%d 番目の role = %q, want %q", index, got, want)
		}
	}
	if got := expanded.Messages[1].Content.Text(); got != "[image: image/png, 3 bytes]" {
		t.Errorf("tool 本文 = %q", got)
	}
	parts := expanded.Messages[3].Content.Parts()
	if len(parts) != 2 || parts[1].Type != "image_url" || parts[1].ImageURL == nil ||
		!strings.HasPrefix(parts[1].ImageURL.URL, "data:image/png;base64,") {
		t.Fatalf("合成メッセージの画像が data URL ではありません: %+v", parts)
	}
	if expanded.ImageTokens <= 0 {
		t.Errorf("画像トークンが加算されていません: %d", expanded.ImageTokens)
	}
	// 元の transcript は書き換えない。
	if original := messages[1].Content.Parts(); len(original) != 2 || original[1].Type != "image_url" {
		t.Fatalf("元の content が書き換えられています: %+v", original)
	}
}

// TestExpandHoistsToolImageKeepsTextParts は複数 text part が区切りなしで連結されず、
// assistant の hoist と同じく part のまま残ることを確認する。
func TestExpandHoistsToolImageKeepsTextParts(t *testing.T) {
	t.Parallel()
	f := newExpanderFixture(t, map[string]string{imageAttachmentID: "picture.png"})
	expander := attachment.NewExpander(f.root, f.resolver)

	messages := []transcript.Message{
		{Role: transcript.RoleAssistant, Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "撮ります"},
		), ToolCalls: []transcript.ToolCall{
			{ID: "call_1", Type: "function", Function: transcript.ToolFunction{Name: "mcp__chrome__take_screenshot", Arguments: "{}"}},
		}},
		{Role: transcript.RoleTool, ToolCallID: "call_1", Content: transcript.PartsContent(
			transcript.Part{Type: "text", Text: "前半"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: "attachment://" + imageAttachmentID}},
			transcript.Part{Type: "text", Text: "後半"},
		)},
	}
	expanded, err := expander.Expand(t.Context(), messages)
	if err != nil {
		t.Fatalf("展開に失敗しました: %v", err)
	}
	if len(expanded.Messages) != 3 || expanded.Messages[1].Role != transcript.RoleTool {
		t.Fatalf("メッセージ = %+v, want assistant/tool/user", expanded.Messages)
	}
	kept := expanded.Messages[1].Content.Parts()
	if len(kept) != 2 || kept[0].Text != "前半" || kept[1].Text != "後半" {
		t.Fatalf("保持された text part = %+v, want 前半・後半の 2 件", kept)
	}
}
