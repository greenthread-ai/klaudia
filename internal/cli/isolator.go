package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/greenthread-ai/klaudia/internal/trust"
	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// gitIsolator gives the spawner's writing sub-agents a git worktree each
// (agent.Isolator): the spawner decides when a child needs one, the worktree
// package knows how to make, land and remove it, and this is the seam between
// them — here, in the wiring, so neither package imports the other.
type gitIsolator struct {
	// carry is [subagents] copy: the ignored folders each worktree gets.
	carry []string
}

// isolator is the configured choice: a worktree each, or nothing when
// [subagents] worktree = false.
func isolator(on bool, carry []string) agent.Isolator {
	if !on {
		return nil
	}
	return gitIsolator{carry: carry}
}

// CanIsolate is asked before the WorktreeSetup hook runs (agent.worktreesetup).
func (gitIsolator) CanIsolate(ctx context.Context, root string) bool {
	return worktree.Supported(ctx, root)
}

func (g gitIsolator) Isolate(ctx context.Context, root, label string) (agent.Workspace, error) {
	if !worktree.Supported(ctx, root) {
		return nil, nil
	}
	t, err := worktree.New(ctx, root, label)
	if err != nil {
		return nil, err
	}
	return gitWorkspace{t, g.carry}, nil
}

// Reopen hands back an earlier run's checkout (agent.Reopener), so a resumed
// sub-agent continues the work it holds instead of starting in a fresh one.
// project is the directory the run was started from: worktree.Open refuses a
// checkout Klaudia did not cut for it.
func (g gitIsolator) Reopen(ctx context.Context, project, dir, baseline string) (agent.Workspace, error) {
	t, err := worktree.Open(ctx, project, dir, baseline)
	if err != nil {
		return nil, err
	}
	t.Recarried(g.carry)
	return gitWorkspace{t, g.carry}, nil
}

type gitWorkspace struct {
	t     *worktree.Tree
	carry []string
}

// Carry copies the configured folders in, and says what it did.
func (w gitWorkspace) Carry(ctx context.Context) []string {
	if len(w.carry) == 0 {
		return nil
	}
	start := time.Now()
	done, problems := w.t.Carry(ctx, w.carry)
	var notes []string
	if len(done) > 0 {
		notes = append(notes, fmt.Sprintf("copied %s in %s", strings.Join(done, ", "), time.Since(start).Round(100*time.Millisecond)))
	}
	for _, p := range problems {
		notes = append(notes, fmt.Sprintf("(not copied: %v)", p))
	}
	return notes
}

// Carried is what the worktree was given, for the sub-agent's prompt.
func (w gitWorkspace) Carried() []string { return w.t.Carried() }

// Baseline is the commit the checkout was seeded at, for the run record.
func (w gitWorkspace) Baseline() string { return w.t.Baseline() }

func (w gitWorkspace) Dir() string    { return w.t.Dir }
func (w gitWorkspace) Origin() string { return w.t.Top() }

// Project is the project as the lead spells it, when that is not under
// Origin (agent's workspaceProject): opened through an outside link.
func (w gitWorkspace) Project() (string, string, bool) { return w.t.Project() }

// Ignored says whether a path in the checkout the worktree was cut from is
// git-ignored there, so a sub-agent can read it at its original path.
func (w gitWorkspace) Ignored(path string) bool { return w.t.Ignored(context.Background(), path) }

// commandOnlyReads is the spawner's test for a shell command that cannot
// change anything: plan mode's classifier, whose "unclear" counts as a write.
func commandOnlyReads(cmd string) bool {
	m, _ := trust.InspectCommand(cmd)
	return m == trust.MutationNone
}
func (w gitWorkspace) Rewrite(s string) string          { return w.t.Rewrite(s) }
func (w gitWorkspace) Remove(ctx context.Context) error { return w.t.Remove(ctx) }

// Untouched reports whether the child left nothing in the checkout
// (agent.Inspector).
func (w gitWorkspace) Untouched(ctx context.Context) (bool, error) { return w.t.Untouched(ctx) }

// WorkDir is the project's place in the checkout, where the child starts.
func (w gitWorkspace) WorkDir() string { return w.t.WorkDir() }

func (w gitWorkspace) Adopt(ctx context.Context) (agent.AdoptResult, error) {
	rep, err := w.t.Adopt(ctx)
	return agent.AdoptResult{Summary: rep.Summary(), Conflicted: len(rep.Conflicted) > 0, Empty: rep.Empty(),
		Applied: rep.AdoptedIn(w.t.Top()), Commits: rep.Commits}, err
}
