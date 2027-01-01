package e2e

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Sub-agent recovery through the real binary. The measured failure: after a
// kill -9 mid-agent, a resume told not to redo anything launched the whole
// job again, then said it had redone nothing. Now the run record
// (~/.klaudia/agents/<session>.jsonl) outlives the process, the next start
// lists what did not finish and asks what to do with each, and the model is
// told about it.

const (
	recovLead  = "launchrecov"            // the lead's prompt keyword
	recovChild = "recovchild"             // the sub-agent's prompt keyword
	recovFile  = "recovered.txt"          // what the sub-agent writes
	recovBody  = "written by the child\n" // and its contents
)

// recoveryScript answers the lead with one foreground general-purpose
// sub-agent and the sub-agent with a Write, then a reply slow enough never to
// finish before the test kills the process. Lead and child are told apart by
// their prompts; everything else falls through to defaultScript.
func recoveryScript(prompt string, step int) Reply {
	// A resumed session whose last turn was cut off sends the old prompt and
	// the new one as one user message; only the newest line is the ask.
	lines := strings.Split(strings.TrimSpace(prompt), "\n")
	prompt = lines[len(lines)-1]
	switch {
	case strings.Contains(prompt, recovChild):
		if step == 0 {
			return Reply{Calls: []ToolCall{{"Write", map[string]any{
				"file_path": recovFile, "content": recovBody}}}}
		}
		return Reply{Text: strings.Repeat("still working ", 400), ChunkDelay: 2 * time.Second}
	case strings.Contains(prompt, recovLead):
		if step == 0 {
			return Reply{Calls: []ToolCall{{"Agent", map[string]any{
				"description": "writer", "subagent_type": "general-purpose",
				"prompt": recovChild + ": write the file"}}}}
		}
		return Reply{Text: "The writer finished."}
	}
	return defaultScript(prompt, step)
}

// recovRecord is one line of the run record (internal/agentrun/store.go).
type recovRecord struct {
	Kind  string `json:"kind"`
	Run   string `json:"run"`
	Start *struct {
		ID       string `json:"id"`
		Worktree string `json:"worktree"`
	} `json:"start"`
	End *struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	} `json:"end"`
	AtExit bool `json:"at_exit"`
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.email=e@x", "-c", "user.name=e", "commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// agentsDir is where run records live.
func (e *Env) agentsDir() string { return filepath.Join(e.Config, "agents") }

// runRecords returns the one session's run-record path and its lines, or ""
// while there is none.
func (e *Env) runRecords(t *testing.T) (string, []recovRecord) {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(e.agentsDir(), "*.jsonl"))
	if len(paths) == 0 {
		return "", nil
	}
	if len(paths) > 1 {
		t.Fatalf("expected one run record, got %q", paths)
	}
	f, err := os.Open(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var recs []recovRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var r recovRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			recs = append(recs, r)
		}
	}
	return paths[0], recs
}

func kinds(recs []recovRecord, kind string) []recovRecord {
	var out []recovRecord
	for _, r := range recs {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// crashedRun is the state after the lead's sub-agent has written its file
// and is blocked mid-reply.
type crashedRun struct {
	tm       *Term
	session  string // from the run record's file name
	runID    string
	worktree string
	record   string // the run record's path
}

// startAgentAndWait starts klaudia, launches the sub-agent and waits until
// its worktree file exists and the run record has its start line.
func startAgentAndWait(t *testing.T, env *Env) crashedRun {
	t.Helper()
	env.Mock.script = recoveryScript
	gitInit(t, env.Project)
	tm := env.Start(t)
	env.Prompt(t, tm, recovLead+" please")
	deadline := time.Now().Add(30 * time.Second)
	for {
		path, recs := env.runRecords(t)
		if starts := kinds(recs, "start"); len(starts) == 1 && starts[0].Start != nil && starts[0].Start.Worktree != "" {
			wt := starts[0].Start.Worktree
			if _, err := os.Stat(filepath.Join(wt, recovFile)); err == nil {
				return crashedRun{tm: tm, session: strings.TrimSuffix(filepath.Base(path), ".jsonl"),
					runID: starts[0].Run, worktree: wt, record: path}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sub-agent never wrote %s in its worktree (records %+v)\n%s", recovFile, recs, tm.Snapshot())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// kill9 SIGKILLs the process and waits for it to go.
func kill9(t *testing.T, tm *Term) {
	t.Helper()
	if err := tm.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if ok, _ := tm.WaitExit(10 * time.Second); !ok {
		t.Fatal("klaudia did not die on SIGKILL")
	}
}

// resume starts klaudia --resume <session> and waits for it to be drawn.
func (e *Env) resume(t *testing.T, session string) *Term {
	t.Helper()
	tm := startTerm(t, klaudiaBin, e.Project, e.environ(), []string{"--resume", session}, 100, 30)
	// The recovery picker replaces the input box, so wait for either.
	tm.WaitFor(t, "the input box or the recovery picker", 20*time.Second, func(s Snapshot) bool {
		return s.InputBox() || strings.Contains(s.All(), "what now?")
	})
	return tm
}

func quit(t *testing.T, tm *Term) {
	t.Helper()
	_ = tm.cmd.Process.Signal(syscall.SIGTERM)
	tm.WaitExit(10 * time.Second)
}

func TestRecoverCrashLeaveNoteMerge(t *testing.T) {
	env := newEnv(t)
	run := startAgentAndWait(t, env)
	kill9(t, run.tm)

	// The record outlives the process: a start and no end.
	_, recs := env.runRecords(t)
	if len(kinds(recs, "start")) != 1 || len(kinds(recs, "end")) != 0 {
		t.Fatalf("want one start line and no end line after kill -9, got %+v", recs)
	}
	if fi, err := os.Stat(run.record); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("run record mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(env.agentsDir()); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("agents dir mode = %v (%v), want 0700", fi.Mode().Perm(), err)
	}
	if _, err := os.Stat(filepath.Join(run.worktree, recovFile)); err != nil {
		t.Fatalf("the worktree file went with the process: %v", err)
	}

	// Resume: the list, then the picker.
	tm := env.resume(t, run.session)
	tm.WaitText(t, "A sub-agent did not finish:", 10*time.Second)
	s := tm.WaitText(t, "what now?", 10*time.Second)
	all := s.All()
	if !strings.Contains(all, "crashed (Klaudia was killed or crashed while it ran)") {
		t.Errorf("the list does not say it crashed:\n%s", all)
	}
	if !strings.Contains(strings.ReplaceAll(all, "\n", ""), "work in") || !strings.Contains(all, filepath.Base(run.worktree)) {
		t.Errorf("the list does not name the worktree %s:\n%s", run.worktree, all)
	}
	if !strings.Contains(all, "("+run.runID+") — what now?") {
		t.Errorf("the picker is not titled for run %s:\n%s", run.runID, all)
	}

	// Leave for now, then the first turn carries the note.
	tm.Type("4")
	tm.WaitText(t, "/agents recover to see it again", 10*time.Second)
	tm.WaitFor(t, "the input box", 10*time.Second, Snapshot.InputBox)
	env.Prompt(t, tm, "hello there")
	body := env.Mock.LastRequestBody()
	if !strings.Contains(body, "system-reminder") || !strings.Contains(body, run.runID) || !strings.Contains(body, "resume") {
		t.Errorf("the first turn's request has no recovery note naming %s and resume:\n%s", run.runID, body)
	}
	tm.WaitFor(t, "the turn to end", 30*time.Second, Snapshot.InputBox)

	// /agents recover reopens it; Merge, Yes.
	tm.Type("/agents recover")
	tm.Press(keyEnter)
	tm.WaitText(t, "what now?", 10*time.Second)
	// The first picker is still in scrollback: wait for the confirm instead.
	tm.Type("2")
	tm.WaitText(t, "Yes, merge", 10*time.Second)
	tm.Type("1")
	tm.WaitText(t, "file", 10*time.Second)
	s = tm.WaitText(t, "into the working tree", 10*time.Second)
	if !strings.Contains(s.All(), "merged ") {
		t.Errorf("no merge result line:\n%s", s.All())
	}
	if b, err := os.ReadFile(filepath.Join(env.Project, recovFile)); err != nil || string(b) != recovBody {
		t.Fatalf("the merged file is not in the project: %q %v\n%s", b, err, tm.Snapshot())
	}
	quit(t, tm)

	// Once more: nothing to report.
	tm = env.resume(t, run.session)
	tm.WaitFor(t, "the input box", 10*time.Second, Snapshot.InputBox)
	time.Sleep(time.Second)
	if all := tm.Snapshot().All(); strings.Contains(all, "did not finish") || strings.Contains(all, "unfinished sub-agent") || strings.Contains(all, "what now?") {
		t.Errorf("a merged run is still reported:\n%s", all)
	}
	quit(t, tm)
}

func TestRecoverCrashDiscard(t *testing.T) {
	env := newEnv(t)
	run := startAgentAndWait(t, env)
	kill9(t, run.tm)

	tm := env.resume(t, run.session)
	tm.WaitText(t, "what now?", 10*time.Second)
	tm.Type("3")
	tm.WaitText(t, "Yes, delete it", 10*time.Second)
	tm.Type("1")
	s := tm.WaitText(t, "removed", 10*time.Second)
	if !strings.Contains(s.All(), "discarded ") {
		t.Errorf("no discard result line:\n%s", s.All())
	}
	if _, err := os.Stat(run.worktree); !os.IsNotExist(err) {
		t.Errorf("the worktree %s is still there after Discard (%v)", run.worktree, err)
	}
	if _, err := os.Stat(filepath.Join(env.Project, recovFile)); !os.IsNotExist(err) {
		t.Errorf("Discard put the file in the project (%v)", err)
	}
	quit(t, tm)
}

func TestRecoverLeaveThenRestart(t *testing.T) {
	env := newEnv(t)
	run := startAgentAndWait(t, env)
	kill9(t, run.tm)

	tm := env.resume(t, run.session)
	tm.WaitText(t, "what now?", 10*time.Second)
	tm.Type("4")
	tm.WaitText(t, "/agents recover to see it again", 10*time.Second)
	quit(t, tm)

	tm = env.resume(t, run.session)
	s := tm.WaitText(t, "1 unfinished sub-agent", 10*time.Second)
	if !strings.Contains(s.All(), "/agents recover") {
		t.Errorf("the one-liner does not point at /agents recover:\n%s", s.All())
	}
	tm.WaitFor(t, "the input box", 10*time.Second, Snapshot.InputBox)
	time.Sleep(time.Second)
	if all := tm.Snapshot().All(); strings.Contains(all, "what now?") || strings.Contains(all, "did not finish:") {
		t.Errorf("a run left for now was asked about again:\n%s", all)
	}
	quit(t, tm)
}

func TestRecoverSigtermRecordsInterrupted(t *testing.T) {
	env := newEnv(t)
	run := startAgentAndWait(t, env)
	if err := run.tm.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if ok, _ := run.tm.WaitExit(15 * time.Second); !ok {
		t.Fatalf("klaudia did not exit on SIGTERM\n%s", run.tm.Snapshot())
	}
	_, recs := env.runRecords(t)
	ends := kinds(recs, "end")
	if len(ends) != 1 || ends[0].End == nil {
		t.Fatalf("want one end line after SIGTERM, got %+v", recs)
	}
	// "interrupted (Klaudia exited)" is how the store renders status
	// interrupted with at_exit set (agentrun.Record.How); those are the fields.
	if ends[0].Run != run.runID || ends[0].End.Status != "interrupted" || !ends[0].AtExit {
		t.Errorf("end line = %+v (status %q, at_exit %v), want run %s interrupted at exit",
			ends[0], ends[0].End.Status, ends[0].AtExit, run.runID)
	}

	// And the next start says so.
	tm := env.resume(t, run.session)
	tm.WaitText(t, "interrupted (Klaudia exited)", 10*time.Second)
	quit(t, tm)
}
