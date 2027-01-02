package goal

import "fmt"

// SwarmTaskPrompt is /swarm <task>: one task, split between sub-agents. It
// leaves the count to the task: told to use exactly n, a model pads small work
// out to n agents. Both of the things it spells out come from the first live
// run: told "up to 5 running at once", the model held its sixth part back
// until one had reported, and it sent read-only sub-agents to the background,
// where each report cost a turn of its own.
func SwarmTaskPrompt(task string, s Swarm) string {
	note := ""
	if !s.Worktrees {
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
- When they have reported, check that the results agree, fill any gaps yourself, and give one combined answer. Account for everything they reported: say what you left out and why.`, task, s.Parallel) + note
}
