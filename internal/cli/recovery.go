package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/greenthread-ai/klaudia/internal/agentrun"
)

// recovery is what a reopened session's model and user are told about the
// sub-agents of that session that never finished (agentrun). The non-TUI
// frontends reach the store through it: stream-json and -p for the session
// the CLI resumed, ACP for every editor thread (acp.Recovery).
type recovery struct{ store *agentrun.Store }

// Claim marks session as this process's, so another Klaudia's scan for
// unfinished runs skips it while this one has it open.
func (r recovery) Claim(session string) error {
	if r.store == nil {
		return nil
	}
	return r.store.Claim(session)
}

// Release gives up the claim on session (an ACP thread closed), so another
// Klaudia's scan can report its unfinished runs again.
func (r recovery) Release(session string) {
	if r.store != nil {
		r.store.Release(session)
	}
}

// Unfinished claims session and returns the note for its model (Turn.Notice)
// and the notice for its user. Both are "" when nothing is unfinished — and
// when another live Klaudia owns the session: its runs may still be working,
// and they are that process's to report.
func (r recovery) Unfinished(session string) (note, notice string) {
	if r.store == nil || session == "" {
		return "", ""
	}
	if err := r.store.Claim(session); err != nil {
		return "", ""
	}
	runs := r.store.Session(session)
	return agentrun.Note(runs, agentrun.RecoverInTUI(session)), recoveryNotice(runs, session)
}

// recoveryNotice is the user-facing line about a resumed session's unfinished
// sub-agents. It says what the model was told and that nothing was touched:
// merging or discarding is the user's call, and the non-TUI frontends have no
// command for it, so it points at the one that does.
func recoveryNotice(runs []agentrun.Run, session string) string {
	if len(runs) == 0 {
		return ""
	}
	var b strings.Builder
	if len(runs) == 1 {
		b.WriteString("A sub-agent of this session did not finish:\n")
	} else {
		fmt.Fprintf(&b, "%d sub-agents of this session did not finish:\n", len(runs))
	}
	for _, r := range runs {
		fmt.Fprintf(&b, "- %s (%s): %s", r.ID, r.Label(), r.How())
		if r.Worktree != "" {
			fmt.Fprintf(&b, "; its work is in %s", r.Worktree)
		} else {
			b.WriteString("; read-only, its answer never arrived")
		}
		b.WriteString("\n")
	}
	b.WriteString("The model has been told, so it can resume them rather than start again. " +
		"Nothing has been merged or deleted; to merge or discard, run `klaudia --resume " + session + "` and use /agents recover.")
	return b.String()
}

// exitContext is the context a non-TUI frontend runs its turns and background
// sub-agents under. It is cancelled when ctx is (a signal) or when stop is
// called (the frontend returning), and in both cases store.Closing comes
// first — so a sub-agent the exit cuts short records "interrupted (Klaudia
// exited)" instead of racing the mark, and the deferred store.Close has an
// end to wait for instead of waiting out its timeout on a run nobody
// cancelled. Defer stop after store.Close is deferred, so it runs first.
func exitContext(ctx context.Context, store *agentrun.Store) (context.Context, func()) {
	c, cancel := context.WithCancel(context.WithoutCancel(ctx))
	exit := func() {
		if store != nil {
			store.Closing()
		}
		cancel()
	}
	unhook := context.AfterFunc(ctx, exit)
	return c, func() { unhook(); exit() }
}
