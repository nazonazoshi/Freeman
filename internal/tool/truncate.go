package tool

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// 切り詰めの既定値（§7）。
const (
	// defaultTailLines は成功時に残す末尾の行数。
	defaultTailLines = 200
	// defaultFailureTailLines は失敗時に残す末尾の行数。
	defaultFailureTailLines = 50
	// defaultContextLines はエラー行の前後に残す行数。
	defaultContextLines = 3
)

// errorKeywords は失敗時に抽出する行の目印。
var errorKeywords = []string{"error", "Error", "FAIL", "panic:"}

// TruncateOptions は §7 の切り詰め規則の入力。
type TruncateOptions struct {
	// MaxChars は返却上限（文字数）。
	MaxChars int
	// Success は成功（exit 0）かを表す。
	Success bool
	// FullPath は全文の保存先。結果の末尾に明記する。
	FullPath string
	// TailLines は成功時に残す末尾行数。0 なら既定 200。
	TailLines int
	// FailureTailLines は失敗時に残す末尾行数。0 なら既定 50。
	FailureTailLines int
	// ContextLines はエラー行の前後に残す行数。0 なら既定 3。
	ContextLines int
}

// Truncate は §7 の規則で text を切り詰める。切り詰めたときは true を返す。
//
// 成功時は末尾 200 行、失敗時は error / Error / FAIL / panic: を含む行の前後 3 行と
// 末尾 50 行を残し、いずれも末尾に全文パスを付ける。文字数上限は行の取捨より優先する。
func Truncate(text string, opts TruncateOptions) (string, bool) {
	if opts.MaxChars <= 0 || utf8.RuneCountInString(text) <= opts.MaxChars {
		return text, false
	}
	opts = opts.withDefaults()

	suffix := fmt.Sprintf("\n…[truncated; full output: %s]", opts.FullPath)
	budget := max(opts.MaxChars-utf8.RuneCountInString(suffix), 0)

	lines := strings.Split(text, "\n")
	var body string
	if opts.Success {
		body = trimToRunes(strings.Join(lastLines(lines, opts.TailLines), "\n"), budget)
	} else {
		body = failureExcerpt(lines, opts.ContextLines, opts.FailureTailLines, budget)
	}
	return body + suffix, true
}

// withDefaults は 0 の指定を既定値で埋める。
func (o TruncateOptions) withDefaults() TruncateOptions {
	if o.TailLines <= 0 {
		o.TailLines = defaultTailLines
	}
	if o.FailureTailLines <= 0 {
		o.FailureTailLines = defaultFailureTailLines
	}
	if o.ContextLines <= 0 {
		o.ContextLines = defaultContextLines
	}
	return o
}

// lastLines は末尾 count 行を返す。
func lastLines(lines []string, count int) []string {
	if len(lines) <= count {
		return lines
	}
	return lines[len(lines)-count:]
}

// lineRange は残す行の範囲 [start, end)。
type lineRange struct {
	start int
	end   int
}

// excerptSeparator は連続しない範囲の間に挟む省略記号。
const excerptSeparator = "\n…\n"

// failureExcerpt はエラー行の前後を優先し、残りの枠へ末尾行を入れる（§7）。
// 文字数上限に収まらない場合はエラー抜粋を残し、末尾行を後ろから詰める。
func failureExcerpt(lines []string, contextLines, tailLines, budget int) string {
	ranges := make([]lineRange, 0, 4)
	for index, line := range lines {
		if !containsErrorKeyword(line) {
			continue
		}
		start := max(index-contextLines, 0)
		end := min(index+contextLines+1, len(lines))
		ranges = appendRange(ranges, lineRange{start: start, end: end})
	}
	errorText := joinRanges(lines, ranges)

	tailStart := max(len(lines)-tailLines, 0)
	tailText := strings.Join(lines[tailStart:], "\n")

	switch {
	case errorText == "":
		return trimToRunes(tailText, budget)
	case utf8.RuneCountInString(errorText) >= budget:
		return trimToRunes(errorText, budget)
	}
	remaining := budget - utf8.RuneCountInString(errorText) - utf8.RuneCountInString(excerptSeparator)
	if remaining <= 0 {
		return errorText
	}
	return errorText + excerptSeparator + trimToRunes(tailText, remaining)
}

// joinRanges は範囲を元の順序で連結する。連続しない範囲の間には省略記号を挟む。
func joinRanges(lines []string, ranges []lineRange) string {
	var builder strings.Builder
	previousEnd := -1
	for _, item := range ranges {
		if item.start >= item.end {
			continue
		}
		if previousEnd >= 0 {
			builder.WriteString(excerptSeparator)
		}
		for index := item.start; index < item.end; index++ {
			builder.WriteString(lines[index])
			if index != item.end-1 {
				builder.WriteString("\n")
			}
		}
		previousEnd = item.end
	}
	return builder.String()
}

// appendRange は昇順を保ち、重なり・隣接する範囲を統合して追加する。
func appendRange(ranges []lineRange, item lineRange) []lineRange {
	if item.start >= item.end {
		return ranges
	}
	merged := make([]lineRange, 0, len(ranges)+1)
	inserted := false
	for _, current := range ranges {
		switch {
		case current.end < item.start:
			merged = append(merged, current)
		case item.end < current.start:
			if !inserted {
				merged = append(merged, item)
				inserted = true
			}
			merged = append(merged, current)
		default:
			// 重なり・隣接する範囲をまとめる。
			if current.start < item.start {
				item.start = current.start
			}
			if current.end > item.end {
				item.end = current.end
			}
		}
	}
	if !inserted {
		merged = append(merged, item)
	}
	return merged
}

// containsErrorKeyword は行がエラーの目印を含むかを返す。
func containsErrorKeyword(line string) bool {
	for _, keyword := range errorKeywords {
		if strings.Contains(line, keyword) {
			return true
		}
	}
	return false
}

// trimToRunes は文字数上限に収まるよう先頭から削る。
func trimToRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[len(runes)-limit:])
}

// runeLen は文字数を返す。
func runeLen(text string) int { return utf8.RuneCountInString(text) }
