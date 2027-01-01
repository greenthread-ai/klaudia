package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/agentrun"
	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

type fakeRuns struct {
	runs     []agentrun.Run
	recorded []agentrun.Action
	merged   int
	discard  int
}

func (f *fakeRuns) Unfinished(string) []agentrun.Run {
	var out []agentrun.Run
	for _, r := range f.runs {
		if r.Action == "" || r.Action == agentrun.Left {
			out = append(out, r)
		}
	}
	return out
}
func (f *fakeRuns) Session(string) []agentrun.Run { return f.Unfinished("") }
func (f *fakeRuns) Record(r agentrun.Run, a agentrun.Action) error {
	f.recorded = append(f.recorded, a)
	for i := range f.runs {
		if f.runs[i].ID == r.ID {
			f.runs[i].Action = a
		}
	}
	return nil
}
func (f *fakeRuns) Merge(context.Context, agentrun.Run) (worktree.Report, error) {
	f.merged++
	return worktree.Report{Adopted: []string{"a.go"}}, nil
}
func (f *fakeRuns) Discard(context.Context, agentrun.Run) error { f.discard++; return nil }
func (f *fakeRuns) Closing()                                    {}

func labels(m *Model) []string {
	var out []string
	for _, c := range m.choiceItems {
		out = append(out, c.label)
	}
	return out
}

func pick(t *testing.T, m *Model, label string) string {
	t.Helper()
	for i, c := range m.choiceItems {
		if c.label == label {
			m.closeChoice()
			_ = i
			return c.apply()
		}
	}
	t.Fatalf("no %q in %v", label, labels(m))
	return ""
}

func recoverModel(runs ...agentrun.Run) (*Model, *fakeRuns) {
	m := newTestModel()
	f := &fakeRuns{runs: runs}
	if m.ctx == nil {
		m.ctx = context.Background()
	}
	m.sess = &Session{Runs: f, CWD: "/p", SessionID: "s1"}
	return m, f
}

func TestRecoveryPickersAndLeave(t *testing.T) {
	wt := agentrun.Run{RunStart: agent.RunStart{ID: "r1", Worktree: "/nowhere/wt", Description: "fix parser"}}
	ro := agentrun.Run{RunStart: agent.RunStart{ID: "r2", ReadOnly: true, Description: "look around"}}
	m, f := recoverModel(wt, ro)
	m.offerRecovery(false)
	if got := strings.Join(labels(m), "|"); got != "Continue|Merge into working tree|Discard|Leave for now" {
		t.Fatalf("worktree run picker = %s", got)
	}
	pick(t, m, "Discard")
	if got := strings.Join(labels(m), "|"); got != "Yes, delete it|No, go back" {
		t.Fatalf("confirm = %s", got)
	}
	pick(t, m, "No, go back")
	if f.discard != 0 || labels(m)[0] != "Continue" {
		t.Fatalf("going back discarded or lost the picker: %d %v", f.discard, labels(m))
	}
	pick(t, m, "Merge into working tree")
	// The merge runs as a command, not in the key handler: nothing has
	// happened until it runs, and the next picker waits for its outcome.
	if msg := pick(t, m, "Yes, merge"); f.merged != 0 || !strings.Contains(msg, "merging") {
		t.Fatalf("merge ran in the key handler: %d %q", f.merged, msg)
	}
	cmd := m.takeChoiceCmd()
	if cmd == nil || m.choiceItems != nil {
		t.Fatalf("no merge command, or the next picker opened early: %v", labels(m))
	}
	done, ok := cmd().(recoveryDoneMsg)
	if !ok || f.merged != 1 || !strings.Contains(done.line, "1 file") {
		t.Fatalf("merge: %d %q", f.merged, done.line)
	}
	m.onRecoveryDone(done)
	if got := strings.Join(labels(m), "|"); got != "Continue|Dismiss|Leave for now" {
		t.Fatalf("read-only picker = %s", got)
	}
	pick(t, m, "Leave for now")
	if m.recover != nil || len(f.recorded) != 1 || f.recorded[0] != agentrun.Left {
		t.Fatalf("leave: %v %v", m.recover, f.recorded)
	}
	// Next start: only the left one remains, so no picker, one line.
	f.runs = []agentrun.Run{f.runs[1]}
	m2, _ := recoverModel(f.runs...)
	m2.offerRecovery(false)
	if m2.choiceItems != nil {
		t.Fatalf("left run opened a picker")
	}
	if got := leftLine(1); got != "1 unfinished sub-agent — /agents recover" {
		t.Fatalf("one-liner = %q", got)
	}
	// /agents recover shows it again.
	m2.offerRecovery(true)
	if got := strings.Join(labels(m2), "|"); got != "Continue|Dismiss|Leave for now" {
		t.Fatalf("/agents recover picker = %s", got)
	}
}

func TestRecoveryContinuePromptAndNoticeOnce(t *testing.T) {
	r := agentrun.Run{RunStart: agent.RunStart{ID: "r9", Worktree: "/nowhere/wt"}}
	m, _ := recoverModel(r)
	m.offerRecovery(false)
	m.recover.continues = append(m.recover.continues, r)
	if p := continuePrompt(m.recover.continues); !strings.Contains(p, "r9") || !strings.Contains(p, "`resume`") {
		t.Fatalf("continue prompt = %q", p)
	}
	if m.recoveryNotice() != nil {
		t.Fatal("notice on a fresh start")
	}
	m.resumed = true
	n := m.recoveryNotice()
	if n == nil || !strings.Contains(n(), "r9") {
		t.Fatal("no note on resume")
	}
	if n() != "" || m.recoveryNotice() != nil {
		t.Fatal("note given twice")
	}
}

// A merge or discard the store refuses — the run was continued, merged or
// discarded since it was listed — says so and why, not that it failed.
func TestRecoveryRefusalSaysWhy(t *testing.T) {
	ref := &agentrun.Refusal{Run: "run_x", Reason: "is already being continued by run run_y, which is still running"}
	s := &refusingRuns{err: ref}
	if got := mergeOutcome(s, context.Background(), agentrun.Run{}, "general-purpose: x"); got !=
		"left general-purpose: x alone: it is already being continued by run run_y, which is still running" {
		t.Errorf("merge refusal reads %q", got)
	}
	if got := discardOutcome(s, context.Background(), agentrun.Run{}, "l"); !strings.HasPrefix(got, "left l alone: it is already") {
		t.Errorf("discard refusal reads %q", got)
	}
	s.err = errors.New("disk full")
	if got := discardOutcome(s, context.Background(), agentrun.Run{}, "l"); got != "discard failed: disk full" {
		t.Errorf("a plain failure reads %q", got)
	}
}

type refusingRuns struct {
	fakeRuns
	err error
}

func (r *refusingRuns) Merge(context.Context, agentrun.Run) (worktree.Report, error) {
	return worktree.Report{}, r.err
}
func (r *refusingRuns) Discard(context.Context, agentrun.Run) error { return r.err }
