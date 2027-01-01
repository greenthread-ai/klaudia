package agentrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

func open(t *testing.T, dir, session string) *Store {
	t.Helper()
	s, err := Open(dir, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(0) })
	return s
}

func start(id, dir string) agent.RunStart {
	return agent.RunStart{ID: id, Type: "general-purpose", Description: "fix " + id,
		Prompt: "Fix the parser.\nThen the tests.", Dir: dir, Time: time.Now()}
}

// The record holds prompts: the directory is 0700 and the files 0600, and
// Open tightens ones it finds looser.
func TestModesArePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(dir, "old.jsonl")
	if err := os.WriteFile(loose, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := open(t, dir, "sess")
	s.Started(start("run_a", "/p"))
	for path, want := range map[string]os.FileMode{
		dir: 0o700, loose: 0o600,
		filepath.Join(dir, "sess.jsonl"): 0o600,
		filepath.Join(dir, "sess.lock"):  0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", filepath.Base(path), got, want)
		}
	}
}

// Each status reads as unfinished or not as RunStatus says; a start with no
// end is a crash; a run in flight in this process is not reported.
func TestScanRules(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, "old")
	for _, st := range []agent.RunStatus{agent.RunOK, agent.RunMaxTurns, agent.RunError,
		agent.RunConflicted, agent.RunAdoptFailed, agent.RunPanicked} {
		id := "run_" + string(st)
		s.Started(start(id, "/p"))
		s.Ended(id, agent.RunEnd{Status: st, Error: "credit balance is too low", Time: time.Now()})
	}
	// Interrupted by the exit. (Stopped on purpose with nothing to keep is
	// finished: TestADeliberateStopWithNothingToKeepIsFinished.)
	s.Started(start("run_interrupted", "/p"))
	s.Started(start("run_crash", "/p"))
	s.Started(start("run_other", "/elsewhere"))
	s.Ended("run_other", agent.RunEnd{Status: agent.RunError})
	s.Closing()
	s.Ended("run_interrupted", agent.RunEnd{Status: agent.RunInterrupted, Time: time.Now()})
	s.mu.Lock()
	delete(s.live, "run_crash") // its process is gone; Close must not wait for it
	s.mu.Unlock()
	s.Close(0)

	// Crash: the entries as a killed process left them, the in-flight run
	// included — a fresh process reads it.
	s2 := open(t, dir, "new")
	s2.Started(start("run_live", "/p")) // in flight here: not reported

	got := map[string]Run{}
	for _, r := range s2.Unfinished("/p") {
		got[r.ID] = r
	}
	want := []string{"run_error", "run_interrupted", "run_conflicted", "run_adopt_failed", "run_panic", "run_crash"}
	if len(got) != len(want) {
		t.Errorf("unfinished = %v, want %v", keys(got), want)
	}
	for _, id := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("%s not reported (got %v)", id, keys(got))
		}
	}
	if h := got["run_crash"].How(); !strings.HasPrefix(h, "crashed") {
		t.Errorf("crash reads %q", h)
	}
	if h := got["run_error"].How(); h != "failed: credit balance is too low" {
		t.Errorf("error reads %q", h)
	}
	if h := got["run_conflicted"].How(); !strings.HasPrefix(h, "conflicted") {
		t.Errorf("conflict reads %q", h)
	}
}

func keys(m map[string]Run) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Every action but left resolves a run; left keeps it unfinished, marked.
func TestActionsResolveAndLeftQuietens(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, "sess")
	for _, a := range []Action{Merged, Discarded, Dismissed, Continued, Left} {
		id := "run_" + string(a)
		s.Started(start(id, "/p"))
		s.Ended(id, agent.RunEnd{Status: agent.RunError})
		r, _ := s.Find(id)
		if err := s.Record(r, a); err != nil {
			t.Fatal(err)
		}
	}
	got := s.Unfinished("/p")
	if len(got) != 1 || got[0].ID != "run_left" || !got[0].Left() {
		t.Fatalf("unfinished after actions = %+v, want only run_left, marked left", got)
	}
}

// Resuming a run settles the one it carries on.
func TestResumeSettlesThePrevious(t *testing.T) {
	s := open(t, t.TempDir(), "sess")
	s.Started(start("run_a", "/p"))
	s.Ended("run_a", agent.RunEnd{Status: agent.RunError})
	b := start("run_b", "/p")
	b.ResumedFrom = "run_a"
	s.Started(b)
	s.Ended("run_b", agent.RunEnd{Status: agent.RunOK})
	if got := s.Unfinished("/p"); len(got) != 0 {
		t.Errorf("unfinished = %+v, want none", got)
	}
	if r, ok := s.Find("run_a"); !ok || r.Prompt == "" || r.Action != Continued {
		t.Errorf("find run_a = %+v, %v", r, ok)
	}
}

// Release hands a claimed session back (an ACP thread the editor closed), so
// another Klaudia's scan sees its unfinished runs; the Store's own session is
// never released.
func TestReleaseReexposesTheSession(t *testing.T) {
	dir := t.TempDir()
	owner := open(t, dir, "own")
	if err := owner.Claim("thread"); err != nil {
		t.Fatal(err)
	}
	r := start("run_t", "/p")
	r.Session = "thread"
	owner.Started(r)
	owner.Ended("run_t", agent.RunEnd{Status: agent.RunError})

	other := open(t, dir, "other")
	if got := other.Unfinished("/p"); len(got) != 0 {
		t.Fatalf("reported %+v from a claimed session", got)
	}
	owner.Release("thread")
	if got := other.Unfinished("/p"); len(got) != 1 || got[0].ID != "run_t" {
		t.Errorf("after Release: %+v, want run_t", got)
	}
	owner.Release("own")
	if err := other.Claim("own"); err == nil {
		t.Error("Release gave up the Store's own session")
	}
}

// A run still in flight keeps its session claimed through Release until it
// records its end: a live run must never read as a crashed one elsewhere.
func TestReleaseWaitsForARunInFlight(t *testing.T) {
	dir := t.TempDir()
	owner := open(t, dir, "own")
	if err := owner.Claim("thread"); err != nil {
		t.Fatal(err)
	}
	r := start("run_live", "/p")
	r.Session = "thread"
	owner.Started(r)
	owner.Release("thread")

	other := open(t, dir, "other")
	if got := other.Unfinished("/p"); len(got) != 0 {
		t.Fatalf("a run in flight was reported elsewhere: %+v", got)
	}
	owner.Ended("run_live", agent.RunEnd{Status: agent.RunError})
	if got := other.Unfinished("/p"); len(got) != 1 || got[0].ID != "run_live" {
		t.Errorf("after its end: %+v, want run_live", got)
	}
}

// A session another live process owns is not scanned: its runs are running.
// flock locks belong to the open file, so a second Store in this process —
// its own descriptor — is refused exactly as a second process would be.
func TestLiveOwnerHidesItsSession(t *testing.T) {
	dir := t.TempDir()
	owner := open(t, dir, "busy")
	owner.Started(start("run_busy", "/p"))
	owner.Ended("run_busy", agent.RunEnd{Status: agent.RunError})

	other := open(t, dir, "mine")
	if err := other.Claim("busy"); err == nil {
		t.Error("claimed a session another owner holds")
	}
	if got := other.Unfinished("/p"); len(got) != 0 {
		t.Errorf("reported %+v from a session another Klaudia owns", got)
	}
	owner.Close(0)
	if got := other.Unfinished("/p"); len(got) != 1 {
		t.Errorf("after the owner exited: %+v, want run_busy", got)
	}
	if err := other.Claim("busy"); err != nil {
		t.Errorf("claim after the owner exited: %v", err)
	}
}

// The pid-file fallback (no flock): a live pid owns, a dead one does not.
func TestPIDFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.lock")
	saved := pidAlive
	t.Cleanup(func() { pidAlive = saved })
	if err := os.WriteFile(path, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pidAlive = func(int) bool { return true }
	if !pidHeld(path) || pidAcquire(path) == nil {
		t.Error("a live pid did not own the lock")
	}
	pidAlive = func(int) bool { return false }
	if pidHeld(path) {
		t.Error("a dead pid owns the lock")
	}
	if err := pidAcquire(path); err != nil {
		t.Fatal(err)
	}
	if pidHeld(path) {
		t.Error("our own pid reads as another owner")
	}
	pidRelease(path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("release left the pid file")
	}
	if !saved(os.Getpid()) {
		t.Error("pidAlive says this process is dead")
	}
}

// The act lock where there is no flock (Windows): a live holder is waited
// for, up to the limit; a dead one, or a file that never got its pid and is
// old, is cleared; release frees it for the next.
func TestPIDExclusiveFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "act.lock")
	saved := pidAlive
	t.Cleanup(func() { pidAlive = saved })

	unlock, err := pidExclusive(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pidExclusive(path, 50*time.Millisecond); err == nil {
		t.Error("took the act lock while it was held")
	}
	unlock()
	again, err := pidExclusive(path, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	again()

	// A holder that died: cleared at once.
	os.WriteFile(path, []byte("999999\n"), 0o600)
	pidAlive = func(int) bool { return false }
	if u, err := pidExclusive(path, 50*time.Millisecond); err != nil {
		t.Errorf("a dead holder kept the act lock: %v", err)
	} else {
		u()
	}
	// A live one is waited for, and the wait is bounded.
	os.WriteFile(path, []byte("999999\n"), 0o600)
	pidAlive = func(int) bool { return true }
	if _, err := pidExclusive(path, 50*time.Millisecond); err == nil {
		t.Error("took the act lock from a live holder")
	}
	// A file that never got its pid: held while fresh, cleared once old.
	os.WriteFile(path, nil, 0o600)
	if _, err := pidExclusive(path, 50*time.Millisecond); err == nil {
		t.Error("took a lock whose holder may still be writing its pid")
	}
	old := time.Now().Add(-time.Minute)
	os.Chtimes(path, old, old)
	if u, err := pidExclusive(path, 50*time.Millisecond); err != nil {
		t.Errorf("an old pid-less lock file was not cleared: %v", err)
	} else {
		u()
	}
}

// Close waits for runs still in flight to record their end, and marks an
// interruption that arrives meanwhile as Klaudia exiting.
func TestCloseFlushesInterruptedAtExit(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, "sess")
	s.Started(start("run_bg", "/p"))
	s.Closing()
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.Ended("run_bg", agent.RunEnd{Status: agent.RunInterrupted, Error: "context canceled"})
	}()
	s.Close(5 * time.Second)

	got := open(t, dir, "next").Unfinished("/p")
	if len(got) != 1 || got[0].How() != "interrupted (Klaudia exited)" {
		t.Fatalf("after exit: %+v", got)
	}
}

// A torn last line — a process killed mid-write — is skipped.
func TestTornLineIsSkipped(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, "sess")
	s.Started(start("run_a", "/p"))
	f, _ := os.OpenFile(filepath.Join(dir, "sess.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"kind":"end","run":"run_a","end":{"sta`)
	f.Close()
	s.Close(0)
	if got := open(t, dir, "next").Unfinished("/p"); len(got) != 1 || got[0].End != nil {
		t.Errorf("got %+v", got)
	}
}

func TestPrune(t *testing.T) {
	dir := t.TempDir()
	wt := t.TempDir()
	s := open(t, dir, "old")
	old := time.Now().Add(-10 * 24 * time.Hour)

	a := start("run_done", "/p")
	a.Time = old
	s.Started(a)
	s.Ended("run_done", agent.RunEnd{Status: agent.RunOK, Time: old})
	g := start("run_gone", "/p")
	g.Worktree = filepath.Join(wt, "missing")
	s.Started(g)
	k := start("run_kept", "/p")
	k.Worktree = wt
	s.Started(k)
	r := start("run_ro", "/p")
	r.ReadOnly, r.Time = true, time.Now().Add(-40*24*time.Hour)
	s.Started(r)
	s.Close(0)

	s2 := open(t, dir, "new")
	s2.prune(time.Now())
	var ids []string
	for _, r := range s2.Unfinished("/p") {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "run_kept" {
		t.Errorf("after prune: %v, want run_kept", ids)
	}
	if _, ok := s2.Find("run_done"); ok {
		t.Error("kept an old resolved run")
	}

	// A file left with no runs goes, lock and all.
	s3 := open(t, dir, "new2")
	rk, _ := s3.Find("run_kept")
	s3.Record(rk, Dismissed)
	s3.prune(time.Now().Add(8 * 24 * time.Hour))
	if _, err := os.Stat(filepath.Join(dir, "old.jsonl")); !os.IsNotExist(err) {
		t.Error("kept a session file with nothing left in it")
	}
}

func TestNote(t *testing.T) {
	if Note(nil, RecoverHere) != "" {
		t.Error("a note for no runs")
	}
	rw := Run{RunStart: agent.RunStart{ID: "run_aaa", Type: "general-purpose", Description: "port the parser",
		Prompt: "Port the parser to Go.\nKeep tests.", Worktree: "/wt/general-purpose-1"}}
	ro := Run{RunStart: agent.RunStart{ID: "run_bbb", Type: "Explore", Description: "find callers",
		Prompt: "Find callers", ReadOnly: true}, End: &agent.RunEnd{Status: agent.RunError, Error: "credit balance is too low"}}
	n := Note([]Run{rw, ro}, RecoverHere)
	for _, want := range []string{
		"2 sub-agents you launched earlier",
		"- run_aaa (general-purpose: port the parser) — task: Port the parser to Go.; crashed",
		"Its work so far is in /wt/general-purpose-1 (not merged into the working tree).",
		"- run_bbb (Explore: find callers) — task: Find callers; failed: credit balance is too low.",
		"It was read-only: it changed nothing, and its answer never arrived.",
		"call the Agent tool with `resume: \"<run id>\"`",
		"Do not launch the job again from scratch",
		"Do not tell the user work was not redone",
		"the user can merge or discard them with /agents recover.",
	} {
		if !strings.Contains(n, want) {
			t.Errorf("note lacks %q:\n%s", want, n)
		}
	}
	// Where /agents recover does not exist, the note sends the user to the
	// terminal UI rather than to a command they cannot type.
	elsewhere := Note([]Run{rw}, RecoverInTUI("sess-1"))
	if want := "the user can merge or discard them by resuming the session in the Klaudia terminal UI (`klaudia --resume sess-1`, then /agents recover)."; !strings.Contains(elsewhere, want) {
		t.Errorf("note lacks %q:\n%s", want, elsewhere)
	}
}

// Merge adopts the work and settles the run; discard removes the checkout.
func TestMergeAndDiscard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	t.Setenv("KLAUDIA_CONFIG_DIR", t.TempDir())
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "T"},
		{"config", "user.email", "t@e"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	s := open(t, t.TempDir(), "sess")
	var runs []Run
	for _, id := range []string{"run_m", "run_d"} {
		tr, err := worktree.New(ctx, root, "general-purpose")
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(tr.Dir, id+".txt"), []byte(id), 0o644)
		st := start(id, root)
		st.Worktree, st.Baseline = tr.Dir, tr.Baseline()
		s.Started(st)
		// Merge and discard act on runs that have ended; one still in
		// flight is refused (TestClaimRunRefusesWhatCannotBeContinued).
		s.Ended(id, agent.RunEnd{Status: agent.RunError})
		r, _ := s.Find(id)
		if got := Describe(ctx, r); len(got.Changed) != 1 || got.Summary() != "1 file changed" {
			t.Errorf("describe = %+v (%s)", got, got.Summary())
		}
		runs = append(runs, r)
	}
	rep, err := s.Merge(ctx, runs[0])
	if err != nil || len(rep.Adopted) != 1 {
		t.Fatalf("merge = %+v, %v", rep, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "run_m.txt")); string(b) != "run_m" {
		t.Error("merge did not bring the file back")
	}
	if err := s.Discard(ctx, runs[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(runs[1].Worktree); !os.IsNotExist(err) {
		t.Error("discard left the checkout")
	}
	if _, err := os.Stat(filepath.Join(root, "run_d.txt")); !os.IsNotExist(err) {
		t.Error("discard merged the file")
	}
	if got := s.Unfinished(root); len(got) != 0 {
		t.Errorf("unfinished after merge and discard: %+v", got)
	}
}
