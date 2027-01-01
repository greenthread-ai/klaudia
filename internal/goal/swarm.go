package goal

import "strconv"

// Swarm is how a run's rounds may fan out. With Parallel < 2 a round is the
// single-step round of IterationPrompt / PlanIterationPrompt, word for word.
//
// Worktrees says whether sub-agents get their own git checkouts. Without them
// every sub-agent writes into the one working tree the round is committing
// from, so the prompt uses them for reading only and keeps the edits serial.
type Swarm struct {
	// Parallel is the most independent steps one round may take.
	Parallel int
	// Worktrees is true when each sub-agent works in its own git worktree and
	// is merged back when it finishes.
	Worktrees bool
}

// SwarmIterationPrompt is IterationPrompt for a round that may take up to
// s.Parallel independent steps. The framing — re-read the spec, inspect the
// repository, keep the spec's Progress section, the completion rule — is the
// single-step prompt's; only the choice of work and how it is carried out
// differ. The round still verifies and commits once, after every sub-agent
// has reported: the loop delivers each background result as it lands and
// keeps the round open until the last one, so the model is told to check
// each as it arrives, to stop a stuck one, and not to poll for them.
func SwarmIterationPrompt(specPath string, s Swarm) string {
	if s.Parallel < 2 {
		return IterationPrompt(specPath)
	}
	verify := "run the build and the tests once for the whole round (or the spec's Verify command), " +
		"and fix what fails. "
	record := "update " + specPath + ": tick the checklist items you verified, and maintain a short " +
		"\"## Progress\" section recording what is done, what remains, and the best next steps — so the " +
		"next run (or a person) can resume from the spec alone. "
	commit := "Make one commit for the round, including the spec update, with a clear message.\n\n"

	var work string
	if s.Worktrees {
		work = delegate(s.Parallel) + deliveredNote +
			"Do not tick a step for work whose sub-agent has not reported, and do not update " + specPath +
			" or commit until every sub-agent has reported. " +
			"When they have all reported, resolve any merge conflict. Then " + verify +
			"Then " + record + "A step whose sub-agent failed or was stopped stays unticked, and the Progress " +
			"section says what went wrong. " + commit
	} else {
		work = readOnly +
			"When the changes are in, " + verify + "Then " + record + commit
	}

	return "You are autonomously iterating toward the goal defined in " + specPath + ".\n" +
		"Re-read " + specPath + " now to recall the objective, acceptance criteria, and the " +
		"\"## Progress\" notes from earlier iterations. Then inspect the current state of the " +
		"repository (git status, git log, and run the build and tests).\n\n" +
		choose(s.Parallel, "toward satisfying the acceptance criteria") +
		work +
		"If and only if EVERY acceptance criterion is satisfied and verification passes, reply with " +
		"exactly " + CompleteToken + " on its own line and make no further changes. Otherwise, end " +
		"your turn after committing this round."
}

// PlanSwarmIterationPrompt is PlanIterationPrompt for a round that may take up
// to s.Parallel independent steps. As with the single-step prompt, progress is
// recorded with TodoWrite and the plan file is not edited.
func PlanSwarmIterationPrompt(planPath string, s Swarm) string {
	if s.Parallel < 2 {
		return PlanIterationPrompt(planPath)
	}
	verify := "run the build and the tests once for the whole round, and fix what fails. "
	record := "mark the steps you verified completed with TodoWrite — keep TodoWrite in step with the " +
		"plan; do not edit the plan file itself. "
	commit := "Make one commit for the round's work, with a clear message.\n\n"

	var work string
	if s.Worktrees {
		work = delegate(s.Parallel) + deliveredNote +
			"Do not mark a step completed for work whose sub-agent has not reported, and do not commit " +
			"until every sub-agent has reported. " +
			"When they have all reported, resolve any merge conflict. Then " + verify +
			"Then " + record + "A step whose sub-agent failed or was stopped stays not completed. " + commit
	} else {
		work = readOnly +
			"When the changes are in, " + verify + "Then " + record + commit
	}

	return "Continue the plan the user approved, saved at " + planPath + ".\n" +
		"Read it to recall the steps and which are done, then inspect the repository (git status, " +
		"and the build and tests) to confirm where things stand.\n\n" +
		choose(s.Parallel, "in the plan") +
		work +
		"If and only if EVERY step is done and verified, reply with exactly " + CompleteToken +
		" on its own line. Otherwise, end your turn after this round."
}

// choose is the step-choice paragraph both swarm prompts share.
func choose(n int, toward string) string {
	return "This round may take more than one step. Choose up to " + strconv.Itoa(n) +
		" independent steps " + toward + " that are not done yet, the most valuable first. Do not pad " +
		"the round: if the remaining steps depend on each other, take only the first. A step that a " +
		"sub-agent cannot do without another step's output is not independent.\n\n"
}

// delegate is how the steps are handed out when sub-agents have worktrees.
func delegate(n int) string {
	return "If you chose one step, do it yourself. Otherwise give each step to its own general-purpose " +
		"sub-agent with run_in_background set to true, and launch them together: several Agent calls in " +
		"one reply, at most " + strconv.Itoa(n) + ". Make each prompt complete in itself — the sub-agent " +
		"has not seen this conversation — saying what to change, how to verify its part, and what to " +
		"report back. Split the work so that no two sub-agents touch the same files. Each sub-agent works " +
		"in its own git worktree, and its changes are merged back into this one when it finishes; a " +
		"merge conflict is reported in its result.\n\n"
}

// deliveredNote tells the model the loop hands it background results itself,
// one as each sub-agent finishes (several in one message when they finish
// together), and that the round stays open until the last has reported — so
// it checks each as it lands, stops a stuck one, and neither polls nor ends
// the round early.
const deliveredNote = "Then wait for their results. Each is delivered to you as a message as its " +
	"sub-agent finishes, while the others are still working, and the round stays open until every " +
	"sub-agent has reported, so do not poll or sleep. Check each result as it lands: read what the " +
	"sub-agent changed and run its part's checks. If one is stuck — going in circles, or far past what " +
	"its step should take — stop it with KillShell and its agent id (agent_N); it then reports as " +
	"stopped, with whatever it had done.\n\n"

// readOnly is the round without worktrees: parallel reading, serial edits.
const readOnly = "Sub-agents would all share this one working tree, so do not give them changes to make. " +
	"Use them only to read and research in parallel: Explore sub-agents, launched together as several " +
	"Agent calls in one reply, without run_in_background. Make the changes yourself, one step after " +
	"another.\n\n"
