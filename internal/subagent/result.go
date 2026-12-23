package subagent

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// maxOutputBytes は Format が返す本文の上限（8 MiB）。最終防衛の切り詰め（R-SUB-18）。
const maxOutputBytes = 8 << 20

// truncationMarker は最終防衛で切り詰めたことを示す印。
const truncationMarker = "\n[truncated by subagent]"

// Format は呼び出し結果を親へ返す本文に整形する（§4.5.1）。
//
// 単一実行は 1 行ヘッダ + 本文、複数は全体ヘッダ + 見出しごとの本文にする。
// 切り詰めは tool.Registry の共通経路（R-TOL-10）に任せ、ここでは 8 MiB の最終防衛だけを行う。
func Format(result *CallResult) string {
	if result == nil || len(result.Outcomes) == 0 {
		return "ERROR: subagent returned no output"
	}
	var builder strings.Builder
	if len(result.Outcomes) == 1 {
		builder.WriteString(formatSingle(result))
	} else {
		builder.WriteString(formatMany(result))
	}
	return truncateOutput(builder.String())
}

// formatSingle は単一実行の本文を作る。
func formatSingle(result *CallResult) string {
	outcome := result.Outcomes[0]
	if outcome.Async && outcome.Status == StatusRunningAsync {
		return fmt.Sprintf("[subagent] started · run %s · check with action \"status\"", outcome.RunID)
	}
	head := "[subagent]"
	if name := outcomeName(outcome); name != "" {
		head = "[subagent: " + name + "]"
	}
	parts := []string{statusText(outcome)}
	if outcome.Partial {
		parts = append(parts, "partial")
	}
	parts = append(parts, fmt.Sprintf("%d calls", outcome.Calls), formatCost(outcome))
	header := head + " " + strings.Join(parts, " · ")
	if result.BudgetExceeded {
		header += " · " + budgetText(result)
	}
	return header + "\n" + body(outcome)
}

// formatMany は複数タスクの本文を作る。結果は tasks の順に並べる。
func formatMany(result *CallResult) string {
	header := fmt.Sprintf("[subagent] %d tasks: %s", len(result.Outcomes), statusCounts(result.Outcomes))
	if result.BudgetExceeded {
		header += " · " + budgetText(result)
	} else {
		header += fmt.Sprintf(" (%.1fs)", result.Elapsed.Seconds())
	}
	lines := []string{header}
	for _, outcome := range result.Outcomes {
		line := fmt.Sprintf("### %s — %s", outcomeName(outcome), statusText(outcome))
		if outcome.Partial {
			line += " · partial"
		}
		if outcome.CostKnown {
			line += " · " + formatCost(outcome)
		}
		lines = append(lines, line)
		if text := body(outcome); text != "" {
			lines = append(lines, text)
		}
	}
	return strings.Join(lines, "\n")
}

// budgetText は合算予算の超過を表す（例: budget exceeded ($5.12 / $5.00)）。
//
// 根拠が max_calls_per_call なら金額ではなくモデル呼び出し回数で表す（R-SUB-11）。
func budgetText(result *CallResult) string {
	if result.BudgetByCalls {
		return fmt.Sprintf("budget exceeded (calls: %d / %d)",
			result.BudgetCalls, result.BudgetCallsLimit)
	}
	return fmt.Sprintf("budget exceeded ($%.2f / $%.2f)", result.BudgetUsed, result.BudgetLimit)
}

// statusCounts は「2 completed, 1 failed」の形へまとめる。並びは初出順。
func statusCounts(outcomes []Outcome) string {
	order := make([]string, 0, len(outcomes))
	counts := make(map[string]int, len(outcomes))
	for _, outcome := range outcomes {
		status := countStatus(outcome.Status)
		if _, ok := counts[status]; !ok {
			order = append(order, status)
		}
		counts[status]++
	}
	parts := make([]string, 0, len(order))
	for _, status := range order {
		parts = append(parts, fmt.Sprintf("%d %s", counts[status], status))
	}
	return strings.Join(parts, ", ")
}

// body は本文を返す。出力が無ければ ERROR を本文にする（§4.2.3）。
//
// 優先順位は「部分出力 > ERROR」。skipped は見出しだけで理由が分かるので本文を付けない。
func body(outcome Outcome) string {
	if text := strings.TrimSpace(outcome.Text); text != "" {
		return text
	}
	switch outcome.Status {
	case StatusSkipped:
		return ""
	case StatusStoppedMaxDuration, StatusStoppedMaxCost:
		return "ERROR: subagent stopped before producing output"
	}
	if reason := strings.TrimSpace(outcome.Error); reason != "" {
		return "ERROR: " + reason
	}
	return "ERROR: subagent returned no output"
}

// outcomeName は見出しに出す名前を返す（label 優先、無ければ preset）。
func outcomeName(outcome Outcome) string {
	if label := strings.TrimSpace(outcome.Label); label != "" {
		return label
	}
	return strings.TrimSpace(outcome.Preset)
}

// statusText はヘッダの状態句を返す（例: completed in 42.3s）。
func statusText(outcome Outcome) string {
	if outcome.Status == StatusSkipped {
		return displayStatus(StatusSkipped)
	}
	return displayStatus(outcome.Status) + " in " + formatSeconds(outcome.Elapsed)
}

// countStatus は件数の表示名を返す。並びの件数では skipped を短く出す。
func countStatus(status string) string {
	if status == StatusSkipped {
		return "skipped"
	}
	return displayStatus(status)
}

// displayStatus はヘッダに出す状態を返す（R-SUB-4）。
func displayStatus(status string) string {
	switch status {
	case StatusStoppedMaxDuration:
		return "stopped (max_duration)"
	case StatusStoppedMaxCost:
		return "stopped (max_cost)"
	case StatusSkipped:
		return "skipped (call budget exceeded)"
	case "":
		return StatusFailed
	default:
		return status
	}
}

// formatSeconds は経過時間を秒で表す（例: 42.3s）。
func formatSeconds(elapsed time.Duration) string {
	return fmt.Sprintf("%.1fs", elapsed.Seconds())
}

// formatCost はコストを表す。不明なら $ unknown（R-SUB-4）。
func formatCost(outcome Outcome) string {
	if !outcome.CostKnown {
		return "$ unknown"
	}
	return fmt.Sprintf("$%.4f", outcome.CostUSD)
}

// truncateOutput は 8 MiB を超えた本文を UTF-8 の境界で切り詰める（R-SUB-18）。
func truncateOutput(text string) string {
	if len(text) <= maxOutputBytes {
		return text
	}
	limit := maxOutputBytes
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit] + truncationMarker
}
