package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/pkg/agent"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// loopStallLimit stops the loop after this many consecutive iterations make no
// new git commit — a sign the agent is spinning without making progress.
const loopStallLimit = 3

// loopRun bundles what the goal loop needs beyond the shared run closure. The
// closure (built in run(), like every other frontend's) carries the model,
// system prompt, tools and permission context, so this holds only what the loop
// itself reasons about: where the project is, that the mode can run unattended,
// how many iterations are allowed, and where output goes.
type loopRun struct {
	run      agent.RunFunc
	approver agent.Approver
	// interject feeds each iteration reports that arrive mid-run (job exits).
	interject  func() agent.Interjection
	cwd        string
	mode       permission.Mode
	iterations int
	render     *Renderer
	// background runs the sub-agents a round starts with run_in_background.
	// Every round claims what it starts (Turn.AwaitBackground), so a round
	// does not end while one is still working; root.go passes the runner the
	// -p path uses (headlessBackground). Nil gets one with no onDone, which
	// only loses a result a cancelled round abandoned.
	background *agent.Background
	// swarm, if set (--swarm), is how each round may fan out, asked as the
	// round starts: the first commit can make worktrees possible mid-run. Nil
	// keeps every round to a single step.
	swarm func() goal.Swarm
}

// roundPrompt is the prompt for an ordinary round.
func (p loopRun) roundPrompt(specPath string) string {
	if p.swarm == nil {
		return goal.IterationPrompt(specPath)
	}
	return goal.SwarmIterationPrompt(specPath, p.swarm())
}

// goalRetryBackoff is how long the goal loop waits before each retry of an
// iteration that failed transiently. A var so tests need not wait.
var goalRetryBackoff = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute}

// retryTransient runs turn, and runs it again after each goalRetryBackoff
// pause while it fails transiently (api.IsTransient). A goal run is often
// hours long, and one overloaded response used to end all of it; an iteration
// re-reads the spec and git, so repeating one is safe, including one that was
// cut off partway. The turn's own fallback chain has already been tried by the
// time an error reaches here, so this is the slower, wider net. Other errors,
// and a cancelled ctx, return at once. (From PR #43.)
func retryTransient(ctx context.Context, errOut io.Writer, what string, turn func() (agent.Result, error)) (agent.Result, error) {
	res, err := turn()
	for retry := 0; err != nil && api.IsTransient(err) && retry < len(goalRetryBackoff); retry++ {
		wait := goalRetryBackoff[retry]
		fmt.Fprintf(errOut, "  %s failed (%v); retrying in %s (%d/%d)\n", what, err, wait, retry+1, len(goalRetryBackoff))
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(wait):
		}
		res, err = turn()
	}
	return res, err
}

// runGoalLoop drives the headless Ralph loop: it iterates against the goal spec,
// each iteration re-orienting from the spec + git with a fresh context (progress
// lives in files and commits, not the conversation window), until the model
// reports completion, the iteration cap is hit, or it stalls (no new commits).
// The last two end in ExitGoalUnfinished.
func runGoalLoop(ctx context.Context, cmd *cobra.Command, p loopRun) error {
	specText, specPath, _ := goal.Read(p.cwd)
	if strings.TrimSpace(specText) == "" {
		return fmt.Errorf("no goal spec found — create PRD.md or .klaudia/GOAL.md first (run klaudia interactively and use /goal)")
	}
	// No human is present to approve tool use, so the loop can only do real work
	// in a mode that does not ask. Autonomous qualifies now that the host gate
	// is what stops a host change: before it existed, the only way to run
	// unattended was bypassPermissions, which turned off every check to get
	// past prompts about editing files in the project.
	if p.mode != permission.ModeAutonomous && p.mode != permission.ModeBypassPermissions {
		return fmt.Errorf("--loop runs unattended and cannot answer prompts; use --permission-mode autonomous "+
			"(host changes still need --allow-host-changes) or bypassPermissions. Current mode: %s", p.mode)
	}

	iters := goal.Iterations(p.iterations)
	errOut := cmd.ErrOrStderr()

	branch := goal.BranchName(specText)
	base := gitBranch(p.cwd) // merge target (the branch we start from)
	if base == branch {
		base = "" // resuming on the goal branch already; base unknown
	}
	onBranch := false
	if out, gerr := gitCheckoutBranch(p.cwd, branch); gerr != nil {
		fmt.Fprintf(errOut, "warning: not branching (%s)\n", strings.TrimSpace(out))
	} else {
		onBranch = true
		fmt.Fprintf(errOut, "↳ on branch %s\n", branch)
	}
	mergeHint := func() {
		if onBranch {
			fmt.Fprintln(errOut, goal.MergeHint(branch, base))
		}
	}

	notices := noticeWriter(errOut)
	emit := func(ev agent.Event) {
		notices(ev)
		_ = p.render.Event(ev)
	}
	bg := p.background
	if bg == nil {
		bg = agent.NewBackground(ctx, nil)
	}
	// What the run has cost so far, and what the current round has: every
	// attempt counts, a failed or retried one included, since its tokens were
	// spent all the same.
	var total, round goal.Cost
	// Each turn starts fresh (no History): it re-reads the spec and git state,
	// per the Ralph principle (bounded context over long runs). The turn waits
	// for the background sub-agents it starts, so a round's result includes
	// theirs and the next round never races a sub-agent still editing files.
	runTurn := func(prompt string) (agent.Result, error) {
		res, err := p.run(ctx, goalTurn(prompt, emit, p, bg))
		c := goal.CostOf(res)
		round, total = round.Add(c), total.Add(c)
		return res, err
	}
	rounds := 0
	// The run's total, on every way out once a round has run.
	defer func() {
		if rounds > 0 {
			fmt.Fprintln(errOut, goal.RunCost(rounds, total))
		}
	}()

	lastCommit := gitCommit(p.cwd)
	stalls := 0
	for i := 1; i <= iters; i++ {
		fmt.Fprintf(errOut, "↻ iteration %d/%d\n", i, iters)
		round, rounds = goal.Cost{}, i
		res, err := retryTransient(ctx, errOut, fmt.Sprintf("iteration %d", i), func() (agent.Result, error) {
			return runTurn(p.roundPrompt(specPath))
		})
		fmt.Fprintln(errOut, goal.RoundCost(i, round))
		if err != nil {
			return loopError(err)
		}
		if goal.IsComplete(res.Text) {
			fmt.Fprintf(errOut, "✓ goal complete in %s\n", countOf(i, "iteration"))
			mergeHint()
			return nil
		}
		// Stall detection: a non-repo (commit == "") never stalls.
		if c := gitCommit(p.cwd); c == "" || c != lastCommit {
			stalls, lastCommit = 0, c
		} else if stalls++; stalls >= loopStallLimit {
			fmt.Fprintf(errOut, "⊘ no new commits for %d iterations — stopping (goal not complete).\n", stalls)
			break
		}
	}

	// Stopped without completing (cap or stall): one wrap-up turn records an
	// end-of-run summary in the spec so the next run (or a person) can resume.
	// Its spend goes into the run's total but it is not a round: it gets no
	// line of its own and does not raise the round count.
	fmt.Fprintf(errOut, "summarising progress to %s…\n", specPath)
	if _, err := retryTransient(ctx, errOut, "the summary", func() (agent.Result, error) {
		return runTurn(goal.WrapUpPrompt(specPath))
	}); err != nil {
		return loopError(err)
	}
	fmt.Fprintf(errOut, "stopped; goal not yet complete. Progress recorded in %s — re-run to resume.\n", specPath)
	mergeHint()
	return exitError{ExitGoalUnfinished} // the line above is the reason
}

// loopError gives an interrupted run the exit code -p gives one.
func loopError(err error) error {
	if errors.Is(err, context.Canceled) {
		return exitError{ExitInterrupted}
	}
	return err
}

// goalTurn is the agent.Turn for one goal-loop round (or the wrap-up): fresh
// context, the run's approver and job inbox, and the background runner with
// AwaitBackground, so the round does not end while a sub-agent it started is
// still running. Ctx cancellation still ends the wait (pkg/agent).
func goalTurn(prompt string, emit func(agent.Event), p loopRun, bg *agent.Background) agent.Turn {
	t := agent.Turn{
		Prompt:          prompt,
		Emit:            emit,
		Approver:        p.approver,
		Interject:       p.interject,
		AwaitBackground: func() bool { return true }, // every turn here is a round
	}
	if bg != nil { // never a typed nil in the interface
		t.Background = bg
	}
	return t
}

// gitRun runs a git command in dir and returns its combined output.
func gitRun(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	return string(out), err
}

// gitCheckoutBranch switches to branch, reusing it if it already exists (so a
// resumed loop continues from earlier commits) or creating it otherwise.
func gitCheckoutBranch(dir, branch string) (string, error) {
	if _, err := gitRun(dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		return gitRun(dir, "checkout", branch)
	}
	return gitRun(dir, "checkout", "-b", branch)
}
