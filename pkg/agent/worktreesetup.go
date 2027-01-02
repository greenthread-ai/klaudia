package agent

import (
	"context"
	"sync"

	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// The WorktreeSetup hook: run once in the project before sub-agents fan out
// into workspaces of their own, so that what each would otherwise install or
// build for itself is there to be copied in.
//
// It is run from the lead's turn. A repository's hooks need the user's
// agreement, and only the lead's turn has the approver that can reach them: the
// spawner holds the headless one, whose "no" would stand for the session.

// workspaceCarrier is implemented by a Workspace with folders to copy in once
// it exists. The notes say what was copied and what was not, for the user.
type workspaceCarrier interface {
	Carry(ctx context.Context) (notes []string)
}

// workspaceCarried is implemented by a Workspace that knows which ignored
// folders it was given.
type workspaceCarried interface {
	Carried() []string
}

// isolateChecker is implemented by an Isolator that can say beforehand whether
// dir can be isolated at all, so setup is not run for nothing.
type isolateChecker interface {
	CanIsolate(ctx context.Context, dir string) bool
}

type setupOnce struct {
	mu   sync.Mutex
	done bool
}

type setupKey struct{}

// withSetup lets a tool running under ctx fire the hook as the turn would.
// Plan mode changes nothing in the project, so it does not.
func withSetup(ctx context.Context, opts Options, emit Emitter) context.Context {
	if opts.SubAgent || !hookEnabled(opts, HookWorktreeSetup) || permission.CurrentMode(opts.Permission) == permission.ModePlan {
		return ctx
	}
	return context.WithValue(ctx, setupKey{}, func(ctx context.Context) {
		fireHooks(ctx, opts, emit, HookInput{Event: HookWorktreeSetup})
	})
}

// PrepareWorktrees runs the WorktreeSetup hook if this is the session's first
// sub-agent that will get a workspace of its own. Calls made meanwhile wait for
// it. A hook that fails has been reported and is not tried again; one the user
// interrupted is.
func (s *Spawner) PrepareWorktrees(ctx context.Context, subagentType string, progress func(string)) {
	run, ok := ctx.Value(setupKey{}).(func(context.Context))
	if !ok || s.isolator == nil || s.types == nil {
		return
	}
	t, ok := s.types(subagentType)
	if !ok || t.Mode != "" {
		return
	}
	childTools := s.base
	if t.Tools != nil {
		childTools = t.Tools(s.base)
	}
	if !writesFiles(childTools) {
		return
	}
	s.setup.mu.Lock()
	defer s.setup.mu.Unlock()
	if s.setup.done || ctx.Err() != nil {
		return
	}
	if c, ok := s.isolator.(isolateChecker); ok && !c.CanIsolate(ctx, s.workingDir) {
		return
	}
	reportf(progress, "preparing worktrees (WorktreeSetup hook)")
	run(ctx)
	s.setup.done = ctx.Err() == nil
}
