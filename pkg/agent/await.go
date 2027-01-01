package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

// claimedMessage is the user message carrying the results of the claimed
// background runs that have finished since the last one, framed the way a
// frontend's own background notice is (steerMessage), so the model reads the
// two routes alike. ok is false when nothing has finished.
func claimedMessage(claim *BackgroundClaim) (anthropic.BetaMessageParam, bool) {
	if claim == nil {
		return anthropic.BetaMessageParam{}, false
	}
	done := claim.Take()
	if len(done) == 0 {
		return anthropic.BetaMessageParam{}, false
	}
	notices := make([]string, len(done))
	for i, t := range done {
		notices[i] = t.Notice()
	}
	return steerMessage(Interjection{Text: strings.Join(notices, "\n\n")})
}

// awaitPoll is how often a waiting turn checks for something the user sent.
// Interject is a poll, not a signal, so this bounds how long a message typed
// during the wait sits unseen. A variable so tests need not wait for it.
var awaitPoll = 250 * time.Millisecond

// awaitClaimed is the end of a turn that must not end under its own
// background runs. When opts.AwaitBackground says so it waits for every
// claimed run still going, and reports whether the turn goes on: there are
// results the model has not seen, or the user sent something (in) during the
// wait — which is handed back at once rather than held until the last run
// finishes, so a correction typed five minutes into a long round is read
// then. The caller puts in in front of the model and, when the reply has no
// tool calls, comes back here to go on waiting. A cancelled ctx ends the wait
// with its error; the claim's Release (deferred in run) then gives the runs
// back to their owner.
func awaitClaimed(ctx context.Context, claim *BackgroundClaim, opts Options, emit Emitter) (more bool, in Interjection, err error) {
	if claim == nil || opts.AwaitBackground == nil || !opts.AwaitBackground() {
		return false, Interjection{}, nil
	}
	if running := claim.Running(); len(running) > 0 {
		if emit != nil {
			noun := "sub-agents"
			if len(running) == 1 {
				noun = "sub-agent"
			}
			emit(Event{Type: EventNotice, Content: fmt.Sprintf(
				"waiting for %d background %s this turn started (%s) — their results go to the model before the turn ends",
				len(running), noun, strings.Join(running, ", "))})
		}
		for {
			idle, err := claim.waitFor(ctx, awaitPoll)
			if err != nil {
				return false, Interjection{}, err
			}
			if idle {
				break
			}
			if in := pollInterjection(opts); !in.Empty() {
				return true, in, nil
			}
		}
	}
	return claim.hasDone(), Interjection{}, nil
}

// hasDone reports whether a claimed run has finished and not been taken.
func (c *BackgroundClaim) hasDone() bool {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	return len(c.done) > 0
}
