package compaction

import (
	"errors"
	"strings"
	"testing"
)

// plain is ToolResults over a slice, as another product's adapter would be.
type plain []string

func (p plain) Len() int                   { return len(p) }
func (p plain) Text(i int) string          { return p[i] }
func (p plain) Tokens(i int) int           { return CharTokens(p[i]) }
func (p plain) Replace(i int, text string) { p[i] = text }

func TestMicrocompactResultsKeepsTheNewestAndElidesTheRest(t *testing.T) {
	big := strings.Repeat("y", 4*15000) // 15k tokens each
	r := plain{"first line\n" + big, big, big, big, big}
	res := MicrocompactResults(r, DefaultLimits(), nil)
	if !res.Compacted || res.ElidedCount != 2 {
		t.Fatalf("result = %+v", res)
	}
	if !strings.HasPrefix(r[0], elidedMarker) || !strings.Contains(r[0], "began: first line") {
		t.Errorf("oldest = %.120q", r[0])
	}
	for i := 2; i < 5; i++ {
		if r[i] != big {
			t.Errorf("result %d, one of the newest %d, changed", i, KeepLastNResults)
		}
	}
	// A second pass finds nothing new to elide: placeholders stay as they are.
	before := r[0]
	if again := MicrocompactResults(r, DefaultLimits(), nil); again.Compacted || r[0] != before {
		t.Errorf("second pass = %+v", again)
	}
}

func TestMicrocompactResultsLeavesASmallConversationAlone(t *testing.T) {
	r := plain{"a", "b", "c", "d", "e"}
	if res := MicrocompactResults(r, DefaultLimits(), nil); res.Compacted || r[0] != "a" {
		t.Errorf("result = %+v, %q", res, r[0])
	}
}

func TestMicrocompactResultsSpills(t *testing.T) {
	big := strings.Repeat("z", 4*15000)
	r := plain{big, big, big, big, big}
	var spilled []string
	MicrocompactResults(r, DefaultLimits(), func(c string) (string, bool) {
		spilled = append(spilled, c)
		return "/tmp/elided-1.log", true
	})
	if len(spilled) != 2 || !strings.Contains(r[0], "full text: /tmp/elided-1.log") {
		t.Errorf("spilled %d, oldest = %.160q", len(spilled), r[0])
	}
}

func TestLimitsForScalesDownForSmallWindows(t *testing.T) {
	if got := LimitsFor(0); got != DefaultLimits() {
		t.Errorf("unknown window = %+v", got)
	}
	if got := LimitsFor(1_000_000); got != DefaultLimits() {
		t.Errorf("large window = %+v", got)
	}
	got := LimitsFor(65536)
	if got.KeepLast != KeepLastNResults || got.Threshold != ToolResultTokenThreshold*65536/DefaultContextWindow || got.MinSave != MinTokensToSave*65536/DefaultContextWindow {
		t.Errorf("64k window = %+v", got)
	}
	// What a 64k window elides that DefaultLimits wouldn't.
	mid := strings.Repeat("m", 4*5000)
	r := plain{mid, mid, mid, mid, mid, mid}
	if MicrocompactResults(append(plain{}, r...), DefaultLimits(), nil).Compacted {
		t.Error("30k tokens of results compacted on a 200k window's limits")
	}
	if !MicrocompactResults(r, got, nil).Compacted {
		t.Error("30k tokens of results left whole on a 64k window")
	}
}

func TestSummaryTextIsWhatReplaceWithSummaryCarries(t *testing.T) {
	msgs := ReplaceWithSummary("  they did one and two \n")
	if got := msgs[0].Content[0].OfText.Text; got != SummaryText("they did one and two") {
		t.Errorf("ReplaceWithSummary = %q, SummaryText = %q", got, SummaryText("they did one and two"))
	}
}

func TestCheckSummaryRefusesWhatMustNotReplaceAHistory(t *testing.T) {
	tests := []struct {
		name, summary string
		truncated     bool
		want          error
	}{
		{name: "complete", summary: "they did one and two"},
		{name: "cut off", summary: "**Goal m", truncated: true, want: ErrSummaryTruncated},
		{name: "cut off before any text", truncated: true, want: ErrSummaryTruncated},
		{name: "blank", summary: " \n", want: ErrSummaryEmpty},
	}
	for _, tc := range tests {
		if got := CheckSummary(tc.summary, tc.truncated); !errors.Is(got, tc.want) {
			t.Errorf("%s: CheckSummary = %v, want %v", tc.name, got, tc.want)
		}
	}
}
