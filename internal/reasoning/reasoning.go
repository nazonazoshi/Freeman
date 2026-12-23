// Package reasoning は Thinking Level（reasoning_effort）の有効な値と
// モデル対応の判定を1か所にまとめる。
//
// 設定検証・セッション画面・サブエージェント実行時で同じ判定を使う。
package reasoning

import "strings"

// Valid は Thinking Level の値として正しいかを返す。
// off は旧設定値との互換のため受け付けるが、新しい選択肢は auto を使う。
func Valid(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "auto", "off", "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// Allowed は指定した Thinking Level がモデルで使えるかを返す。
//
// known=false（対応情報なし）・supported=false（推論非対応）の扱いは呼び出し側の
// モデル情報で決める。ここでは判明している場合の対応レベル一覧だけで判定し、
// 不明な場合は許可する（不正値の拒否は Valid を先に呼ぶこと）。
// auto/off は常に許可する（送らない）。
func Allowed(effort string, known, supported bool, efforts []string) bool {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if !Valid(effort) {
		return false
	}
	if effort == "auto" || effort == "off" {
		return true
	}
	if !known {
		return true
	}
	if !supported {
		return effort == "none"
	}
	if len(efforts) == 0 {
		return true
	}
	if effort == "none" {
		return true
	}
	for _, supportedEffort := range efforts {
		if strings.EqualFold(strings.TrimSpace(supportedEffort), effort) {
			return true
		}
	}
	return false
}
