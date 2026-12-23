package handler

import (
	"strings"
	"testing"

	"freeman/internal/repository"
	"freeman/internal/transcript"
	"freeman/internal/web/markdown"
)

// TestBuildConversationShowsInjectedUserMessage は差し込みが会話に表示され、
// [user] の目印が本文から落ちることを固定する（R-AGT-9）。
func TestBuildConversationShowsInjectedUserMessage(t *testing.T) {
	md := markdown.New()
	messages := []repository.Message{
		{Seq: 0, Role: transcript.RoleUser, Content: "最初の依頼"},
		{Seq: 1, Role: transcript.RoleAssistant, Content: "作業中です"},
		{Seq: 2, Role: transcript.RoleUser, Content: transcript.InjectPrefix + " 追加の指示"},
		{Seq: 3, Role: transcript.RoleAssistant, Content: "反映しました"},
		{Seq: 4, Role: transcript.RoleUser, Content: "[turn 2] context 1.0k"},
	}
	view := buildConversation("session-1", messages, nil, nil, "", 0, md)

	var users int
	var injectedHTML string
	for _, message := range view.Messages {
		if message.Role != transcript.RoleUser {
			continue
		}
		users++
		if strings.Contains(string(message.HTML), "追加の指示") {
			injectedHTML = string(message.HTML)
		}
	}
	if users != 2 {
		t.Fatalf("user メッセージ数 = %d, want 2（差し込みは表示し、ステータス行は出さない）", users)
	}
	if strings.Contains(injectedHTML, transcript.InjectPrefix) {
		t.Errorf("差し込みの目印が本文に残っています: %q", injectedHTML)
	}
}
