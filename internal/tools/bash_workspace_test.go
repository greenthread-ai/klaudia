package tools

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/sandbox"
)

// recordingExecutor runs every command locally and keeps the requests.
type recordingExecutor struct {
	mu   sync.Mutex
	reqs []sandbox.Request
}

func (e *recordingExecutor) Name() string { return "recording" }
func (e *recordingExecutor) Run(ctx context.Context, req sandbox.Request) (sandbox.Response, error) {
	e.mu.Lock()
	e.reqs = append(e.reqs, req)
	e.mu.Unlock()
	return (&sandbox.Local{}).Run(ctx, req)
}
func (e *recordingExecutor) Argv(req sandbox.Request) (string, []string) {
	e.mu.Lock()
	e.reqs = append(e.reqs, req)
	e.mu.Unlock()
	return (&sandbox.Local{}).Argv(req)
}

func (e *recordingExecutor) last(t *testing.T) sandbox.Request {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.reqs) == 0 {
		t.Fatal("no command ran")
	}
	return e.reqs[len(e.reqs)-1]
}

// A sub-agent started at its project's place inside its checkout carries the
// whole checkout as its workspace: Bash hands it to the executor as a write
// root, in the foreground, in the background, and when the job is restarted.
func TestBashGivesTheSandboxTheWholeWorkspace(t *testing.T) {
	co := t.TempDir()
	tctx := Context{WorkingDir: co, WorkspaceRoot: co + "/.."}
	ex := &recordingExecutor{}
	jobs := NewJobStore(context.Background(), t.TempDir(), "s")
	t.Cleanup(jobs.KillAll)
	b, err := NewBash(ex, jobs)
	if err != nil {
		t.Fatal(err)
	}
	run := func(in map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(in)
		if _, err := b.Execute(context.Background(), tctx, raw); err != nil {
			t.Fatal(err)
		}
	}
	run(map[string]any{"command": "true"})
	if got := ex.last(t).WriteRoots; !slices.Contains(got, tctx.WorkspaceRoot) {
		t.Errorf("foreground write roots %v, want the workspace %s", got, tctx.WorkspaceRoot)
	}
	run(map[string]any{"command": "sleep 30", "run_in_background": true})
	if got := ex.last(t).WriteRoots; !slices.Contains(got, tctx.WorkspaceRoot) {
		t.Errorf("background write roots %v, want the workspace", got)
	}
	if _, ok := jobs.Restart("bash_1"); !ok {
		t.Fatal("restart failed")
	}
	if got := ex.last(t).WriteRoots; !slices.Contains(got, tctx.WorkspaceRoot) {
		t.Errorf("a restarted job lost its write roots: %v", got)
	}

	// Without a wider workspace, nothing is added.
	tctx.WorkspaceRoot = ""
	run(map[string]any{"command": "true"})
	if got := ex.last(t).WriteRoots; len(got) != 0 {
		t.Errorf("write roots %v with no workspace", got)
	}
}
