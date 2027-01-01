package tui

import (
	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// runCost is what a goal or plan run has cost so far. Each round prints its
// own line — sub-agents used and their tokens, then the main loop's — and a
// run of more than one round ends with the total. The figures are the loop's
// own (agent.Result.Subagents), read through goal.CostOf, which the headless
// --loop prints from too.
type runCost struct {
	open   bool
	rounds int
	total  goal.Cost
}

// beginRun marks a goal or plan run as begun: its rounds are counted, and a
// turn ending now waits for the background sub-agents it started (inRun,
// read by agent.Turn.AwaitBackground from the agent's goroutine). It is set
// here rather than fixed when a turn starts because "keep going" on plan
// approval makes the turn already running the run's first round.
func (m *Model) beginRun() {
	m.runCost = runCost{open: true}
	m.inRun.Store(true)
}

// recordRoundCost prints the round that just finished, when a run is open.
func (m *Model) recordRoundCost(res agent.Result) {
	if !m.runCost.open {
		return
	}
	m.runCost.rounds++
	c := goal.CostOf(res)
	m.runCost.total = m.runCost.total.Add(c)
	m.appendLine(hintStyle.Render("  " + goal.RoundCost(m.runCost.rounds, c)))
}

// endRun ends the run, printing the total when there was more than one round
// to add up.
func (m *Model) endRun() {
	m.inRun.Store(false)
	if !m.runCost.open {
		return
	}
	if m.runCost.rounds > 1 {
		m.appendLine(hintStyle.Render("  " + goal.RunCost(m.runCost.rounds, m.runCost.total)))
	}
	m.runCost = runCost{}
}
