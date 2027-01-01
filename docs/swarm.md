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
- **It is paused during `/goal run` and `/plan run`**, and says so. An iteration
  is asked for the single next step, and the next one starts without waiting for
  background sub-agents, which would still be changing files. Making those runs
  wait comes first.
- `/swarm <task>` still swarms one task, on or off. It is a field on
  `agent.Turn`; only the TUI sets it.

## Running out of turns

A sub-agent stops at 50 turns (`--max-turns` when that is set). It then gets one
more request to write its report, and no tool it asks for there is run.
**Measured** before this: one part of a live swarm spent 50 turns and 1.43M
input tokens and returned nothing, because it was cut off straight after a
batch of tools. The usage on each result now says how much was read from cache.

## No approval prompts

Sub-agents are given `hostgate.HeadlessApprover`, which answers by itself, so
several at once cannot compete for the TUI's one prompt. An approver that asks
a person must queue its questions before it is given to a `Spawner`.

## Not done

- A cheaper model for research sub-agents.
- Opening or stopping one foreground sub-agent from the panel. `/stopjob
  agent_N` stops a background one.
