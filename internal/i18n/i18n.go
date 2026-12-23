// Package i18n は UI 文言の翻訳・相対時刻・OS ロケール判定を提供する。
// 辞書の正本はリポジトリ直下の locales/ja.json と locales/en.json。
package i18n

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"freeman/locales"
)

// Locale は UI の表示言語。
type Locale string

// 対応ロケール。
const (
	LocaleJA Locale = "ja"
	LocaleEN Locale = "en"
)

// Normalize は境界で受け取った文字列を対応ロケールへ寄せる。
// 未知の値・空文字は既存利用者との後方互換のため ja として扱う。
func Normalize(raw string) Locale {
	if strings.EqualFold(strings.TrimSpace(raw), string(LocaleEN)) {
		return LocaleEN
	}
	return LocaleJA
}

// Valid は保存・設定として許容するロケール値かを返す。
func Valid(raw string) bool {
	raw = strings.TrimSpace(raw)
	return raw == string(LocaleJA) || raw == string(LocaleEN)
}

// placeholderPattern は辞書内の {name} 形式のプレースホルダを表す。
var placeholderPattern = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)

// dictionaries は埋め込み辞書をロケール別に保持する。
var dictionaries = mustLoadDictionaries()

func mustLoadDictionaries() map[Locale]map[string]string {
	out := make(map[Locale]map[string]string, 2)
	for _, locale := range []Locale{LocaleJA, LocaleEN} {
		data, err := locales.FS.ReadFile(string(locale) + ".json")
		if err != nil {
			panic(fmt.Sprintf("i18n: 辞書 %s.json を読み込めませんでした: %v", locale, err))
		}
		messages := make(map[string]string)
		if err := json.Unmarshal(data, &messages); err != nil {
			panic(fmt.Sprintf("i18n: 辞書 %s.json を解析できませんでした: %v", locale, err))
		}
		out[locale] = messages
	}
	return out
}

// Messages は指定ロケールの辞書を返す（読み取り専用として扱う）。
func Messages(locale Locale) map[string]string {
	return dictionaries[Normalize(string(locale))]
}

// T は locale の辞書から key の文言を返し、{name} を params で置換する。
//
// 未知キーは key をそのまま返す。引数不足のプレースホルダは残し、余剰引数は無視する。
func T(locale Locale, key string, params map[string]any) string {
	template, ok := Messages(locale)[key]
	if !ok {
		return key
	}
	if len(params) == 0 {
		return template
	}
	return placeholderPattern.ReplaceAllStringFunc(template, func(match string) string {
		name := match[1 : len(match)-1]
		value, ok := params[name]
		if !ok {
			return match
		}
		return fmt.Sprint(value)
	})
}

// TimeAgo は now を基準にした相対時刻を返す（例: 3分前 / 3m ago）。
// at がゼロ値なら空文字を返し、30 日以上前は日付（2006-01-02）にする。
func TimeAgo(at time.Time, locale Locale) string {
	if at.IsZero() {
		return ""
	}
	elapsed := max(time.Since(at), 0)
	switch {
	case elapsed < time.Minute:
		return T(locale, "timeago.just_now", nil)
	case elapsed < time.Hour:
		return T(locale, "timeago.minutes_ago", map[string]any{"n": int(elapsed.Minutes())})
	case elapsed < 24*time.Hour:
		return T(locale, "timeago.hours_ago", map[string]any{"n": int(elapsed.Hours())})
	case elapsed < 30*24*time.Hour:
		return T(locale, "timeago.days_ago", map[string]any{"n": int(elapsed.Hours() / 24)})
	default:
		return at.Local().Format("2006-01-02")
	}
}

// localeFromName は BCP 47 のロケール名の先頭が ja かで判定する。
func localeFromName(name string) Locale {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), string(LocaleJA)) {
		return LocaleJA
	}
	return LocaleEN
}

// detectFromOSAPI は OS のロケール API 呼び出し結果（UTF-16 のロケール名）から判定する。
// 取得失敗・空バッファは en とする。
func detectFromOSAPI(call func([]uint16) (int, error)) Locale {
	buf := make([]uint16, 85) // LOCALE_NAME_MAX_LENGTH
	n, err := call(buf)
	if err != nil || n <= 0 {
		return LocaleEN
	}
	if n > len(buf) {
		n = len(buf)
	}
	for n > 0 && buf[n-1] == 0 {
		n--
	}
	return localeFromName(string(utf16.Decode(buf[:n])))
}
