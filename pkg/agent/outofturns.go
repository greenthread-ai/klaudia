package agent

import (
	"fmt"

	"github.com/anthropics/anthropic-sdk-go"
)

const (
	outOfTurnsHeader = "# Turn limit reached"
	turnsLeftHeader  = "# Turns running out"
)

// handoverItems is what a sub-agent's last report must hold for another
// agent to pick the work up cold: the stopped one's conversation goes nowhere,
// so whatever is not in the report is lost. worktree is whether it works in a
// worktree of its own, where the "where" is different (worktreeWhere).
func handoverItems(worktree bool) string {
	where := "- Where the work is: the branch, the worktree or directory you worked in, and which files " +
		"you changed and left uncommitted (or the commits you made).\n"
	if worktree {
		where = "- Where the work is: which files you changed. " + worktreeWhere + " So say what any commit " +
			"contained rather than citing its hash.\n"
	}
	return "- Done: what you finished, and how you verified it.\n" +
		"- Not done: what is left, and anything you found out that the next agent will need.\n" +
		where +
		"- Failing: the exact command that failed and its output, if one did.\n" +
		"- Next step: the one thing to do first."
}

// worktreeWhere is what happens to a worktree sub-agent's work, which the
// notes must not contradict: the merge brings its changes back to the lead's
// tree, committed or not, and drops its history (collect, commitsNote).
const worktreeWhere = "You are in a git worktree of your own: when you stop, your changes are merged " +
	"into the lead's working tree uncommitted, and commits you make here are not carried over."

// tellOutOfTurns asks a sub-agent that has used its last turn for its
// handover, in the message carrying its last tool results. The loop then
// allows one more request, and runs no tools it asks for.
//
// Only a sub-agent's final reply reaches anyone. One stopped straight after a
// batch of tools had usually said nothing yet, so everything it had read was
// lost: measured in a live swarm, 50 turns and 1.43M input tokens for an empty
// result. And a report that says only what it found leaves the next agent to
// rediscover where the work is and what broke, so it is asked for as a
// handover. The main loop needs none of this, as its work is on the screen.
func tellOutOfTurns(msg *anthropic.BetaMessageParam, limit int, worktree bool) {
	msg.Content = append(msg.Content, anthropic.NewBetaTextBlock(fmt.Sprintf(
		"%s\nAn automatic note. You have used all %d of your turns, and any further tool call will not "+
			"run. Reply now with your final report, written as a handover that another agent could pick up "+
			"cold, without this conversation:\n%s\nIf you were asked for findings rather than changes, the "+
			"same shape applies: what you found, what you did not get to, and where to look next.",
		outOfTurnsHeader, limit, handoverItems(worktree))))
}

// turnsLeftWarnAt is how many turns a sub-agent has left when it is first
// told: a fifth of its budget, and never fewer than three — one to finish
// what is in hand, one to save it, one to write the handover — or, under a
// budget too small for that, from its first tool batch.
//
// Found live: of seven writing sub-agents in one session, three reached their
// limit (50 turns then) with their work uncommitted, two straight after a test
// failure they had no turns left to read. The wrap-up (tellOutOfTurns) was
// the first they heard of the limit, and it comes after the last tool call
// has run.
func turnsLeftWarnAt(limit int) int {
	return min(max(3, limit/5), limit-1)
}

// turnsLastCall is when a sub-agent with a budget big enough to have been
// warned well ahead is told once more, that it is time to stop and save.
const turnsLastCall = 2

// tellTurnsLeft tells a sub-agent how many of its turns are left, in the
// message carrying its tool results, while there is still room to act on it.
// The limit itself is unchanged, and so is the system prompt: it is a note
// in the conversation, like the other automatic notes. In a worktree of its
// own, committing saves nothing (worktreeWhere), so it is not told to.
func tellTurnsLeft(msg *anthropic.BetaMessageParam, left, limit int, worktree bool) {
	save := "and save it: commit if your task asked you to commit, otherwise leave the files in place and say so."
	last := "Save what you have (commit it if your task asked for that), then make your handover your reply."
	if worktree {
		save = "— that is what saves it. " + worktreeWhere + " So do not spend turns committing; if your task " +
			"asked for a commit, say so in your report, and the lead will make it."
		last = "Leave the files as they are — they go back to the lead uncommitted, and commits made here are " +
			"not carried over — and make your handover your reply."
	}
	text := fmt.Sprintf("%s\nAn automatic note. You have %d of your %d turns left; after them no tool call "+
		"will run. Plan to finish inside them. Bring the work to a safe state — nothing half-edited, the "+
		"build passing or the failure understood — %s Do not start anything you cannot finish. If you "+
		"cannot finish, stop while there are turns left to write a handover as your final report:\n%s",
		turnsLeftHeader, left, limit, save, handoverItems(worktree))
	if left <= turnsLastCall {
		text = fmt.Sprintf("%s\nAn automatic note. %d turns left: start nothing new. %s", turnsLeftHeader, left, last)
	}
	msg.Content = append(msg.Content, anthropic.NewBetaTextBlock(text))
}

// turnsCountdown decides, after each tool batch of a sub-agent, whether it is
// told its turns are running out: once at turnsLeftWarnAt, and once more at
// turnsLastCall when the first warning came well before it. Thresholds are
// crossed rather than hit exactly, since a turn the loop spends waiting for
// background sub-agents takes no tool batch.
type turnsCountdown struct {
	warned, lastCall bool
}

// note returns how many turns are left if the sub-agent should be told now,
// or 0.
func (c *turnsCountdown) note(left, limit int) int {
	if left <= 0 || limit <= 1 {
		return 0
	}
	warnAt := turnsLeftWarnAt(limit)
	switch {
	case !c.warned && left <= warnAt:
		c.warned = true
		if left <= turnsLastCall {
			c.lastCall = true
		}
		return left
	case c.warned && !c.lastCall && warnAt >= 5 && left <= turnsLastCall:
		c.lastCall = true
		return left
	}
	return 0
}
