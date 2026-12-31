package agent

import (
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/plan"
)

// The user watches the step list; the model has to remember to update it, and
// on long work it does not. Measured in one session: 172 tool calls over 1h41m
// without a TodoWrite, across three finished steps, while the model's own
// prose described the state correctly. Nothing in the loop noticed. So the
// loop says so, in the message carrying the tool results.

// planNudgeAfter is how many tool-calling replies may pass without the list
// being touched before the model is asked to check it, and then how many
// between one reminder and the next. A guess, not a tuned figure: across 25
// recorded sessions, 131 of 278 gaps between updates reached 20, and an
// unnecessary reminder costs one short note.
const planNudgeAfter = 20

// planNudgeHeader opens the reminder. The conversation itself records when the
// model was last reminded, as it does for the permission mode, so the count
// survives the end of a Run and a resume.
const planNudgeHeader = "# Step list check"

// tellStaleSteps adds the reminder to msg, the tool results about to be sent
// and recorded, when steps are open and the list has gone untouched for
// planNudgeAfter replies. history ends with the reply msg answers. The note
// goes in the recorded message so that a resume replays exactly what was sent;
// a difference would invalidate every thinking block after it.
func tellStaleSteps(history []anthropic.BetaMessageParam, msg *anthropic.BetaMessageParam, store *plan.Store) {
	if store == nil {
		return
	}
	snap := store.Snapshot()
	if snap.Remaining() == 0 || repliesSincePlanTouched(history) < planNudgeAfter {
		return
	}
	msg.Content = append(msg.Content, anthropic.NewBetaTextBlock(fmt.Sprintf(
		"%s\nAn automatic note, not a message from the user. The step list the user is watching has "+
			"not changed in the last %d or more rounds of tool calls. It says:\n%s"+
			"If that is out of date, call TodoWrite with the list as it really stands: tick what is "+
			"finished, mark what you are on, split a step that covers several rounds, and add or drop "+
			"steps where the work has changed. If it is still right, carry on without mentioning this.",
		planNudgeHeader, planNudgeAfter, snap.Checklist())))
}

// repliesSincePlanTouched counts the replies that called tools since the list
// was last written or the model last reminded, stopping at planNudgeAfter.
func repliesSincePlanTouched(history []anthropic.BetaMessageParam) int {
	n := 0
	for i := len(history) - 1; i >= 0 && n < planNudgeAfter; i-- {
		called := false
		for _, b := range history[i].Content {
			switch {
			case b.OfToolUse != nil:
				if b.OfToolUse.Name == "TodoWrite" || b.OfToolUse.Name == "ExitPlanMode" {
					return n
				}
				called = true
			case b.OfText != nil && history[i].Role == anthropic.BetaMessageParamRoleUser &&
				strings.HasPrefix(b.OfText.Text, planNudgeHeader):
				return n
			}
		}
		if called {
			n++
		}
	}
	return n
}

// SummaryWithSteps appends the open step list to a compaction summary.
//
// The model knows the list only from its own TodoWrite calls, which a
// compaction removes. It is part of the summary, not a block beside it,
// because the summary is what the transcript keeps: a resume has to rebuild
// the same message.
func SummaryWithSteps(summary string, store *plan.Store) string {
	if store == nil {
		return summary
	}
	snap := store.Snapshot()
	if snap.Remaining() == 0 {
		return summary
	}
	return strings.TrimSpace(summary) + "\n\n# Step list at this point\n" + snap.Checklist() +
		"The user is watching this list. Keep it current with TodoWrite."
}
