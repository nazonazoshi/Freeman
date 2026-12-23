//go:build !windows

package i18n

import "testing"

func TestDetectFromEnv(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	if got := detectFromEnv(env(map[string]string{"LANG": "ja_JP.UTF-8"})); got != LocaleJA {
		t.Errorf("LANG=ja_JP.UTF-8 = %s, want ja", got)
	}
	if got := detectFromEnv(env(map[string]string{"LANG": "JA_JP"})); got != LocaleJA {
		t.Errorf("大文字 JA_JP = %s, want ja", got)
	}
	// LC_ALL が優先される。
	if got := detectFromEnv(env(map[string]string{"LC_ALL": "en_US.UTF-8", "LANG": "ja_JP.UTF-8"})); got != LocaleEN {
		t.Errorf("LC_ALL=en / LANG=ja = %s, want en", got)
	}
	if got := detectFromEnv(env(map[string]string{"LC_ALL": "", "LC_MESSAGES": "ja_JP.UTF-8", "LANG": "en_US"})); got != LocaleJA {
		t.Errorf("空の LC_ALL は次を見る = %s, want ja", got)
	}
	if got := detectFromEnv(env(map[string]string{})); got != LocaleEN {
		t.Errorf("未設定 = %s, want en", got)
	}
	if got := localeFromName("ja-JP"); got != LocaleJA {
		t.Errorf("ja-JP = %s, want ja", got)
	}
	if got := localeFromName("en-US"); got != LocaleEN {
		t.Errorf("en-US = %s, want en", got)
	}
}
