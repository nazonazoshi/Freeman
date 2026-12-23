package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"freeman/internal/i18n"
	"freeman/internal/repository"
	"freeman/internal/transcript"
	"freeman/internal/web/chat"
	"freeman/internal/web/markdown"
)

// dtoFixtureMessages は識別子・ツール・部分保存を含む会話を返す。
func dtoFixtureMessages(t *testing.T) ([]repository.Message, []repository.Turn, []repository.Attachment, string) {
	t.Helper()
	turnID := "11111111-1111-4111-8111-111111111111"
	activeID := "22222222-2222-4222-8222-222222222222"
	calls := string(mustJSON(t, []transcript.ToolCall{{
		ID: "call-1", Type: "function",
		Function: transcript.ToolFunction{Name: "bash", Arguments: `{"command":"ls"}`},
	}}))
	// 部分保存は投影の末尾にだけ在る（Upsert位置 = len(items)+len(pending)）。
	messages := []repository.Message{
		{Seq: 0, TurnID: &turnID, Role: transcript.RoleUser, Content: "質問"},
		{Seq: 1, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "確認します",
			ToolCallsJSON: &calls},
		{Seq: 2, TurnID: &turnID, Role: transcript.RoleTool, ToolCallID: new("call-1"), Content: "ファイル一覧\nexit code: 0"},
		{Seq: 3, TurnID: &activeID, Role: transcript.RoleAssistant, Content: "実行中の部分本文"},
	}
	turns := []repository.Turn{
		{ID: turnID, Seq: 1},
		{ID: activeID, Seq: 2},
	}
	return messages, turns, nil, activeID
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("JSON化に失敗しました: %v", err)
	}
	return b
}

// TestConversationDTOShape は JSON shape と安定識別子を固定する（S1-1 / §4.2）。
func TestConversationDTOShape(t *testing.T) {
	t.Parallel()
	messages, turns, attachments, activeID := dtoFixtureMessages(t)
	view := buildConversation("session-1", excludeRunningPartial(messages, activeID),
		turns, attachments, activeID, 0, markdown.New())
	view.Footer.Provider = "prov"
	view.Footer.Model = "model"
	view.Followups = followupViews(i18n.LocaleJA, []chat.Followup{{ID: "f-1", Text: "追記", AttachmentIDs: []string{viewTextID}}})

	dto := toDTO(view)
	data, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		`"session_id":"session-1"`, `"active_turn_id":"` + activeID + `"`, `"active_turn_seq":2`,
		`"seq":0`, `"turn_id":"11111111-1111-4111-8111-111111111111"`,
		`"tool_call_id":"call-1"`, `"id":"call-1"`,
		`"id":"f-1"`, `"text":"追記"`, `"provider":"prov"`, `"model":"model"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("DTO JSON に %s がありません: %s", want, body)
		}
	}
	// 案 A: 部分保存行は DTO に含まない（件数と Seq で固定する）
	if strings.Contains(body, "実行中の部分本文") {
		t.Errorf("実行中部分保存行が DTO に残っています: %s", body)
	}
	if len(dto.Messages) != 2 {
		t.Errorf("DTO メッセージ数 = %d, want 2（部分行除外後）: %+v", len(dto.Messages), dto.Messages)
	}
	for i, wantSeq := range []int{0, 1} {
		if i < len(dto.Messages) && dto.Messages[i].Seq != wantSeq {
			t.Errorf("DTO メッセージ[%d].Seq = %d, want %d", i, dto.Messages[i].Seq, wantSeq)
		}
	}
	// 空の DTO でも配列になる（Svelte 側の前提）
	empty := toDTO(conversationView{SessionID: "s"})
	data, _ = json.Marshal(empty)
	if !strings.Contains(string(data), `"messages":[]`) || !strings.Contains(string(data), `"followups":[]`) {
		t.Errorf("空 DTO が配列になりません: %s", data)
	}
}

// TestLatestTurnError は最新ターンの異常終了理由だけを画面用 DTO に載せる（子画面の失敗表示）。
func TestLatestTurnError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		turns []repository.Turn
		want  string
	}{
		{name: "ターン無し", want: ""},
		{name: "正常完了", turns: []repository.Turn{{Status: repository.TurnReplied}}, want: ""},
		{name: "実行中", turns: []repository.Turn{{Status: repository.TurnRunning}}, want: ""},
		{name: "error 理由あり", turns: []repository.Turn{{Status: repository.TurnError, Error: new("JSON 不正")}}, want: "JSON 不正"},
		{name: "error 理由なし", turns: []repository.Turn{{Status: repository.TurnError}}, want: "ターンが失敗しました。"},
		{name: "上限停止 理由あり", turns: []repository.Turn{{Status: repository.TurnStoppedMaxDuration, Error: new("時間上限")}}, want: "時間上限"},
		{name: "過去 error のあと正常完了", turns: []repository.Turn{
			{Status: repository.TurnError, Error: new("過去")},
			{Status: repository.TurnReplied},
		}, want: ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := latestTurnError(tt.turns); got != tt.want {
				t.Errorf("latestTurnError = %q, want %q", got, tt.want)
			}
		})
	}

	dto := toDTO(conversationView{SessionID: "session-1", TurnError: "壊れた応答"})
	data, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("DTO の JSON 化に失敗しました: %v", err)
	}
	if !strings.Contains(string(data), `"turn_error":"壊れた応答"`) {
		t.Errorf("turn_error が DTO JSON にありません: %s", data)
	}
}

// TestExcludeRunningPartial は案 A の除外条件を固定する（§4.3）。
func TestExcludeRunningPartial(t *testing.T) {
	t.Parallel()
	turnID := "11111111-1111-4111-8111-111111111111"
	activeID := "22222222-2222-4222-8222-222222222222"
	calls := `[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{}"}}]`
	// fromSeq は投影末尾の連続した active assistant 行の先頭。
	tests := []struct {
		name    string
		message repository.Message
		active  string
		fromSeq int
		want    bool
	}{
		{name: "実行中の部分行", active: activeID, fromSeq: 3, want: true,
			message: repository.Message{Seq: 3, TurnID: &activeID, Role: transcript.RoleAssistant, Content: "途中"}},
		{name: "過去ターンの本文だけの行", active: activeID, fromSeq: 3, want: false,
			message: repository.Message{Seq: 1, TurnID: &turnID, Role: transcript.RoleAssistant, Content: "確定"}},
		{name: "投影内の確定行は TurnID一致でも残す", active: activeID, fromSeq: 3, want: false,
			message: repository.Message{Seq: 2, TurnID: &activeID, Role: transcript.RoleAssistant, Content: "確認", ToolCallsJSON: &calls}},
		{name: "active無しでは残す", active: "", fromSeq: 0, want: false,
			message: repository.Message{Seq: 3, TurnID: &activeID, Role: transcript.RoleAssistant, Content: "途中"}},
		{name: "user行は残す", active: activeID, fromSeq: 3, want: false,
			message: repository.Message{Seq: 4, TurnID: &activeID, Role: transcript.RoleUser, Content: "次"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isRunningPartial(tt.message, tt.active, tt.fromSeq); got != tt.want {
				t.Errorf("isRunningPartial = %v, want %v", got, tt.want)
			}
		})
	}

	// 確定反復（ツール呼び出し行）は除外後も会話に残る
	messages := []repository.Message{
		{Seq: 0, TurnID: &turnID, Role: transcript.RoleUser, Content: "依頼"},
		{Seq: 1, TurnID: &activeID, Role: transcript.RoleAssistant, Content: "確認", ToolCallsJSON: &calls},
		{Seq: 2, TurnID: &activeID, Role: transcript.RoleAssistant, Content: "部分本文"},
	}
	filtered := excludeRunningPartial(messages, activeID)
	if len(filtered) != 2 || filtered[1].Content != "確認" {
		t.Errorf("除外後のメッセージ = %+v, want 確定行のみ残る", filtered)
	}
}
