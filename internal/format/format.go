// Package format は、トークン・パーセント・コストなど、数値の表示整形を担う。
package format

import "fmt"

// FormatTokens はトークン数を 1 行表示用に整形する（例: 42100 → 42.1k）。
func FormatTokens(tokens int) string {
	if tokens < 1000 {
		return fmt.Sprintf("%d", tokens)
	}
	return fmt.Sprintf("%.1fk", float64(tokens)/1000)
}

// FormatPercent は分母に対する使用率を整形する（例: 42100, 200000 → 21%）。
// 分母が不明（0 以下）なら空文字を返す。
func FormatPercent(tokens, window int) string {
	if window <= 0 {
		return ""
	}
	percent := float64(tokens) / float64(window) * 100
	if percent < 10 {
		return fmt.Sprintf("%.1f%%", percent)
	}
	return fmt.Sprintf("%.0f%%", percent)
}

// FormatCost はコストを整形する。単価不明なら $? を返す（R-CST-3）。
//
// 実額は 1 セント未満が多く、2 桁では 0 に見えるため 6 桁まで表示する。
func FormatCost(cost float64, known bool) string {
	if !known {
		return "$?"
	}
	return fmt.Sprintf("$%.6f", cost)
}

// FormatDuration はミリ秒を 1 行表示用に整形する（例: 4800 → 4.8s）。
func FormatDuration(ms int64) string {
	if ms < 0 {
		return ""
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dm%ds", ms/60000, (ms%60000)/1000)
}

// FormatBytes はバイト数を 1 行表示用に整形する（例: 1536 → 1.5 KiB）。
//
// 添付や DB の大きさの表示に使う。1 KiB 未満はバイト数のまま返す。
func FormatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	value := float64(bytes)
	index := -1
	for value >= unit && index < len(units)-1 {
		value /= unit
		index++
	}
	if value >= 100 {
		return fmt.Sprintf("%.0f %s", value, units[index])
	}
	return fmt.Sprintf("%.1f %s", value, units[index])
}
