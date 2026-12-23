package subagent_test

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"freeman/internal/subagent"
)

// TestFormatSingle は単一実行の整形を確認する（§4.5.1）。
func TestFormatSingle(t *testing.T) {
	result := &subagent.CallResult{Outcomes: []subagent.Outcome{{
		Status:    subagent.StatusCompleted,
		Text:      "調査結果の本文",
		Calls:     3,
		CostUSD:   0.0123,
		CostKnown: true,
		Elapsed:   42300 * time.Millisecond,
	}}}
	want := "[subagent] completed in 42.3s · 3 calls · $0.0123\n調査結果の本文"
	if got := subagent.Format(result); got != want {
		t.Fatalf("Format() = %q, want %q", got, want)
	}
}

// TestFormatSingleLabelPrioritized は label がプリセット名より優先されることを確認する。
func TestFormatSingleLabelPrioritized(t *testing.T) {
	result := &subagent.CallResult{Outcomes: []subagent.Outcome{{
		Label:  "調査",
		Preset: "上位サブ",
		Status: subagent.StatusCompleted,
		Text:   "本文",
	}}}
	got := subagent.Format(result)
	if !strings.HasPrefix(got, "[subagent: 調査] completed in ") {
		t.Fatalf("Format() = %q", got)
	}
	if !strings.Contains(got, "$ unknown") {
		t.Fatalf("コスト不明の表示がありません: %q", got)
	}

	result.Outcomes[0].Label = ""
	got = subagent.Format(result)
	if !strings.HasPrefix(got, "[subagent: 上位サブ] completed in ") {
		t.Fatalf("Format() = %q", got)
	}
}

// TestFormatSingleFailed は出力の無い失敗を ERROR にすることを確認する（§4.2.3）。
func TestFormatSingleFailed(t *testing.T) {
	result := &subagent.CallResult{Outcomes: []subagent.Outcome{{
		Status: subagent.StatusFailed,
		Error:  "model returned an empty response",
		Failed: true,
	}}}
	want := "[subagent] failed in 0.0s · 0 calls · $ unknown\nERROR: model returned an empty response"
	if got := subagent.Format(result); got != want {
		t.Fatalf("Format() = %q, want %q", got, want)
	}

	result.Outcomes[0].Error = ""
	got := subagent.Format(result)
	if !strings.HasSuffix(got, "ERROR: subagent returned no output") {
		t.Fatalf("Format() = %q, want 出力なしの ERROR", got)
	}
}

// TestFormatMany は複数タスクの整形を確認する（§4.5.1）。
func TestFormatMany(t *testing.T) {
	result := &subagent.CallResult{
		Outcomes: []subagent.Outcome{
			{Label: "backend", Status: subagent.StatusCompleted, Text: "A", CostKnown: true,
				CostUSD: 0.0101, Elapsed: 31200 * time.Millisecond},
			{Label: "docs", Status: subagent.StatusFailed, Error: "boom",
				Elapsed: 12000 * time.Millisecond, Failed: true},
		},
		Elapsed: 58100 * time.Millisecond,
		Failed:  false,
	}
	lines := strings.Split(subagent.Format(result), "\n")
	if len(lines) != 5 {
		t.Fatalf("行数 = %d, want 5:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if lines[0] != "[subagent] 2 tasks: 1 completed, 1 failed (58.1s)" {
		t.Fatalf("全体ヘッダ = %q", lines[0])
	}
	if lines[1] != "### backend — completed in 31.2s · $0.0101" {
		t.Fatalf("見出し = %q", lines[1])
	}
	if lines[2] != "A" {
		t.Fatalf("本文 = %q", lines[2])
	}
	if lines[3] != "### docs — failed in 12.0s" {
		t.Fatalf("見出し = %q", lines[3])
	}
	if lines[4] != "ERROR: boom" {
		t.Fatalf("本文 = %q", lines[4])
	}
}

// TestFormatStoppedDisplay は上限停止の表示を確認する（R-SUB-4）。
func TestFormatStoppedDisplay(t *testing.T) {
	for status, want := range map[string]string{
		subagent.StatusStoppedMaxDuration: "stopped (max_duration)",
		subagent.StatusStoppedMaxCost:     "stopped (max_cost)",
	} {
		result := &subagent.CallResult{Outcomes: []subagent.Outcome{{
			Status: status,
			Text:   "途中までの出力",
			Failed: true,
		}}}
		got := subagent.Format(result)
		if !strings.HasPrefix(got, "[subagent] "+want+" in ") {
			t.Fatalf("Format() = %q, want 接頭辞 %q", got, want)
		}
		if !strings.Contains(got, "途中までの出力") {
			t.Fatalf("部分出力がありません: %q", got)
		}
	}
}

// TestFormatSingleBudgetExceeded は単一実行でも合算予算の超過をヘッダに出す（R-SUB-11）。
func TestFormatSingleBudgetExceeded(t *testing.T) {
	result := &subagent.CallResult{
		Outcomes: []subagent.Outcome{{
			Status:    subagent.StatusCompleted,
			Text:      "本文",
			Calls:     2,
			CostUSD:   6,
			CostKnown: true,
			Elapsed:   42300 * time.Millisecond,
		}},
		BudgetExceeded: true,
		BudgetUsed:     6,
		BudgetLimit:    5,
	}
	want := "[subagent] completed in 42.3s · 2 calls · $6.0000 · budget exceeded ($6.00 / $5.00)\n本文"
	if got := subagent.Format(result); got != want {
		t.Fatalf("Format() = %q, want %q", got, want)
	}
}

// TestFormatBudgetExceededByCalls は呼び出し回数由来の超過を金額ではなく回数で表す（R-SUB-11）。
func TestFormatBudgetExceededByCalls(t *testing.T) {
	cases := []struct {
		name   string
		result *subagent.CallResult
		want   string
	}{
		{
			name: "単一（呼び出し回数）",
			result: &subagent.CallResult{
				Outcomes: []subagent.Outcome{{
					Status:  subagent.StatusCompleted,
					Text:    "本文",
					Calls:   65,
					Elapsed: 42300 * time.Millisecond,
				}},
				BudgetExceeded:   true,
				BudgetByCalls:    true,
				BudgetCalls:      65,
				BudgetCallsLimit: 64,
			},
			want: "[subagent] completed in 42.3s · 65 calls · $ unknown · budget exceeded (calls: 65 / 64)",
		},
		{
			name: "並列（呼び出し回数）",
			result: &subagent.CallResult{
				Outcomes: []subagent.Outcome{
					{Label: "backend", Status: subagent.StatusCompleted, Text: "A",
						Calls: 64, Elapsed: 31200 * time.Millisecond},
					{Label: "docs", Status: subagent.StatusSkipped, Error: "call budget exceeded"},
				},
				Elapsed:          58100 * time.Millisecond,
				BudgetExceeded:   true,
				BudgetByCalls:    true,
				BudgetCalls:      65,
				BudgetCallsLimit: 64,
			},
			want: "[subagent] 2 tasks: 1 completed, 1 skipped · budget exceeded (calls: 65 / 64)",
		},
		{
			name: "単一（コスト）",
			result: &subagent.CallResult{
				Outcomes: []subagent.Outcome{{
					Status:    subagent.StatusCompleted,
					Text:      "本文",
					CostUSD:   6,
					CostKnown: true,
					Elapsed:   42300 * time.Millisecond,
				}},
				BudgetExceeded: true,
				BudgetUsed:     6,
				BudgetLimit:    5,
			},
			want: "[subagent] completed in 42.3s · 0 calls · $6.0000 · budget exceeded ($6.00 / $5.00)",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			header, _, _ := strings.Cut(subagent.Format(test.result), "\n")
			if header != test.want {
				t.Fatalf("ヘッダ = %q, want %q", header, test.want)
			}
		})
	}
}

// TestFormatManySkippedAndBudget は skipped と合算予算の表示を確認する（A64 / §4.5.1）。
func TestFormatManySkippedAndBudget(t *testing.T) {
	result := &subagent.CallResult{
		Outcomes: []subagent.Outcome{
			{Label: "backend", Status: subagent.StatusCompleted, Text: "A",
				CostKnown: true, CostUSD: 3.40, Elapsed: 31200 * time.Millisecond},
			{Label: "docs", Status: subagent.StatusSkipped, Error: "call budget exceeded"},
		},
		Elapsed:        58100 * time.Millisecond,
		BudgetExceeded: true,
		BudgetUsed:     5.12,
		BudgetLimit:    5.00,
	}
	lines := strings.Split(subagent.Format(result), "\n")
	if len(lines) != 4 {
		t.Fatalf("行数 = %d, want 4（skipped は本文を付けない）:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if want := "[subagent] 2 tasks: 1 completed, 1 skipped · budget exceeded ($5.12 / $5.00)"; lines[0] != want {
		t.Fatalf("全体ヘッダ = %q, want %q", lines[0], want)
	}
	if want := "### backend — completed in 31.2s · $3.4000"; lines[1] != want {
		t.Fatalf("見出し = %q, want %q", lines[1], want)
	}
	if lines[2] != "A" {
		t.Fatalf("本文 = %q", lines[2])
	}
	if want := "### docs — skipped (call budget exceeded)"; lines[3] != want {
		t.Fatalf("見出し = %q, want %q", lines[3], want)
	}
}

// TestFormatStoppedWithoutOutput は上限停止で出力が無いときの ERROR を確認する（§4.2.3）。
func TestFormatStoppedWithoutOutput(t *testing.T) {
	result := &subagent.CallResult{Outcomes: []subagent.Outcome{{
		Status:  subagent.StatusStoppedMaxDuration,
		Failed:  true,
		Calls:   30,
		Elapsed: 10000 * time.Millisecond,
	}}}
	want := "[subagent] stopped (max_duration) in 10.0s · 30 calls · $ unknown\n" +
		"ERROR: subagent stopped before producing output"
	if got := subagent.Format(result); got != want {
		t.Fatalf("Format() = %q, want %q", got, want)
	}
}

// TestFormatTruncatesOutputAtEightMiB は 8 MiB の最終防衛切り詰めを確認する（R-SUB-18）。
func TestFormatTruncatesOutputAtEightMiB(t *testing.T) {
	marker := "\n[truncated by subagent]"
	body := strings.Repeat("あ", (8<<20)/len("あ")+100)
	result := &subagent.CallResult{Outcomes: []subagent.Outcome{{
		Status: subagent.StatusCompleted,
		Text:   body,
	}}}
	got := subagent.Format(result)
	if !strings.HasSuffix(got, marker) {
		t.Fatalf("切り詰めの印がありません: %.50s…", got[len(got)-50:])
	}
	if len(got) > 8<<20+len(marker) {
		t.Fatalf("長さ = %d, want 8 MiB + 印", len(got))
	}
	if !utf8.ValidString(got[:len(got)-len(marker)]) {
		t.Fatal("UTF-8 の境界で切れています")
	}
	if !strings.HasPrefix(got, "[subagent] completed in ") {
		t.Fatalf("ヘッダがありません: %.100s", got)
	}

	// 上限以下なら切り詰めない。
	small := &subagent.CallResult{Outcomes: []subagent.Outcome{{
		Status: subagent.StatusCompleted,
		Text:   "短い本文",
	}}}
	if strings.Contains(subagent.Format(small), "truncated by subagent") {
		t.Fatal("短い出力が切り詰められています")
	}
}
