package agent

import (
	"fmt"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/plan"
)

// The end-of-turn step check.
//
// Measured over 149 recorded turns that used TodoWrite: 105 ended with steps
// still open, only 3 of those had been given the mid-turn reminder
// (tellStaleSteps, which waits planNudgeAfter rounds), and most had run more
// tool calls after the last TodoWrite — the list the user watches was left
// saying "in progress" about work that had finished. Nothing looked when the
// turn ended. So when the model gives its final reply with steps open and
// tools have run since the list was last written, it is asked once to bring
// the list up to date before the turn ends.
//
// What it must not do is just as important. Many open lists are right —
// waiting for the user, for background sub-agents, work left for later — so
// the check can be answered by leaving the list alone, and it says plainly
// not to tick what is not done. It is invisible: the reply to it streams to
// no one, its text never enters the history (a replay would show it as a
// second answer), and Result.Text stays the reply the user read, which -p
// output, sub-agent reports and the goal loop's completion token all read.
// Only TodoWrite runs; anything else it asks for gets a "not run" result, and
// there is no second round. A check answered without a TodoWrite leaves no
// trace at all. It is skipped when the turn was halted, cancelled, or ran
// out of turns, and a failed check request costs the turn nothing.

// stepCheckNote is the check for a turn ending on history, or false when it
// does not apply: no store, nothing open, or no tools since the list was
// last written (or the model last reminded).
func stepCheckNote(history []anthropic.BetaMessageParam, store *plan.Store) (anthropic.BetaMessageParam, bool) {
	if store == nil {
		return anthropic.BetaMessageParam{}, false
	}
	snap := store.Snapshot()
	if snap.Remaining() == 0 || repliesSincePlanTouched(history) == 0 {
		return anthropic.BetaMessageParam{}, false
	}
	return anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(fmt.Sprintf(
		"%s\nAn automatic note, not a message from the user. You are ending your turn, and tools have run "+
			"since the step list the user is watching was last written. It says:\n%s"+
			"If it is out of date, call TodoWrite once with the list as it really stands: tick only what is "+
			"finished, and mark what is in progress. A step that is open because it waits for the user, for "+
			"background sub-agents, or for later is right as it is — leave it; never tick a step that is not "+
			"done. If the list is right, reply with just: ok. Your answer above stands and is what the user "+
			"has read; nothing you write now is shown, and no other tool will run.",
		planNudgeHeader, snap.Checklist()))), true
}

// withoutText is a reply to the check as the history keeps it: its tool calls
// and thinking, without its text, which nobody was shown.
func withoutText(m anthropic.BetaMessageParam) anthropic.BetaMessageParam {
	out := m
	out.Content = nil
	for _, b := range m.Content {
		if b.OfText == nil {
			out.Content = append(out.Content, b)
		}
	}
	return out
}

// stepCheckRefusal is the result for a call the check does not run.
const stepCheckRefusal = "Not run: the turn has ended. Only TodoWrite is taken in the end-of-turn step check; " +
	"do this in the next turn if it is still needed."

// withoutAssistantText is the check request's emitter: everything but the
// reply's text and thinking, which would read as a second answer. The
// TodoWrite it makes, and the plan event after it, still go through.
func withoutAssistantText(emit Emitter) Emitter {
	if emit == nil {
		return nil
	}
	return func(e Event) {
		if e.Type != EventAssistant {
			emit(e)
		}
	}
}

// stepCheckResults are the check's tool results in the order it asked: what
// TodoWrite returned, and stepCheckRefusal for anything else.
func stepCheckResults(uses []anthropic.BetaToolUseBlock, ran []anthropic.BetaContentBlockParamUnion) []anthropic.BetaContentBlockParamUnion {
	out := make([]anthropic.BetaContentBlockParamUnion, 0, len(uses))
	next := 0
	for _, tu := range uses {
		if tu.Name == todoWriteTool && next < len(ran) {
			out = append(out, ran[next])
			next++
			continue
		}
		out = append(out, anthropic.NewBetaToolResultBlock(tu.ID, stepCheckRefusal, true))
	}
	return out
}

const todoWriteTool = "TodoWrite"
