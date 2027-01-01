package agentrun

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// gitRepo makes a repository with one commit, under a sandboxed config root
// so the checkouts cut from it land in a worktrees directory of the test's.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("KLAUDIA_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "T"},
		{"config", "user.email", "t@e"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	return root
}

// mirror is project's counterpart inside tr's checkout.
func mirror(t *testing.T, tr *worktree.Tree, project string) string {
	t.Helper()
	top, err1 := filepath.EvalSymlinks(tr.Top())
	p, err2 := filepath.EvalSymlinks(project)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	rel, err := filepath.Rel(top, p)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(tr.Dir, rel)
}

// crashedRun records, through a store that then goes away, a run with a
// checkout holding one file and no end line: what a kill -9 leaves.
func crashedRun(t *testing.T, agents, root, id string) Run {
	t.Helper()
	tr, err := worktree.New(context.Background(), root, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	// The checkout mirrors the whole working tree; the project's files are at
	// the project's place in it (not its top, when the project is a
	// subdirectory).
	if err := os.WriteFile(filepath.Join(mirror(t, tr, root), id+".txt"), []byte(id), 0o644); err != nil {
		t.Fatal(err)
	}
	old, err := Open(agents, "old-"+id)
	if err != nil {
		t.Fatal(err)
	}
	st := start(id, root)
	st.Worktree, st.Baseline = tr.Dir, tr.Baseline()
	old.Started(st)
	// Forget it was in flight, so Close does not wait for an end: the process
	// that ran it is gone.
	old.mu.Lock()
	delete(old.live, id)
	old.mu.Unlock()
	old.Close(0)
	r, ok := old.Find(id)
	if !ok {
		t.Fatal("run not recorded")
	}
	return r
}

// (1) Window B lists a crashed run; window A then continues it; B's Discard,
// acting on what it listed, must not delete the checkout under A's sub-agent.
func TestDiscardRefusesARunContinuedSinceItWasListed(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	listed := crashedRun(t, agents, root, "run_old")

	a := open(t, agents, "win-a")
	b := open(t, agents, "win-b")
	if got := b.Unfinished(root); len(got) != 1 {
		t.Fatalf("B lists %+v, want the crashed run", got)
	}
	cont := start("run_new", root)
	cont.Session, cont.ResumedFrom = "win-a", "run_old"
	cont.Worktree, cont.Baseline = listed.Worktree, listed.Baseline
	a.Started(cont)

	err := b.Discard(context.Background(), listed)
	if err == nil {
		t.Fatal("discard of a run being continued elsewhere went ahead")
	}
	if !strings.Contains(err.Error(), "run_new") {
		t.Errorf("refusal does not say who has it: %v", err)
	}
	if _, serr := os.Stat(filepath.Join(listed.Worktree, "run_old.txt")); serr != nil {
		t.Errorf("the continuing run's checkout was touched: %v", serr)
	}
	if _, err := b.Merge(context.Background(), listed); err == nil {
		t.Error("merge of a run being continued elsewhere went ahead")
	}
}

// (1) Acting on a run already resolved is refused with the reason.
func TestActingTwiceIsRefused(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	r := crashedRun(t, agents, root, "run_x")
	s := open(t, agents, "now")
	if err := s.Discard(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	err := s.Discard(context.Background(), r)
	if err == nil || !strings.Contains(err.Error(), "discarded") {
		t.Errorf("second discard: %v, want a refusal naming the discard", err)
	}
	if _, err := s.Merge(context.Background(), r); err == nil || !strings.Contains(err.Error(), "discarded") {
		t.Errorf("merge after discard: %v", err)
	}
}

// (1) Two stores acting on one run at once: exactly one goes ahead.
func TestConcurrentActsOnOneRunAreExclusive(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	r := crashedRun(t, agents, root, "run_race")
	stores := []*Store{open(t, agents, "p1"), open(t, agents, "p2"), open(t, agents, "p3")}
	var wg sync.WaitGroup
	errs := make([]error, len(stores))
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				errs[i] = s.Discard(context.Background(), r)
			} else {
				_, errs[i] = s.Merge(context.Background(), r)
			}
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Errorf("%d of %d acts went ahead (%v), want exactly one", ok, len(errs), errs)
	}
}

// (2) A record naming a folder that is not one of Klaudia's checkouts for the
// project: discard refuses and leaves it.
func TestDiscardDeletesOnlyKlaudiasOwnCheckouts(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	ctx := context.Background()

	plain := t.TempDir()
	os.WriteFile(filepath.Join(plain, "keep.txt"), []byte("mine"), 0o644)

	// A real git checkout of the project, but not under Klaudia's worktrees.
	foreign := filepath.Join(t.TempDir(), "hand-made")
	if out, err := exec.Command("git", "-C", root, "worktree", "add", "-q", "--detach", foreign).CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %s", out)
	}
	// A symlink inside the project's worktrees directory that points out of it.
	real, err := worktree.New(ctx, root, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(real.Dir), "general-purpose-link")
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
	// A checkout Klaudia cut for another project.
	other := gitRepo(t)
	otherTree, err := worktree.New(ctx, other, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}

	s := open(t, agents, "now")
	for i, dir := range []string{plain, foreign, link, otherTree.Dir} {
		st := start("run_bad"+string(rune('a'+i)), root)
		st.Worktree = dir
		s.Started(st)
		s.Ended(st.ID, agent.RunEnd{Status: agent.RunError, Error: "x"})
		r, _ := s.Find(st.ID)
		if err := s.Discard(ctx, r); err == nil {
			t.Errorf("discard of %s went ahead", dir)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s was deleted: %v", dir, err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(plain, "keep.txt")); string(b) != "mine" {
		t.Error("the plain folder's file is gone")
	}
}

// (3) An end line with no end object is skipped, not a panic at startup.
func TestEndLineWithoutItsEndIsSkipped(t *testing.T) {
	agents := t.TempDir()
	s := open(t, agents, "old")
	s.Started(start("run_torn", "/p"))
	s.mu.Lock()
	delete(s.live, "run_torn")
	s.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(agents, "old.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"kind":"end","run":"run_torn"}` + "\n")
	f.Close()
	s.Close(0)

	now := open(t, agents, "now")
	got := now.Unfinished("/p")
	if len(got) != 1 || got[0].ID != "run_torn" || got[0].End != nil {
		t.Errorf("scan = %+v, want the run read as a crash", got)
	}
}

// (5) Stopped on purpose (Esc, /stopjob, KillShell — not Klaudia exiting)
// with nothing in its checkout: finished. With work in it, or cut off by an
// exit: still offered.
func TestADeliberateStopWithNothingToKeepIsFinished(t *testing.T) {
	root := gitRepo(t)
	ctx := context.Background()
	s := open(t, t.TempDir(), "now")
	run := func(id string, write bool, readOnly bool) agent.RunStart {
		st := start(id, root)
		if readOnly {
			st.ReadOnly = true
			return st
		}
		tr, err := worktree.New(ctx, root, "general-purpose")
		if err != nil {
			t.Fatal(err)
		}
		if write {
			os.WriteFile(filepath.Join(tr.Dir, id+".txt"), []byte(id), 0o644)
		}
		st.Worktree, st.Baseline = tr.Dir, tr.Baseline()
		return st
	}
	for _, c := range []struct {
		id         string
		write, ro  bool
		unfinished bool
	}{
		{"run_clean", false, false, false},
		{"run_ro", false, true, false},
		{"run_work", true, false, true},
	} {
		st := run(c.id, c.write, c.ro)
		s.Started(st)
		s.Ended(c.id, agent.RunEnd{Status: agent.RunInterrupted, Error: "context canceled"})
		r, _ := s.Find(c.id)
		if r.Unfinished() != c.unfinished {
			t.Errorf("%s: unfinished = %v, want %v (end %+v)", c.id, r.Unfinished(), c.unfinished, r.End)
		}
	}
	if r, _ := s.Find("run_work"); !strings.Contains(r.How(), "stopped") {
		t.Errorf("a stopped run with work reads %q", r.How())
	}

	// Cut off by Klaudia exiting: offered even with nothing in it.
	st := run("run_exit", false, false)
	s.Started(st)
	s.Closing()
	s.Ended("run_exit", agent.RunEnd{Status: agent.RunInterrupted})
	if r, _ := s.Find("run_exit"); !r.Unfinished() {
		t.Errorf("a run cut off by the exit is not offered: %+v", r.End)
	}
}

// (4) The Agent tool's resume takes only a run that is still there to be
// continued, and says which it is when it is not.
func TestClaimRunRefusesWhatCannotBeContinued(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	ctx := context.Background()
	s := open(t, agents, "now")

	ended := func(id string, status agent.RunStatus) {
		s.Started(start(id, "/p"))
		s.Ended(id, agent.RunEnd{Status: status})
	}
	ended("run_ok", agent.RunOK)
	ended("run_turns", agent.RunMaxTurns)
	merged := crashedRun(t, agents, root, "run_merged")
	if _, err := s.Merge(ctx, merged); err != nil {
		t.Fatal(err)
	}
	discarded := crashedRun(t, agents, root, "run_gone")
	if err := s.Discard(ctx, discarded); err != nil {
		t.Fatal(err)
	}
	s.Started(start("run_live", "/p"))

	for id, want := range map[string]string{
		"run_ok":     "finished",
		"run_turns":  "finished",
		"run_merged": "merged",
		"run_gone":   "discarded",
		"run_live":   "still running",
		"run_nope":   "no record",
	} {
		_, err := s.ClaimRun(id)
		var ref *Refusal
		if !errors.As(err, &ref) || !strings.Contains(err.Error(), want) {
			t.Errorf("claim %s: %v, want a refusal saying %q", id, err, want)
		}
	}

	// Claimed once, continued: a second claim names the run continuing it.
	r := crashedRun(t, agents, root, "run_again")
	prev, err := s.ClaimRun("run_again")
	if err != nil || prev.Worktree != r.Worktree {
		t.Fatalf("first claim: %+v, %v", prev, err)
	}
	cont := start("run_cont", root)
	cont.ResumedFrom, cont.Worktree, cont.Baseline = "run_again", r.Worktree, r.Baseline
	s.Started(cont)
	if _, err := s.ClaimRun("run_again"); err == nil || !strings.Contains(err.Error(), "run_cont") {
		t.Errorf("second claim: %v, want it to name run_cont", err)
	}
	// The continuation holds the checkout: merge and discard are refused too.
	if err := s.Discard(ctx, r); err == nil {
		t.Error("discard under a running continuation went ahead")
	}
}

// (4) A claim given back (the continuation never started) restores the run,
// left or not; one whose claimant died is void.
func TestUnclaimAndAStaleClaim(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	r := crashedRun(t, agents, root, "run_u")
	s := open(t, agents, "now")
	if err := s.Record(r, Left); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimRun("run_u"); err != nil {
		t.Fatal(err)
	}
	if got := s.Unfinished(root); len(got) != 0 {
		t.Fatalf("a claimed run is listed: %+v", got)
	}
	s.UnclaimRun("run_u")
	if got := s.Unfinished(root); len(got) != 1 || !got[0].Left() {
		t.Fatalf("after unclaim: %+v, want it back, still left", got)
	}

	// A claimant that dies before its continuation starts: the claim is void.
	dead := open(t, agents, "dead")
	if _, err := dead.ClaimRun("run_u"); err != nil {
		t.Fatal(err)
	}
	dead.Close(0)
	if got := s.Unfinished(root); len(got) != 1 {
		t.Fatalf("a dead claimant's claim still hides the run: %+v", got)
	}
	if _, err := s.ClaimRun("run_u"); err != nil {
		t.Errorf("reclaim after the claimant died: %v", err)
	}
}

// (1)/(4) Claims from several stores at once: exactly one wins.
func TestConcurrentClaimsAreExclusive(t *testing.T) {
	root := gitRepo(t)
	agents := t.TempDir()
	crashedRun(t, agents, root, "run_c")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		s := open(t, agents, "claimant"+string(rune('a'+i)))
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = s.ClaimRun("run_c") }()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Errorf("%d claims won (%v), want exactly one", ok, errs)
	}
}

// The act lock holds across processes, not just goroutines: while this
// process holds it, a child process cannot take it.
func TestActLockExcludesAnotherProcess(t *testing.T) {
	if dir := os.Getenv("AGENTRUN_ACT_CHILD"); dir != "" {
		done := make(chan struct{})
		go func() {
			if unlock, err := exclusive(filepath.Join(dir, "act.lock")); err == nil {
				unlock()
			}
			close(done)
		}()
		select {
		case <-done:
			os.Exit(3) // took a lock the parent holds
		case <-time.After(700 * time.Millisecond):
			os.Exit(0)
		}
	}
	dir := t.TempDir()
	unlock, err := exclusive(filepath.Join(dir, "act.lock"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestActLockExcludesAnotherProcess$")
	cmd.Env = append(os.Environ(), "AGENTRUN_ACT_CHILD="+dir)
	err = cmd.Run()
	unlock()
	if err != nil {
		t.Fatalf("the child took the act lock while this process held it: %v", err)
	}
}

var _ = errors.New
