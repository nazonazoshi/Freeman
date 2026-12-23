//go:build !windows

package i18n

import (
	"os"
	"strings"
)

// DetectLocale は Unix 系の環境変数から初回起動時のロケールを判定する。
func DetectLocale() Locale {
	return detectFromEnv(os.Getenv)
}

// detectFromEnv は LC_ALL → LC_MESSAGES → LANG の順に最初に設定された値を調べる。
// 先頭が ja なら ja、それ以外または未設定なら en とする。
func detectFromEnv(getenv func(string) string) Locale {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		value := strings.TrimSpace(getenv(name))
		if value == "" {
			continue
		}
		return localeFromName(value)
	}
	return LocaleEN
}
