package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

type fakeSwarm struct{ n int }

func (f *fakeSwarm) Parallel() int     { return f.n }
func (f *fakeSwarm) SetParallel(n int) { f.n = n }

func TestSwarmCommand(t *testing.T) {
	tests := []struct {
		name, line string
		busy       bool
		on         bool   // swarm mode, afterwards
		limit      int    // afterwards
		says       string // in the transcript
		prompt     string // part of the turn's prompt; "" means no turn
	}{
		{name: "alone it reports", line: "/swarm", limit: 5, says: "Swarm mode is off. Up to 5 sub-agents run at once"},
		{name: "a number sets the limit", line: "/swarm 8", limit: 8, says: "Up to 8 sub-agents will run"},
		{name: "one is singular", line: "/swarm 1", limit: 1, says: "Up to 1 sub-agent will run"},
		{name: "a limit can change mid-turn", line: "/swarm 3", busy: true, limit: 3, says: "Up to 3"},
		{name: "too many", line: "/swarm 17", limit: 5, says: "1 to 16"},
		{name: "none", line: "/swarm 0 audit it", limit: 5, says: "1 to 16"},
		{name: "on", line: "/swarm on", limit: 5, on: true, says: "Swarm mode on"},
		{name: "on with a limit, mid-turn", line: "/swarm on 3", busy: true, limit: 3, on: true, says: "up to 3 sub-agents"},
		{name: "on with too many", line: "/swarm on 40", limit: 5, says: "1 to 16"},
		{name: "off", line: "/swarm off", limit: 5, says: "Swarm mode off"},
		{name: "a task that starts with on", line: "/swarm on reflection audit it", limit: 5, says: "up to 5", prompt: "on reflection audit it"},
		{name: "a task", line: "/swarm audit the packages", limit: 5, says: "up to 5 sub-agents", prompt: "audit the packages"},
		{name: "a number and a task", line: "/swarm 3 audit the packages", limit: 3, says: "up to 3 sub-agents", prompt: "3 run at once and any more wait"},
		{name: "a task waits for the turn, and changes nothing", line: "/swarm 3 audit it", busy: true, limit: 5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newTestModel()
			m.resize(100, 30)
			m.ctx = context.Background()
			got := make(chan string, 1)
			m.run = func(_ context.Context, turn agent.Turn) (agent.Result, error) {
				got <- turn.Prompt
				return agent.Result{}, nil
			}
			swarm := &fakeSwarm{n: 5}
			m.sess.Swarm = swarm
			if tc.busy {
				m.state = stateRunning
			}
			_, cmd := m.handleSlash(tc.line)
			if swarm.n != tc.limit {
				t.Errorf("limit = %d, want %d", swarm.n, tc.limit)
			}
			if m.swarming() != tc.on || strings.Contains(visibleText(m.statusLineAt(200)), "· swarm") != tc.on {
				t.Errorf("swarm mode = %v, want %v; status %q", m.swarming(), tc.on, visibleText(m.statusLineAt(200)))
			}
			if out := stripANSI(m.transcript.String()); !strings.Contains(out, tc.says) {
				t.Errorf("transcript lacks %q:\n%s", tc.says, out)
			}
			if (cmd != nil) != (tc.prompt != "") {
				t.Fatalf("started a turn = %v", cmd != nil)
			}
			if tc.prompt != "" {
				if p := <-got; !strings.Contains(p, tc.prompt) {
					t.Errorf("prompt lacks %q:\n%s", tc.prompt, p)
				}
			}
		})
	}
}

func TestStartupTipShowsInTheBanner(t *testing.T) {
	m := newTestModel()
	if strings.Contains(m.introText(), "tip:") {
		t.Error("a tip with none set")
	}
	m.sess.StartupTip = "tip: try it"
	if !strings.Contains(stripANSI(m.introText()), "\n  tip: try it\n") {
		t.Errorf("banner lacks the tip:\n%s", stripANSI(m.introText()))
	}
}

// Without git the prompt says that changes cannot be split between worktrees.
func TestSwarmPromptWithoutWorktrees(t *testing.T) {
	if p := goal.SwarmTaskPrompt("x", goal.Swarm{Parallel: 5}); !strings.Contains(p, "there are no worktrees") || !strings.Contains(p, "Do not run git init") {
		t.Errorf("not told:\n%s", p)
	}
	if p := goal.SwarmTaskPrompt("x", goal.Swarm{Parallel: 5, Worktrees: true}); strings.Contains(p, "no worktrees") {
		t.Errorf("told in a repository:\n%s", p)
	}
}

// Swarm mode applies to a goal or plan run now that a round waits for the
// background sub-agents it starts: a run's turns get it, and wait.
func TestSwarmModeAppliesToARun(t *testing.T) {
	m := newTestModel()
	m.resize(100, 30)
	m.ctx = context.Background()
	m.sess.Swarm = &fakeSwarm{n: 5}
	m.bg = agent.NewBackground(context.Background(), nil)
	got := make(chan agent.Turn, 1)
	m.run = func(_ context.Context, turn agent.Turn) (agent.Result, error) {
		got <- turn
		return agent.Result{}, nil
	}
	m.handleSlash("/swarm on")
	m.startTurn("hello")
	if turn := <-got; !turn.Swarm() || awaits(turn) {
		t.Errorf("an ordinary turn: swarm=%v await=%v, want swarm and no wait", turn.Swarm(), awaits(turn))
	}
	m.startPlanRun(3, false)
	if strings.Contains(stripANSI(m.transcript.String()), "paused") {
		t.Error("swarm mode still pauses for a run")
	}
	m.startTurn("iterate")
	if turn := <-got; !turn.Swarm() || !awaits(turn) {
		t.Errorf("a run's turn: swarm=%v await=%v, want both", turn.Swarm(), awaits(turn))
	}
	// Swarm mode off, a run's turn still waits for what it started.
	m.handleSlash("/swarm off")
	m.startTurn("iterate")
	if turn := <-got; turn.Swarm() || !awaits(turn) {
		t.Errorf("swarm off in a run: swarm=%v await=%v, want a wait and no swarm", turn.Swarm(), awaits(turn))
	}
	// And once the run is over, turns stop waiting.
	m.endRun()
	m.startTurn("hello again")
	if turn := <-got; awaits(turn) {
		t.Error("a turn after the run still waits")
	}
}

// With swarm mode on a round takes the swarm prompt; with it off the round
// prompt is exactly the single-step one it always was.
func TestRoundPromptFollowsSwarmMode(t *testing.T) {
	m := newTestModel()
	m.ctx = context.Background()
	m.sess.CWD = t.TempDir() // no git, so no worktrees
	m.sess.Swarm = &fakeSwarm{n: 4}
	m.plan.Path = "/plans/p.md"
	swarm := goal.Swarm{Parallel: 4, Worktrees: false}

	if got := m.roundPrompt("SPEC.md"); got != goal.IterationPrompt("SPEC.md") {
		t.Errorf("swarm off, goal:\n%s", got)
	}
	m.loopPlan = true
	if got := m.roundPrompt(""); got != goal.PlanIterationPrompt("/plans/p.md") {
		t.Errorf("swarm off, plan:\n%s", got)
	}
	m.swarmOn.Store(true)
	if got := m.roundPrompt(""); got != goal.PlanSwarmIterationPrompt("/plans/p.md", swarm) {
		t.Errorf("swarm on, plan:\n%s", got)
	}
	m.loopPlan = false
	if got := m.roundPrompt("SPEC.md"); got != goal.SwarmIterationPrompt("SPEC.md", swarm) {
		t.Errorf("swarm on, goal:\n%s", got)
	}
}

// A round already gave the model the results of the sub-agents it waited
// for; the TUI shows them finishing but must not queue them a second time.
func TestDeliveredBackgroundResultIsNotQueued(t *testing.T) {
	m := newTestModel()
	m.resize(100, 30)
	m.state = stateRunning
	done := agent.BackgroundTask{ID: "agent_1", Label: "x", Result: "r", Delivered: true}
	if cmd := m.onBackgroundDone(done); cmd != nil {
		t.Error("a delivered result started something")
	}
	if in := m.steer.drain(); !in.Empty() {
		t.Errorf("a delivered result was queued: %+v", in)
	}
	if !strings.Contains(stripANSI(m.transcript.String()), "agent_1") {
		t.Error("its finishing was not shown")
	}
	done.Delivered = false
	m.onBackgroundDone(done)
	if in := m.steer.drain(); in.Empty() {
		t.Error("an undelivered result was not queued")
	}
}

// /goal stop while a round waits for its sub-agents cancels the wait (the
// turn's context), and the round it cut short is still counted.
func TestGoalStopEndsTheWait(t *testing.T) {
	m := newTestModel()
	m.resize(100, 30)
	m.ctx = context.Background()
	m.bg = agent.NewBackground(context.Background(), nil)
	cancelled := make(chan struct{})
	m.run = func(ctx context.Context, turn agent.Turn) (agent.Result, error) {
		<-ctx.Done() // the loop's wait selects on this
		close(cancelled)
		return agent.Result{Subagents: agent.SubagentSpend{Count: 2, InputTokens: 3000, OutputTokens: 400}}, ctx.Err()
	}
	m.loopTotal, m.loopRemaining, m.loopSpecPath = 3, 3, "SPEC.md"
	m.beginRun()
	m.setState(stateRunning)
	m.startTurn("round")
	m.handleSlash("/goal stop")
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("/goal stop did not cancel the waiting round")
	}
	m.update(doneMsg{res: agent.Result{Subagents: agent.SubagentSpend{Count: 2, InputTokens: 3000, OutputTokens: 400}}, err: context.Canceled})
	out := stripANSI(m.transcript.String())
	if !strings.Contains(out, "round 1 · 2 sub-agents") {
		t.Errorf("the stopped round's cost is missing:\n%s", out)
	}
	if m.runCost.open {
		t.Error("the run's count was left open")
	}
}

// Each round prints its cost, and a run of several ends with the total.
func TestRunPrintsRoundAndTotalCost(t *testing.T) {
	m := newTestModel()
	m.resize(100, 30)
	m.beginRun()
	res := agent.Result{InputTokens: 1000, OutputTokens: 100,
		Subagents: agent.SubagentSpend{Count: 3, InputTokens: 9000, OutputTokens: 900}}
	m.recordRoundCost(res)
	m.recordRoundCost(agent.Result{InputTokens: 1000, OutputTokens: 100})
	m.endRun()
	out := stripANSI(m.transcript.String())
	for _, want := range []string{
		goal.RoundCost(1, goal.CostOf(res)),
		"round 2 · no sub-agents",
		"run total over 2 rounds · 3 sub-agents",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	m.recordRoundCost(res) // after the run: nothing
	if strings.Count(stripANSI(m.transcript.String()), "round 1 ·") != 1 {
		t.Error("a turn after the run was counted")
	}
}
