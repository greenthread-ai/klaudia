package cli

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/internal/skill"
	"github.com/greenthread-ai/klaudia/pkg/agent"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

type fakeLimit struct{ n int }

func (f *fakeLimit) Parallel() int     { return f.n }
func (f *fakeLimit) SetParallel(n int) { f.n = n }

func TestSwarmFlagValues(t *testing.T) {
	for v, want := range map[string]int{"": 0, "on": 0, "1": 1, "16": 16, "0": -1, "17": -1, "off": -1, "-2": -1} {
		n, err := parseSwarm(v)
		if want < 0 {
			if exitCodeFor(err) != ExitUsage {
				t.Errorf("parseSwarm(%q) = %d, %v; want a usage error", v, n, err)
			}
		} else if err != nil || n != want {
			t.Errorf("parseSwarm(%q) = %d, %v; want %d", v, n, err, want)
		}
	}
	// "--swarm 5 task" would otherwise run the prompt "5".
	if err := swarmValueApart("on", []string{"5", "task"}); err == nil || !strings.Contains(err.Error(), "--swarm=5") {
		t.Errorf("a separate value was let through: %v", err)
	}
	for _, c := range []struct {
		v    string
		args []string
	}{{"on", []string{"fix 5 bugs"}}, {"5", []string{"7"}}, {"", []string{"5"}}} {
		if err := swarmValueApart(c.v, c.args); err != nil {
			t.Errorf("%q %q: %v", c.v, c.args, err)
		}
	}
}

func TestExpandPrintPrompt(t *testing.T) {
	skills := []skill.Skill{{Name: "review", Body: "Review this: $ARGUMENTS"}}
	expand := func(p string) (string, int, error) {
		l := &fakeLimit{5}
		out, err := expandPrintPrompt(p, skills, l, true, io.Discard)
		return out, l.n, err
	}
	task := func(s string, n int) string {
		return goal.SwarmTaskPrompt(s, goal.Swarm{Parallel: n, Worktrees: true})
	}
	for _, c := range []struct {
		in, want string
		limit    int
	}{
		{"fix it", "fix it", 5},
		{"/etc/hosts is wrong, why?", "/etc/hosts is wrong, why?", 5},
		{"/undo", "/undo", 5},
		{"/reviewer hello", "/reviewer hello", 5},
		{"//review", "//review", 5},
		{"/swarm audit it", task("audit it", 5), 5},
		{"/swarm 3 audit it", task("audit it", 3), 3},
		{"/swarm on the parser, fix it", task("on the parser, fix it", 5), 5},
		// Piped stdin follows the argument after a blank line.
		{"/swarm review this\n\n+ a\n+ b", task("review this\n\n+ a\n+ b", 5), 5},
	} {
		if got, n, err := expand(c.in); err != nil || got != c.want || n != c.limit {
			t.Errorf("%q = %q, limit %d, %v; want %q, %d", c.in, got, n, err, c.want, c.limit)
		}
	}
	if got, _, err := expand("/review\n\n+ a\n+ b"); err != nil || !strings.Contains(got, "Review this: + a\n+ b") {
		t.Errorf("the skill did not get the piped text: %q, %v", got, err)
	}
	for _, in := range []string{"/swarm", "/swarm on", "/swarm off", "/swarm on 3", "/swarm 3", "/swarm 99 x"} {
		if got, n, err := expand(in); exitCodeFor(err) != ExitUsage || n != 5 {
			t.Errorf("%q = %q, limit %d, %v; want a usage error", in, got, n, err)
		}
	}
}

// --loop's rounds are single-step unless --swarm, which is asked about anew
// for each: the first commit can make worktrees possible.
func TestGoalLoopSwarmRounds(t *testing.T) {
	dir, cmd, _ := goalLoopFixture(t)
	var prompts []string
	run := func(_ context.Context, turn agent.Turn) (agent.Result, error) {
		prompts = append(prompts, turn.Prompt)
		if len(prompts) == 2 {
			return agent.Result{Text: goal.CompleteToken}, nil
		}
		return agent.Result{Text: "progress"}, nil
	}
	asked := 0
	p := loopRun{run: run, cwd: dir, mode: permission.ModeAutonomous, iterations: 3, render: NewRenderer(FormatText, io.Discard),
		swarm: func() goal.Swarm { asked++; return goal.Swarm{Parallel: 4, Worktrees: asked > 1} }}
	if err := runGoalLoop(context.Background(), cmd, p); err != nil {
		t.Fatal(err)
	}
	_, spec, _ := goal.Read(dir)
	for i, s := range []goal.Swarm{{Parallel: 4}, {Parallel: 4, Worktrees: true}} {
		if prompts[i] != goal.SwarmIterationPrompt(spec, s) {
			t.Errorf("round %d prompt:\n%s", i+1, prompts[i])
		}
	}
	if got := (loopRun{}).roundPrompt(spec); got != goal.IterationPrompt(spec) {
		t.Errorf("without --swarm:\n%s", got)
	}
}

func TestGoalLoopInterruptedExitCode(t *testing.T) {
	dir, cmd, _ := goalLoopFixture(t)
	err := runGoalLoop(context.Background(), cmd, loopRun{
		run: func(context.Context, agent.Turn) (agent.Result, error) { return agent.Result{}, context.Canceled },
		cwd: dir, mode: permission.ModeAutonomous, render: NewRenderer(FormatText, io.Discard),
	})
	if exitCodeFor(err) != ExitInterrupted {
		t.Errorf("err = %v, exit %d", err, exitCodeFor(err))
	}
}
