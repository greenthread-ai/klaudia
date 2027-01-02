package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/pkg/agent"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// goalLoopFixture is a project with a goal spec and no git repository (so the
// loop neither branches nor stalls), and a command whose stderr is captured.
func goalLoopFixture(t *testing.T) (dir string, cmd *cobra.Command, errOut *bytes.Buffer) {
	t.Helper()
	dir = t.TempDir()
	// Keep git from finding a repository above the temp dir.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	if err := os.WriteFile(filepath.Join(dir, "PRD.md"), []byte("# Goal\n\nShip it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	errOut = &bytes.Buffer{}
	cmd = &cobra.Command{}
	cmd.SetErr(errOut)
	cmd.SetOut(io.Discard)
	return dir, cmd, errOut
}

// Every round's turn carries the background runner and waits for what it
// starts, so a round cannot end with a sub-agent still editing the tree.
func TestGoalLoopTurnsAwaitBackground(t *testing.T) {
	dir, cmd, _ := goalLoopFixture(t)
	bg := agent.NewBackground(context.Background(), nil)
	var turns []agent.Turn
	err := runGoalLoop(context.Background(), cmd, loopRun{
		run: func(_ context.Context, turn agent.Turn) (agent.Result, error) {
			turns = append(turns, turn)
			if len(turns) == 2 {
				return agent.Result{Text: "all done " + goal.CompleteToken}, nil
			}
			return agent.Result{Text: "progress"}, nil
		},
		cwd:        dir,
		mode:       permission.ModeAutonomous,
		iterations: 5,
		render:     NewRenderer(FormatText, io.Discard),
		background: bg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 {
		t.Fatalf("%d turns; want 2 (complete on the second)", len(turns))
	}
	for i, turn := range turns {
		if turn.Background != bg {
			t.Errorf("turn %d: Background = %v; want the loop's runner", i+1, turn.Background)
		}
		if turn.AwaitBackground == nil || !turn.AwaitBackground() {
			t.Errorf("turn %d: AwaitBackground not set", i+1)
		}
	}

	// With no runner passed in, the loop still gives the turn one (and never a
	// typed nil inside the interface).
	turn := goalTurn("p", nil, loopRun{}, nil)
	if turn.Background != nil || turn.AwaitBackground == nil || !turn.AwaitBackground() {
		t.Errorf("goalTurn(nil bg) = Background %v, Await set %v", turn.Background, turn.AwaitBackground != nil)
	}
	dir2, cmd2, _ := goalLoopFixture(t)
	var got agent.Turn
	_ = runGoalLoop(context.Background(), cmd2, loopRun{
		run: func(_ context.Context, turn agent.Turn) (agent.Result, error) {
			got = turn
			return agent.Result{Text: goal.CompleteToken}, nil
		},
		cwd: dir2, mode: permission.ModeAutonomous, iterations: 1,
		render: NewRenderer(FormatText, io.Discard),
	})
	if got.Background == nil {
		t.Error("a loop with no runner passed in gave its turn none")
	}
}

// A cost line after each round and the run's total at the end, in
// goal.RoundCost / goal.RunCost's words; the wrap-up turn's spend is in the
// total though it is not a round.
func TestGoalLoopPrintsRoundAndRunCost(t *testing.T) {
	dir, cmd, errOut := goalLoopFixture(t)
	round := agent.Result{
		Text:                 "progress",
		InputTokens:          1000,
		CacheReadInputTokens: 9000,
		OutputTokens:         500,
		Subagents:            agent.SubagentSpend{Count: 2, InputTokens: 20000, CacheReadTokens: 15000, OutputTokens: 3000},
	}
	wrap := agent.Result{Text: "summary written", InputTokens: 100, OutputTokens: 50}
	calls := 0
	err := runGoalLoop(context.Background(), cmd, loopRun{
		run: func(_ context.Context, turn agent.Turn) (agent.Result, error) {
			calls++
			if calls > 2 {
				return wrap, nil
			}
			return round, nil
		},
		cwd:        dir,
		mode:       permission.ModeAutonomous,
		iterations: 2,
		render:     NewRenderer(FormatText, io.Discard),
	})
	if exitCodeFor(err) != ExitGoalUnfinished {
		t.Fatalf("err = %v, want the unfinished-goal exit code", err)
	}
	out := errOut.String()
	c := goal.CostOf(round)
	for _, want := range []string{
		goal.RoundCost(1, c) + "\n",
		goal.RoundCost(2, c) + "\n",
		goal.RunCost(2, c.Add(c).Add(goal.CostOf(wrap))) + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stderr lacks %q:\n%s", want, out)
		}
	}
	// The literal shape, so a change to it is a visible decision.
	if !strings.Contains(out, "round 1 · 2 sub-agents · 20k in (15k cached) · 3k out · main 10k in (9k cached) · 500 out\n") {
		t.Errorf("round line not in the expected shape:\n%s", out)
	}
	if strings.Contains(out, "round 3") {
		t.Errorf("the wrap-up turn was reported as a round:\n%s", out)
	}
	// Round lines come after their iteration header, the total last.
	if i1, r1, i2 := strings.Index(out, "iteration 1/2"), strings.Index(out, "round 1 ·"), strings.Index(out, "iteration 2/2"); !(i1 < r1 && r1 < i2) {
		t.Errorf("round 1's cost not between the iteration headers:\n%s", out)
	}
	if strings.Index(out, "run total") < strings.Index(out, "round 2 ·") {
		t.Errorf("run total not after the rounds:\n%s", out)
	}
}

// A round that fails still spent tokens: its line and the total count them,
// the retried attempts included.
func TestGoalLoopCountsFailedRoundSpend(t *testing.T) {
	fastBackoff(t)
	dir, cmd, errOut := goalLoopFixture(t)
	spent := agent.Result{InputTokens: 2000, OutputTokens: 100}
	calls := 0
	err := runGoalLoop(context.Background(), cmd, loopRun{
		run: func(_ context.Context, turn agent.Turn) (agent.Result, error) {
			calls++
			if calls == 1 {
				return spent, api.ErrStreamStalled
			}
			return spent, errors.New("invalid x-api-key")
		},
		cwd:        dir,
		mode:       permission.ModeAutonomous,
		iterations: 3,
		render:     NewRenderer(FormatText, io.Discard),
	})
	if err == nil {
		t.Fatal("the loop did not return the round's error")
	}
	out := errOut.String()
	both := goal.CostOf(spent).Add(goal.CostOf(spent))
	if !strings.Contains(out, goal.RoundCost(1, both)+"\n") {
		t.Errorf("the failed round's line does not count both attempts:\n%s", out)
	}
	if !strings.Contains(out, goal.RunCost(1, both)+"\n") {
		t.Errorf("no run total after a failed round:\n%s", out)
	}
}

// The -p and --loop runner: a run its turn claimed has already reached the
// model and must not be queued again; one nobody claimed joins the inbox.
func TestHeadlessBackgroundSkipsDelivered(t *testing.T) {
	inbox := &agent.Inbox{}
	bg := headlessBackground(context.Background(), inbox)

	claim := bg.Claim()
	claim.Start("Explore: claimed", func(context.Context, func(string)) (string, error) { return "claimed result", nil })
	deadline := time.Now().Add(5 * time.Second)
	for len(claim.Running()) > 0 { // finishing and being kept for Take happen together
		if time.Now().After(deadline) {
			t.Fatal("the claimed run never finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := claim.Take(); len(got) != 1 || !got[0].Delivered {
		t.Fatalf("Take = %+v; want the one run, Delivered", got)
	}
	claim.Release()
	if in := inbox.Interject(); !in.Empty() {
		t.Errorf("a delivered run was queued again: %q", in.Text)
	}

	bg.Start("Explore: unclaimed", func(context.Context, func(string)) (string, error) { return "loose result", nil })
	deadline = time.Now().Add(5 * time.Second)
	for {
		if in := inbox.Interject(); !in.Empty() {
			if !strings.Contains(in.Text, "loose result") {
				t.Errorf("inbox = %q; want the unclaimed run's notice", in.Text)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("an unclaimed run never reached the inbox")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
