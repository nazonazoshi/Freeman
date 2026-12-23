package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"freeman/internal/format"
	"freeman/internal/transcript"
)

// ハーネスノートの接頭辞と文面。
const (
	// harnessPrefix はハーネス通知の接頭辞（R-STS-3）。
	harnessPrefix = "[harness] "
	// progressNote は progress_updates が true のときにターン先頭へ足す進捗リマインダ。
	progressNote = "Before a long step, write one short line of progress in the user's language."
)

// statusLine はモデル呼び出し直前に末尾へ足すステータス行を作る（R-STS-1）。
//
// 例: `[turn 7] context 42.1k tokens (cached 38.4k 91%) | total in 120.3k out 8.1k | $0.42 | 3m12s`
// 括弧内は直前呼び出しの cached と、その prompt に対するヒット率。
func statusLine(turnSeq int, usage turnUsage, elapsed time.Duration) string {
	hit := format.FormatPercent(usage.lastCached, usage.lastPrompt)
	cached := format.FormatTokens(usage.lastCached)
	if hit != "" {
		cached += " " + hit
	}
	return fmt.Sprintf("[turn %d] context %s tokens (cached %s) | total in %s out %s | %s | %s",
		turnSeq,
		format.FormatTokens(usage.lastPrompt+usage.lastCompletion),
		cached,
		format.FormatTokens(usage.prompt),
		format.FormatTokens(usage.completion),
		format.FormatCost(usage.cost, usage.costKnown),
		formatElapsed(elapsed),
	)
}

// statusInfo はステータス行の構造化した内容を作る（R-STS-4）。
//
// contextWindow はモデルの文脈長。0 なら使用率は表示しない。
func statusInfo(turnSeq int, usage turnUsage, elapsed time.Duration, contextWindow int) StatusInfo {
	contextTokens := usage.lastPrompt + usage.lastCompletion
	return StatusInfo{
		Turn:                turnSeq,
		ContextTokens:       contextTokens,
		CachedTokens:        usage.lastCached,
		PromptTokens:        usage.prompt,
		CompletionTokens:    usage.completion,
		CostUSD:             usage.cost,
		CostKnown:           usage.costKnown,
		Elapsed:             elapsed,
		ContextWindow:       contextWindow,
		ContextLabel:        format.FormatTokens(contextTokens),
		ContextPercentLabel: format.FormatPercent(contextTokens, contextWindow),
		CachedLabel:         format.FormatTokens(usage.lastCached),
		CachedHitLabel:      format.FormatPercent(usage.lastCached, usage.lastPrompt),
	}
}

// harnessText は [harness] 接頭辞を付ける。
func harnessText(text string) string {
	return harnessPrefix + text
}

// noteMessage は [turn N] / [harness] で始まる user メッセージを作る（R-STS-3）。
func noteMessage(text string) transcript.Message {
	return transcript.Message{Role: transcript.RoleUser, Content: transcript.TextContent(text)}
}

// formatElapsed は経過時間を m と s で表す。
func formatElapsed(elapsed time.Duration) string {
	if elapsed < 0 {
		elapsed = 0
	}
	total := int(elapsed.Seconds())
	hours := total / 3600
	minutes := (total % 3600) / 60
	seconds := total % 60
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	if minutes > 0 {
		return fmt.Sprintf("%dm%ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}

// StatusContext はステータス行からターン番号と context トークン数を読む（R-STS-1）。
//
// turns.context_tokens を保存していない移行前のターンを表示するために使う。
// ステータス行でなければ ok=false を返す。
func StatusContext(text string) (turn, tokens int, ok bool) {
	turn, tokens, _, ok = StatusContextAndCached(text)
	return turn, tokens, ok
}

// StatusContextAndCached はステータス行からターン番号・context・cached を読む（R-STS-1）。
//
// `(cached …)` が無い旧行でも context だけは読める。その場合は cached=0。
// ステータス行でなければ ok=false を返す。
func StatusContextAndCached(text string) (turn, context, cached int, ok bool) {
	rest, found := strings.CutPrefix(text, "[turn ")
	if !found {
		return 0, 0, 0, false
	}
	seqText, rest, found := strings.Cut(rest, "] context ")
	if !found {
		return 0, 0, 0, false
	}
	turn, err := strconv.Atoi(seqText)
	if err != nil {
		return 0, 0, 0, false
	}
	label, after, found := strings.Cut(rest, " tokens")
	if !found {
		return 0, 0, 0, false
	}
	context, found = parseTokenLabel(label)
	if !found {
		return 0, 0, 0, false
	}
	if cachedText, found := strings.CutPrefix(after, " (cached "); found {
		cachedLabel, _, _ := strings.Cut(cachedText, " ")
		cachedLabel, _, _ = strings.Cut(cachedLabel, ")")
		if value, ok := parseTokenLabel(cachedLabel); ok {
			cached = value
		}
	}
	return turn, context, cached, true
}

// parseTokenLabel は FormatTokens の表記（42.1k / 421）をトークン数へ戻す。
func parseTokenLabel(label string) (int, bool) {
	if value, found := strings.CutSuffix(label, "k"); found {
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return 0, false
		}
		return int(math.Round(parsed * 1000)), true
	}
	parsed, err := strconv.Atoi(label)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

// ToolSummary はツール引数から 1 行要約を作る（M4 の表示用）。
//
// 会話画面のツール見出し（web/handler）とエージェントの進捗通知の両方が
// 同じ整形を必要とするため exported にする。
func ToolSummary(name, arguments string) string {
	summary := ""
	switch {
	case name == "bash":
		summary = jsonStringField(arguments, "description")
	case name == subagentToolName:
		// 子の実行中は「subagent: <label>」「subagent: 3 tasks」で見分ける（R-SUB-19）。
		summary = subagentToolName + ": " + subagentSummary(arguments)
	case name == toolInvokeName:
		// tool_invoke は対象ツールとして要約する（対象名は見出し側が別に出すため重ねない。R-TS-9）。
		if target, inner, ok := invokeArguments(arguments); ok {
			switch target {
			case subagentToolName:
				// subagent 対象は「subagent: <要約>」の形を保つ（R-SUB-19）。
				summary = subagentToolName + ": " + subagentSummary(inner)
			case toolInvokeName:
				summary = inner
			default:
				summary = ToolSummary(target, inner)
			}
		}
	case strings.HasPrefix(name, mcpToolPrefix):
		// MCP ツールは引数をそのまま見せる（例: mcp__github__search_code {"q":"..."}）。
		summary = arguments
	}
	isEmptyInvoke := false
	if name == toolInvokeName {
		if _, inner, ok := invokeArguments(arguments); ok && inner == "" {
			isEmptyInvoke = true
		}
	}
	if summary == "" && name == toolInvokeName && !isEmptyInvoke {
		if target, inner, ok := invokeArguments(arguments); ok && target != subagentToolName {
			summary = jsonStringField(inner, "path")
		}
	}
	if summary == "" && !isEmptyInvoke {
		summary = jsonStringField(arguments, "path")
	}
	if summary == "" && !isEmptyInvoke {
		summary = arguments
	}
	summary = strings.Join(strings.Fields(summary), " ")
	if runes := []rune(summary); len(runes) > toolSummaryMaxRunes {
		summary = string(runes[:toolSummaryMaxRunes]) + "…"
	}
	return summary
}

// subagentToolName は subagent ツールの名前。表示の出し分けにだけ使う。
const subagentToolName = "subagent"

// subagentUnnamed は label も preset も無いときの表示名（R-SUB-19）。
const subagentUnnamed = "【無題】"

// subagentSummary は subagent ツールの引数から 1 行要約を作る（R-SUB-19）。
//
// tasks は件数を出し、単一実行は label を出す（無ければ【無題】）。
func subagentSummary(arguments string) string {
	var decoded struct {
		Label string            `json:"label"`
		Tasks []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		return subagentUnnamed
	}
	if decoded.Tasks != nil {
		return fmt.Sprintf("%d tasks", len(decoded.Tasks))
	}
	if label := strings.TrimSpace(decoded.Label); label != "" {
		return label
	}
	return subagentUnnamed
}

// toolSummaryMaxRunes は 1 行要約の上限。
const toolSummaryMaxRunes = 120

// mcpToolPrefix は MCP ツール名の接頭辞（§12.5）。表示の出し分けにだけ使う。
const mcpToolPrefix = "mcp__"

// toolInvokeName は tool_invoke の名前。表示の出し分けにだけ使う。
const toolInvokeName = "tool_invoke"

// ツール種別。連続するツール実行をまとめた見出しの内訳に使う。
const (
	ToolKindSearch = "検索"
	ToolKindRead   = "読取"
	ToolKindRun    = "実行"
	ToolKindEdit   = "編集"
	ToolKindWrite  = "書込"
)

// bash の先頭コマンドから種別を引く表。判定できないものは実行扱いにする。
var (
	bashSearchCommands = map[string]struct{}{"rg": {}, "grep": {}, "ag": {}, "ack": {}, "fd": {}, "find": {}}
	bashReadCommands   = map[string]struct{}{"cat": {}, "bat": {}, "head": {}, "tail": {}, "less": {}, "more": {}, "sed": {}, "awk": {}, "nl": {}, "wc": {}, "ls": {}, "tree": {}}
	bashEditCommands   = map[string]struct{}{"cp": {}, "mv": {}, "rm": {}, "mkdir": {}, "touch": {}}
)

// ToolKind はツールの種別を返す。表示のグループ内訳に使う。
func ToolKind(name, arguments string) string {
	switch name {
	case "edit":
		return ToolKindEdit
	case "write":
		return ToolKindWrite
	case "bash":
		return bashKind(jsonStringField(arguments, "command"))
	case toolInvokeName:
		// tool_invoke は対象ツール名で種別を決める（R-TS-9）。
		if target, inner, ok := invokeArguments(arguments); ok && target != toolInvokeName {
			return ToolKind(target, inner)
		}
	}
	return ToolKindRun
}

// DisplayToolName は表示用のツール名を返す。tool_invoke 経由は対象ツール名にする（R-TS-9）。
// 引数全体が壊れている・対象名が無い場合は呼び出し名のまま。
func DisplayToolName(name, arguments string) string {
	if name != toolInvokeName {
		return name
	}
	if target, _, ok := invokeArguments(arguments); ok {
		return target
	}
	return name
}

// invokeArguments は tool_invoke の引数から対象ツール名と対象の引数を取り出す。
//
// 対象の引数は、arguments がオブジェクトならその JSON、オブジェクトを表す文字列なら
// その文字列、省略なら空。引数全体が壊れている・対象名が無い場合は ok=false を返し、
// 呼び出し側は従来どおり引数全体を要約に使う。
func invokeArguments(arguments string) (target, inner string, ok bool) {
	var decoded struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		return "", "", false
	}
	if decoded.Name == "" {
		return "", "", false
	}
	raw := strings.TrimSpace(string(decoded.Arguments))
	switch {
	case raw == "", raw == "null":
	case strings.HasPrefix(raw, `"`):
		if err := json.Unmarshal([]byte(raw), &inner); err != nil {
			return "", "", false
		}
	case strings.HasPrefix(raw, "{"):
		inner = raw
	default:
		// オブジェクトでも文字列でもない arguments は壊れた扱いにする。
		return "", "", false
	}
	return decoded.Name, inner, true
}

// bashKind はパイプや && で区切った最初の実コマンドで種別を決める。
func bashKind(command string) string {
	segments := strings.FieldsFunc(command, func(r rune) bool {
		switch r {
		case '|', '&', ';', '\n':
			return true
		}
		return false
	})
	for _, segment := range segments {
		fields := strings.Fields(segment)
		if len(fields) == 0 {
			continue
		}
		// cd/export などは引数まで含めて前置きなので、セグメントごと捨てる。
		switch strings.Trim(fields[0], `'"`) {
		case "cd", "export", "set", "unset", "echo", "source":
			continue
		}
		for _, field := range fields {
			word := strings.Trim(field, `'"`)
			// VAR=value の代入、コマンドの修飾（sudo / env）、フラグは読み飛ばす。
			if word == "" || strings.ContainsRune(word, '=') || strings.HasPrefix(word, "-") {
				continue
			}
			switch word {
			case "sudo", "env", "time", "nice", "nohup":
				continue
			}
			if _, ok := bashSearchCommands[word]; ok {
				return ToolKindSearch
			}
			if _, ok := bashReadCommands[word]; ok {
				return ToolKindRead
			}
			if _, ok := bashEditCommands[word]; ok {
				return ToolKindEdit
			}
			return ToolKindRun
		}
	}
	return ToolKindRun
}

// jsonStringField は JSON オブジェクトから文字列項目を取り出す。壊れていれば空文字。
func jsonStringField(arguments, key string) string {
	var decoded map[string]any
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		return ""
	}
	value, ok := decoded[key].(string)
	if !ok {
		return ""
	}
	return value
}
