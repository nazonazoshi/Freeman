package transcript

// NormalizeToolOrder はツール呼び出しと結果の間に挟まった user メッセージを、
// 結果の直後へ移す。
//
// Responses は function_call と function_call_output の間に別のメッセージが挟まると
// 「結果が無い」とみなして 400 を返す。中断時に [harness] ノートが結果より先に
// 追記された場合などに、この並びが残る。呼び出しの結果がすべて揃った位置で、
// その間の user メッセージを結果の後ろへ回す。
//
// ツール結果と assistant は動かさない。移したメッセージ数を返す。
func NormalizeToolOrder(messages []Message) ([]Message, int) {
	// after は「index のメッセージを、この位置の直後へ移す」対応。
	after := make(map[int]int)
	for source, message := range messages {
		if message.Role != RoleAssistant || len(message.ToolCalls) == 0 {
			continue
		}
		last, ok := lastResultIndex(messages, source, message.ToolCalls)
		if !ok {
			continue
		}
		for between := source + 1; between < last; between++ {
			if messages[between].Role == RoleUser {
				after[between] = last
			}
		}
	}
	if len(after) == 0 {
		return messages, 0
	}

	out := make([]Message, 0, len(messages))
	// 移すメッセージは元の位置では出さず、移動先の直後に元の順でまとめて出す。
	moving := make(map[int]struct{}, len(after))
	byTarget := make(map[int][]Message, len(after))
	// 元の順序を保つため、index の昇順（messages の並び順）で積む。
	for index := range messages {
		target, ok := after[index]
		if !ok {
			continue
		}
		moving[index] = struct{}{}
		byTarget[target] = append(byTarget[target], messages[index])
	}
	for index, message := range messages {
		if _, ok := moving[index]; !ok {
			out = append(out, message)
		}
		out = append(out, byTarget[index]...)
	}
	return out, len(after)
}

// lastResultIndex は source の assistant が宣言した呼び出しがすべて揃う
// 最後の結果の位置を返す。揃っていなければ ok=false。
func lastResultIndex(messages []Message, source int, calls []ToolCall) (int, bool) {
	last := -1
	for _, call := range calls {
		index := resultIndex(messages, source, call.ID)
		if index < 0 {
			return 0, false
		}
		if index > last {
			last = index
		}
	}
	return last, true
}

// resultIndex は source より後にある callID の結果の位置を返す。無ければ -1。
func resultIndex(messages []Message, source int, callID string) int {
	for index := source + 1; index < len(messages); index++ {
		if messages[index].Role == RoleTool && messages[index].ToolCallID == callID {
			return index
		}
	}
	return -1
}
