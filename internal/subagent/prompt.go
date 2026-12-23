package subagent

import (
	"fmt"
	"strings"

	"freeman/internal/prompt"
	"freeman/internal/session"
)

// boundaryTemplate は子の system プロンプト末尾へ足す固定文（§4.4.4 / R-SUB-16a）。
//
// %s は親セッション ID。親の transcript のパスは渡さない（D-SUB-9）。
const boundaryTemplate = `## Subagent boundary
You are a subagent launched by parent session %s. You have the same tools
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

// ChildSystem は子の system プロンプトを組み立てる（§4.4.4）。
//
// opts は子の TranscriptPath と親の AppendPrompt を渡す。
func ChildSystem(parentID string, opts prompt.Options) (string, error) {
	system, err := prompt.System(opts)
	if err != nil {
		return "", err
	}
	boundary := fmt.Sprintf(boundaryTemplate, strings.TrimSpace(parentID))
	return strings.TrimRight(system, "\n") + "\n\n" + boundary, nil
}

// ChildContext は子の初回 <context> の入力を作る（R-SUB-16）。
//
// 子の値を使い、親セッションの行だけを足す。親の transcript は渡さない（D-SUB-9）。
func ChildContext(parent *session.Session, child *session.Session) prompt.ContextOptions {
	return prompt.ContextOptions{
		CWD:            child.CWD(),
		SessionID:      child.ID(),
		Provider:       child.Provider(),
		Model:          child.Model(),
		TranscriptPath: child.TranscriptPath(),
		ParentSession:  parent.ID(),
	}
}
