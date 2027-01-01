package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// RunStatus is how a sub-agent run ended, as a RunRecorder hears it.
type RunStatus string

const (
	// RunOK: it finished and whatever it changed was merged back.
	RunOK RunStatus = "ok"
	// RunMaxTurns: it hit its turn limit. Its changes were merged and its
	// handover returned, so the user has everything it did — finished.
	RunMaxTurns RunStatus = "max_turns"
	// RunError: the loop failed (an API error such as running out of
	// credit, say). Its work, if any, stays in its worktree.
	RunError RunStatus = "error"
	// RunInterrupted: its context was cancelled (Esc, /stopjob, KillShell, a
	// shutdown) with work it had not handed over.
	RunInterrupted RunStatus = "interrupted"
	// RunStopped: it was stopped on purpose and left nothing to keep — no
	// checkout, or one with no changes and no commits. A recorder decides
	// this, since only it can look in the checkout; the spawner reports
	// RunInterrupted.
	RunStopped RunStatus = "stopped"
	// RunConflicted: it finished, but some of its changes could not be
	// applied; its versions of those files exist only in its worktree.
	RunConflicted RunStatus = "conflicted"
	// RunAdoptFailed: it finished, but merging its changes back failed.
	RunAdoptFailed RunStatus = "adopt_failed"
	// RunPanicked: the spawner panicked while running it.
	RunPanicked RunStatus = "panic"
)

// Unfinished reports whether a run that ended this way left work or an
// answer the user does not have. A run with no end record at all (the
// process died) is unfinished too; that is the recorder's to decide.
func (s RunStatus) Unfinished() bool {
	switch s {
	case RunOK, RunMaxTurns, RunStopped:
		return false
	}
	return true
}

// RunStart describes a sub-agent run as it begins. The recorder adds what
// the spawner does not know (the session and the process).
type RunStart struct {
	ID string `json:"id"`
	// Session is the launching conversation's session id
	// (tools.SpawnRequest.Session); "" leaves it to the recorder.
	Session     string `json:"session,omitempty"`
	ToolUseID   string `json:"tool_use_id,omitempty"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	// Prompt is the task as the model wrote it, before any framing the
	// spawner adds — what a resumed run is given again.
	Prompt string `json:"prompt"`
	// Dir is the working directory the run was started from (the user's).
	Dir string `json:"dir"`
	// Worktree is the run's own checkout, "" when it had none (a read-only
	// type, or one that shared the user's tree).
	Worktree string `json:"worktree,omitempty"`
	// Baseline is the commit the worktree was seeded at; its changes are
	// what lies beyond it.
	Baseline string `json:"baseline,omitempty"`
	// ReadOnly: a type that cannot change files. It has nothing to merge or
	// discard; all it owed was an answer.
	ReadOnly bool `json:"read_only,omitempty"`
	// ResumedFrom names the earlier run this one continues.
	ResumedFrom string    `json:"resumed_from,omitempty"`
	Time        time.Time `json:"time"`
}

// RunEnd is how a run ended.
type RunEnd struct {
	Status RunStatus `json:"status"`
	// Error is the failure's text, for RunError, RunAdoptFailed and
	// RunPanicked.
	Error string    `json:"error,omitempty"`
	Time  time.Time `json:"time"`
}

// RunRecorder is told about each sub-agent run as it starts and as it ends,
// so a run the process never saw finish can be found afterwards. Without
// one, the only trace of a run was the assistant message that launched it —
// and that is recorded once its tools return, which a killed process never
// reaches.
//
// Started is called before the child's first turn, Ended exactly once after
// it (also when the spawner panics, before the panic continues). Both are
// called synchronously: a recorder that writes to disk has the record there
// before the child does any work.
type RunRecorder interface {
	Started(RunStart)
	Ended(id string, end RunEnd)
}

// RunClaimer is the optional half of a RunRecorder that lets the model
// continue a run (the Agent tool's resume).
//
// ClaimRun takes an earlier run by id for a continuation, or says why it
// cannot: it finished, was merged, discarded or dismissed, is being
// continued already, or its checkout is in use by a live run — in this
// process or another. The check and the claim are one exclusive step across
// processes, so two continuations (or a continuation and a discard) cannot
// both pass it. UnclaimRun gives a claim back when the continuation never
// started; once Started has recorded the new run, the claim is its.
type RunClaimer interface {
	ClaimRun(id string) (RunStart, error)
	UnclaimRun(id string)
}

// Reopener is the optional half of an Isolator that hands back an existing
// workspace — an earlier run's checkout — instead of making a new one.
// project is the directory that run was started from; an implementation
// refuses a checkout that was not made for it.
type Reopener interface {
	Reopen(ctx context.Context, project, worktree, baseline string) (Workspace, error)
}

// workspaceBaseline is what a Workspace implements to report the commit it
// was seeded at, for the run record.
type workspaceBaseline interface {
	Baseline() string
}

// WithRunRecorder records each sub-agent run as it starts and ends
// (RunRecorder). nil — the default — records nothing, and resume is
// unavailable.
func (s *Spawner) WithRunRecorder(r RunRecorder) *Spawner {
	s.runs = r
	return s
}

func newRunID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "run_" + hex.EncodeToString(b[:])
}

// resumeTask is the task given to a run that continues an earlier one.
func resumeTask(prev RunStart, extra string) string {
	var b strings.Builder
	b.WriteString("[You are continuing an earlier sub-agent run (" + prev.ID + ") that did not finish: " +
		"the process running it stopped before it could report. ")
	if prev.Worktree != "" {
		fmt.Fprintf(&b, "Your working directory is the checkout it was working in, and it already holds "+
			"its earlier work: see `git diff %s` and `git log --oneline %s..HEAD` there for what it changed "+
			"and committed. Continue from that work; do not start over or redo what is already done. ",
			prev.Baseline, prev.Baseline)
	} else {
		b.WriteString("Its answer never arrived, so do the task below. ")
	}
	b.WriteString("The original task follows.]\n\n")
	b.WriteString(prev.Prompt)
	if extra = strings.TrimSpace(extra); extra != "" && extra != strings.TrimSpace(prev.Prompt) {
		b.WriteString("\n\n[Further instructions from the main agent:]\n\n" + extra)
	}
	return b.String()
}
