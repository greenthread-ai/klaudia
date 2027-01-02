# Sub-agents at once

How several sub-agents run together, and why it is limited the way it is.

## What was wrong

**Measured** (2026-12-31, 31 recorded sessions of 20 or more tool calls): 161
of 29,871 calls started a sub-agent, and 31 replies launched more than one. 29
of those 31 were foreground launches, and foreground sub-agents ran one after
another: `Agent` had never opted in to concurrent dispatch, though
`docs/roadmap.md` said it had. Background ones did run together, with no limit.

Opting in would not have been enough. A concurrent group's events are delivered
in call order, with everything but the first call held back until the ones
before it finish. For three Reads that is a few milliseconds. For three
sub-agents it is most of the time anyone wants to watch them.

## What runs together

- **Read-only types (Explore, Plan)** launched in one reply. `Agent` answers
  per call (`tool.ConcurrencySafeCall`), from the type.
- **Anything in the background**, as before.
- **Not foreground sub-agents that write.** Each works in its own checkout and
  its changes are applied when it finishes. The next should start from them.

Each that writes has a git worktree and its changes are merged back, one at a
time (`docs/working-tree.md`), so several can run at once in the background.

**Measured** (2027-01-01): of three launched in one reply, two usually failed to
get a worktree and edited the shared directory instead. The name was the time
to the second, looked up and then created. It is now claimed by creating it,
and checkouts are made one at a time.

**Without git there are no worktrees**, nor in a repository with no commit.
Those sub-agents used to edit the one directory together, and only the progress
line hinted at it. Now they take turns (`sharedTree` in the `Spawner`), each
result says its changes were made in place, and the `Agent` description and the
`/swarm` prompt say so beforehand. Reading still runs side by side. Setting
`[subagents] worktree = false` is a choice to share, and is left alone.

**A worktree does not isolate `git stash`.** The list is one ref for the whole
repository. **Measured** (2027-01-02): in a swarm, one fixer popped another's
stash and had to put it back. Both were in worktrees the lead had made by hand,
so the rule goes by who is calling: a sub-agent's Bash refuses any stash
command that changes the list or reads "the latest" from it
(`trust.UsesSharedStash`) and names the alternatives. A stash inside a script
it runs is not seen. The main agent may still stash.

In bypass mode the read-only types are not held to it, but they still run
together: the type decides, and their prompts still tell them not to write.

`dispatchAgents` announces the calls in order, each before the next starts, and
then sends events as they happen. A consumer matches progress and results by
`tool_use_id`; results can arrive in any order. The model still gets them in
the order it asked. None of this is provider-specific: it happens above the
provider interface.

## The limit

Five at once, foreground and background together. It lives in the `Spawner`
(`pkg/agent/slots.go`) because every sub-agent goes through it, whichever way
it was started. The rest queue in order and their rows say so.

- `[subagents] parallel` sets the default, 1 to 16. A project's config may
  lower it but not raise it, because the tokens are the user's.
- `/swarm <n>` changes it for the session, mid-turn included. Lowering it stops
  nothing that is running.

**Assumed:** five, and the ceiling of sixteen. Neither has been measured against
a provider's rate limits.

**On a busy machine, starts are 3 seconds apart** (`pkg/agent/stagger.go`), for
sub-agents that get a worktree. Busy is a one-minute load of at least one per
core. A user asked for it, since a swarm's first act is often the same build
several times over. **Measured** (2027-01-02, 8 cores, already loaded): four
identical cold Go builds took 119 s and 145 s started together, 84 s and 78 s
started 3 s apart, in alternating runs; one alone took 20 s. **Assumed:** that
it carries over to real sub-agents, whose builds already drift apart as their
models think, and that 3 s is a good gap; no other was tried.

A foreground sub-agent waits if background ones hold every slot. Sub-agents
cannot start their own, so nothing holds a slot while waiting for another.

## `/swarm <task>`

A prompt, not a separate mode: it asks the model to split the task, launch the
parts in one reply, and combine what comes back, without padding small work out
to the limit. **Measured** on the first live run (Opus 5.5, six parts, limit
five): told "up to 5 running at once", the model held the sixth part back, and
it put read-only sub-agents in the background, where each report costs a turn.
The prompt now says that extra parts queue and that read-only ones belong in
the foreground. **Measured** on a later one (five-part audit): two findings
from the sub-agents' reports were in neither the answer nor its list of dropped
ones, so the prompt now asks for everything reported to be accounted for.

The banner mentions `/swarm` in a git project of 300 or more tracked files, at
most three times per machine, and not where it has already been used. The file
count is a guess at where a sub-agent costs less than reading things directly.

## Swarm mode: `/swarm on`

The same request, standing: the model splits whatever divides, on every turn,
until `/swarm off`. `/swarm on 3` sets the limit as well. Off by default, because
it spends tokens, and in the status line while it is on.

- **It is a note in the conversation** (`pkg/agent/swarmmode.go`), added when
  the setting changes, as the permission mode is. The system prompt does not
  move, so nothing is lost from the cache or from earlier reasoning. A resume
  reads the setting back from the conversation; a compaction or `/clear` has it
  told again.
- **Plan mode** gets read-only sub-agents for the research, one plan written by
  the main agent, and the independent steps marked in it.
- **It applies to `/goal run` and `/plan run`** (below). Until a round waited
  for its sub-agents it was paused there, because the next round would have
  started on a tree they were still changing.
- `/swarm <task>` still swarms one task, on or off. It is a field on
  `agent.Turn`; only the TUI sets it.

## Rounds wait for their sub-agents

A round of a goal or plan run — one turn of the loop — does not end while
background sub-agents it started are still running. Their results reach the
model inside the round, before it ticks anything, commits, or hands over to the
next one. This holds with swarm mode off too (the model may background a
sub-agent on its own), and in the headless `--loop` and `-p` as well as the
TUI.

It lives in the loop, not in a frontend: `agent.Turn.AwaitBackground`, a
predicate the loop asks **when the turn is about to end**, not when it starts.
Approving a plan with "keep going" makes the turn already running — the one
that called `ExitPlanMode` — the run's first round; with a value fixed at the
start, that round did not wait, and the second started under its sub-agents.
The TUI answers from whether a run is on (`inRun`, set when a run begins and
cleared when it ends); the headless `--loop` and `-p` always answer yes.

- **The turn claims what it starts.** Whenever the predicate is set, the loop
  wraps the turn's background runner in a `BackgroundClaim`
  (`pkg/agent/background.go`), so "the sub-agents this round started" is known
  exactly, not guessed from the running list — including ones started before
  the turn became a round. Whether a finishing run goes to the claim or to the
  owner's `onDone` is decided under the runner's lock, so neither both nor
  neither get it. When the predicate says no at the end, the claim is released
  and the runs report through the owner as if never held.
- **Delivery, as each one finishes.** A run that finishes while the round
  works goes in at the next poll point, with the same `<background-agent>`
  framing a frontend uses. A reply with no tool calls while some are still
  going does not end the turn: the loop emits a notice naming the ones still
  running, waits for the **first** to finish, and makes the next request with
  its result — the rest keep working. Until this, that wait was for the last
  of them: measured, three results sat for up to seven minutes behind a
  fourth, where the model could have checked them. Results that land together
  share one request: after the first arrival the wait collects for
  `awaitCoalesce` (2 s), or until nothing is left running, so three siblings
  finishing at once cost one request, not three. The round still ends only
  when every claimed run has reported; the notice is repeated only when the
  set still running changes. At `--max-turns` there is no request left to
  carry a partial set, so that wait is still for all of them before they are
  recorded (`awaitClaimed`'s `untilIdle`).
- **The user is heard during the wait.** Something typed while the round
  waits goes to the model within `awaitPoll` (250 ms — `Interject` is a poll,
  not a signal), as its own request; the round does not end, and if the reply
  has no tool calls it goes back to waiting. Before this a correction sat
  unread until the last sub-agent finished, which could be many minutes.
- **The owner still hears.** `onDone` fires for a claimed run with
  `Delivered` set, so the TUI prints it finishing and does not queue it again.
- **Stopping.** Esc and `/goal stop` cancel the turn's context, which ends the
  wait at once; the claim is released, and the sub-agents carry on and report
  through the owner's route as before (`/stopjob agent_N` stops one). A user
  halt skips the wait the same way. Stopping the loop is not stopping its
  sub-agents: they are in worktrees, and their work merges when they finish.
  The model can stop one too: `KillShell` takes an `agent_N` id for a run this
  conversation started (`tool.BackgroundStopper`, `pkg/tool/stopper.go`). A
  stopped run still reports, as "stopped" with what it had, so the round's
  accounting holds and its step stays unticked. The swarm prompts tell the
  lead to check each result as it lands, stop one that is stuck, and tick or
  commit nothing whose sub-agent has not reported.
- Ordinary interactive turns answer no, and keep talking while a background
  sub-agent works.

## Swarm rounds

With swarm mode on, a round takes `goal.SwarmIterationPrompt` (or
`PlanSwarmIterationPrompt`) instead of the single-step prompt: choose up to the
limit of independent steps — not padded, and only the first if they depend on
each other — give each to a background general-purpose sub-agent in one reply,
wait for all of them, resolve conflicts, run the build and tests **once**, tick
what was verified and make **one** commit. Without worktrees the sub-agents
only read and research, and the main agent makes the changes. Each round picks
its prompt afresh, so `/swarm on` mid-run applies from the next round. With
swarm mode off the single-step prompt is byte-for-byte what it was (pinned by
`TestSingleStepPromptsGolden`). The headless `--loop` takes the
single-step prompt unless it was given `--swarm`.

## Without the TUI: `--swarm`

`/swarm` is a TUI command, so until 2027-01-02 a script had no way to ask for
any of this, though `-p` and `--loop` could already run sub-agents and wait for
them. `--swarm` is swarm mode for the whole run, with `-p`, `--loop` (whose
rounds become swarm rounds) and `--input-format stream-json`. `--swarm=N` also
sets the limit. Off by default, for the tokens.

- **The value needs the `=`.** `--swarm 5 "task"` would run the prompt `5` and
  drop the task, so a bare number beside `--swarm` is a usage error.
- **`-p "/swarm [n] <task>"`** is the one-task form, with the prompt the TUI
  uses (`goal.SwarmTaskPrompt`). `/<skill>` is expanded as well. The other
  built-ins act on a session's screen or state and are sent to the model as
  text, as is any other prompt that starts with a slash: it may be a path.
- **Not in the TUI or ACP.** The TUI has `/swarm on`; ACP keeps sub-agents in
  the foreground. Both refuse the flag rather than ignore it.

## What a round cost

Every round prints one line — sub-agents used and their tokens, then the main
loop's — and a run of more than one round ends with the total:

```
round 3 · 4 sub-agents · 1.2M in (980k cached) · 41k out · main 220k in (150k cached) · 9k out
run total over 5 rounds · 9 sub-agents · …
```

The count is kept in the loop: each finished sub-agent adds its `Result`
(its own sub-agents included) to the ledger of the turn that started it, which
becomes `agent.Result.Subagents`. Background runs get the ledger through the
turn's runner, because their context is the runner's and not the turn's. A
background sub-agent the turn did not wait for is not in it. The TUI and the
headless `--loop` both format it through `goal.CostOf` and `goal.RoundCost`, so
the two frontends cannot disagree.

## Running out of turns

A sub-agent that can change files stops at 100 turns, and one that only reads
(Explore, Plan) at 50; `--max-turns`, when set, replaces both (`turnLimit` in
`pkg/agent/spawner.go`). Up to v0.14.1 both had 50. **Measured** over 57
recorded background runs: 6 of the 22 that changed files used 45 turns or more,
against 2 of the 35 that did not, and all four that built sub-agent recovery
used 48 to 50. Work cut at the limit goes to a fresh sub-agent that has to read
everything again. **Assumed:** that 100 is enough, and that the longer runs
cost less than those restarts.

At its limit a sub-agent gets one more request to write its report, and no tool it asks for there is run.
**Measured** before this: one part of a live swarm spent 50 turns and 1.43M
input tokens and returned nothing, because it was cut off straight after a
batch of tools. The usage on each result now says how much was read from cache.

That wrap-up came too late to save anything: **measured** in a later session,
three of seven writing sub-agents stopped at the limit with their work
uncommitted, two straight after a test failure they had no turns left to read.
So a sub-agent is now counted down, in the conversation and not in the system
prompt (`pkg/agent/outofturns.go`).

- **Warning.** With a fifth of its turns left — 20 of 100, 10 of 50, never
  fewer than three — the message carrying its tool results gets a `# Turns running out`
  note: how many are left, reach a safe state, save (commit only if its task
  asked for that), start nothing it cannot finish, and leave turns for the
  handover. A budget large enough to be warned that early gets one last call
  at two turns left. Thresholds are crossed rather than hit, since a turn spent
  waiting for background sub-agents has no tool batch to carry a note. A
  sub-agent in a worktree of its own is told something different about saving:
  its changes go back to the lead uncommitted when it stops, and commits made
  there are not carried over (`docs/working-tree.md`), so it is told not to
  spend turns committing, and to say in its report if a commit was asked for —
  the lead's note then tells the lead to make it.
- **Handover.** The wrap-up asks for the final report as a handover another
  agent could pick up cold: done, not done, where the work is (branch,
  worktree, uncommitted files or commits), the exact failing command and its
  output, and the next step. In a worktree, "where" is which files it changed,
  and what a commit contained rather than its hash, which will name nothing.
- **The lead's note.** A stopped sub-agent's result opens by saying its work
  is unfinished, that the report is its handover, and that the lead can finish
  it or give the handover to a fresh sub-agent; nothing is started
  automatically. When the sub-agent had a worktree, its files have already
  been merged (or left there on conflict), and the note points at the
  `[Working tree: …]` line for where they are now.
- The main loop is not counted down: the user is watching it.

## What a sub-agent changed

The finish summary reports only the checks made after the last edit, so a
sub-agent's merge has to count as one — before this a test run from before any
code existed outranked every later pass, and a successful swarm run ended with
"✗ tests failed". The loop records what each sub-agent changed in the caller's
tree (`pkg/agent/subagentchanges.go`): the files merged from its worktree
(`AdoptResult.Applied`, conflicted files excluded), or on a shared tree the
files its own successful Write, Edit and NotebookEdit calls changed. A
foreground one's list is on its tool result as `Data["subagent_changed"]`
(`agent.DataSubagentChanged`), a background one's on `BackgroundTask.Changed`;
the TUI counts either as an edit at the moment it arrives and adds the files
to the turn's. A sub-agent that changed nothing — read-only, or nothing to do
— reports nothing and cannot hide a real failure. A shared-tree sub-agent's
Bash writes are not seen: with no merge there is nothing to read them from.

## No approval prompts

Sub-agents are given `hostgate.HeadlessApprover`, which answers by itself, so
several at once cannot compete for the TUI's one prompt. An approver that asks
a person must queue its questions before it is given to a `Spawner`.

## Not done

- A cheaper model for research sub-agents.
- Opening or stopping one foreground sub-agent from the panel. `/stopjob
  agent_N` (or the model's `KillShell agent_N`) stops a background one.
