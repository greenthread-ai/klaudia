package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

type fakeSwarm struct{ n int }

func (f *fakeSwarm) Parallel() int     { return f.n }
func (f *fakeSwarm) SetParallel(n int) { f.n = n }

func TestSwarmCommand(t *testing.T) {
	tests := []struct {
		name, line string
		busy       bool
		limit      int    // afterwards
		says       string // in the transcript
		prompt     string // part of the turn's prompt; "" means no turn
	}{
		{name: "alone it reports", line: "/swarm", limit: 5, says: "Up to 5 sub-agents run at once"},
		{name: "a number sets the limit", line: "/swarm 8", limit: 8, says: "Up to 8 sub-agents will run"},
		{name: "one is singular", line: "/swarm 1", limit: 1, says: "Up to 1 sub-agent will run"},
		{name: "a limit can change mid-turn", line: "/swarm 3", busy: true, limit: 3, says: "Up to 3"},
		{name: "too many", line: "/swarm 17", limit: 5, says: "1 to 16"},
		{name: "none", line: "/swarm 0 audit it", limit: 5, says: "1 to 16"},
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
	if p := swarmPrompt(5, "x", false); !strings.Contains(p, "there are no worktrees") || !strings.Contains(p, "Do not run git init") {
		t.Errorf("not told:\n%s", p)
	}
	if p := swarmPrompt(5, "x", true); strings.Contains(p, "no worktrees") {
		t.Errorf("told in a repository:\n%s", p)
	}
}
