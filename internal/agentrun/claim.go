package agentrun

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// Refusal is why a run cannot be merged, discarded or continued now. It is
// what the user sees in the picker and what the model is told when a resume
// is refused, so Reason is written for both.
type Refusal struct{ Run, Reason string }

func (e *Refusal) Error() string { return "sub-agent run " + e.Run + " " + e.Reason }

// actMu keeps this process's acts apart. The act lock does that across
// processes, and for goroutines too where it is a flock; the pid-file
// fallback cannot tell two goroutines of one process apart.
var actMu sync.Mutex

// act runs fn holding the record's act lock: one check-and-act at a time
// across every Klaudia that shares the record. Merge, Discard and ClaimRun
// go through it, each re-reading the run inside (check), so what a picker
// listed minutes ago is never what is acted on.
//
// Started and Ended do not take it — a sub-agent starting or ending never
// waits on another process's merge — so what keeps an act off a run being
// recorded meanwhile is that a continuation is claimed (ClaimRun, under this
// lock) before it starts.
func (s *Store) act(fn func() error) error {
	actMu.Lock()
	defer actMu.Unlock()
	unlock, err := exclusive(filepath.Join(s.dir, "act.lock"))
	if err != nil {
		return fmt.Errorf("sub-agent record: %w", err)
	}
	defer unlock()
	return fn()
}

// check re-reads run id from the record and returns it, or a Refusal saying
// why it cannot be acted on: it is settled (merged, discarded, dismissed,
// continued), it finished, it is still running, its session is open in
// another Klaudia, or a live run is using its checkout. The caller holds the
// act lock, not s.mu.
func (s *Store) check(id string) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.allRunsLocked()
	var r *Run
	for _, x := range all {
		if x.ID == id {
			r = x
		}
	}
	refuse := func(format string, a ...any) (Run, error) {
		out := Run{}
		if r != nil {
			out = *r
		}
		return out, &Refusal{Run: id, Reason: fmt.Sprintf(format, a...)}
	}
	if r == nil {
		return refuse("has no record here")
	}
	s.voidStaleClaimLocked(r, all)
	switch r.Action {
	case Merged:
		return refuse("was already merged into the working tree")
	case Discarded:
		return refuse("was already discarded")
	case Dismissed:
		return refuse("was dismissed")
	case Continued:
		c, ok := continuer(all, id)
		switch {
		case ok && s.liveLocked(c):
			return refuse("is already being continued by run %s, which is still running", c.ID)
		case ok:
			return refuse("was continued by run %s; act on that run instead", c.ID)
		}
		return refuse("is already being continued by a sub-agent that is starting")
	}
	if r.End != nil && !r.End.Status.Unfinished() {
		if r.End.Status == agent.RunStopped {
			return refuse("was stopped with nothing in its worktree: there is no work to pick up")
		}
		return refuse("finished (%s): its changes were merged and its result delivered", r.End.Status)
	}
	if s.live[id] {
		return refuse("is still running in this Klaudia")
	}
	if s.ownedElsewhere(r.Session) {
		return refuse("belongs to a session another running Klaudia has open")
	}
	for _, o := range all {
		if o.ID == id || !s.liveLocked(o) {
			continue
		}
		if o.ResumedFrom == id || (r.Worktree != "" && o.Worktree != "" && sameDir(o.Worktree, r.Worktree)) {
			return refuse("has its worktree in use by run %s, which is still running", o.ID)
		}
	}
	return *r, nil
}

// ClaimRun takes an earlier run for a continuation (agent.RunClaimer). Under
// the act lock it re-reads the run, refuses as check does, and otherwise
// records it continued at once, naming this session as the claimant — so
// neither another Klaudia nor a Merge or Discard here can take it while the
// continuation waits for a slot. If this process dies before the
// continuation starts, the claim is void (voidStaleClaimLocked).
func (s *Store) ClaimRun(id string) (agent.RunStart, error) {
	var out agent.RunStart
	err := s.act(func() error {
		r, err := s.check(id)
		if err != nil {
			return err
		}
		if r.Worktree != "" {
			if _, err := worktree.Managed(r.Dir, r.Worktree); err != nil {
				return &Refusal{Run: id, Reason: "cannot be continued: " + err.Error()}
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.append(r.Session, entry{Kind: "action", Run: id, Action: Continued, By: s.def}); err != nil {
			return err
		}
		s.claimed[id] = r.Action
		out = r.RunStart
		return nil
	})
	return out, err
}

// UnclaimRun gives back a run ClaimRun took whose continuation never started,
// restoring the action it had ("left" stays left).
func (s *Store) UnclaimRun(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.claimed[id]
	if !ok {
		return
	}
	delete(s.claimed, id)
	r, ok := s.findLocked(id)
	if !ok {
		return
	}
	if prev == "" {
		prev = Released
	}
	_ = s.append(r.Session, entry{Kind: "action", Run: id, Action: prev})
}

// nothingToKeep reports whether a run left nothing the user does not have:
// no checkout (a read-only run, or one that wrote into the shared tree), or
// a checkout with no changes and no commits beyond its baseline. Anything it
// cannot tell counts as something to keep.
func nothingToKeep(st agent.RunStart) bool {
	if st.Worktree == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The same test the spawner uses to remove the checkout
	// (worktree.Tree.Untouched), so the record and the disk agree.
	t, err := worktree.Open(ctx, st.Dir, st.Worktree, st.Baseline)
	if err != nil {
		return false
	}
	untouched, err := t.Untouched(ctx)
	return err == nil && untouched
}
