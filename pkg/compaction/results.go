package compaction

import "strings"

// ToolResults is Microcompact's view of a conversation: its tool results,
// oldest first. It lets a product whose messages aren't the Anthropic SDK's
// apply the same rules (Assist's chats are OpenAI-shaped; docs/compaction.md,
// "Other products"). Microcompact is this over the SDK's message list.
type ToolResults interface {
	// Len is how many tool results there are.
	Len() int
	// Text is result i's text; images carry none.
	Text(i int) string
	// Tokens is result i's size as the window sees it, images included.
	Tokens(i int) int
	// Replace puts text in place of result i, keeping whatever else the
	// result carries (its call id, whether it was an error).
	Replace(i int, text string)
}

// Limits are what Microcompact goes by.
type Limits struct {
	// KeepLast results stay whole, however large.
	KeepLast int
	// Threshold: results are elided only once they hold more tokens than this.
	Threshold int
	// MinSave: and only when that saves at least this many.
	MinSave int
}

// DefaultLimits are the constants Microcompact has always used, sized for a
// DefaultContextWindow-sized window.
var DefaultLimits = Limits{KeepLast: KeepLastNResults, Threshold: ToolResultTokenThreshold, MinSave: MinTokensToSave}

// LimitsFor scales DefaultLimits down for a smaller window, in proportion: on
// a 64k window, 40k tokens of tool results is most of what the model can see,
// so waiting for it, as on 200k, leaves no room to answer. A window at least
// DefaultContextWindow, or unknown (0), gets DefaultLimits unchanged.
func LimitsFor(window int) Limits {
	if window <= 0 || window >= DefaultContextWindow {
		return DefaultLimits
	}
	scale := func(n int) int { return n * window / DefaultContextWindow }
	return Limits{KeepLast: KeepLastNResults, Threshold: scale(ToolResultTokenThreshold), MinSave: scale(MinTokensToSave)}
}

// MicrocompactResults elides the tool results older than the newest
// lim.KeepLast, by the rules Microcompact documents: only when their tokens
// exceed lim.Threshold and the saving clears lim.MinSave, never re-eliding an
// earlier placeholder, spilling each elided result when spill is given. It
// changes results only through r.Replace.
func MicrocompactResults(r ToolResults, lim Limits, spill Spiller) Result {
	n := r.Len()
	total := 0
	for i := 0; i < n; i++ {
		total += r.Tokens(i)
	}
	if total <= lim.Threshold || n <= lim.KeepLast {
		return Result{}
	}
	var elide []int
	for i := 0; i < n-lim.KeepLast; i++ {
		if !strings.HasPrefix(r.Text(i), elidedMarker) {
			elide = append(elide, i)
		}
	}
	if len(elide) == 0 {
		return Result{}
	}
	// Priced before anything is spilled, as Microcompact explains.
	content := make([]string, len(elide))
	saved := 0
	for k, i := range elide {
		content[k] = r.Text(i)
		saved += r.Tokens(i) - charTokens(elidedPlaceholder(content[k], spillPathAllowance))
	}
	if saved < lim.MinSave {
		return Result{}
	}
	replacement := make([]string, len(elide))
	saved = 0
	for k, i := range elide {
		path := ""
		if spill != nil && content[k] != "" {
			if p, ok := spill(content[k]); ok {
				path = p
			}
		}
		replacement[k] = elidedPlaceholder(content[k], path)
		saved += r.Tokens(i) - charTokens(replacement[k])
	}
	for k, i := range elide {
		r.Replace(i, replacement[k])
	}
	return Result{Compacted: true, TokensSaved: saved, ElidedCount: len(elide)}
}

// CharTokens is the estimate EstimateTokens charges text at, about four
// characters a token, for a product estimating its own messages the same way.
func CharTokens(s string) int { return charTokens(s) }

// The text ReplaceWithSummary wraps a summary in.
const (
	summaryPreamble = "[Conversation compacted to save context. Summary of the prior conversation follows.]\n\n"
	summaryClosing  = "\n\n[End of summary. The conversation continues below.]"
)

// SummaryText is the summary as ReplaceWithSummary carries it forward, for a
// product that builds its own message from it.
func SummaryText(summary string) string {
	return summaryPreamble + strings.TrimSpace(summary) + summaryClosing
}
