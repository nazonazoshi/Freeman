package chat

import (
	"context"
	"strings"
	"time"

	"freeman/internal/repository"
	"freeman/internal/subagent"
)

// SubagentRunRow は GET /sessions/:id/subagents の1行（第2期 §8.1）。
type SubagentRunRow struct {
	ID    string `json:"id"`
	Async bool   `json:"async"`
	// Name はパネル左端に出す表示名（label → preset → 子タイトル → 【無題】）。
	// preset はパネル先頭に別カラムで出すため、ここには含めずラベルを優先する。
	Name           string     `json:"name"`
	Preset         string     `json:"preset,omitempty"`
	Label          string     `json:"label,omitempty"`
	Task           string     `json:"task"`
	Provider       string     `json:"provider"`
	Model          string     `json:"model"`
	Status         string     `json:"status"`
	Error          *string    `json:"error,omitempty"`
	Calls          int        `json:"calls"`
	StartedAt      time.Time  `json:"started_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
	ElapsedMS      int64      `json:"elapsed_ms"`
	ChildSessionID string     `json:"child_session_id"`
}

// SubagentsView は親セッションの子 run 直近20件と未通知件数（§8.1）。
type SubagentsView struct {
	Runs       []SubagentRunRow `json:"runs"`
	Unnotified int              `json:"unnotified"`
}

// ToRunSnapshot は chat.SubagentsView を subagent.RunSnapshot へ変換するアダプタ（§5.3）。
//
// 行変換の正本は subagentRunRowOf の一本化を保ち、各 Row を RunSnapshotRow へ写す。
// subagent → chat の逆 import は循環になるため、変換は chat 側に置く。
func (v SubagentsView) ToRunSnapshot() subagent.RunSnapshot {
	runs := make([]subagent.RunSnapshotRow, 0, len(v.Runs))
	for _, row := range v.Runs {
		runs = append(runs, subagent.RunSnapshotRow{
			ID:             row.ID,
			Async:          row.Async,
			Name:           row.Name,
			Preset:         row.Preset,
			Label:          row.Label,
			Task:           row.Task,
			Provider:       row.Provider,
			Model:          row.Model,
			Status:         row.Status,
			Error:          row.Error,
			Calls:          row.Calls,
			StartedAt:      row.StartedAt,
			EndedAt:        row.EndedAt,
			ElapsedMS:      row.ElapsedMS,
			ChildSessionID: row.ChildSessionID,
		})
	}
	return subagent.RunSnapshot{Runs: runs, Unnotified: v.Unnotified}
}

// SubagentRuns は親セッションの子 run を返す（直近20件・新しい順）。
func (s *Service) SubagentRuns(ctx context.Context, sessionID string) (SubagentsView, error) {
	if err := s.requireVisibleSession(ctx, sessionID); err != nil {
		return SubagentsView{}, err
	}
	rows, err := s.repos.SubagentRuns.ListRecentByParent(ctx, sessionID, 20)
	if err != nil {
		return SubagentsView{}, err
	}
	titles, err := s.childTitles(ctx, sessionID)
	if err != nil {
		return SubagentsView{}, err
	}
	out := make([]SubagentRunRow, 0, len(rows))
	untitled := s.untitledSubagentName()
	for i := range rows {
		out = append(out, subagentRunRowOf(&rows[i], titles[rows[i].ChildSessionID], untitled))
	}
	unnotified, err := s.repos.SubagentRuns.ListUnnotified(ctx, sessionID)
	if err != nil {
		return SubagentsView{}, err
	}
	return SubagentsView{Runs: out, Unnotified: len(unnotified)}, nil
}

// childTitles は親の子セッションの ID → タイトルを 1 クエリで返す（サブエージェント名の候補）。
func (s *Service) childTitles(ctx context.Context, parentID string) (map[string]string, error) {
	children, err := s.sessions.Children(ctx, parentID)
	if err != nil {
		return nil, err
	}
	titles := make(map[string]string, len(children))
	for _, child := range children {
		titles[child.ID] = child.Title
	}
	return titles, nil
}

// subagentNameMaxRunes はパネル左端の名前の上限（label 入力上限と同じ 20 ルーン）。
const subagentNameMaxRunes = 20

// subagentName はパネル左端の名前を返す（label → preset → 子タイトル → 未設定時の文言）。
//
// 候補ごとに 20 ルーンへ切り詰め、表示幅を揃える。子タイトルには
// "subagent: " 接頭辞が付くことがあるため、付いていれば落としてから切り詰める。
func subagentName(label, preset, title, untitled string) string {
	title = strings.TrimPrefix(title, "subagent: ")
	for _, candidate := range []string{label, preset, title} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return truncateNameRunes(trimmed)
		}
	}
	return untitled
}

// truncateNameRunes は名前を 20 ルーンへ切り詰める（切り詰めたら末尾に … を付ける）。
func truncateNameRunes(name string) string {
	runes := []rune(name)
	if len(runes) <= subagentNameMaxRunes {
		return name
	}
	return string(runes[:subagentNameMaxRunes]) + "…"
}

// subagentRunRowOf は repository.Run を DTO へ変換する。
func subagentRunRowOf(row *repository.Run, childTitle, untitled string) SubagentRunRow {
	task := row.Task
	if runes := []rune(task); len(runes) > 80 {
		task = string(runes[:80])
	}
	elapsed := int64(0)
	if row.EndedAt != nil {
		elapsed = row.EndedAt.Sub(row.StartedAt).Milliseconds()
	} else {
		elapsed = time.Since(row.StartedAt).Milliseconds()
	}
	out := SubagentRunRow{
		ID:             row.ID,
		Async:          row.Async,
		Task:           task,
		Provider:       row.Provider,
		Model:          row.Model,
		Status:         string(row.Status),
		Calls:          row.Calls,
		StartedAt:      row.StartedAt,
		EndedAt:        row.EndedAt,
		ElapsedMS:      elapsed,
		ChildSessionID: row.ChildSessionID,
	}
	if row.Preset != nil {
		out.Preset = strings.TrimSpace(*row.Preset)
	}
	if row.Label != nil {
		out.Label = strings.TrimSpace(*row.Label)
	}
	if row.Error != nil && strings.TrimSpace(*row.Error) != "" {
		errText := *row.Error
		out.Error = &errText
	}
	out.Name = subagentName(out.Label, out.Preset, childTitle, untitled)
	return out
}
