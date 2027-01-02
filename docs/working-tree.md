# Your changes, Klaudia's changes, and undo

A working tree is a shared surface. You have two files half-edited before
Klaudia starts; it touches four more; while it works you fix a typo in a third.
Afterwards `git status` cannot tell those apart — which is how an undo eats an
afternoon and how a commit message ends up describing a third of its own diff.

## Ownership

Klaudia tracks three facts, all cheap:

- **What was already dirty** when the session began, captured once at startup.
- **What it wrote**, recorded when each write completes.
- **Whether anything moved underneath it** — a size and mtime stamp taken after
  each write, so an edit you make in another window is noticed.

`/changes` renders the split:

```
Working tree

Your existing changes
  M src/config.ts

Klaudia
  M src/auth/session.ts
  M test/auth/session.test.ts

Both
  M shared.go
  changed by Klaudia and by you — undo will not touch these
```

**Both** is the interesting category. A file Klaudia wrote that was already
dirty, or that you edited afterwards, belongs to neither alone. Klaudia cannot
merge the two changes, but it can refuse to pretend they are not there.

## `/commit`

Stages only Klaudia-owned files, lists what it is leaving out, and — if you
staged something yourself — commits exactly that and adds nothing on top. An
explicit `git add` is a statement about what belongs in the commit; overriding
it would be the same mistake as `git add -A` in the other direction.

Shared files are deliberately excluded. Sweeping your edit into a commit
describing Klaudia's work is precisely the bug this replaced.

`/commit <message>` uses your message. A bare `/commit` has the model draft
one from the diff of exactly what will be committed, the repository's recent
subjects (so it follows house style) and your last request. That is a single
call outside the conversation, so it adds nothing to the history. The draft
is shown and still needs your y; `n` and `/commit <message>` writes your own.

## `/undo`

**The one guarantee: undo cannot destroy work you did.** Everything else — how
far back it goes, how clever it is about hunks — is secondary, because an undo
that occasionally eats an afternoon is worse than no undo at all.

Before a turn writes a file, Klaudia stores the current contents as a git blob:

```
git hash-object -w -- path
```

That is a plain object write. It does not touch the index, does not touch HEAD,
creates no stash entry, and is invisible to `git status`. Your staging area is
exactly as you left it.

A stash would have been simpler and is wrong: it moves the *whole* working tree
including your unrelated edits, and popping it later can conflict. The index is
wrong for the same reason — it is yours.

`/undo` shows the plan before doing anything, including the equivalent commands:

```
Undo: "fix the refresh-token race"
  restore  src/auth/session.ts
  delete   src/auth/session.test.ts  (Klaudia created it)

Leaving alone — you changed these too:
  · shared.go

Equivalent by hand:
  git cat-file -p a1b2c3d4 > src/auth/session.ts
```

Undo is per turn, not per write: several edits to one file restore to the state
before the turn began. The stack holds ten; deeper history is what git is for.

Outside a git repository there is no object database, so nothing is undoable —
and Klaudia says so rather than pretending.

## Sub-agents get a checkout of their own

Two sub-agents editing one working tree is not a race in the usual sense. No
file is corrupted and nothing reports an error: one writes a file, the other
reads a half-finished version and reasons about it, a third rewrites the first
one's edit, and every step succeeds. The alternative is running children one at
a time, which is the thing concurrency was for.

So a sub-agent whose toolset can write — anything holding Write, Edit,
NotebookEdit or Bash, and not running read-only — is given its own `git
worktree` (under the config root, `~/.klaudia` by default):

```
~/.klaudia/worktrees/<project>/<agent-type>-<timestamp>/
```

Not inside the project. A checkout under the project root is walked by the
parent's own Glob and Grep, so the model finds two of every file and reads a
copy of the code it is editing.

Explore and Plan do not get one. They hold Bash, but they run in plan mode
(`subagent.Type.Mode`), so nothing they run can write and there is nothing to
isolate them from — and their entire output is paths, which a checkout would
make wrong. (Under `bypassPermissions` plan mode does not bind them, so they
are given a checkout like any writer.)

### It holds your uncommitted work, not HEAD

`git worktree add <dir> HEAD` on its own would hand the child the last commit:
the one state nobody asked about. A child told to "test the function I just
wrote" would look at a tree without it and report, convincingly, that there is
no such function.

The checkout is therefore seeded with the tracked delta (`git diff HEAD`,
staged and unstaged together) and the untracked, non-ignored files, and that
state is committed on the checkout's detached HEAD as the baseline the child's
work is measured against. The commit skips hooks and signing: a repository's
pre-commit hook is aimed at the user's commits, and running their linter every
time a sub-agent spawns is a side effect nobody asked for.

**Ignored files are not copied.** `node_modules`, `target/`, `.venv` — build
output is what makes a copy expensive, and a tree that builds is a different
promise from a tree that matches. The consequence is real and worth knowing: a
child that must run an install step before it can test will pay for it, or
fail. Two settings answer that, and `[subagents] worktree = false` is for a
project they do not suit.

**`[subagents] copy` names the ones worth having.**

```toml
[subagents]
copy = ["node_modules", "packages/*/node_modules", "target"]

[[hooks]]                    # optional: fill them once, before the first worktree
event = "WorktreeSetup"
command = "npm ci"
```

- **Copied, not linked**, so two builds do not write into one folder. macOS
  clones on APFS, and Linux on Btrfs and XFS, so the blocks are shared until
  one side changes; elsewhere it is a full copy, in time and in disk, for each
  sub-agent. **Measured** once (APFS, 20,000 files, 391 MB): 11.5 s cloning
  file by file against 29.5 s copying. Klaudia clones the folder in one call,
  which was not timed.
- **Times are kept**, because build tools judge freshness by them. A tool that
  records absolute paths (CMake's cache, a Python venv's scripts) may still
  rebuild or point at the original. Absolute links into the project are pointed
  at the worktree.
- **Paths stay inside the project**: no `..`, no symbolic links, nothing of
  git's. A project's config may therefore set it. What could not be copied is
  said in the sub-agent's progress and stops nothing.
- The setup command is a hook, and not a setting of its own, so a
  repository's takes the approval hooks already have (`docs/hooks.md`).
- Nothing copied comes back: it is ignored, so it is not part of the change.

### Coming back

When the child finishes, its work is diffed against the baseline and applied to
your tree with `git apply` — which touches files and not the index, the same
reason `/undo` writes loose objects instead of stashing. Your staging area is
exactly as you left it.

`git apply` is all-or-nothing, and that is the behaviour worth having: a patch
that no longer fits is one whose file changed underneath us. It is then retried
file by file, so one collision does not discard four good files, and what did
not fit is reported to both you and the model:

```
[Working tree: 3 files applied to the working tree; 1 file NOT applied
 (changed meanwhile): internal/api/client.go. The sub-agent's versions of
 those files are in ~/.klaudia/worktrees/…]
```

The model is told because it has to be: it asked a child to change files, and
a silent conflict would have it carry on describing work that is not there.
The checkout survives when anything conflicted — it holds the only copy of that
version — and is removed when everything landed.

Adoption is serialised per repository. Two children finishing at the same
instant would otherwise each read, compute and write the same file, and the
loser's version could land on top of the winner's with neither reporting a
conflict: the precise failure the feature exists to remove. Measured, not
assumed — without the lock, two concurrent adoptions of one file reported
success twice and kept one version.

### A project in a subdirectory

A checkout mirrors the whole working tree, so repository-wide work runs at
the working tree's top (`Tree.Top`), not at `Root`: seeding, applying the
child's changes, and mapping paths back (`Rewrite`, `Origin`). From a
subdirectory, `git apply` silently skips every path outside it (exit 0, the
change simply lost), and `ls-files` lists paths relative to it, which put the
parent's untracked files at the wrong place in the checkout. Measured with
git directly, then pinned by
`TestASubdirectoryProjectSeedsAndAdoptsTheWholeTree`. Released versions lose
work this way (confirmed on v0.13.0: two files changed, both reported
applied, one lost). `Top` is spelled the way `Root` is (`/var/…`, not git's
resolved `/private/var/…`), because the lead's paths are — but only when,
with symlinks resolved, that spelling is the top git reported
(`chooseTop`). Walking a path up as text is not walking the directory up.
With `/tmp/other/link` → `/tmp/repo/sub`, the spelled top of
`/tmp/other/link` is `/tmp/other`, an unrelated folder, and Adopt wrote the
child's change into it (found by the maintainer, with that folder a
repository of its own). Then git's top is used, and `Tree.Project` names the
project as the lead spells it, so relocation maps `/tmp/other/link/…` onto
the project's place in the checkout and `Rewrite` maps it back. `Ignored`
resolves a path before asking git, because one spelled through such a link
is outside the repository as git sees it.

The child starts at the project's place in its checkout (`Tree.WorkDir`,
`startDir` in the spawner), fresh or resumed, so a relative path from the
lead names the same file in both. Before, it started at the checkout's top,
where `made.txt` meant the repository's top and `../x` left the checkout
altogether. The whole checkout is still its workspace. Its tools get it as
`tool.Context.WorkspaceRoot`, and Bash hands it to the OS sandbox as a write
root (`sandbox.Request.WriteRoots`; a container mounts it in place of the
working directory, and a restarted job keeps it). Trust zones need nothing
new: the checkout is under `$HOME`, which classifies the same inside the
subdirectory and out. The run record's `Worktree` stays the checkout's top,
because merge and discard work on the whole checkout.

A subdirectory with nothing tracked in it has no directory in the checkout
git makes, so `New` and `Open` create it. A git-ignored one cannot be carried
at all: nothing written there would ever be seen to change, so none of it
would come back. `New` refuses it, and the sub-agent works in the project
itself, as a writer without a worktree does.

### When the child fails

A failed or interrupted sub-agent keeps its checkout, and the error says where
it is. Half a change applied to your tree is the outcome isolation exists to
prevent, and nobody has looked at what that child left behind.

Checkouts older than seven days are cleared lazily, the next time one is
created — but only one with nothing to lose. It used to be every checkout that
age, so the work in a failed, interrupted or conflicted child's checkout, which
never reached your tree, was deleted a week later. Now each checkout has an
owner record beside it (`<checkout>.owner`: the owning process and the baseline
commit; beside, not inside, where it would read as a change), and a checkout
is cleared only when all three are known: its owner is not running (a live one,
another Klaudia included, is still using it), HEAD is still the baseline, and
`git status` shows nothing, untracked files included. Anything that cannot be
determined — no owner record (checkouts made before there were records), no
baseline in it, a process whose liveness cannot be checked (Windows), git
unable to read the checkout — keeps it: a directory left behind is only disk.
An empty reservation git never filled is removed.

### Finding it again

A checkout kept that way used to be remembered by nothing. The assistant
message that launches a sub-agent is recorded only once its tools finish, so a
process killed mid-agent left no trace in the transcript. **Measured:** after a
`kill -9` mid-agent, a resume told not to redo anything launched the whole job
again and then said it had redone nothing.

So every run is recorded on its own, when it starts and when it ends
(`internal/agentrun`, behind `agent.RunRecorder`). It goes in
`~/.klaudia/agents/<session>.jsonl`, one synced line per event. The directory
is 0700 and the files 0600, because the record holds prompts. A start line
holds the run id, session, tool_use id, type, description, task, worktree and
baseline. An end line holds how the run ended, with the error text if there is
one. A checkout a record points to carries a `<checkout>.run` mark, and the
stale-checkout prune keeps it until the run is resolved.

A run is **unfinished** when its work or its answer is something you do not
have:

- it never ended (a crash or a kill);
- it failed (an API error such as running out of credit, or a panic);
- Klaudia exiting cut it off;
- it was stopped on purpose (Esc, `/stopjob`, the lead's `KillShell`) with
  changes or commits in its checkout;
- it conflicted, or its merge failed: its versions exist only in its checkout.

A run that reached its turn limit is *finished*: its changes were merged and
its handover delivered. So is one stopped on purpose that left nothing to
keep — no checkout, or one with no changes and no commits. The store decides
that when the run ends (`agent.RunStopped`), since only it looks in the
checkout. A read-only run has no checkout. If it did not finish, its answer
never arrived, but there is nothing to merge or discard.

A run stays unfinished until you resolve it: merged, discarded, dismissed (a
read-only run), or continued. The Agent tool's `resume: <run id>` continues
one in its own checkout, with its own task and a note that the checkout
already holds its earlier work. "Leave for now" keeps it unfinished but quiet.

**Acting on a run is one exclusive step.** A picker shows what was true when
it was drawn, and a run listed in one window may be continued from another
before the user chooses. So Merge, Discard and a `resume` each take an act
lock on the record (`act.lock`: a flock, or a pid file where there is none),
re-read the run inside it, and refuse, saying why, if by then the run:

- was merged, discarded, dismissed or continued (naming the continuing run);
- finished;
- is still running here, or its session is open in another Klaudia;
- has its checkout in use by a live run, in this process or another.

A `resume` records its claim inside that same step, before the continuation
waits for a slot. Two windows therefore cannot both pass the check. A claim
whose continuation never starts is given back (`UnclaimRun`). A claim left by
a process that died before its continuation started counts for nothing.

**Only Klaudia's own checkouts are deleted.** A record can name any path.
`worktree.Managed` accepts only a direct child of
`~/.klaudia/worktrees/<project>/`, with symlinks resolved. `worktree.Open`
also requires the checkout and the project to share git's common dir: the
one thing every working tree of a repository has in common. Path containment
is not used, because the common dir names the main checkout (or a bare
repository, or a separate git dir), not the project. A project that is a
linked worktree, nested in the main checkout or beside it, would otherwise be
refused, or its work written into the main checkout. A reopened Tree's `Root`
is the project, as `New` had it. Discard, Merge and reopening for a `resume`
all go through this check. A record naming anything else is refused and the
path left alone. So is a checkout of another repository, even in the right
place: Discard deletes a checkout of the right repository that cannot be
opened only when its baseline is missing (`worktree.ErrNoBaseline`).

**A stop that left nothing.** When a sub-agent stopped on purpose changed
nothing and committed nothing (`Tree.Untouched`, which answers yes only when
git could say so), the spawner removes its checkout, and the report says
nothing about one. If the checkout cannot be removed, `Remove` still drops
its `.run` mark and keeps the owner record, so the stale prune can judge it
and take it later. Whenever the checkout's state cannot be told, or Klaudia is
exiting, the checkout is kept.

The process that owns a session holds an exclusive lock on
`<session>.lock` (flock; a pid file where there is none), and a session whose
lock another running Klaudia holds is never reported. The record prunes
itself:

- resolved runs go after a week;
- runs whose checkout is gone go at once;
- checkout-less unfinished runs go after 30 days;
- a file with nothing left is deleted.

On the next start in that directory, and on a resume, the TUI lists each
unfinished run: how it ended ("crashed", "failed: …", "interrupted (Klaudia
exited)", "conflicted"), and its checkout with a summary ("3 files changed, 1
commit beyond its baseline") or "read-only — nothing to merge". Each gets a
picker:

- a run with a checkout: **Continue**, **Merge into working tree**,
  **Discard**, **Leave for now**;
- a read-only run: **Continue**, **Dismiss**, **Leave for now**.

Nothing is merged or deleted without a choice: Merge and Discard are confirmed
first. One the record refuses by then reads `left <run> alone: it <reason>`. A
merge that conflicts keeps the checkout, and the run stays
unfinished. Continue asks the lead to call the Agent tool with the run's
`resume` id, so the result lands in the conversation. Leave for now is
remembered: later starts print one line (`2 unfinished sub-agents —
/agents recover`) instead of the list and pickers, and `/agents recover` shows
every unfinished run, left ones included. Esc stops asking; runs not yet asked
about come back on the next start.

A run cut short by a normal exit or a signal is recorded as "interrupted
(Klaudia exited)": each frontend marks the record closing before it cancels its
sub-agents, and waits for their end lines to flush (`exitContext`,
`Store.Close`).

### It stays in its checkout

A checkout only isolates a child that works in it. **Found live:** the lead
wrote the main checkout's absolute path into a child's prompt, and the child
edited and committed there, not in its worktree — several at once overwrite
each other, and the merge back finds nothing. So the spawner maps the parent's
checkout onto the child's (`pkg/agent/relocate.go`): in the prompt, with a note
saying why the paths differ from the ones the lead wrote, and in the
`file_path`, `path`, `notebook_path`, `cwd` and `command` inputs of every tool
call, before the gate and the tool see them. Matches are whole paths — a
checkout at `~/src/app` is not in `~/src/app2`, nor in a longer path that only
ends in `src/app` — in either the given or the symlink-resolved
spelling, and a path already inside the worktree is left alone. A file's
*content* is never rewritten, and a directory outside the checkout, one a child
was deliberately sent to, is not touched. It applies to a `Workspace` that
reports where it was cut from (`Origin()`, optional so embedders' types keep
compiling); Klaudia's does.

Two more places are deliberate destinations, and are left as written:

- **A separate checkout nested under the parent's** — another git worktree, a
  submodule, a nested repository. **Found live:** the lead ran `git worktree
  add .klaudia/wt/render -b gaps/render HEAD` in the repository and sent each
  child there; mapping that path sent them to a folder in their own worktree
  that did not exist. A nested checkout is known by a `.git` entry (directory
  or file) in one of its directories, looked for when the path is used — so one
  made after the child started counts, and a worktree path that stands for one
  (because the prompt was mapped before it existed) is sent back to it. Tool
  inputs, shell commands and the prompt alike.
- **A git-ignored file, for reading.** Ignored files (`.env`, `node_modules`,
  local data) are not copied into a checkout, so the mapped path names nothing;
  **found live**, a child asked for a value in the project's `.env` could not
  get it. A path the parent has, the worktree lacks, and git ignores
  (`Ignored()`, optional on the `Workspace` like `Origin()`) is kept in the
  prompt and in a *read*: a tool that only reads (Read, Glob, Grep, the
  code-intelligence tools) or a shell command plan mode's classifier calls
  read-only (`Spawner.WithReadOnlyCommand`). A write, an edit, or a command
  that may write is mapped as always, so it cannot reach the parent's copy by
  accident — and, being ignored, it is not merged back either, which the
  prompt's note says. Without a classifier every command counts as a write.

### Commits do not come back

The merge is a diff against the baseline, so a child's committed changes come
back with the rest — uncommitted, like the rest. Its commits do not: the
checkout is removed, and the hashes in its report name nothing on the user's
branches. Transferring them is deliberately not attempted (the parent's tree
has moved on, and a cherry-pick there is a decision, not bookkeeping).
Instead the lead's note lists them (`AdoptResult.Commits`, from `git log
<baseline>..HEAD`) and says plainly that they were not carried over and to
commit the changes itself if the task asked for a commit. A child in a
checkout is told the same as its turns run out (`docs/swarm.md`): committing
there saves nothing, so it is not asked to, and its handover describes what a
commit contained rather than citing its hash.

### Two sharp edges

- `.git` inside the checkout is a *file* pointing into the main repository, not
  a directory. Everything git works; a tool that looks for a `.git` directory
  to decide "is this a repo" may disagree.
- Under `sandbox.mode = "os"`, the writable roots follow the child's working
  directory, so the checkout is writable — but the object database it needs is
  back in the project's `.git`, which is not. A child that runs git commands
  under OS confinement is the combination to watch.


## Resume

Resuming reconciles rather than reports. The working tree is re-read, ownership
is recovered from the transcript's own Write/Edit calls, and jobs are named as
*stopped* — they were children of a process that has exited, and the
conversation you are about to continue implies they are still up.

Approvals are deliberately **not** restored. They are session-scoped, and
resurrecting them would mean a permission you granted yesterday silently
applying today.

On screen that is one line on every resume — `↻ continuing the last session
here · 14 messages · approvals start fresh · /clear to start over` — with a
line each for a goal, uncommitted work and stopped jobs only when there are
any, and a warning only when the host guardrail is off.

Unfinished sub-agents are reconciled too. The screen shows them as above, and
the model is told: the first turn after a resume carries a note
(`Turn.Notice`, `agentrun.Note`) naming each of the session's unfinished runs,
left ones included, because the model still lacks their result. The note gives
each run's id, task and checkout, and how it ended. It says to continue with
the Agent tool's `resume` rather than relaunch or redo, and not to say work
was not redone unless it resumed it. The note is worked out when that turn
starts, so a run merged or discarded from the startup picker is not mentioned.
stream-json and `-p` send the same note, and announce the runs too: a `notice`
event after `system/init`, or a line on stderr. ACP sends the same note on
`session/load` (`docs/acp.md`). Outside the TUI, merging and discarding are
done by resuming the session there.

## `/rewind`

`/rewind` lists the prompts you have sent this session, newest first. Picking
one shows the plan — every file Klaudia changed from that turn on, put back as
it was before it (deleted if Klaudia created it), and the conversation cut
back to before the prompt — and on `y` does it, putting the prompt back in the
input box to edit or send again. The rules are `/undo`'s: a file you also
changed is left alone and named. The cut is recorded in the transcript (a
`rewind` boundary), so `--resume` comes back rewound.

Only this process's prompts are offered: the checkpoints that make the file
half possible are kept in memory, and offering a point whose files could not
be restored would rewind the conversation and not the work. Outside a git
repository there are no checkpoints at all, and the plan says so.

## What Klaudia has in context

`/context` lists pinned files, what changed this session, the directories the
work has been in, and what was recently read — then says plainly that this is
what Klaudia looked at, not what the task needed.

```
/pin <path>      keep a file in context every turn; survives compaction
/unpin <path>
/forget <path>   drop it from tracking
```

`/pin` is the only one that changes behaviour rather than reporting it: a pinned
file is re-stated to the model every turn, which is what keeps "the architecture
doc" relevant after forty turns instead of quietly falling out of the window.

`/forget` cannot unsee what the model has already read — the message history is
the message history. `/compact` is the thing that shrinks that.
