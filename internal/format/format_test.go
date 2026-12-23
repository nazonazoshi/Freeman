package format

import "testing"

// TestFormatPercent は context 使用率の整形を確認する。
//
// 文脈長が不明（0 以下）なら空文字にして表示しない。
func TestFormatPercent(t *testing.T) {
	tests := []struct {
		name   string
		tokens int
		window int
		want   string
	}{
		{name: "10% 以上は整数", tokens: 42000, window: 200000, want: "21%"},
		{name: "10% 未満は小数1桁", tokens: 5000, window: 200000, want: "2.5%"},
		{name: "満杯", tokens: 200000, window: 200000, want: "100%"},
		{name: "文脈長不明", tokens: 42000, window: 0, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatPercent(test.tokens, test.window); got != test.want {
				t.Errorf("FormatPercent(%d, %d) = %q, want %q", test.tokens, test.window, got, test.want)
			}
		})
	}
}

// TestFormatTokens はトークン数の整形を確認する。
func TestFormatTokens(t *testing.T) {
	tests := []struct {
		name   string
		tokens int
		want   string
	}{
		{name: "1 万未満は整数", tokens: 421, want: "421"},
		{name: "1 万以上は k 表記", tokens: 42100, want: "42.1k"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatTokens(test.tokens); got != test.want {
				t.Errorf("FormatTokens(%d) = %q, want %q", test.tokens, got, test.want)
			}
		})
	}
}

// TestFormatCost はコストの整形を確認する。単価不明なら $? を返す（R-CST-3）。
func TestFormatCost(t *testing.T) {
	if got := FormatCost(0.50, true); got != "$0.500000" {
		t.Errorf("FormatCost(0.50, true) = %q, want $0.500000", got)
	}
	if got := FormatCost(0.001234, true); got != "$0.001234" {
		t.Errorf("FormatCost(0.001234, true) = %q, want $0.001234", got)
	}
	if got := FormatCost(0.50, false); got != "$?" {
		t.Errorf("FormatCost(0.50, false) = %q, want $?", got)
	}
}

// TestFormatDuration は、ツール実行時間の表示を固定する。
func TestFormatDuration(t *testing.T) {
	tests := []struct {
		ms   int64
		want string
	}{
		{0, "0ms"},
		{850, "850ms"},
		{4800, "4.8s"},
		{62000, "1m2s"},
		{-1, ""},
	}
	for _, test := range tests {
		if got := FormatDuration(test.ms); got != test.want {
			t.Errorf("FormatDuration(%d) = %q, want %q", test.ms, got, test.want)
		}
	}
}
