package goal

import (
	"strings"
	"testing"
)

// The single-step prompts are what every run without swarm mode sends; they
// are pinned literally so that adding the swarm variants cannot drift them.
func TestSingleStepPromptsGolden(t *testing.T) {
	const wantGoal = "You are autonomously iterating toward the goal defined in SPEC.md.\n" +
		"Re-read SPEC.md now to recall the objective, acceptance criteria, and the \"## Progress\" notes from earlier iterations. Then inspect the current state of the repository (git status, git log, and run the build and tests). Choose the SINGLE most valuable next step toward satisfying the acceptance criteria, implement it, verify it (build + tests, or the spec's Verify command), and commit your work with a clear message.\n" +
		"\n" +
		"Before ending the turn, update SPEC.md and commit it: tick the checklist items you verified, and maintain a short \"## Progress\" section recording what is done, what remains, and the single best next step — so the next run (or a person) can resume from the spec alone.\n" +
		"\n" +
		"If and only if EVERY acceptance criterion is satisfied and verification passes, reply with exactly <goal-complete/> on its own line and make no further changes. Otherwise, end your turn after committing this step."
	const wantPlan = "Continue the plan the user approved, saved at PLAN.md.\n" +
		"Read it to recall the steps and which are done, then inspect the repository (git status, and the build and tests) to confirm where things stand. Do the next step that is not done, verify it, and mark it completed with TodoWrite — keep TodoWrite in step with the plan; do not edit the plan file itself.\n" +
		"\n" +
		"If and only if EVERY step is done and verified, reply with exactly <goal-complete/> on its own line. Otherwise, end your turn after this step."

	if got := IterationPrompt("SPEC.md"); got != wantGoal {
		t.Errorf("IterationPrompt drifted:\n got: %q\nwant: %q", got, wantGoal)
	}
	if got := PlanIterationPrompt("PLAN.md"); got != wantPlan {
		t.Errorf("PlanIterationPrompt drifted:\n got: %q\nwant: %q", got, wantPlan)
	}
}

func TestSwarmPromptsFallBackBelowTwo(t *testing.T) {
	for _, n := range []int{-1, 0, 1} {
		for _, wt := range []bool{false, true} {
			s := Swarm{Parallel: n, Worktrees: wt}
			if got := SwarmIterationPrompt("SPEC.md", s); got != IterationPrompt("SPEC.md") {
				t.Errorf("SwarmIterationPrompt(%+v) is not the single-step prompt:\n%s", s, got)
			}
			if got := PlanSwarmIterationPrompt("PLAN.md", s); got != PlanIterationPrompt("PLAN.md") {
				t.Errorf("PlanSwarmIterationPrompt(%+v) is not the single-step prompt:\n%s", s, got)
			}
		}
	}
}

func TestSwarmPrompts(t *testing.T) {
	type prompt struct {
		name, path, text string
		worktrees        bool
	}
	var cases []prompt
	for _, wt := range []bool{true, false} {
		s := Swarm{Parallel: 4, Worktrees: wt}
		cases = append(cases,
			prompt{"goal", "SPEC.md", SwarmIterationPrompt("SPEC.md", s), wt},
			prompt{"plan", "PLAN.md", PlanSwarmIterationPrompt("PLAN.md", s), wt},
		)
	}
	for _, c := range cases {
		name := c.name
		if c.worktrees {
			name += "/worktrees"
		} else {
			name += "/shared-tree"
		}
		t.Run(name, func(t *testing.T) {
			has := func(sub string) {
				t.Helper()
				if !strings.Contains(c.text, sub) {
					t.Errorf("prompt lacks %q:\n%s", sub, c.text)
				}
			}
			lacks := func(sub string) {
				t.Helper()
				if strings.Contains(c.text, sub) {
					t.Errorf("prompt should not contain %q:\n%s", sub, c.text)
				}
			}
			if n := strings.Count(c.text, c.path); n < 1 {
				t.Errorf("prompt does not name %s", c.path)
			}
			has("up to 4 independent steps")
			has("Do not pad the round")
			has("take only the first")
			has("is not independent")
			has("once for the whole round")
			has("Make one commit for the round")
			has("reply with exactly " + CompleteToken + " on its own line")
			lacks("SINGLE")

			if c.worktrees {
				has("general-purpose")
				has("run_in_background set to true")
				has("several Agent calls in one reply")
				has("own git worktree")
				has("no two sub-agents touch the same files")
				has("do not poll or sleep")
				has("until every sub-agent has reported")
				has("as its sub-agent finishes")
				has("Check each result as it lands")
				has("KillShell")
				has("agent_N")
				has("has not reported")
				has("resolve any merge conflict")
			} else {
				has("without run_in_background")
				has("Explore")
				has("Make the changes yourself, one step after another")
				lacks("run_in_background set to true")
				lacks("poll")
			}

			switch c.name {
			case "goal":
				has("## Progress")
				has("tick the checklist items you verified")
				has("including the spec update")
				if c.worktrees {
					has("stays unticked")
				}
			case "plan":
				has("TodoWrite")
				has("do not edit the plan file itself")
				if c.worktrees {
					has("stays not completed")
				}
			}
		})
	}
}

// The limit is the caller's, not a constant in the prose.
func TestSwarmPromptsCarryTheLimit(t *testing.T) {
	s := Swarm{Parallel: 7, Worktrees: true}
	for _, p := range []string{SwarmIterationPrompt("S", s), PlanSwarmIterationPrompt("P", s)} {
		if !strings.Contains(p, "up to 7 independent steps") || !strings.Contains(p, "at most 7") {
			t.Errorf("limit 7 missing:\n%s", p)
		}
	}
}

func TestHumanTokens(t *testing.T) {
	for _, c := range []struct {
		n    int64
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1k"},
		{1200, "1.2k"},
		{1250, "1.3k"},
		{41000, "41k"},
		{980_000, "980k"},
		{999_949, "999.9k"},
		{999_950, "1M"},
		{1_000_000, "1M"},
		{1_200_000, "1.2M"},
		{12_345_678, "12.3M"},
	} {
		if got := humanTokens(c.n); got != c.want {
			t.Errorf("humanTokens(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

func TestRoundCost(t *testing.T) {
	swarm := Cost{
		Subagents:   4,
		InputTokens: 220_000, CacheReadTokens: 980_000, OutputTokens: 41_000,
		MainInput: 210_000, MainOutput: 9_000,
	}
	if got, want := RoundCost(3, swarm),
		"round 3 · 4 sub-agents · 1.2M in (980k cached) · 41k out · main 210k in · 9k out"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}

	solo := Cost{MainInput: 60_000, MainCacheRead: 150_000, MainOutput: 9_000}
	if got, want := RoundCost(3, solo),
		"round 3 · no sub-agents · main 210k in (150k cached) · 9k out"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}

	one := Cost{Subagents: 1, InputTokens: 5_000, OutputTokens: 800, MainInput: 999, MainOutput: 12}
	if got, want := RoundCost(1, one),
		"round 1 · 1 sub-agent · 5k in · 800 out · main 999 in · 12 out"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRunCost(t *testing.T) {
	a := Cost{Subagents: 4, InputTokens: 220_000, CacheReadTokens: 980_000, OutputTokens: 41_000,
		MainInput: 210_000, MainOutput: 9_000}
	b := Cost{Subagents: 5, InputTokens: 300_000, CacheReadTokens: 900_000, OutputTokens: 39_000,
		MainInput: 40_000, MainCacheRead: 850_000, MainOutput: 31_000}
	total := a.Add(b)
	want := Cost{Subagents: 9, InputTokens: 520_000, CacheReadTokens: 1_880_000, OutputTokens: 80_000,
		MainInput: 250_000, MainCacheRead: 850_000, MainOutput: 40_000}
	if total != want {
		t.Fatalf("Add = %+v, want %+v", total, want)
	}
	if got, want := RunCost(5, total),
		"run total over 5 rounds · 9 sub-agents · 2.4M in (1.9M cached) · 80k out · main 1.1M in (850k cached) · 40k out"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got, want := RunCost(1, Cost{MainInput: 2_000, MainOutput: 300}),
		"run total over 1 round · no sub-agents · main 2k in · 300 out"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
