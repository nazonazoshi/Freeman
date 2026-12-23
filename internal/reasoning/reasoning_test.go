package reasoning

import "testing"

// TestValid は有効な値の集合を固定する。
func TestValid(t *testing.T) {
	t.Parallel()
	for _, effort := range []string{"auto", "off", "none", "minimal", "low", "medium", "high", "xhigh", "max", "HIGH", " high "} {
		if !Valid(effort) {
			t.Errorf("Valid(%q) = false, want true", effort)
		}
	}
	for _, effort := range []string{"", "bogus", "hi", "auto2"} {
		if Valid(effort) {
			t.Errorf("Valid(%q) = true, want false", effort)
		}
	}
}

// TestAllowed はモデル対応の判定を固定する。
func TestAllowed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		effort    string
		known     bool
		supported bool
		efforts   []string
		want      bool
	}{
		{name: "不正値は不明モデルでも拒否", effort: "bogus", known: false, want: false},
		{name: "不明なら許可", effort: "high", known: false, want: true},
		{name: "autoは常時許可", effort: "auto", known: true, supported: false, want: true},
		{name: "対応なしはlowを拒否", effort: "low", known: true, supported: false, want: false},
		{name: "対応なしでもnoneは許可", effort: "none", known: true, supported: false, want: true},
		{name: "対応一覧に無いhighを拒否", effort: "high", known: true, supported: true, efforts: []string{"low"}, want: false},
		{name: "対応一覧にあるlowを許可", effort: "low", known: true, supported: true, efforts: []string{"low"}, want: true},
		{name: "対応一覧が空なら許可", effort: "max", known: true, supported: true, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Allowed(tt.effort, tt.known, tt.supported, tt.efforts); got != tt.want {
				t.Errorf("Allowed(%q) = %v, want %v", tt.effort, got, tt.want)
			}
		})
	}
}
