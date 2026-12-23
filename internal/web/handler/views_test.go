package handler

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"freeman/internal/agent"
	"freeman/internal/repository"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"

	"freeman/internal/i18n"
)

// テストで使う添付 ID（UUID 形式）。
const (
	viewImageID   = "0b6f9d3e-2f4a-4c7b-9f1d-6a1c2b3d4e5f"
	viewTextID    = "7c1e2d3f-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
	viewMissingID = "9f8e7d6c-5b4a-4932-8170-6f5e4d3c2b1a"
)

// partsJSON は content part 配列の JSON を返す。
func partsJSON(t *testing.T, parts ...transcript.Part) *string {
	t.Helper()
	data, err := json.Marshal(parts)
	if err != nil {
		t.Fatalf("parts の JSON 変換に失敗しました: %v", err)
	}
	raw := string(data)
	return &raw
}

func TestParseContentParts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  *string
		want []transcript.Part
	}{
		{name: "nil", raw: nil},
		{name: "空文字", raw: new("")},
		{name: "壊れた JSON", raw: new(`[{"type":`)},
		{name: "JSON null", raw: new("null")},
		{name: "文字列", raw: new(`"本文"`)},
		{name: "text part",
			raw:  partsJSON(t, transcript.Part{Type: "text", Text: "本文"}),
			want: []transcript.Part{{Type: "text", Text: "本文"}}},
		{
			name: "未知の part",
			raw:  partsJSON(t, transcript.Part{Type: "unknown"}),
			want: []transcript.Part{{Type: "unknown"}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := parseContentParts(test.raw); !reflect.DeepEqual(got, test.want) {
				t.Errorf("parseContentParts() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestUserMessageParts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		message    repository.Message
		wantText   string
		wantRefIDs []string
	}{
		{
			name:     "parts が無ければ本文をそのまま返す",
			message:  repository.Message{Content: "こんにちは"},
			wantText: "こんにちは",
		},
		{
			name: "空の parts_json は本文をそのまま返す",
			message: repository.Message{
				Content: "こんにちは", PartsJSON: new(""),
			},
			wantText: "こんにちは",
		},
		{
			name: "壊れた parts_json は本文をそのまま返す",
			message: repository.Message{
				Content: "こんにちは", PartsJSON: new(`[{"type":`),
			},
			wantText: "こんにちは",
		},
		{
			name: "text part と画像参照",
			message: repository.Message{Content: "説明して", PartsJSON: partsJSON(t,
				transcript.Part{Type: "text", Text: "説明して"},
				transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
					URL: "attachment://" + viewImageID, Detail: "auto"}},
			)},
			wantText:   "説明して",
			wantRefIDs: []string{viewImageID},
		},
		{
			name: "テキスト添付の参照 part は本文から除く",
			message: repository.Message{Content: "メモ", PartsJSON: partsJSON(t,
				transcript.Part{Type: "text", Text: "メモ"},
				transcript.Part{Type: "text", Text: "\nattachment://" + viewTextID},
			)},
			wantText:   "メモ",
			wantRefIDs: []string{viewTextID},
		},
		{
			name: "本文中の参照は本文として残す",
			message: repository.Message{Content: "確認しました", PartsJSON: partsJSON(t,
				transcript.Part{Type: "text", Text: "確認しました: attachment://" + viewImageID + " です"},
			)},
			wantText: "確認しました: attachment://" + viewImageID + " です",
		},
		{
			name: "参照形式でない画像 URL は添付にしない",
			message: repository.Message{Content: "画像", PartsJSON: partsJSON(t,
				transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
					URL: "data:image/png;base64,AAAA"}},
			)},
		},
		{
			name: "image_url が nil でも落ちない",
			message: repository.Message{Content: "画像", PartsJSON: partsJSON(t,
				transcript.Part{Type: "image_url"},
				transcript.Part{Type: "text", Text: "画像"},
			)},
			wantText: "画像",
		},
		{
			name: "同じ参照が複数あれば重複して返す",
			message: repository.Message{Content: "添付", PartsJSON: partsJSON(t,
				transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
					URL: "attachment://" + viewImageID}},
				transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
					URL: "attachment://" + viewImageID}},
			)},
			wantRefIDs: []string{viewImageID, viewImageID},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			text, references := userMessageParts(test.message)
			if text != test.wantText {
				t.Errorf("本文 = %q, want %q", text, test.wantText)
			}
			if len(references) != len(test.wantRefIDs) {
				t.Fatalf("参照 = %v, want %v", references, test.wantRefIDs)
			}
			for index, want := range test.wantRefIDs {
				if references[index] != want {
					t.Errorf("参照[%d] = %q, want %q", index, references[index], want)
				}
			}
		})
	}
}

func TestAttachmentViews(t *testing.T) {
	t.Parallel()
	width, height := 3, 2
	byID := map[string]repository.Attachment{
		viewImageID: {
			ID: viewImageID, Kind: "image", Filename: "picture.png",
			Width: &width, Height: &height,
		},
		viewTextID: {ID: viewTextID, Kind: "text", Filename: "memo.md"},
	}
	tests := []struct {
		name string
		ids  []string
		want []attachmentView
	}{
		{name: "参照なし", ids: nil},
		{
			name: "画像とテキスト",
			ids:  []string{viewImageID, viewTextID},
			want: []attachmentView{
				{ID: viewImageID, Kind: "image", Filename: "picture.png", Width: 3, Height: 2},
				{ID: viewTextID, Kind: "text", Filename: "memo.md"},
			},
		},
		{
			name: "未知の ID は表示しない",
			ids:  []string{viewMissingID, viewTextID},
			want: []attachmentView{{ID: viewTextID, Kind: "text", Filename: "memo.md"}},
		},
		{
			name: "順序は参照の順",
			ids:  []string{viewTextID, viewImageID},
			want: []attachmentView{
				{ID: viewTextID, Kind: "text", Filename: "memo.md"},
				{ID: viewImageID, Kind: "image", Filename: "picture.png", Width: 3, Height: 2},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := attachmentViews(test.ids, byID); !reflect.DeepEqual(got, test.want) {
				t.Errorf("attachmentViews() = %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestFooterShowsUnknownCostAsQuestionMark は R-CST-3 を確認する。
//
// 単価不明のターンを含む場合、コストは 0 ではなく $? を表示する。
func TestFooterShowsUnknownCostAsQuestionMark(t *testing.T) {
	cost := 0.5
	turns := []repository.Turn{
		{Seq: 1, PromptTokens: 10, CompletionTokens: 2, CachedTokens: 4, CostKnown: true, CostUSD: &cost},
	}
	if footer := buildFooter(turns, nil, 0); footer.CostLabel != "$0.500000" {
		t.Errorf("コスト判明時の CostLabel = %q, want $0.500000", footer.CostLabel)
	}

	// モデル応答前に失敗したターン（消費トークン 0）はコスト 0 として無視する。
	withFailed := append([]repository.Turn{{Seq: 0}}, turns...)
	if footer := buildFooter(withFailed, nil, 0); footer.CostLabel != "$0.500000" {
		t.Errorf("消費 0 の失敗ターン混在時の CostLabel = %q, want $0.500000", footer.CostLabel)
	}

	unknown := append(turns, repository.Turn{Seq: 2, PromptTokens: 3, CompletionTokens: 1})
	footer := buildFooter(unknown, nil, 0)
	if footer.CostLabel != "$?" {
		t.Errorf("コスト不明時の CostLabel = %q, want $?", footer.CostLabel)
	}
	if footer.CachedLabel == "" {
		t.Errorf("フッターのトークン表示 = %+v", footer)
	}
}

// TestFooterShowsContextPercent はフッターの context 使用率を確認する。
//
// 文脈長が分かるモデルでは使用率を併記し、不明なら空にして表示しない。
func TestFooterShowsContextPercent(t *testing.T) {
	turns := []repository.Turn{
		{Seq: 1, PromptTokens: 180000, CompletionTokens: 20000, ContextTokens: 200000},
	}
	footer := buildFooter(turns, nil, 200000)
	if footer.ContextLabel != "200.0k" {
		t.Errorf("ContextLabel = %q, want 200.0k", footer.ContextLabel)
	}
	if footer.ContextPercentLabel != "100%" {
		t.Errorf("ContextPercentLabel = %q, want 100%%", footer.ContextPercentLabel)
	}

	if unknown := buildFooter(turns, nil, 0); unknown.ContextPercentLabel != "" {
		t.Errorf("文脈長不明の ContextPercentLabel = %q, want 空", unknown.ContextPercentLabel)
	}

	small := buildFooter([]repository.Turn{{Seq: 1, PromptTokens: 1000, ContextTokens: 1000}}, nil, 200000)
	if small.ContextPercentLabel != "0.5%" {
		t.Errorf("小さい使用率の ContextPercentLabel = %q, want 0.5%%", small.ContextPercentLabel)
	}
}

// TestFooterContextIgnoresCumulativePromptTokens は、複数回のモデル呼び出しを合算した
// prompt_tokens が文脈サイズとして使われないことを確認する。
func TestFooterContextIgnoresCumulativePromptTokens(t *testing.T) {
	turns := []repository.Turn{
		{Seq: 1, PromptTokens: 1200000, CompletionTokens: 30000, ContextTokens: 200000},
	}
	footer := buildFooter(turns, nil, 1000000)
	if footer.ContextLabel != "200.0k" {
		t.Errorf("ContextLabel = %q, want 200.0k", footer.ContextLabel)
	}
	if footer.ContextPercentLabel != "20%" {
		t.Errorf("ContextPercentLabel = %q, want 20%%", footer.ContextPercentLabel)
	}
}

// TestFooterContextFallsBackToStatusLine は、context_tokens を保存していない
// ターンの context を最後のステータス行から読むことを確認する。
func TestFooterContextFallsBackToStatusLine(t *testing.T) {
	turns := []repository.Turn{
		{Seq: 1, PromptTokens: 500, CompletionTokens: 50},
		{Seq: 2, PromptTokens: 1300000, CompletionTokens: 900},
	}
	messages := []repository.Message{
		{Seq: 0, Role: transcript.RoleUser, Content: "[turn 1] context 42.1k tokens (cached 38.4k) | total in 42.1k out 0.1k | $0.00 | 1s"},
		{Seq: 1, Role: transcript.RoleUser, Content: "[turn 2] context 239.7k tokens (cached 239.4k) | total in 1431.4k out 1.4k | $0.00 | 45s"},
	}
	footer := buildFooter(turns, messages, 1000000)
	if footer.ContextLabel != "239.7k" {
		t.Errorf("ContextLabel = %q, want 239.7k", footer.ContextLabel)
	}
	if footer.ContextPercentLabel != "24%" {
		t.Errorf("ContextPercentLabel = %q, want 24%%", footer.ContextPercentLabel)
	}

	// 最後のターンのステータス行が無いときは、前のターンの値を流用しない。
	stale := buildFooter(turns, messages[:1], 1000000)
	if stale.ContextLabel != "0" || stale.ContextPercentLabel != "0.0%" {
		t.Errorf("ステータス行が無いときの context = %q (%q)", stale.ContextLabel, stale.ContextPercentLabel)
	}
}

// TestFooterCacheFromLastCall は、フッターの cache が直前呼び出し基準で
// ヒット率（cached / last prompt）を併記することを確認する。
func TestFooterCacheFromLastCall(t *testing.T) {
	turns := []repository.Turn{
		{
			Seq: 1, PromptTokens: 208585, CompletionTokens: 4759,
			CachedTokens: 190516, ContextTokens: 17515,
			LastPromptTokens: 17089, LastCachedTokens: 16628,
		},
		{
			Seq: 2, PromptTokens: 960878, CompletionTokens: 12114,
			CachedTokens: 901940, ContextTokens: 79243,
			LastPromptTokens: 75086, LastCachedTokens: 74356,
		},
	}
	footer := buildFooter(turns, nil, 0)
	if footer.CachedLabel != "74.4k" {
		t.Errorf("CachedLabel = %q, want 74.4k（セッション累計ではない）", footer.CachedLabel)
	}
	if footer.CachedHitLabel != "99%" {
		t.Errorf("CachedHitLabel = %q, want 99%%", footer.CachedHitLabel)
	}
}

// TestGroupTools は、メッセージ 1 件分のツール実行を 1 行の見出しへまとめることを確認する。
func TestGroupTools(t *testing.T) {
	runs := []toolRunView{
		{Name: "bash", Kind: agent.ToolKindSearch, State: "completed"},
		{Name: "bash", Kind: agent.ToolKindSearch, State: "completed"},
		{Name: "bash", Kind: agent.ToolKindRead, State: "completed"},
		{Name: "bash", Kind: agent.ToolKindRun, State: "completed"},
	}
	groups := groupTools(runs)
	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(groups))
	}
	if groups[0].Label != "検索2・読取1・実行1" {
		t.Errorf("Label = %q, want 検索2・読取1・実行1", groups[0].Label)
	}
	if groups[0].State != "completed" {
		t.Errorf("State = %q, want completed", groups[0].State)
	}
}

// TestBuildToolGroupState は、グループの状態が実行中 > 完了で決まり、失敗は全件/一部を区別することを確認する。
func TestBuildToolGroupState(t *testing.T) {
	running := buildToolGroup([]toolRunView{
		{Kind: agent.ToolKindRun, State: "completed"},
		{Kind: agent.ToolKindRun, State: "running"},
	})
	if running.State != "running" || running.Failed || running.FailedCount != 0 {
		t.Errorf("running = %q (failed=%v, failed_count=%d), want running", running.State, running.Failed, running.FailedCount)
	}
	// 一部だけ失敗しても全体は失敗扱いにしない（実行中が残っていても部分失敗）。
	partial := buildToolGroup([]toolRunView{
		{Kind: agent.ToolKindRun, State: "running"},
		{Kind: agent.ToolKindRun, State: "failed", Failed: true},
	})
	if partial.State != "partial_failed" || !partial.Failed || partial.FailedCount != 1 {
		t.Errorf("partial = %q (failed=%v, failed_count=%d), want partial_failed", partial.State, partial.Failed, partial.FailedCount)
	}
	// 全件失敗のときだけ failed になる。
	failed := buildToolGroup([]toolRunView{
		{Kind: agent.ToolKindRun, State: "failed", Failed: true},
		{Kind: agent.ToolKindRun, State: "failed", Failed: true},
	})
	if failed.State != "failed" || !failed.Failed || failed.FailedCount != 2 {
		t.Errorf("failed = %q (failed=%v, failed_count=%d), want failed", failed.State, failed.Failed, failed.FailedCount)
	}
}

// TestGroupConversationTools は、本文を挟まない連続ツール実行をメッセージ境界をまたいで
// 1 つのグループへまとめることを確認する。
func TestGroupConversationTools(t *testing.T) {
	messages := []messageView{
		{Role: transcript.RoleAssistant, HTML: "確認します", Tools: []toolRunView{{Kind: agent.ToolKindSearch, State: "completed"}}},
		{Role: transcript.RoleAssistant, Empty: true, Tools: []toolRunView{{Kind: agent.ToolKindRead, State: "completed"}}},
		{Role: transcript.RoleAssistant, Empty: true, Tools: []toolRunView{{Kind: agent.ToolKindRun, State: "completed"}}},
		{Role: transcript.RoleAssistant, HTML: "次です", Tools: []toolRunView{{Kind: agent.ToolKindRun, State: "completed"}}},
	}
	groupConversationTools(messages)
	if len(messages[0].ToolGroups) != 1 || len(messages[0].ToolGroups[0].Runs) != 3 {
		t.Fatalf("先頭グループ = %d 件, want 3 件", len(messages[0].ToolGroups[0].Runs))
	}
	if messages[0].ToolGroups[0].Label != "検索1・読取1・実行1" {
		t.Errorf("Label = %q, want 検索1・読取1・実行1", messages[0].ToolGroups[0].Label)
	}
	if len(messages[1].Tools) != 0 || len(messages[2].Tools) != 0 {
		t.Error("グループへ移したツールが元のメッセージに残っています")
	}
	if len(messages[3].ToolGroups) != 1 || len(messages[3].ToolGroups[0].Runs) != 1 {
		t.Error("本文を持つ応答が新しいグループを開始していません")
	}
}

// TestGroupConversationToolsSplitsOnUser は、user メッセージがグループの区切りになることを確認する。
func TestGroupConversationToolsSplitsOnUser(t *testing.T) {
	messages := []messageView{
		{Role: transcript.RoleAssistant, Empty: true, Tools: []toolRunView{{Kind: agent.ToolKindRun, State: "completed"}}},
		{Role: transcript.RoleUser, HTML: "続けて"},
		{Role: transcript.RoleAssistant, Empty: true, Tools: []toolRunView{{Kind: agent.ToolKindRun, State: "completed"}}},
	}
	groupConversationTools(messages)
	if len(messages[0].ToolGroups) != 1 || len(messages[0].ToolGroups[0].Runs) != 1 {
		t.Error("user の前のグループが正しくありません")
	}
	if len(messages[2].ToolGroups) != 1 || len(messages[2].ToolGroups[0].Runs) != 1 {
		t.Error("user の後のグループが正しくありません")
	}
}

// TestBuildToolGroupDuration は、グループ見出しにメンバーの実行時間の合計を出すことを確認する。
func TestBuildToolGroupDuration(t *testing.T) {
	first, second := int64(1200), int64(3600)
	group := buildToolGroup([]toolRunView{
		{Kind: agent.ToolKindSearch, State: "completed", DurationMS: &first},
		{Kind: agent.ToolKindRead, State: "completed", DurationMS: &second},
	})
	if group.DurationLabel != "4.8s" {
		t.Errorf("DurationLabel = %q, want 4.8s", group.DurationLabel)
	}
	unknown := buildToolGroup([]toolRunView{{Kind: agent.ToolKindRun, State: "completed"}})
	if unknown.DurationLabel != "" {
		t.Errorf("時間不明の DurationLabel = %q, want 空", unknown.DurationLabel)
	}
	// 1 件でも不明なら部分合計を出さない。
	partial := buildToolGroup([]toolRunView{
		{Kind: agent.ToolKindRun, State: "completed", DurationMS: &first},
		{Kind: agent.ToolKindRun, State: "completed"},
	})
	if partial.DurationLabel != "" {
		t.Errorf("一部不明の DurationLabel = %q, want 空", partial.DurationLabel)
	}
}

// TestBuildConversationShowsAssistantImage は assistant の画像が添付として表示されることを
// 確認する（画像の持ち主は assistant）。
func TestBuildConversationShowsAssistantImage(t *testing.T) {
	t.Parallel()
	width, height := 2, 2
	messages := []repository.Message{{
		Seq:     0,
		Role:    transcript.RoleAssistant,
		Content: "確認画像です。",
		PartsJSON: partsJSON(t,
			transcript.Part{Type: "text", Text: "確認画像です。"},
			transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
				URL: transcript.AttachmentScheme + viewImageID, Detail: "auto"}},
		),
	}}
	attachments := []repository.Attachment{{
		ID: viewImageID, Kind: "image", Filename: "image-0123abcd.png",
		Width: &width, Height: &height,
	}}
	view := buildConversation("session-1", messages, nil, attachments, "", 0, markdown.New())
	if len(view.Messages) != 1 {
		t.Fatalf("メッセージ数 = %d, want 1", len(view.Messages))
	}
	entry := view.Messages[0]
	if entry.Role != transcript.RoleAssistant {
		t.Errorf("role = %q, want assistant", entry.Role)
	}
	if entry.Empty || !strings.Contains(string(entry.HTML), "確認画像です") {
		t.Errorf("本文が描画されていません: %q", entry.HTML)
	}
	if len(entry.Attachments) != 1 || entry.Attachments[0].ID != viewImageID {
		t.Fatalf("添付 = %+v, want %s", entry.Attachments, viewImageID)
	}
}

// TestBuildConversationShowsToolImage は tool 結果の画像がツール実行へ添付されることを確認する。
func TestBuildConversationShowsToolImage(t *testing.T) {
	t.Parallel()
	turnID := "11111111-1111-4111-8111-111111111111"
	width, height := 2, 2
	calls := string(mustJSON(t, []transcript.ToolCall{{
		ID: "call-1", Type: "function",
		Function: transcript.ToolFunction{Name: "mcp__chrome__take_screenshot", Arguments: "{}"},
	}}))
	messages := []repository.Message{
		{Seq: 0, TurnID: &turnID, Role: transcript.RoleUser, Content: "撮って"},
		{Seq: 1, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "撮ります", ToolCallsJSON: &calls},
		{Seq: 2, TurnID: &turnID, Role: transcript.RoleTool, ToolCallID: new("call-1"),
			Content: "[image: image/png, 3 bytes]",
			PartsJSON: partsJSON(t,
				transcript.Part{Type: "text", Text: "[image: image/png, 3 bytes]"},
				transcript.Part{Type: "image_url", ImageURL: &transcript.ImageURL{
					URL: transcript.AttachmentScheme + viewImageID, Detail: "auto"}},
			)},
	}
	attachments := []repository.Attachment{{
		ID: viewImageID, Kind: "image", Filename: "image-0123abcd.png",
		Width: &width, Height: &height,
	}}
	view := buildConversation("session-1", messages, nil, attachments, "", 0, markdown.New())
	var found bool
	for _, m := range view.Messages {
		for _, g := range m.ToolGroups {
			for _, run := range g.Runs {
				if len(run.Attachments) == 1 && run.Attachments[0].ID == viewImageID {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("ツール画像が表示にありません: %+v", view.Messages)
	}
	dto := toDTO(view)
	data, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	if !strings.Contains(string(data), `"attachments":[{"id":"`+viewImageID+`"`) {
		t.Fatalf("DTO にツール添付がありません: %s", data)
	}
}

func TestGroupSessionsByCWD(t *testing.T) {
	t.Parallel()
	rows := []chat.SessionRow{
		{ID: "a", CWD: "/work/a"},
		{ID: "b", CWD: "/work/b"},
		{ID: "c", CWD: "/work/a"},
		{ID: "d", CWD: ""},
	}
	groups := groupSessionsByCWD(rows)
	if len(groups) != 3 {
		t.Fatalf("グループ数 = %d, want 3", len(groups))
	}
	if groups[0].Path != "/work/a" || groups[1].Path != "/work/b" {
		t.Errorf("並び = %q, %q, want /work/a, /work/b", groups[0].Path, groups[1].Path)
	}
	if len(groups[0].Rows) != 2 || groups[0].Rows[0].ID != "a" || groups[0].Rows[1].ID != "c" {
		t.Errorf("グループ /work/a の行 = %+v, want a, c", groups[0].Rows)
	}
	if len(groups[2].Rows) != 1 || groups[2].Rows[0].ID != "d" {
		t.Errorf("空 cwd の行 = %+v, want d", groups[2].Rows)
	}
	if groups[2].Path == "" {
		t.Error("空 cwd の見出しが空です")
	}
	if groups[0].ID == groups[1].ID {
		t.Error("見出しの id が重複しています")
	}
}

// TestSessionListRendersCWDHeadings は CWD まとまりが DTO のグループとして
// 頭出しされることを固定する（P1-2: 断片描画から DTO 検証へ移行）。
func TestSessionListRendersCWDHeadings(t *testing.T) {
	t.Parallel()
	rows := []chat.SessionRow{
		{ID: "a", Title: "A", CWD: "/work/a"},
		{ID: "b", Title: "B", CWD: "/work/b"},
		{ID: "c", Title: "C", CWD: "/work/a"},
	}
	groups := toTopGroups(groupSessionsByCWD(rows), i18n.LocaleJA)
	if len(groups) != 2 {
		t.Fatalf("グループ数 = %d, want 2", len(groups))
	}
	if groups[0].Path != "/work/a" || groups[1].Path != "/work/b" {
		t.Errorf("グループのパス = %q, %q, want /work/a, /work/b", groups[0].Path, groups[1].Path)
	}
	if groups[0].ID != "0" || groups[1].ID != "1" {
		t.Errorf("グループ ID = %q, %q, want 0, 1（タブ/パネルの id 規則 cwd-tab-{id}）", groups[0].ID, groups[1].ID)
	}
	// 同名ラベルのタブは親要素で区別できること（末尾要素 "a" / "b"）。
	if groups[0].Label != "a" || groups[1].Label != "b" {
		t.Errorf("タブラベル = %q, %q, want a, b", groups[0].Label, groups[1].Label)
	}
	total := 0
	for _, g := range groups {
		total += len(g.Rows)
	}
	if total != 3 {
		t.Errorf("行総数 = %d, want 3", total)
	}
}

// TestToolOutputAndUserTextAreNotMarkdown は、ツール出力とユーザー本文が
// Markdown 変換されないことを固定する（AI 本文だけが Markdown）。
// 例: git status -sb の行頭 `## branch` が見出し化して大きく表示されるのを防ぐ。
func TestToolOutputAndUserTextAreNotMarkdown(t *testing.T) {
	t.Parallel()
	turnID := "11111111-1111-4111-8111-111111111111"
	calls := string(mustJSON(t, []transcript.ToolCall{{
		ID: "call-1", Type: "function",
		Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"git status -sb"}`},
	}}))
	messages := []repository.Message{
		{Seq: 0, TurnID: &turnID, Role: transcript.RoleUser, Content: "# タイトル\n## 見出し\n**太字**\n---\n<script>alert(1)</script>"},
		{Seq: 1, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "# AI見出し\n\n**太字**", ToolCallsJSON: &calls},
		{Seq: 2, TurnID: &turnID, Role: transcript.RoleTool, ToolCallID: new("call-1"),
			Content: "## feature/openai-responses...origin/feature/openai-responses\n---\n**hi**\nfoo\n---\nbar\n<script>alert(1)</script>\nexit code: 0"},
	}
	view := buildConversation("session-1", messages, nil, nil, "", 0, markdown.New())
	if len(view.Messages) != 2 {
		t.Fatalf("メッセージ数 = %d, want 2", len(view.Messages))
	}
	userHTML := string(view.Messages[0].HTML)
	if strings.Contains(userHTML, "<h1>") || strings.Contains(userHTML, "<h2>") || strings.Contains(userHTML, "<strong>") {
		t.Errorf("ユーザー本文が Markdown 化されています: %q", userHTML)
	}
	if !strings.Contains(userHTML, "# タイトル") || !strings.Contains(userHTML, "&lt;script&gt;") {
		t.Errorf("ユーザー本文が生テキストとしてエスケープされていません: %q", userHTML)
	}
	assistantHTML := string(view.Messages[1].HTML)
	if !strings.Contains(assistantHTML, "<h1>") || !strings.Contains(assistantHTML, "<strong>") {
		t.Errorf("AI 本文が Markdown 化されていません: %q", assistantHTML)
	}
	var toolHTML string
	for _, group := range view.Messages[1].ToolGroups {
		for _, run := range group.Runs {
			toolHTML = string(run.Output)
		}
	}
	if toolHTML == "" {
		t.Fatal("ツール出力が空です")
	}
	if strings.Contains(toolHTML, "<h1>") || strings.Contains(toolHTML, "<h2>") || strings.Contains(toolHTML, "<strong>") || strings.Contains(toolHTML, "<hr") {
		t.Errorf("ツール出力が Markdown 化されています: %q", toolHTML)
	}
	if !strings.Contains(toolHTML, "## feature/openai-responses") || !strings.Contains(toolHTML, "&lt;script&gt;") {
		t.Errorf("ツール出力が生テキストとしてエスケープされていません: %q", toolHTML)
	}
	// コピー用 DTO: assistant だけ Markdown 原文を持ち、user は空（omitempty）。
	dto := toDTO(view)
	if len(dto.Messages) != 2 {
		t.Fatalf("DTO メッセージ数 = %d, want 2", len(dto.Messages))
	}
	if got, want := dto.Messages[1].Markdown, "# AI見出し\n\n**太字**"; got != want {
		t.Errorf("assistant の Markdown = %q, want %q", got, want)
	}
	if dto.Messages[0].Markdown != "" {
		t.Errorf("user の Markdown = %q, want 空", dto.Messages[0].Markdown)
	}
}

// TestBuildConversationDropsEmptiedAssistant は、ツールを直前グループへ移した後の
// 空 assistant が DTO に残らないことを固定する。
// 残すと再入時に空 <article> となり gap で隙間が空く（実行中はライブ表示に無い現象）。
func TestBuildConversationDropsEmptiedAssistant(t *testing.T) {
	t.Parallel()
	turnID := "11111111-1111-4111-8111-111111111111"
	calls1 := string(mustJSON(t, []transcript.ToolCall{{
		ID: "call-1", Type: "function",
		Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"ls"}`},
	}}))
	calls2 := string(mustJSON(t, []transcript.ToolCall{{
		ID: "call-2", Type: "function",
		Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"pwd"}`},
	}}))
	messages := []repository.Message{
		{Seq: 0, TurnID: &turnID, Role: transcript.RoleUser, Content: "質問"},
		{Seq: 1, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "前の本文", ToolCallsJSON: &calls1},
		{Seq: 2, TurnID: &turnID, Role: transcript.RoleTool, ToolCallID: new("call-1"), Content: "ok\nexit code: 0"},
		{Seq: 3, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "", ToolCallsJSON: &calls2},
		{Seq: 4, TurnID: &turnID, Role: transcript.RoleTool, ToolCallID: new("call-2"), Content: "ok\nexit code: 0"},
		{Seq: 5, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "後続本文"},
	}
	view := buildConversation("session-1", messages, nil, nil, "", 0, markdown.New())
	var seqs []int
	for _, m := range view.Messages {
		seqs = append(seqs, m.Seq)
		if m.Role == transcript.RoleAssistant && m.Empty && len(m.ToolGroups) == 0 && len(m.Attachments) == 0 {
			t.Errorf("空 assistant が残っています: %+v", m)
		}
	}
	// seq3（空反復）が落ち、seq1 グループへ call-2 が移っていること
	if len(seqs) != 3 || seqs[0] != 0 || seqs[1] != 1 || seqs[2] != 5 {
		t.Fatalf("seqs = %v, want [0 1 5]", seqs)
	}
	found := false
	for _, m := range view.Messages {
		for _, g := range m.ToolGroups {
			if len(g.Runs) == 2 {
				found = true
			}
		}
	}
	if !found {
		t.Error("call-2 が先頭グループへ移っていません")
	}
}

// TestBuildConversationShowsHandoffSummary は引き継ぎ要約ノートだけを
// 専用カードとして表示し、通常の [harness] ノートは非表示のままにすることを固定する。
func TestBuildConversationShowsHandoffSummary(t *testing.T) {
	t.Parallel()
	messages := []repository.Message{
		{Seq: 0, Role: transcript.RoleUser, Content: transcript.HandoffSummaryPrefix + "- 要点\n- <script>x</script>"},
		{Seq: 1, Role: transcript.RoleUser, Content: "[harness] 古いツール出力を省略してコンテキストを圧縮しました。"},
		{Seq: 2, Role: transcript.RoleUser, Content: "質問"},
	}
	view := buildConversation("session-1", messages, nil, nil, "", 0, markdown.New())
	if len(view.Messages) != 2 {
		t.Fatalf("表示メッセージ数 = %d, want 2: %+v", len(view.Messages), view.Messages)
	}
	summary := view.Messages[0]
	if summary.Kind != messageKindHandoffSummary {
		t.Errorf("要約カードの Kind = %q, want %q", summary.Kind, messageKindHandoffSummary)
	}
	if summary.Seq != 0 || summary.Role != transcript.RoleUser {
		t.Errorf("要約カード = %+v", summary)
	}
	html := string(summary.HTML)
	if !strings.Contains(html, "<li>要点</li>") ||
		strings.Contains(html, "<script") || strings.Contains(html, "[harness]") {
		t.Errorf("要約本文の Markdown HTML が不正です: %q", html)
	}
	if summary.RawText != "- 要点\n- <script>x</script>" {
		t.Errorf("要約本文の RawText = %q", summary.RawText)
	}
	if view.Messages[1].Kind != "" || !strings.Contains(string(view.Messages[1].HTML), "質問") {
		t.Errorf("通常のユーザーメッセージが不正です: %+v", view.Messages[1])
	}
	dto := toDTO(view)
	if len(dto.Messages) != 2 || dto.Messages[0].Kind != messageKindHandoffSummary {
		t.Errorf("DTO に要約カードの Kind がありません: %+v", dto.Messages)
	}
}
