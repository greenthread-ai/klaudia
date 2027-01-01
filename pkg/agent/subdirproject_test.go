package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

// A project that is a subdirectory of its repository. A sub-agent's
// checkout mirrors the whole working tree, so it must start at the
// project's place inside it — where a relative path from the lead means the
// same file — while the whole checkout stays its workspace.

func gitDo(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// subProject is a repository whose project is its subdirectory "sub", which
// holds a tracked file.
func subProject(t *testing.T) (top, sub string) {
	t.Helper()
	top = gitRepo(t)
	sub = filepath.Join(top, "sub")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "tracked.txt"), []byte("t\n"), 0o644)
	gitDo(t, top, "add", "-A")
	gitDo(t, top, "commit", "-q", "-m", "sub")
	return top, sub
}

func real(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func spawnWrite(t *testing.T, dir, rel string, runs *memRuns) *relWriteTool {
	t.Helper()
	w := &relWriteTool{rel: rel, body: "from the child\n"}
	sp := writingSpawner(t, w, dir).WithIsolator(testIsolator(true))
	if runs != nil {
		sp = sp.WithRunRecorder(runs)
	}
	if _, err := sp.Spawn(context.Background(), "general-purpose", "write it", nil); err != nil {
		t.Fatalf("spawn: %v", err)
	}
	return w
}

// End to end through the spawner: a relative Write lands at the same place
// the lead means — in the project, not the repository's top — and the run
// record's worktree is the checkout's top, which merge and discard use.
func TestASubdirectoryProjectsSubAgentStartsAtTheProject(t *testing.T) {
	top, sub := subProject(t)
	runs := &memRuns{}
	w := spawnWrite(t, sub, "made.txt", runs)

	if b, err := os.ReadFile(filepath.Join(sub, "made.txt")); err != nil || string(b) != "from the child\n" {
		t.Errorf("a relative Write did not reach the project: %v", err)
	}
	if _, err := os.Stat(filepath.Join(top, "made.txt")); err == nil {
		t.Error("a relative Write landed at the repository's top")
	}
	if len(w.dirs) != 1 || len(runs.starts) != 1 {
		t.Fatalf("dirs %v, starts %+v", w.dirs, runs.starts)
	}
	// The record names the checkout's top (the child's directory is its
	// subdirectory): merge and discard work on the whole checkout.
	wt := runs.starts[0].Worktree
	if got, want := w.dirs[0], filepath.Join(wt, "sub"); got != want {
		t.Errorf("the child worked in %s, want %s (the project's place in its checkout)", got, want)
	}
	// Its tools get the whole checkout as their workspace, which Bash hands
	// the sandbox as a write root.
	if w.roots[0] != wt {
		t.Errorf("the child's workspace root is %q, want the whole checkout %s", w.roots[0], wt)
	}
}

// The whole checkout stays reachable: a relative path out of the
// subdirectory lands at the same place in the repository.
func TestASubdirectoryProjectsSubAgentReachesTheWholeCheckout(t *testing.T) {
	top, sub := subProject(t)
	spawnWrite(t, sub, "../beside.txt", nil)
	if _, err := os.Stat(filepath.Join(top, "beside.txt")); err != nil {
		t.Errorf("a write outside the subdirectory did not come back: %v", err)
	}
}

// A subdirectory with nothing tracked in it is not in the checkout git made;
// the child still starts there, and its work comes back.
func TestAnUntrackedSubdirectoryProject(t *testing.T) {
	top := gitRepo(t)
	sub := filepath.Join(top, "fresh")
	os.MkdirAll(sub, 0o755)
	spawnWrite(t, sub, "made.txt", nil)
	if _, err := os.Stat(filepath.Join(sub, "made.txt")); err != nil {
		t.Errorf("work from an untracked subdirectory project did not come back: %v", err)
	}
}

// A git-ignored subdirectory cannot be carried by a checkout: its changes
// would never be seen to come back. It gets no worktree, and the child works
// in the project itself, as any writer without one does.
func TestAnIgnoredSubdirectoryProjectGetsNoWorktree(t *testing.T) {
	top := gitRepo(t)
	os.WriteFile(filepath.Join(top, ".gitignore"), []byte("scratch/\n"), 0o644)
	gitDo(t, top, "add", "-A")
	gitDo(t, top, "commit", "-q", "-m", "ignore")
	sub := filepath.Join(top, "scratch")
	os.MkdirAll(sub, 0o755)
	w := spawnWrite(t, sub, "made.txt", nil)
	if _, err := os.Stat(filepath.Join(sub, "made.txt")); err != nil {
		t.Errorf("work in an ignored project was lost: %v", err)
	}
	if len(w.dirs) != 1 || real(t, w.dirs[0]) != real(t, sub) {
		t.Errorf("the child worked in %v, want the project itself", w.dirs)
	}
	if len(w.roots) == 1 && w.roots[0] != "" {
		t.Errorf("a child with no checkout has the workspace root %q", w.roots[0])
	}
}

// Relocation in a subdirectory project. An absolute path the lead gives
// into its project is sent to the same place in the child's checkout, and
// so is one outside the subdirectory. A git-ignored file, which no checkout
// holds, is still read where it is.
func TestRelocationInASubdirectoryProject(t *testing.T) {
	top, sub := subProject(t)
	os.WriteFile(filepath.Join(top, ".gitignore"), []byte("*.env\n"), 0o644)
	gitDo(t, top, "add", "-A")
	gitDo(t, top, "commit", "-q", "-m", "ignore")
	os.WriteFile(filepath.Join(sub, "secret.env"), []byte("k=v\n"), 0o644)

	ws, err := gitTestIsolator{}.Isolate(context.Background(), sub, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Remove(context.Background()) })
	r := newRelocation(ws.(workspaceOrigin).Origin(), ws.Dir())
	r.ignored = ws.(workspaceIgnores).Ignored

	for _, c := range []struct{ in, want string }{
		{filepath.Join(sub, "tracked.txt"), filepath.Join(ws.Dir(), "sub", "tracked.txt")},
		{filepath.Join(top, "README"), filepath.Join(ws.Dir(), "README")},
	} {
		if got := r.text(c.in, false); got != c.want {
			t.Errorf("relocate %s = %s, want %s", c.in, got, c.want)
		}
	}
	ignored := filepath.Join(sub, "secret.env")
	if got := r.text(ignored, true); got != ignored {
		t.Errorf("an ignored read was sent to %s, where the checkout has no copy", got)
	}
}

// A resumed sub-agent starts at the project's place in its reopened
// checkout, too.
func TestAResumedSubAgentStartsAtTheProject(t *testing.T) {
	_, sub := subProject(t)
	ws, err := gitTestIsolator{}.Isolate(context.Background(), sub, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	checkout := ws.Dir()
	runs := &memRuns{starts: []RunStart{{ID: "run_old", Type: "general-purpose", Prompt: "write it",
		Dir: sub, Worktree: checkout, Baseline: ws.(gitTestWorkspace).t.Baseline()}}}
	w := &relWriteTool{rel: "made.txt", body: "resumed\n"}
	ctx := tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{Resume: "run_old"})
	sp := newTestSpawner(&scriptedProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "tu1", "Write", map[string]any{}),
	}}, tools.NewRegistry(w), "claude-opus-4-8", bypassPerm(), nil, 2).
		WithWorkingDir(sub).WithIsolator(testIsolator(true)).WithRunRecorder(runs)
	if _, err := sp.Spawn(ctx, "general-purpose", "", nil); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if len(w.dirs) != 1 || w.dirs[0] != filepath.Join(checkout, "sub") {
		t.Errorf("the resumed child worked in %v, want %s", w.dirs, filepath.Join(checkout, "sub"))
	}
	if _, err := os.Stat(filepath.Join(sub, "made.txt")); err != nil {
		t.Errorf("the resumed child's relative Write did not reach the project: %v", err)
	}
}
