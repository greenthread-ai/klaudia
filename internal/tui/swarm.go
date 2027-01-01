package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// SwarmControl is the session's limit on sub-agents running at once. The
// spawner holds the figure (agent.Spawner), because every sub-agent passes
// through it whoever started it.
type SwarmControl interface {
	Parallel() int
	SetParallel(n int)
}

// swarming reports whether swarm mode is on. Called from the agent's
// goroutine as well. It applies to goal and plan runs too: each round picks
// its prompt from it (roundPrompt), and a round waits for the sub-agents it
// started (agent.Turn.AwaitBackground), which is what held it off there
// before.
func (m *Model) swarming() bool { return m.swarmOn.Load() }

// roundPrompt is the prompt for an ordinary round of a goal run (specPath) or
// a plan run: a single step, or — with swarm mode on — several independent
// ones split between sub-agents, built and tested once and committed once.
func (m *Model) roundPrompt(specPath string) string {
	if m.swarming() && m.sess != nil && m.sess.Swarm != nil {
		s := goal.Swarm{Parallel: m.sess.Swarm.Parallel(), Worktrees: worktree.Supported(m.ctx, m.sess.CWD)}
		if m.loopPlan {
			return goal.PlanSwarmIterationPrompt(m.plan.Path, s)
		}
		return goal.SwarmIterationPrompt(specPath, s)
	}
	if m.loopPlan {
		return goal.PlanIterationPrompt(m.plan.Path)
	}
	return goal.IterationPrompt(specPath)
}

// swarmCommand is /swarm: no argument reports the setting, on and off switch
// swarm mode, a number sets how many run at once for the session, and a task
// — after a number or on its own — is worked by several sub-agents at once.
func (m *Model) swarmCommand(args []string) tea.Cmd {
	if m.sess.Swarm == nil {
		m.appendLine(errStyle.Render("Sub-agents are not available in this session."))
		return nil
	}
	// "/swarm on the parser, …" is a task; only the bare word, or the word and
	// a number, is the switch.
	if len(args) > 0 && len(args) <= 2 {
		word := strings.ToLower(args[0])
		limit, isNumber := 0, true
		if len(args) == 2 {
			v, err := strconv.Atoi(args[1])
			limit, isNumber = v, err == nil
		}
		switch {
		case word == "on" && isNumber:
			if len(args) == 2 && (limit < 1 || limit > agent.MaxParallelAgents) {
				m.appendLine(errStyle.Render(fmt.Sprintf("/swarm on takes 1 to %d sub-agents.", agent.MaxParallelAgents)))
				return nil
			}
			if limit > 0 {
				m.sess.Swarm.SetParallel(limit)
			}
			m.swarmOn.Store(true)
			line := fmt.Sprintf("Swarm mode on: work that divides is split between up to %s at once, until /swarm off. "+
				"Each spends tokens of its own.", countOf(m.sess.Swarm.Parallel(), "sub-agent"))
			if m.loopRemaining > 0 || m.loopWrapUp {
				line += " This run's rounds use it from the next one."
			}
			m.appendLine(bannerStyle.Render(line))
			return nil
		case word == "off" && len(args) == 1:
			m.swarmOn.Store(false)
			m.appendLine(bannerStyle.Render("Swarm mode off. Sub-agents already running carry on."))
			return nil
		}
	}
	n, set := 0, false
	if len(args) > 0 {
		if v, err := strconv.Atoi(args[0]); err == nil {
			if v < 1 || v > agent.MaxParallelAgents {
				m.appendLine(errStyle.Render(fmt.Sprintf("/swarm takes 1 to %d sub-agents.", agent.MaxParallelAgents)))
				return nil
			}
			n, set, args = v, true, args[1:]
		}
	}
	task := strings.Join(args, " ")
	if task != "" && m.busyGuard("/swarm <task>") {
		return nil
	}
	if set {
		m.sess.Swarm.SetParallel(n)
	}
	limit := m.sess.Swarm.Parallel()
	if task == "" {
		m.appendLine(bannerStyle.Render(swarmStatus(limit, set, m.swarmOn.Load())))
		return nil
	}
	m.appendLine(bannerStyle.Render(fmt.Sprintf("Swarm: up to %s at once.", countOf(limit, "sub-agent"))))
	m.setState(stateRunning)
	return m.startTurn(swarmPrompt(limit, task, worktree.Supported(m.ctx, m.sess.CWD)))
}

func swarmStatus(limit int, set, on bool) string {
	if set {
		return fmt.Sprintf("Up to %s will run at once for the rest of this session. Each spends tokens of its own. "+
			"[subagents] parallel in ~/.klaudia/config.toml makes it the default.", countOf(limit, "sub-agent"))
	}
	state := "off"
	if on {
		state = "on"
	}
	return fmt.Sprintf("Swarm mode is %s. Up to %s run at once.\n"+
		"  /swarm on [n]       split work between them on every request, until /swarm off\n"+
		"  /swarm <n>          change that for this session (1-%d)\n"+
		"  /swarm [n] <task>   split a task between them: reading, or changes, each in\n"+
		"                      a worktree of its own and merged back (needs git)", state, countOf(limit, "sub-agent"), agent.MaxParallelAgents)
}

// swarmPrompt asks for the split. It leaves the count to the task: told to use
// exactly n, a model pads small work out to n agents. Both of the things it
// spells out come from the first live run: told "up to 5 running at once", the
// model held its sixth part back until one had reported, and it sent read-only
// sub-agents to the background, where each report cost a turn of its own.
func swarmPrompt(limit int, task string, worktrees bool) string {
	note := ""
	if !worktrees {
		note = "\n- This is not a git repository with a commit, so there are no worktrees: sub-agents that change files edit " +
			"this directory itself, one at a time, and nothing is merged or can be undone with git. Use sub-agents for the " +
			"reading, and make the changes yourself unless a part is large. Do not run git init unless asked to."
	}
	return fmt.Sprintf(`Work on this with a swarm of sub-agents:

%s

Split it into independent parts and give each to its own sub-agent. %d run at once and any more wait their turn by themselves, so launch every part now rather than holding some back. Do not pad small work out to that many, and say so if it does not divide at all.
- Launch them together, as several Agent calls in one reply. Give each a short description that names its part: the user watches those.
- Give each a complete, self-contained prompt with what to return. They cannot see this conversation or each other.
- Use Explore or Plan for reading and research, without run_in_background: they run side by side anyway, and their reports reach you together. For parts that change files use general-purpose with run_in_background, and split them so that no two touch the same files.
- When they have reported, check that the results agree, fill any gaps yourself, and give one combined answer. Account for everything they reported: say what you left out and why.`, task, limit) + note
}
