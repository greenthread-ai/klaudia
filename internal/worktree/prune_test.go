package worktree

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// deadPID is the pid of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skip("no `true` to run:", err)
	}
	return cmd.Process.Pid
}

// abandoned is a checkout as a crashed or finished run leaves it: made, then
// let go, with its owner recorded as pid, or no owner record when pid is 0.
func abandoned(t *testing.T, root string, pid int) *Tree {
	t.Helper()
	tr, err := New(context.Background(), root, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	lease := tr.Dir + ".owner"
	if pid == 0 {
		_ = os.Remove(lease)
	} else if err := os.WriteFile(lease, []byte(fmt.Sprintf("%d\n%s\n", pid, tr.base)), 0o644); err != nil {
		t.Fatal(err)
	}
	return tr
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// prune is pruneStale with everything old enough.
func prune(t *testing.T, tr *Tree) {
	t.Helper()
	pruneStale(context.Background(), tr.Root, filepath.Dir(tr.Dir), -time.Hour)
}

// pruneStale deleted any checkout a week old, including one holding work that
// never reached the user's tree: a sub-agent that failed, was interrupted, or
// conflicted keeps its checkout so that work can be found. Only a checkout
// with nothing to lose may go.
func TestPruneKeepsACheckoutWithUncommittedWork(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), deadPID(t))
	write(t, tr.Dir, "half-done.go", "package main\n")
	prune(t, tr)
	if !exists(filepath.Join(tr.Dir, "half-done.go")) {
		t.Fatal("pruned a checkout holding a change nobody had adopted")
	}
}

func TestPruneKeepsACheckoutWithAnEditToATrackedFile(t *testing.T) {
	gitAvailable(t)
	root := repo(t)
	tr := abandoned(t, root, deadPID(t))
	write(t, tr.Dir, "a.txt", "changed by the child\n")
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout with an edit in it")
	}
}

func TestPruneKeepsACheckoutWithCommitsBeyondItsBaseline(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), deadPID(t))
	write(t, tr.Dir, "done.go", "package main\n")
	git(t, tr.Dir, "add", "-A")
	git(t, tr.Dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "the child's work")
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout with a commit the user never saw")
	}
}

// A checkout another running process owns is in use, however old.
func TestPruneKeepsACheckoutALiveProcessOwns(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), os.Getpid())
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout its owner is still running in")
	}
}

// Whoever owns it unknown — made before owners were recorded — it is kept.
func TestPruneKeepsACheckoutWithNoOwnerRecord(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), 0)
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout nobody could say was unused")
	}
}

// If git cannot say what is in it, it is kept.
func TestPruneKeepsACheckoutItCannotRead(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), deadPID(t))
	if err := os.WriteFile(filepath.Join(tr.Dir, ".git"), []byte("gitdir: /nowhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout whose state could not be read")
	}
}

// What it is for still works: a clean checkout at its baseline, whose owner
// has gone, is cleared, with its owner record and git's entry for it.
func TestPruneClearsACheckoutWithNothingToLose(t *testing.T) {
	gitAvailable(t)
	root := repo(t)
	tr := abandoned(t, root, deadPID(t))
	prune(t, tr)
	if exists(tr.Dir) {
		t.Fatal("kept a clean, unowned checkout at its baseline")
	}
	if exists(tr.Dir + ".owner") {
		t.Error("left its owner record behind")
	}
	if list := git(t, root, "worktree", "list", "--porcelain"); strings.Contains(list, filepath.Base(tr.Dir)) {
		t.Errorf("git still lists it:\n%s", list)
	}
}

// A record without a baseline (the run died while seeding) cannot say what
// "nothing beyond the baseline" means: kept.
func TestPruneKeepsACheckoutWithNoBaselineRecorded(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), deadPID(t))
	if err := os.WriteFile(tr.Dir+".owner", []byte(fmt.Sprintf("%d\n\n", deadPID(t))), 0o644); err != nil {
		t.Fatal(err)
	}
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout with no baseline to compare against")
	}
}

// Where it cannot tell whether the owner runs (Windows has no signal 0), it
// keeps the checkout.
func TestPruneKeepsACheckoutWhenTheOwnerCannotBeChecked(t *testing.T) {
	gitAvailable(t)
	tr := abandoned(t, repo(t), deadPID(t))
	saved := processAlive
	processAlive = func(int) (bool, bool) { return false, false }
	defer func() { processAlive = saved }()
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout whose owner could not be checked")
	}
}

// An empty reservation git never filled holds nothing, and goes.
func TestPruneClearsAnEmptyReservation(t *testing.T) {
	gitAvailable(t)
	root := repo(t)
	tr := abandoned(t, root, deadPID(t))
	empty := filepath.Join(filepath.Dir(tr.Dir), "general-purpose-20200101-000000")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	prune(t, tr)
	if exists(empty) {
		t.Error("kept an empty reservation")
	}
}

// Adopt lists the commits the child made: their changes come back, the
// commits do not, and the lead must be told which they were.
func TestAdoptListsTheChildsCommits(t *testing.T) {
	gitAvailable(t)
	root := repo(t)
	tr, err := New(context.Background(), root, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Remove(context.Background()) //nolint:errcheck
	write(t, tr.Dir, "feature.go", "package x\n")
	git(t, tr.Dir, "add", "-A")
	git(t, tr.Dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "add the feature")
	rep, err := tr.Adopt(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Commits) != 1 || !strings.HasSuffix(rep.Commits[0], " add the feature") {
		t.Errorf("commits = %q", rep.Commits)
	}
	if len(rep.Adopted) != 1 || rep.Adopted[0] != "feature.go" {
		t.Errorf("adopted = %q: the committed change did not come back", rep.Adopted)
	}
	if !exists(filepath.Join(root, "feature.go")) {
		t.Error("feature.go is not in the parent's tree")
	}
}

// A new checkout records its owner and baseline, and Remove clears the record.
func TestCheckoutRecordsItsOwner(t *testing.T) {
	gitAvailable(t)
	tr, err := New(context.Background(), repo(t), "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	pid, baseline, ok := readOwner(tr.Dir)
	if !ok || pid != os.Getpid() || baseline == "" || baseline != tr.base {
		t.Fatalf("owner record = pid %d, baseline %q, ok %v; want %d, %q", pid, baseline, ok, os.Getpid(), tr.base)
	}
	if err := tr.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exists(tr.Dir + ".owner") {
		t.Error("Remove left the owner record")
	}
}
