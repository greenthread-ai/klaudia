package agentrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/greenthread-ai/klaudia/internal/worktree"
)

// State is what a run's worktree holds now.
type State struct {
	// Gone: the checkout no longer exists.
	Gone bool
	// Changed are the files that differ from the baseline.
	Changed []string
	// Commits are the commits beyond the baseline, newest first.
	Commits []string
	// Err is why the checkout could not be read, when it could not.
	Err error
}

// Describe reads what a run's worktree holds. A run with no worktree gives
// the zero State.
func Describe(ctx context.Context, r Run) State {
	if r.Worktree == "" {
		return State{}
	}
	if _, err := os.Stat(r.Worktree); err != nil {
		return State{Gone: true}
	}
	t, err := worktree.Open(ctx, r.Dir, r.Worktree, r.Baseline)
	if err != nil {
		return State{Err: err}
	}
	changed, err := t.Changed(ctx)
	return State{Changed: changed, Commits: t.Commits(ctx), Err: err}
}

// Summary is the State in a few words: "3 files changed, 1 commit".
func (st State) Summary() string {
	switch {
	case st.Gone:
		return "worktree is gone"
	case st.Err != nil:
		return "worktree unreadable: " + oneLine(st.Err.Error())
	}
	s := plural(len(st.Changed), "file") + " changed"
	if n := len(st.Commits); n > 0 {
		s += ", " + plural(n, "commit") + " beyond its baseline"
	}
	return s
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// Merge adopts a run's changes into the tree it was cut from and records it
// merged — unless some files conflicted, when the checkout is kept (their
// versions exist only there) and the run stays unfinished.
//
// r is what a picker listed, perhaps minutes ago; the run is re-read under
// the act lock and the merge refused (a *Refusal) if it is settled or in use
// by now. Only a checkout Klaudia cut for the run's project is opened.
func (s *Store) Merge(ctx context.Context, r Run) (worktree.Report, error) {
	var rep worktree.Report
	err := s.act(func() error {
		cur, err := s.check(r.ID)
		if err != nil {
			return err
		}
		if cur.Worktree == "" {
			return &Refusal{Run: r.ID, Reason: "has no worktree to merge"}
		}
		t, err := worktree.Open(ctx, cur.Dir, cur.Worktree, cur.Baseline)
		if err != nil {
			return err
		}
		if rep, err = t.Adopt(ctx); err != nil || len(rep.Conflicted) > 0 {
			return err
		}
		_ = t.Remove(ctx)
		return s.Record(cur, Merged)
	})
	return rep, err
}

// Discard removes a run's worktree and records it discarded. Like Merge it
// re-reads the run under the act lock and refuses one settled or in use.
//
// It deletes only a path worktree.Managed accepts: with symlinks resolved, a
// checkout in Klaudia's own worktrees directory for the run's project. A
// record naming anything else is refused and the path left alone — a
// damaged record must not be able to delete a folder that is not Klaudia's.
func (s *Store) Discard(ctx context.Context, r Run) error {
	return s.act(func() error {
		cur, err := s.check(r.ID)
		if err != nil {
			return err
		}
		if cur.Worktree != "" {
			if _, err := os.Lstat(cur.Worktree); err == nil {
				real, err := worktree.Managed(cur.Dir, cur.Worktree)
				if err != nil {
					return fmt.Errorf("left %s in place: %w", cur.Worktree, err)
				}
				t, err := worktree.Open(ctx, cur.Dir, cur.Worktree, cur.Baseline)
				switch {
				case errors.Is(err, worktree.ErrNoBaseline):
					// Ours and of this repository, with no baseline to open
					// it by: delete the directory anyway, which is what the
					// user asked for.
					if rerr := os.RemoveAll(real); rerr != nil {
						return fmt.Errorf("%v; removing it: %w", err, rerr)
					}
					_ = os.Remove(real + ".owner")
					_ = os.Remove(real + ".run")
				case err != nil:
					// Not a checkout of the project's repository, or not one
					// at all: not Klaudia's to delete.
					return fmt.Errorf("left %s in place: %w", cur.Worktree, err)
				default:
					if err := t.Remove(ctx); err != nil {
						return err
					}
				}
			}
		}
		return s.Record(cur, Discarded)
	})
}

// Label is the run's one-line name: "general-purpose: fix the parser".
func (r Run) Label() string {
	label := r.Type
	if label == "" {
		label = "sub-agent"
	}
	if d := oneLine(r.Description); d != "" {
		label += ": " + d
	}
	return label
}

// Note is what a resumed conversation's model is told about the runs it
// launched that never finished (Turn.Notice). "" for none. It is worded so
// the model carries the work on rather than starting it again, and does not
// then claim nothing was redone.
//
// recover completes "the user can merge or discard them …": where this
// frontend's user does that. The TUI passes RecoverHere; a frontend without
// /agents recover passes RecoverInTUI(session), so the model does not send
// the user to a command that does not exist where they are.
func Note(runs []Run, recover string) string {
	if len(runs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<system-reminder>\n")
	if len(runs) == 1 {
		b.WriteString("A sub-agent you launched earlier in this conversation did not finish, so its result never reached you:\n")
	} else {
		fmt.Fprintf(&b, "%d sub-agents you launched earlier in this conversation did not finish, so their results never reached you:\n", len(runs))
	}
	for _, r := range runs {
		fmt.Fprintf(&b, "- %s (%s) — %s; %s.\n", r.ID, r.Label(), summary(r.Prompt), r.How())
		if r.Worktree != "" {
			fmt.Fprintf(&b, "  Its work so far is in %s (not merged into the working tree).\n", r.Worktree)
		} else {
			b.WriteString("  It was read-only: it changed nothing, and its answer never arrived.\n")
		}
	}
	b.WriteString("To carry one on, call the Agent tool with `resume: \"<run id>\"` — it continues in the same worktree with the same task. " +
		"Do not launch the job again from scratch and do not redo its work yourself: that repeats what is already done. " +
		"A read-only run can be relaunched the same way. ")
	b.WriteString("If the user asks for something else, leave these runs alone; the user can merge or discard them " + recover + ". " +
		"Do not tell the user work was not redone unless you actually resumed it rather than repeating it.\n")
	b.WriteString("</system-reminder>")
	return b.String()
}

// RecoverHere is Note's recover for a frontend that has /agents recover.
const RecoverHere = "with /agents recover"

// RecoverInTUI is Note's recover for a frontend without /agents recover
// (stream-json, -p, ACP): the terminal UI, resumed on the runs' session.
func RecoverInTUI(session string) string {
	return "by resuming the session in the Klaudia terminal UI (`klaudia --resume " + session + "`, then /agents recover)"
}

// summary is the first line of a task, capped.
func summary(prompt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	line = oneLine(line)
	if line == "" {
		return "no task recorded"
	}
	return "task: " + clip(line, 120)
}
