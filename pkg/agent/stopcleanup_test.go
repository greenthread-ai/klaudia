package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/api"
	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

// stopProvider plays its turns, then stops the run the way Esc, /stopjob or
// the lead's KillShell do: by cancelling its context.
type stopProvider struct {
	turns  []anthropic.BetaMessage
	cancel context.CancelFunc
	n      int
}

func (p *stopProvider) StreamTurn(ctx context.Context, _ anthropic.BetaMessageNewParams, _ api.StreamSink) (anthropic.BetaMessage, error) {
	if p.n < len(p.turns) {
		p.n++
		return p.turns[p.n-1], nil
	}
	p.cancel()
	return anthropic.BetaMessage{}, ctx.Err()
}

// blindWorkspace cannot tell what is in it.
type blindIsolator struct{}

func (blindIsolator) Isolate(ctx context.Context, root, label string) (Workspace, error) {
	w, err := gitTestIsolator{}.Isolate(ctx, root, label)
	if err != nil || w == nil {
		return w, err
	}
	return blindWorkspace{w.(gitTestWorkspace)}, nil
}

type blindWorkspace struct{ gitTestWorkspace }

func (blindWorkspace) Untouched(context.Context) (bool, error) {
	return false, errors.New("git status failed")
}

// A sub-agent stopped on purpose that changed nothing leaves no checkout
// behind, and its report does not point at one. One with work keeps its
// checkout and says where; so does one cut off by Klaudia exiting, and one
// whose checkout cannot be looked into.
func TestAStoppedSubAgentWithNothingToKeepLeavesNoCheckout(t *testing.T) {
	for _, c := range []struct {
		name    string
		write   bool
		exiting bool
		iso     Isolator
		kept    bool
	}{
		{name: "changed nothing", kept: false},
		{name: "wrote a file", write: true, kept: true},
		{name: "cut off by the exit", exiting: true, kept: true},
		{name: "cannot be told", iso: blindIsolator{}, kept: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := gitRepo(t)
			w := &relWriteTool{rel: "made.txt", body: "work\n"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := &stopProvider{cancel: cancel}
			if c.write {
				p.turns = []anthropic.BetaMessage{toolUseTurn(t, "tu1", "Write", map[string]any{})}
			}
			runs := &memRuns{exiting: c.exiting}
			iso := c.iso
			if iso == nil {
				iso = testIsolator(true)
			}
			sp := newTestSpawner(p, tools.NewRegistry(w), "claude-opus-4-8", bypassPerm(), nil, 4).
				WithWorkingDir(root).WithIsolator(iso).WithRunRecorder(runs)
			_, err := sp.Spawn(ctx, "general-purpose", "work", nil)
			if err == nil {
				t.Fatal("a stopped run reported success")
			}
			if len(runs.starts) != 1 || runs.starts[0].Worktree == "" {
				t.Fatalf("starts = %+v", runs.starts)
			}
			wt := runs.starts[0].Worktree
			_, serr := os.Stat(wt)
			if kept := serr == nil; kept != c.kept {
				t.Errorf("checkout kept = %v, want %v", kept, c.kept)
			}
			says := strings.Contains(err.Error(), wt) || strings.Contains(err.Error(), "left in")
			if says != c.kept {
				t.Errorf("report mentions a checkout = %v, want %v: %v", says, c.kept, err)
			}
		})
	}
}
