package goal

import (
	"strconv"
	"strings"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// Cost is what a round (or a whole run) spent, as plain token counts. The
// sub-agent fields are summed over every sub-agent the round started; the
// Main fields are the round's own turn. InputTokens and MainInput are the
// uncached input — cache reads are counted separately — so the input total
// shown as "in" is input plus cache reads.
type Cost struct {
	Subagents int

	// Sub-agents', summed.
	InputTokens, CacheReadTokens, OutputTokens int64

	// The main loop's.
	MainInput, MainCacheRead, MainOutput int64
}

// Add returns the field-wise sum of c and o, for a run's running total.
func (c Cost) Add(o Cost) Cost {
	return Cost{
		Subagents:       c.Subagents + o.Subagents,
		InputTokens:     c.InputTokens + o.InputTokens,
		CacheReadTokens: c.CacheReadTokens + o.CacheReadTokens,
		OutputTokens:    c.OutputTokens + o.OutputTokens,
		MainInput:       c.MainInput + o.MainInput,
		MainCacheRead:   c.MainCacheRead + o.MainCacheRead,
		MainOutput:      c.MainOutput + o.MainOutput,
	}
}

// CostOf is a round's cost from its agent.Result — the TUI and the headless
// loop both read it through here, so they report the same figure. Cache
// writes count as uncached input, which is what they are billed like.
func CostOf(res agent.Result) Cost {
	s := res.Subagents
	return Cost{
		Subagents:       s.Count,
		InputTokens:     s.InputTokens - s.CacheReadTokens,
		CacheReadTokens: s.CacheReadTokens,
		OutputTokens:    s.OutputTokens,
		MainInput:       res.InputTokens + res.CacheCreationInputTokens,
		MainCacheRead:   res.CacheReadInputTokens,
		MainOutput:      res.OutputTokens,
	}
}

// RoundCost is the one-line summary of a round, e.g.
//
//	round 3 · 4 sub-agents · 1.2M in (980k cached) · 41k out · main 210k in · 9k out
func RoundCost(round int, c Cost) string {
	return "round " + strconv.Itoa(round) + " · " + c.pieces()
}

// RunCost is the one-line summary of a whole run, e.g.
//
//	run total over 5 rounds · 9 sub-agents · 2.4M in (1.9M cached) · 80k out · main 1.1M in · 40k out
func RunCost(rounds int, c Cost) string {
	unit := " rounds"
	if rounds == 1 {
		unit = " round"
	}
	return "run total over " + strconv.Itoa(rounds) + unit + " · " + c.pieces()
}

// pieces is the part RoundCost and RunCost share.
func (c Cost) pieces() string {
	var parts []string
	switch c.Subagents {
	case 0:
		parts = append(parts, "no sub-agents")
	case 1:
		parts = append(parts, "1 sub-agent")
	default:
		parts = append(parts, strconv.Itoa(c.Subagents)+" sub-agents")
	}
	if c.Subagents > 0 {
		parts = append(parts, inPiece(c.InputTokens, c.CacheReadTokens), humanTokens(c.OutputTokens)+" out")
	}
	parts = append(parts, "main "+inPiece(c.MainInput, c.MainCacheRead), humanTokens(c.MainOutput)+" out")
	return strings.Join(parts, " · ")
}

// inPiece renders an input total, naming the cached part when there is one.
func inPiece(input, cached int64) string {
	s := humanTokens(input+cached) + " in"
	if cached > 0 {
		s += " (" + humanTokens(cached) + " cached)"
	}
	return s
}

// humanTokens shortens a token count: 999 → "999", 1200 → "1.2k",
// 41000 → "41k", 1200000 → "1.2M". One decimal at most, dropped when zero.
func humanTokens(n int64) string {
	if n < 0 {
		return "-" + humanTokens(-n)
	}
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	// Round to tenths of the unit first, so 999_960 reads "1M", not "1000k".
	if tenths := (n + 50) / 100; tenths < 10000 {
		return tenthsString(tenths) + "k"
	}
	return tenthsString((n+50_000)/100_000) + "M"
}

// tenthsString formats a count of tenths as "12" or "12.3".
func tenthsString(t int64) string {
	s := strconv.FormatInt(t/10, 10)
	if r := t % 10; r != 0 {
		s += "." + strconv.FormatInt(r, 10)
	}
	return s
}
