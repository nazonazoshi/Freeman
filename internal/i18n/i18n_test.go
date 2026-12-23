package i18n

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// 辞書のキー完全性・プレースホルダ一致・空文字なしを固定する。
func TestDictionariesConsistent(t *testing.T) {
	ja := Messages(LocaleJA)
	en := Messages(LocaleEN)
	if len(ja) == 0 {
		t.Fatal("ja.json が空です")
	}

	var jaKeys, enKeys []string
	for k, v := range ja {
		jaKeys = append(jaKeys, k)
		if strings.TrimSpace(v) == "" {
			t.Errorf("ja.json の %q が空です", k)
		}
	}
	for k, v := range en {
		enKeys = append(enKeys, k)
		if strings.TrimSpace(v) == "" {
			t.Errorf("en.json の %q が空です", k)
		}
	}
	slices.Sort(jaKeys)
	slices.Sort(enKeys)
	if !slices.Equal(jaKeys, enKeys) {
		for _, k := range jaKeys {
			if _, ok := en[k]; !ok {
				t.Errorf("en.json に %q がありません", k)
			}
		}
		for _, k := range enKeys {
			if _, ok := ja[k]; !ok {
				t.Errorf("ja.json に %q がありません", k)
			}
		}
	}

	placeholder := regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)
	for _, key := range jaKeys {
		enValue, ok := en[key]
		if !ok {
			continue
		}
		got := placeholders(placeholder, ja[key])
		want := placeholders(placeholder, enValue)
		if !slices.Equal(got, want) {
			t.Errorf("%q のプレースホルダが一致しません: ja=%v en=%v", key, got, want)
		}
	}
}

func placeholders(re *regexp.Regexp, value string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(value, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestTInterpolation(t *testing.T) {
	if got := T(LocaleJA, "timeago.minutes_ago", map[string]any{"n": 3}); got != "3分前" {
		t.Errorf("ja 補間 = %q, want 3分前", got)
	}
	if got := T(LocaleEN, "timeago.minutes_ago", map[string]any{"n": 3}); got != "3m ago" {
		t.Errorf("en 補間 = %q, want 3m ago", got)
	}
	// 引数不足はプレースホルダを残す。
	if got := T(LocaleEN, "timeago.minutes_ago", nil); got != "{n}m ago" {
		t.Errorf("引数不足 = %q, want {n}m ago", got)
	}
	// 余剰引数は無視する。
	if got := T(LocaleEN, "timeago.just_now", map[string]any{"n": 3}); got != "just now" {
		t.Errorf("余剰引数 = %q, want just now", got)
	}
	// 未知キーはキーそのものを返す。
	if got := T(LocaleJA, "no.such.key", nil); got != "no.such.key" {
		t.Errorf("未知キー = %q, want no.such.key", got)
	}
}

func TestTimeAgo(t *testing.T) {
	now := time.Now()
	cases := []struct {
		at     time.Time
		locale Locale
		want   string
	}{
		{time.Time{}, LocaleJA, ""},
		{now.Add(-10 * time.Second), LocaleJA, "たった今"},
		{now.Add(-10 * time.Second), LocaleEN, "just now"},
		{now.Add(-3 * time.Minute), LocaleJA, "3分前"},
		{now.Add(-3 * time.Minute), LocaleEN, "3m ago"},
		{now.Add(-2 * time.Hour), LocaleJA, "2時間前"},
		{now.Add(-2 * time.Hour), LocaleEN, "2h ago"},
		{now.Add(-4 * 24 * time.Hour), LocaleJA, "4日前"},
		{now.Add(-4 * 24 * time.Hour), LocaleEN, "4d ago"},
	}
	for _, tc := range cases {
		if got := TimeAgo(tc.at, tc.locale); got != tc.want {
			t.Errorf("TimeAgo(%v, %s) = %q, want %q", tc.at, tc.locale, got, tc.want)
		}
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	if got := TimeAgo(old, LocaleEN); got != old.Local().Format("2006-01-02") {
		t.Errorf("30日以上 = %q, want date", got)
	}
}

func TestNormalizeAndValid(t *testing.T) {
	if Normalize("EN") != LocaleEN || Normalize("en") != LocaleEN {
		t.Error("en を正規化できません")
	}
	if Normalize("") != LocaleJA || Normalize("fr") != LocaleJA {
		t.Error("未知・空は ja にしてください")
	}
	if !Valid("ja") || !Valid("en") || Valid("fr") || Valid("") {
		t.Error("Valid の判定が不正です")
	}
}

func TestDetectFromOSAPI(t *testing.T) {
	utf16le := func(s string) []uint16 {
		out := make([]uint16, 0, len(s)+1)
		for _, r := range s {
			out = append(out, uint16(r))
		}
		return append(out, 0)
	}
	call := func(name string, n int, err error) func([]uint16) (int, error) {
		return func(buf []uint16) (int, error) {
			if err != nil {
				return 0, err
			}
			copy(buf, utf16le(name))
			return n, nil
		}
	}
	if got := detectFromOSAPI(call("ja-JP", 6, nil)); got != LocaleJA {
		t.Errorf("ja-JP = %s, want ja", got)
	}
	if got := detectFromOSAPI(call("en-US", 6, nil)); got != LocaleEN {
		t.Errorf("en-US = %s, want en", got)
	}
	if got := detectFromOSAPI(call("", 0, nil)); got != LocaleEN {
		t.Errorf("取得失敗 = %s, want en", got)
	}
	if got := detectFromOSAPI(call("ja-JP", 0, errors.New("failed"))); got != LocaleEN {
		t.Errorf("API エラー = %s, want en", got)
	}
}

// テンプレートとフロントエンドの t("...") がすべて ja.json に存在することを固定する。
func TestAllKeysExist(t *testing.T) {
	root := filepath.Join("..", "..")
	known := Messages(LocaleJA)

	templateRe := regexp.MustCompile(`(?:\{\{|\(\s*)t\s+"([^"]+)"`)
	frontRe := regexp.MustCompile(`\bt\(\s*"([^"]+)"`)
	scans := []struct {
		dir   string
		re    *regexp.Regexp
		match func(string) bool
	}{
		{filepath.Join(root, "web", "templates"), templateRe, func(name string) bool { return strings.HasSuffix(name, ".tmpl") }},
		{filepath.Join(root, "frontend", "src"), frontRe, func(name string) bool {
			if strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".test.svelte") {
				return false
			}
			return strings.HasSuffix(name, ".svelte") || strings.HasSuffix(name, ".ts")
		}},
	}
	for _, scan := range scans {
		err := filepath.WalkDir(scan.dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !scan.match(path) {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range scan.re.FindAllStringSubmatch(string(data), -1) {
				if _, ok := known[m[1]]; !ok {
					t.Errorf("%s のキー %q が locales/ja.json にありません", path, m[1])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s を走査できませんでした: %v", scan.dir, err)
		}
	}
}
