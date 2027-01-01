package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"

	"github.com/greenthread-ai/klaudia/internal/agentrun"
	"github.com/greenthread-ai/klaudia/internal/worktree"
)

// Sub-agent recovery: a killed Klaudia leaves a sub-agent's worktree holding
// its work with nothing to say so. On start (fresh or resumed) the runs that
// did not finish are listed with where their work is, and each gets a picker:
// continue, merge, discard or leave (a read-only run: continue, dismiss or
// leave). Nothing is merged or deleted unless the user picks it, and merge and
// discard are confirmed first. "Leave" quietens a run: later starts show a
// one-line count pointing at /agents recover instead of the list.

// RunStore is the record of sub-agent runs the TUI recovers from; the
// product's is *agentrun.Store.
type RunStore interface {
	Unfinished(projectRoot string) []agentrun.Run
	Session(session string) []agentrun.Run
	Record(r agentrun.Run, a agentrun.Action) error
	Merge(ctx context.Context, r agentrun.Run) (worktree.Report, error)
	Discard(ctx context.Context, r agentrun.Run) error
	Closing()
}

// recovery is the state of one pass over unfinished runs.
type recovery struct {
	queue     []agentrun.Run // runs still to ask about
	continues []agentrun.Run // runs the user asked to continue
}

// offerRecovery lists unfinished runs and opens the first picker. all is
// /agents recover: left runs too, and a report when there are none.
func (m *Model) offerRecovery(all bool) {
	if m.recoveryBusy {
		m.appendLine(hintStyle.Render("A recovery merge or discard is still running — try again when it reports."))
		return
	}
	if m.sess == nil || m.sess.Runs == nil {
		if all {
			m.appendLine(bannerStyle.Render("No record of sub-agent runs in this session."))
		}
		return
	}
	var shown []agentrun.Run
	left := 0
	for _, r := range m.sess.Runs.Unfinished(m.sess.CWD) {
		if r.Left() && !all {
			left++
			continue
		}
		shown = append(shown, r)
	}
	if len(shown) == 0 {
		switch {
		case all:
			m.appendLine(bannerStyle.Render("No unfinished sub-agents here."))
		case left > 0:
			m.appendLine(hintStyle.Render(leftLine(left)))
		}
		return
	}
	m.appendLine(noticeStyle.Render(renderUnfinished(m.ctx, shown, left)))
	m.recover = &recovery{queue: shown}
	m.nextRecovery()
}

// leftLine is the whole startup report when every unfinished run was left.
func leftLine(n int) string {
	return countOf(n, "unfinished sub-agent") + " — /agents recover"
}

// renderUnfinished is the list: label, how it ended, where its work is.
func renderUnfinished(ctx context.Context, runs []agentrun.Run, left int) string {
	var b strings.Builder
	if len(runs) == 1 {
		b.WriteString("⚠ A sub-agent did not finish:")
	} else {
		fmt.Fprintf(&b, "⚠ %d sub-agents did not finish:", len(runs))
	}
	for _, r := range runs {
		fmt.Fprintf(&b, "\n  • %s (%s)\n    %s", oneline(r.Label(), 80), r.ID, r.How())
		if r.HasWorktree() {
			fmt.Fprintf(&b, "\n    work in %s — %s", r.Worktree, agentrun.Describe(ctx, r).Summary())
		} else {
			b.WriteString("\n    read-only — nothing to merge")
		}
	}
	if left > 0 {
		fmt.Fprintf(&b, "\n  (and %s left earlier — /agents recover)", countOf(left, "more"))
	}
	return b.String()
}

// nextRecovery opens the picker for the next queued run, or ends the pass.
func (m *Model) nextRecovery() {
	rc := m.recover
	if rc == nil {
		return
	}
	if len(rc.queue) == 0 {
		m.recover = nil
		m.finishRecovery(rc.continues)
		return
	}
	r := rc.queue[0]
	rc.queue = rc.queue[1:]
	m.startChoice(runTitle(r), m.runChoices(r))
}

func runTitle(r agentrun.Run) string {
	return oneline(r.Label(), 60) + " (" + r.ID + ") — what now?"
}

// runChoices is one run's picker.
func (m *Model) runChoices(r agentrun.Run) []choiceItem {
	label := oneline(r.Label(), 60)
	cont := choiceItem{label: "Continue", apply: func() string {
		m.recover.continues = append(m.recover.continues, r)
		m.nextRecovery()
		return "continuing " + label
	}}
	leave := choiceItem{label: "Leave for now", apply: func() string {
		msg := "left " + label + " — /agents recover to see it again"
		if err := m.sess.Runs.Record(r, agentrun.Left); err != nil {
			msg = "could not record that: " + err.Error()
		}
		m.nextRecovery()
		return msg
	}}
	if !r.HasWorktree() {
		dismiss := choiceItem{label: "Dismiss", apply: func() string {
			msg := "dismissed " + label
			if err := m.sess.Runs.Record(r, agentrun.Dismissed); err != nil {
				msg = "could not record that: " + err.Error()
			}
			m.nextRecovery()
			return msg
		}}
		return []choiceItem{cont, dismiss, leave}
	}
	back := choiceItem{label: "No, go back", apply: func() string {
		m.startChoice(runTitle(r), m.runChoices(r))
		return ""
	}}
	merge := choiceItem{label: "Merge into working tree", apply: func() string {
		m.startChoice(fmt.Sprintf("Merge %s's changes (%s) into your working tree?",
			label, agentrun.Describe(m.ctx, r).Summary()),
			[]choiceItem{{label: "Yes, merge", apply: func() string {
				m.choiceCmd = m.recoveryOp(func(ctx context.Context) string {
					return mergeOutcome(m.sess.Runs, ctx, r, label)
				})
				return "merging " + label + "…"
			}}, back})
		return ""
	}}
	discard := choiceItem{label: "Discard", apply: func() string {
		m.startChoice(fmt.Sprintf("Discard %s? Its worktree %s and everything in it will be deleted.", label, r.Worktree),
			[]choiceItem{{label: "Yes, delete it", apply: func() string {
				store := m.sess.Runs
				m.choiceCmd = m.recoveryOp(func(ctx context.Context) string {
					return discardOutcome(store, ctx, r, label)
				})
				return "discarding " + label + "…"
			}}, back})
		return ""
	}}
	return []choiceItem{cont, merge, discard, leave}
}

// recoveryDoneMsg ends a merge or discard started from a recovery picker:
// line is its outcome, and the pass moves on to the next run.
type recoveryDoneMsg struct{ line string }

// recoveryOp runs a merge or discard off the key handler — both walk a
// worktree and run git, long enough to freeze the UI — and hands its outcome
// back as a recoveryDoneMsg. The "merging…" line the picker prints stands for
// the wait; the next run's picker opens when this one is done, not before.
func (m *Model) recoveryOp(op func(context.Context) string) tea.Cmd {
	ctx := m.ctx
	m.recoveryBusy = true
	return func() tea.Msg { return recoveryDoneMsg{line: op(ctx)} }
}

// onRecoveryDone prints a merge's or discard's outcome and opens the next
// picker.
func (m *Model) onRecoveryDone(msg recoveryDoneMsg) tea.Cmd {
	m.recoveryBusy = false
	if msg.line != "" {
		m.appendLine(bannerStyle.Render("  → " + msg.line))
	}
	m.nextRecovery()
	return m.takeChoiceCmd()
}

// mergeOutcome merges a run and words the outcome.
func mergeOutcome(store RunStore, ctx context.Context, r agentrun.Run, label string) string {
	rep, err := store.Merge(ctx, r)
	var ref *agentrun.Refusal
	switch {
	case errors.As(err, &ref):
		return refusedOutcome(label, ref)
	case err != nil:
		return "merge failed: " + oneline(err.Error(), 120) + " — its worktree is kept at " + r.Worktree
	case len(rep.Conflicted) > 0:
		return fmt.Sprintf("merged %s except %s (%s) — their versions are still in %s; it stays unfinished",
			label, countOf(len(rep.Conflicted), "conflicted file"), shortList(rep.Conflicted, 3), r.Worktree)
	}
	return fmt.Sprintf("merged %s: %s into the working tree", label, countOf(len(rep.Adopted), "file"))
}

// refusedOutcome is a merge or discard the store would not do because the
// run changed since it was listed: settled, or in use by a live run.
func refusedOutcome(label string, ref *agentrun.Refusal) string {
	return "left " + label + " alone: it " + ref.Reason
}

// discardOutcome runs a confirmed discard.
func discardOutcome(store RunStore, ctx context.Context, r agentrun.Run, label string) string {
	err := store.Discard(ctx, r)
	var ref *agentrun.Refusal
	switch {
	case errors.As(err, &ref):
		return refusedOutcome(label, ref)
	case err != nil:
		return "discard failed: " + oneline(err.Error(), 160)
	}
	return "discarded " + label + " — removed " + r.Worktree
}

// finishRecovery asks the lead to resume the runs the user chose to
// continue. The store records them continued when the resumed run starts.
func (m *Model) finishRecovery(runs []agentrun.Run) {
	if len(runs) == 0 {
		return
	}
	prompt := continuePrompt(runs)
	if m.state == stateIdle {
		m.setState(stateRunning)
		m.choiceCmd = m.startTurn(prompt)
		return
	}
	m.steer.add(fmt.Sprintf("[continue %s]", countOf(len(runs), "sub-agent")), prompt)
}

func continuePrompt(runs []agentrun.Run) string {
	var b strings.Builder
	if len(runs) == 1 {
		b.WriteString("Carry on the unfinished sub-agent run below: call the Agent tool with its `resume` parameter set to the run id.")
	} else {
		b.WriteString("Carry on the unfinished sub-agent runs below: for each, call the Agent tool with its `resume` parameter set to the run id.")
	}
	for _, r := range runs {
		fmt.Fprintf(&b, "\n- %s (%s)", r.ID, r.Label())
	}
	b.WriteString("\nIt continues in its own worktree with its saved work and the same task; do not start the job again from scratch.")
	return b.String()
}

// recoveryNotice is Turn.Notice on a resumed session: the model is told,
// once, about the runs this conversation launched that never finished —
// left ones included, since the model lacks their result either way. It is
// read when the first turn starts, so runs merged or discarded from the
// startup picker are no longer mentioned.
func (m *Model) recoveryNotice() func() string {
	if m.sess == nil || m.sess.Runs == nil || !m.resumed {
		return nil
	}
	if m.noticeSent == nil {
		m.noticeSent = new(onceFlag)
	}
	sent, store, id := m.noticeSent, m.sess.Runs, m.sess.SessionID
	if sent.Load() {
		return nil
	}
	return func() string {
		if sent.Swap(true) {
			return ""
		}
		return agentrun.Note(store.Session(id), agentrun.RecoverHere)
	}
}

// onceFlag is an atomic.Bool: Notice is read on the turn's goroutine.
type onceFlag = atomic.Bool
