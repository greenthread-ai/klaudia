package compaction

import (
	"errors"
	"strings"
)

// ToolResults is Microcompact's view of a conversation: its tool results,
// oldest first. It lets a product whose messages aren't the Anthropic SDK's
// apply the same rules (Assist's chats are OpenAI-shaped; docs/compaction.md,
// "Other products"). Microcompact is this over the SDK's message list.
//
// The caller must carry the replaced results into its next pass, as the agent
// loop does. Limits.MinSave batches elisions: nothing more is elided until
// there is that much more to save, so the start of the conversation, which
// the provider's prompt cache is keyed on, changes once per batch. A caller
// that keeps its original history and compacts that afresh each round gets no
// batching: once past the threshold, each new result moves the elision point
// and the cache is lost from there on every request.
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
// DefaultContextWindow-sized window. A function, not a variable: products
// share this package, and none should be able to change another's limits.
func DefaultLimits() Limits {
	return Limits{KeepLast: KeepLastNResults, Threshold: ToolResultTokenThreshold, MinSave: MinTokensToSave}
}

// LimitsFor scales DefaultLimits down for a smaller window, in proportion: on
// a 64k window, 40k tokens of tool results is most of what the model can see,
// so waiting for it, as on 200k, leaves no room to answer. A window at least
// DefaultContextWindow, or unknown (0), gets DefaultLimits unchanged.
func LimitsFor(window int) Limits {
	if window <= 0 || window >= DefaultContextWindow {
		return DefaultLimits()
	}
	scale := func(n int) int { return n * window / DefaultContextWindow }
	return Limits{KeepLast: KeepLastNResults, Threshold: scale(ToolResultTokenThreshold), MinSave: scale(MinTokensToSave)}
}

// MicrocompactResults elides the tool results older than the newest
// lim.KeepLast, but only when the results' tokens exceed lim.Threshold and the
// saving clears lim.MinSave. It never re-elides an earlier placeholder, spills
// each elided result when spill is given, and changes results only through
// r.Replace.
func MicrocompactResults(r ToolResults, lim Limits, spill Spiller) Result {
	n := r.Len()
	total := 0
	for i := 0; i < n; i++ {
		total += r.Tokens(i)
	}
	if total <= lim.Threshold || n <= lim.KeepLast {
		return Result{}
	}
	// Candidates to elide: all but the last KeepLast, minus anything a previous
	// pass already elided.
	//
	// Skipping those is load-bearing. Without it every turn re-elided every
	// earlier placeholder: spilled it to a fresh file, wrapped it in another
	// placeholder, and reported the lot as new. While the placeholder was one
	// fixed string that was a no-op the savings floor refused; once it carried
	// a preview and a path it was not. Measured in a long goal session: ~1,200
	// files written per turn, 15,728 of 20,200 spill files holding nothing but
	// an earlier placeholder, and each original reachable only by one hop per
	// turn since it was elided — i.e. lost.
	var elide []int
	for i := 0; i < n-lim.KeepLast; i++ {
		if !strings.HasPrefix(r.Text(i), elidedMarker) {
			elide = append(elide, i)
		}
	}
	if len(elide) == 0 {
		return Result{}
	}

	// Two passes, because spilling has a side effect on disk and the floor
	// below can still say no. The loop compacts at the top of every turn, so a
	// single pass that spilled first would write a fresh set of files every
	// turn a conversation sat just under MinSave. Pass one prices each
	// placeholder with a path-sized allowance: pricing it with no path at all
	// understated every placeholder by its path, which on its own was enough
	// to clear the floor once a session had ~1,200 elisions.
	content := make([]string, len(elide))
	saved := 0
	for k, i := range elide {
		content[k] = r.Text(i)
		saved += r.Tokens(i) - charTokens(elidedPlaceholder(content[k], spillPathAllowance))
	}
	if saved < lim.MinSave {
		return Result{}
	}

	// Pass two: committed now, so spill and build the real placeholders. The
	// saving is recomputed rather than adjusted, because each path has its own
	// length and the reported figure feeds a user-visible message.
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

// Why CheckSummary refuses a summary.
var (
	ErrSummaryTruncated = errors.New("compaction summary was cut off at the output limit")
	ErrSummaryEmpty     = errors.New("compaction produced no summary")
)

// CheckSummary says whether a summary may replace the history it was made
// from. truncated is whether the model stopped at its output cap: stop reason
// "max_tokens" on the Anthropic API, finish reason "length" on OpenAI's.
//
// A cut-off summary is refused, not used with a note: a long session's once
// ended mid-sentence ("**Goal m") and was accepted as the whole history, and
// the session asked again for answers it had already been given. On an error,
// keep the history: an unsummarised history is recoverable, a silently
// truncated one is not.
func CheckSummary(summary string, truncated bool) error {
	if truncated {
		return ErrSummaryTruncated
	}
	if strings.TrimSpace(summary) == "" {
		return ErrSummaryEmpty
	}
	return nil
}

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
