package tui

import (
	"context"
	"time"
)

// terminalPoll is how often the terminal is checked for.
const terminalPoll = 2 * time.Second

// watchTerminal calls gone once the terminal the TUI draws on no longer
// exists.
//
// SIGHUP is meant to say so, but it goes to the session's leader, and under
// login(1) that is not Klaudia. Found when a terminal was closed under a
// running swarm: minutes later the process was alive with its connection to
// the provider open, spending tokens with nobody able to see or stop it.
//
// Two misses in a row, so that one failed call does not end a session.
// Output that never was a terminal is left alone.
func watchTerminal(ctx context.Context, gone func(), every time.Duration, present func() bool) {
	if !present() {
		return
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for misses := 0; misses < 2; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if present() {
			misses = 0
		} else {
			misses++
		}
	}
	gone()
}
