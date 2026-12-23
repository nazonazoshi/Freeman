package subagent_test

import (
	"path/filepath"
	"strings"
	"testing"

	"freeman/internal/prompt"
	"freeman/internal/subagent"
)

// expectedBoundary は仕様書 §4.4.4 の境界節（親 ID を埋めた全文）。
const expectedBoundary = `## Subagent boundary
You are a subagent launched by parent session parent-1. You have the same tools
as the parent, except the subagent tool.
- Your task defines your role and scope. Follow it exactly, including any
  instruction not to edit files.
- Your final message is returned to the parent. Intermediate output is not shown to the user.
- Do not ask questions. There is no channel back to the parent mid-run.
- If the work is read-only, make the best decision and report the assumptions you made.
- Before an irreversible or destructive change that the task does not clearly authorize,
  stop and report what is unclear, what you already did, and what you left untouched.
- Do not launch other subagents. The subagent tool is not available to you.
- Keep the final message focused: what you did, what you found, and what remains.
- List every file you changed and the result of any verification you ran.
`

// TestChildSystemAddsBoundary は子の system プロンプトを確認する（A69）。
func TestChildSystemAddsBoundary(t *testing.T) {
	transcriptPath := filepath.Join(t.TempDir(), "sessions", "child-1", "transcript.json")
	appendPrompt := "回答は日本語で書いてください。"
	system, err := subagent.ChildSystem("parent-1", prompt.Options{
		TranscriptPath: transcriptPath,
		AppendPrompt:   appendPrompt,
	})
	if err != nil {
		t.Fatalf("ChildSystem が失敗しました: %v", err)
	}

	base, err := prompt.System(prompt.Options{
		TranscriptPath: transcriptPath,
		AppendPrompt:   appendPrompt,
	})
	if err != nil {
		t.Fatalf("prompt.System が失敗しました: %v", err)
	}
	// 親と同じ組み込みプロンプト（利用者の追記を含む）+ 境界文の順に並ぶ。
	if !strings.HasPrefix(system, strings.TrimRight(base, "\n")+"\n\n") {
		t.Fatalf("子の system プロンプトが組み込みプロンプトで始まっていません:\n%s", system)
	}
	if !strings.HasSuffix(system, expectedBoundary) {
		t.Fatalf("境界文が仕様と一致しません:\n%s", system)
	}
	if strings.Contains(system, "## Progress updates") {
		t.Fatal("子の system プロンプトに進捗節が残っています")
	}
}

// TestChildContextAddsParentSession は <context> の子用の行を確認する（A69 / R-SUB-16）。
func TestChildContextAddsParentSession(t *testing.T) {
	f := newFixture(t)
	f.chat.push(step{text: "ok"})
	result := f.runCall(t, subagent.CallInput{Tasks: []subagent.Input{{Task: "調査"}}})

	child, err := f.sessions.Open(t.Context(), result.Outcomes[0].ChildSessionID)
	if err != nil {
		t.Fatalf("子セッションを開けませんでした: %v", err)
	}
	opts := subagent.ChildContext(f.parent, child)
	if opts.ParentSession != f.parent.ID() {
		t.Fatalf("ParentSession = %q, want %q", opts.ParentSession, f.parent.ID())
	}
	if opts.SessionID != child.ID() || opts.CWD != child.CWD() || opts.Model != child.Model() {
		t.Fatalf("子の値が入っていません: %+v", opts)
	}

	block := prompt.Context(opts)
	if !strings.Contains(block, "- parent_session: "+f.parent.ID()) {
		t.Fatalf("<context> に parent_session がありません:\n%s", block)
	}
	if strings.Contains(block, "parent_transcript") {
		t.Fatalf("<context> に parent_transcript があります:\n%s", block)
	}
}
