package cli

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/internal/skill"
	"github.com/greenthread-ai/klaudia/internal/tui"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// swarmOn is what a bare --swarm parses as.
const swarmOn = "on"

// parseSwarm reads --swarm's value: how many sub-agents may run at once, or 0
// to keep the configured limit.
func parseSwarm(v string) (int, error) {
	if v == "" || v == swarmOn {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > agent.MaxParallelAgents {
		return 0, usageErrorf("--swarm takes 1 to %d sub-agents, not %q", agent.MaxParallelAgents, v)
	}
	return n, nil
}

// swarmValueApart catches `--swarm 5`. A flag whose value is optional only
// takes one after "=", so the 5 would arrive as the prompt, and the real
// prompt after it be dropped without a word.
func swarmValueApart(swarm string, args []string) error {
	if swarm != swarmOn {
		return nil
	}
	for _, a := range args {
		if _, err := strconv.Atoi(a); err == nil {
			return usageErrorf("write --swarm=%s, with no space", a)
		}
	}
	return nil
}

// expandPrintPrompt gives a -p prompt the two slash commands that are prompts
// underneath, /swarm <task> and /<skill>, so one that works in the TUI works in
// a script. The other built-ins act on a session's screen and state, which a
// one-shot run does not have.
//
// Anything else starting with a slash goes to the model as it is: a prompt may
// well open with a path. Arguments are the rest of the prompt, line breaks
// included, since that is where piped stdin is.
func expandPrintPrompt(p string, skills []skill.Skill, swarm tui.SwarmControl, worktrees bool, notes io.Writer) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return p, nil
	}
	name, args := cutWord(p[1:])
	if name == "swarm" {
		limit, task := "", args
		if first, rest := cutWord(args); first != "" {
			if _, err := strconv.Atoi(first); err == nil {
				limit, task = first, rest
			}
		}
		word, rest := cutWord(task)
		_, numErr := strconv.Atoi(rest)
		isSwitch := limit == "" && (word == "on" || word == "off") && (rest == "" || numErr == nil)
		if task == "" || isSwitch {
			return "", usageErrorf("/swarm needs a task here: -p \"/swarm <task>\". --swarm turns swarm mode on for the run")
		}
		if limit != "" {
			n, err := strconv.Atoi(limit)
			if err != nil || n < 1 || n > agent.MaxParallelAgents {
				return "", usageErrorf("/swarm takes 1 to %d sub-agents", agent.MaxParallelAgents)
			}
			swarm.SetParallel(n)
		}
		return goal.SwarmTaskPrompt(task, goal.Swarm{Parallel: swarm.Parallel(), Worktrees: worktrees}), nil
	}
	for _, sk := range skills {
		if sk.Name == name {
			fmt.Fprintln(notes, "Running skill /"+sk.Name)
			return sk.Render(args), nil
		}
	}
	return p, nil
}

// cutWord splits s at its first white space, trimming the rest.
func cutWord(s string) (word, rest string) {
	if i := strings.IndexAny(s, " \t\r\n"); i >= 0 {
		return s[:i], strings.TrimSpace(s[i:])
	}
	return s, ""
}
