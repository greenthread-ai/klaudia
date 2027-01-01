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

// awaitCoalesce is how long the wait goes on collecting after the first
// result arrives while others are still running, so that sub-agents finishing
// close together cost the lead one request rather than one each. Short beside
// a sub-agent's minutes, long beside the seconds between siblings that
// finish "together". A variable so tests need not wait for it.
var awaitCoalesce = 2 * time.Second

// awaitClaimed is the end of a turn that must not end under its own
// background runs. When opts.AwaitBackground says so it waits on the claimed
// runs still going, and reports whether the turn goes on (more): there are
// results the model has not seen, or the user sent something (in) during the
// wait.
//
// It does not wait for all of them. It returns as soon as one result is ready
// — after collecting for awaitCoalesce more, or until nothing is left
// running, whichever is first — so the lead can check that work, and stop a
// sub-agent that is stuck, while the others go on; three results once sat
// seven minutes waiting on a fourth. The round stays open regardless: a reply
// with no tool calls comes back here, and the turn ends only when nothing
// claimed is running and nothing finished is unseen.
//
// untilIdle waits for every run instead, for the caller with no request left
// to carry partial results (max turns). What the user sends is handed back at
// once either way, rather than held until the runs finish, so a correction
// typed five minutes into a long round is read then. A cancelled ctx ends the
// wait with its error; the claim's Release (deferred in run) then gives the
// runs back to their owner.
func awaitClaimed(ctx context.Context, claim *BackgroundClaim, opts Options, emit Emitter, untilIdle bool) (more bool, in Interjection, err error) {
	if claim == nil || opts.AwaitBackground == nil || !opts.AwaitBackground() {
		return false, Interjection{}, nil
	}
	// A result that finished during the last request is already waiting:
	// hand it over now, without a window, since nothing was waited for.
	if !untilIdle && claim.hasDone() {
		return true, Interjection{}, nil
	}
	running := claim.Running()
	if len(running) == 0 {
		return claim.hasDone(), Interjection{}, nil
	}
	claim.announce(emit, running, untilIdle)
	wait := claim.waitReady
	if untilIdle {
		wait = claim.waitFor
	}
	for {
		ready, err := wait(ctx, awaitPoll)
		if err != nil {
			return false, Interjection{}, err
		}
		if ready {
			break
		}
		if in := pollInterjection(opts); !in.Empty() {
			return true, in, nil
		}
	}
	if untilIdle {
		return claim.hasDone(), Interjection{}, nil
	}
	// One has landed. Collect what lands close behind it, for one request.
	deadline := time.Now().Add(awaitCoalesce)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		idle, err := claim.waitFor(ctx, min(left, awaitPoll))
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
	return true, Interjection{}, nil
}

// announce tells the user what the turn is waiting for: how many, and which.
// Said again only when that changes — a round that goes back to waiting after
// each result would otherwise repeat the same line every time.
func (c *BackgroundClaim) announce(emit Emitter, running []string, untilIdle bool) {
	if emit == nil {
		return
	}
	noun := "sub-agents"
	if len(running) == 1 {
		noun = "sub-agent"
	}
	how := "each result goes to the model as it arrives, and the turn ends once all have reported"
	if untilIdle {
		how = "out of turns, so their results are recorded once all have finished"
	}
	msg := fmt.Sprintf("waiting for %d background %s this turn started, still running (%s) — %s",
		len(running), noun, strings.Join(running, ", "), how)
	if msg == c.announced {
		return
	}
	c.announced = msg
	emit(Event{Type: EventNotice, Content: msg})
}

// hasDone reports whether a claimed run has finished and not been taken.
func (c *BackgroundClaim) hasDone() bool {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	return len(c.done) > 0
}
