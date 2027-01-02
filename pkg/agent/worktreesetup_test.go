package agent

import (
	"context"
	"testing"

	"github.com/greenthread-ai/klaudia/pkg/permission"
)

type setupHooks struct {
	ran       int
	approvers []Approver
	during    func()
}

func (h *setupHooks) Has(ev HookEvent) bool   { return ev == HookWorktreeSetup }
func (h *setupHooks) ClaimSessionStart() bool { return false }
func (h *setupHooks) Run(_ context.Context, in HookInput, a Approver) HookResult {
	if in.Event == HookWorktreeSetup {
		h.ran++
		h.approvers = append(h.approvers, a)
		if h.during != nil {
			h.during()
		}
	}
	return HookResult{}
}

type cannotIsolate struct{ gitTestIsolator }

func (cannotIsolate) CanIsolate(context.Context, string) bool { return false }

type namedApprover struct{ Approver }

// Once, for the first sub-agent that will get a worktree, and through the
// lead's approver: the spawner's own can only say no.
func TestWorktreeSetupRunsOnceFromTheLead(t *testing.T) {
	root := gitRepo(t)
	lead := &namedApprover{DenyAll}
	spawner := func(iso Isolator) *Spawner {
		return writingSpawner(t, &relWriteTool{rel: "x"}, root).WithIsolator(iso)
	}
	opts := func(h Hooks, m permission.Mode) Options {
		return Options{Hooks: h, Approver: lead, Permission: permission.Context{Mode: permission.StaticMode(m)}}
	}
	bg := context.Background()

	h := &setupHooks{}
	s := spawner(testIsolator(true))
	ctx := withSetup(bg, opts(h, permission.ModeAutonomous), nil)
	s.PrepareWorktrees(ctx, "no-such-type", nil)
	if h.ran != 0 {
		t.Error("ran for an unknown type")
	}
	for range 3 {
		s.PrepareWorktrees(ctx, "general-purpose", nil)
	}
	if h.ran != 1 || h.approvers[0] != Approver(lead) {
		t.Errorf("ran %d times, approvers %v; want once, through the lead's", h.ran, h.approvers)
	}

	for name, c := range map[string]struct {
		iso  Isolator
		mode permission.Mode
	}{
		"plan mode":          {testIsolator(true), permission.ModePlan},
		"no worktrees here":  {cannotIsolate{}, permission.ModeAutonomous},
		"worktrees switched": {nil, permission.ModeAutonomous},
	} {
		h := &setupHooks{}
		spawner(c.iso).PrepareWorktrees(withSetup(bg, opts(h, c.mode), nil), "general-purpose", nil)
		if h.ran != 0 {
			t.Errorf("%s: the hook ran", name)
		}
	}

	// Interrupted, it is run again next time.
	cctx, cancel := context.WithCancel(bg)
	h = &setupHooks{during: cancel}
	s = spawner(testIsolator(true))
	s.PrepareWorktrees(withSetup(cctx, opts(h, permission.ModeAutonomous), nil), "general-purpose", nil)
	s.PrepareWorktrees(withSetup(bg, opts(h, permission.ModeAutonomous), nil), "general-purpose", nil)
	if h.ran != 2 {
		t.Errorf("ran %d times around an interrupt, want 2", h.ran)
	}
}
