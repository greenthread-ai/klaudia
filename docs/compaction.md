# Context Compaction

How Klaudia keeps a conversation within the model's context window.
Implemented in `pkg/compaction` and driven from `pkg/agent/loop.go`.

## Two stages, every turn

At the top of each agent turn:

1. **Microcompact** — fast, local, no model call. Elides old tool results when
   they dominate the context.
2. **Autocompact** — model-based summarization, only when nearing the window
   limit. Replaces the history with a summary.

Either can be turned off with `agent.Options.NoMicrocompact` /
`NoAutocompact`. These were the `DISABLE_*COMPACT` environment variables, read
on every turn by every loop in the process; they are fields now so an embedder
can set them per conversation. The CLI does not expose them — they were only
ever for debugging.

Token counts are estimates (~4 chars/token for text, a flat per-item estimate
for images/documents) — close enough to drive the thresholds without a real
tokenizer. See `EstimateTokens` in `pkg/compaction`.

## Preserved thinking: what may not be edited

On Opus 5.5, Fable 5.1 and Sonnet 5.5 a thinking block is valid only in the
conversation that produced it: the system prompt, the tool set and every
earlier message must be what they were. Replaying one after any of that
changed is a 400 for accounts created on or after 2026-08-31 (older accounts
are not enforced, which is why it did not show up in development). Every
request after the first must therefore be the previous one with messages
appended. `pkg/agent/appendonly_test.go` checks exactly that, scenario by
scenario, through the real loop.

What Klaudia does about it (PR #63):

- **Safety net.** Once the history holds thinking, the Anthropic client asks
  for `block_binding` `drop_block` (beta `thinking-binding-controls-2026-08-01`):
  a mismatched block is dropped instead of the request failing. Measured live,
  only the mismatched block goes; blocks written after it stay valid. Where
  that cannot be asked for, the 400 is recovered once by removing all thinking
  (`stripThinking`).
- **A dropped block is removed from the history**, once. The API drops it for
  one request only, so a history that kept it re-sent it every turn and had
  it dropped again — measured: the same block at `messages.1.content.0` on
  every request of a resumed session, which is the notice that kept
  reappearing. The client resolves each reported path against the request it
  actually sent (shaping adds messages, so the path does not index the
  caller's history) and hands back the block's signature; the loop removes
  that block (`WithoutThinkingSigned`), and the next request reports nothing.
  Each drop is a notice and a `thinking_dropped` line in the transcript, and
  says what changed since the last request (`whyDropped` in
  `pkg/agent/prefix.go`). On a process's first request there is no last
  request, and the notice says the history "is not exactly what an earlier
  Klaudia process sent" — except when the transcript has messages and no
  `request_prefix` line, which means it was last run by a Klaudia before
  v0.11.1. That version did not record its tools, so one drop is expected, and
  the notice says so (`Prefix.RestoreUnrecorded`, set by `recordedPrefix` in
  `internal/cli`; the wording lives there, not in `pkg/`). The first send
  records a `request_prefix`, so it is said once.
- **The system prompt and tools are kept** (`agent.Prefix`). The first request
  of a conversation fixes both, and every later one sends the same. What has
  changed since goes to the model as a note in the next message: the prompt's
  changed lines (`prompt.Changes`), and the new definition of a changed tool.
  A tool that appears later is sent deferred, which the check ignores, and
  revealed by a marker like any other; one that goes away stays in the list,
  and the model is told not to call it. The kept prefix is written to the
  transcript (`request_prefix` lines, only what changed each time), so a
  resume, `--fork-session` and ACP `session/load` send it too, in a later
  release as well: the API documentation asks for exactly that. A conversation
  is known by its first message, so a compaction or `/clear`, which leaves no
  reasoning to protect, starts again with the current prompt and tools.
  What this replaced kept the prompt only when it could tell that nothing of
  Klaudia's own had changed, and it took a heading inside `MEMORY.md` or
  `CLAUDE.md` for Klaudia's. Of five recorded resumes it kept the prompt in
  none. Nothing kept the tools, and `ToolSearch`'s description counts each MCP
  server's.
- **A resume removes it too.** The `thinking_dropped` line carries a key for
  each removed block (`session.ThinkingKey`, a hash of the signature), and
  every reader that rebuilds a conversation — `--resume`, `--resume --full`,
  ACP `session/load` — removes those blocks (`session.DroppedThinking`). Without
  that, the transcript put the block back, which changed the prefix of every
  block written after the drop: the API dropped all of them. Measured on one
  session: each resume dropped every block since its last compaction (371,
  525, 619, 637), including the blocks the previous resumed process had
  written and the API had accepted. A transcript written before the keys
  existed drops once more on its next resume and is stable after.
- **Microcompact stands aside** for those conversations: the client asks the
  API to clear old tool results itself (`clear_tool_uses`, below), which does
  not count as an edit. A provider without that keeps microcompact.
- **The permission mode is not in the system prompt**; it is added to the next
  user message when it changes (`pkg/agent/mode.go`).
- **Autocompact is safe**: the summary request appends to the conversation, and
  the history it produces holds no earlier thinking to replay.
- **A ToolSearch reveal does not change `tools`** (`pkg/api/toolreveal.go`).
  Every tool is sent from the first request, the deferred ones with
  `defer_loading`, which keeps them out of the model's context and out of the
  check until referenced. A reveal is recorded as a marker block in the
  tool-result message, so it survives the end of a run and a resume (the
  revealed set used to start empty every run, changing `tools` again on the
  next prompt). The Anthropic client sends each marker as a `role: "system"`
  message of `tool_addition` blocks directly after that message (beta
  `mid-conversation-tool-changes-2026-07-01`), which appends rather than
  edits. Fallbacks: a model that refuses `tool_addition` (Sonnet 5, measured)
  gets the revealed tool with the flag cleared, remembered per model; an
  endpoint that refuses `defer_loading`, and the OpenAI shim, get unrevealed
  deferred tools left out, as before. Opus 5.5 and Sonnet 5.5 accepted it
  live; Fable 5.1 was not probed (the API docs list it as supported).

- **`/add-dir` is told in the next prompt message**, not the system prompt
  (`pkg/agent/workdirs.go`), naming only directories the conversation has not
  been told. The note is also the record: a resume reads the directories back
  from it (`agent.AnnouncedDirs`), where before they were lost and the system
  prompt silently changed back.

A `/model` switch no longer changes the system prompt: its model line stays as
it was and the new model is told in a note. Whether the new model can read the
old one's blocks is the API's to say, and it drops them if not; measured live,
Sonnet 5.6 took Sonnet 5.5's.

Known to remain: scaling images down once a request holds more than 20, and
"summarise up to here", edit the history, and drop the reasoning after the edit.

## Microcompact

Drops the content of tool results older than the most recent few when they
dominate the context, replacing each with a short placeholder. It only acts when
the saving is worthwhile, so it's cheap and rarely disruptive.

The three limits are for a 200k window, and are scaled down in proportion for a
smaller one (`LimitsFor`): a 64k model elides past about 13k tokens of tool
results. Unscaled, it would summarise at 32k and only elide at 40k, so the
stage that loses more always ran first. From 200k up, or when the window is
unknown, they are as listed.

| Constant | Value | Purpose |
| --- | --- | --- |
| `KeepLastNResults` | 3 | Recent tool results left untouched |
| `ToolResultTokenThreshold` | 40000 | Act only when tool-result tokens exceed this |
| `MinTokensToSave` | 20000 | Minimum saving before eliding |
| `EstimatedTokensPerImage` | 2000 | Flat estimate per image/document |
| `elidedPreviewBytes` | 120 | How much of the original survives in the placeholder |

### The placeholder is a handle

An elided result is not simply deleted. The placeholder names the original's
size, quotes its first non-empty line, and points at a spill file holding the
full text:

```
[Old tool result elided to save context; 70 bytes; began: ./pkg/agent/loop.go:349: for _, tu := range toolUses {; full text: /…/outputs/elided-123.log]
```

Without that, a pass left several byte-identical markers and the model had no
way to tell which call each had been, nor to get any of them back short of
re-running the tool. The preview and path cost a few dozen tokens against the
thousands a pass reclaims, and recovery is an ordinary `Read`.

The spill is supplied by the caller as a `Spiller` func, not imported, so this
package keeps no dependency on `internal/tools`; the agent loop passes the same
on-disk spill the per-result cap uses. A nil `Spiller` is valid and the
placeholder then promises no file.

`Microcompact` therefore runs two passes. `compact()` is called at the top of
every turn, so the first pass prices the placeholders with a path-sized
allowance (`spillPathAllowance`; pricing them with no path let a very long
session clear the floor with nothing to save) and checks `MinTokensToSave`, letting the floor reject the pass before anything is
written — a single pass would write a fresh set of spill files on every turn a
conversation spent sitting just under that floor. The second pass spills and
recomputes the exact saving with the real paths in place.


## Autocompact

When the estimated token count exceeds the compaction threshold, Klaudia asks
the model to summarize the conversation and replaces the history with that
summary. Thresholds (`ComputeThresholds`):

```
room             = contextWindow - 20000
effectiveWindow  = max(room, 2/3 of contextWindow)
compactThreshold = max(room - 13000, 1/2 of contextWindow)  // autocompact triggers above this
blockingLimit    = max(room - 3000, 3/5 of contextWindow)   // hard ceiling
```

The floors are for small windows and change nothing from 66k up. Without them
the fixed offsets put a 32k window's threshold at -232, and every turn asked
for a summary.

`DefaultContextWindow` (200000) is assumed when the model's window is unknown.
That assumption is the expensive one on a large model: a 1M-context model whose
id was missing from `modelContextWindows` summarised its history at a fifth of
the room it had. `api.Resolve` narrows the gap by preferring the provider's figures
(`GET /v1/models`, cached for a day) over the table, and asking live for any model
the table cannot size, and deliberately leaves
the window at 0/"unknown" rather than guessing high when neither can — guessing
high would skip compaction until the request 400s, which is unrecoverable
whereas compacting early is merely wasteful.

The summary call (`agent.summarize`, behind both autocompact and `/compact`)
runs at the session's resolved output cap, and a summary that stops with
`max_tokens` is **refused**: the history is kept and a notice says why. It
used to request a fixed 4096 tokens and ignore the stop reason, so a long
session's summary ended mid-word and silently replaced everything after the
cut — the model then re-asked questions the user had already answered. An
unsummarised history can still be compacted later; a truncated one cannot be
recovered.

### Idle compaction (TUI)

A conversation at 85% or more of the compact threshold will be compacted on
its next turn anyway, mid-turn, with the user waiting. So after four idle
minutes — under the provider's five-minute prompt cache, so the summary
request reads the conversation from cache — the TUI compacts it then, with a
line saying so. Never with a draft in the input box, never once another turn
has started, and not at all with `idleCompact = false` in config. Headless
and stream-json runs have no idle time to use and keep compacting in-turn.

That cache read depends on the summary request starting the way the
conversation's requests do. The prompt cache is keyed on tools, then system,
then messages, and the summary request used to carry neither tools nor
system prompt, so it read nothing from cache — measured on Opus 5.5, 0
tokens read against 20,504 with the prefix. Every summary request (auto,
idle and `/compact`) now carries the conversation's system prompt, tools and
betas; `/compact` reuses the last request's. Its lower effort does not cost
the cache: the same measurement read the full prefix at medium effort as at
high.

## Before either stage: the per-result cap

Compaction deals with history that has already accumulated. The cheaper defence
is not letting a single tool result become enormous in the first place, and that
happens at dispatch time in `pkg/tool/output.go`.

Two levels, deliberately:

1. **Tool-level, smart.** A tool that understands its own output clamps it
   itself. Bash is the only one today: it keeps a head *and* a tail, because the
   verdict (`FAIL`, the error that stopped the build, the last stack frame) is at
   the end, and it appends the exit-code annotation after clamping so that
   survives too.
2. **Loop-level, dumb, universal.** `tools.SpillStore.Cap` is the backstop the agent loop
   applies to whatever a tool returned. It is byte-level and content-blind — the
   weaker of the two — but it is the only one that covers tools nobody tuned,
   including every MCP tool.

Both clamp to `maxToolOutput` (30000 bytes, head-heavy at 20000/10000) and write
the untruncated text to `<config root>/outputs/<tool>-*.log` (`~/.klaudia`
unless `KLAUDIA_CONFIG_DIR` says otherwise — the host passes the directory in
`tools.SpillStore`; an empty one clamps without writing), appending a
`[full output: <path>]` notice so the model can read the elided middle. Files
older than 24h are pruned on each spill. Output already within budget is
returned unchanged, so the backstop never re-cuts a self-clamped result.

The UI never sees a truncated result: `tools.Result.Full` carries the complete
text in memory for local display, separately from what the model receives.

### And the per-message cap, after it

A per-result cap cannot see a batch. Five results that each stop just under
30 KB are 150 KB in one user message, and a turn is not limited to five calls:
twenty well-behaved `Grep`s is most of a 200K window, with nothing in the
per-result path finding anything wrong. Parallel dispatch makes that shape
common rather than theoretical.

`capMessage` (`pkg/agent/batchcap.go`) holds one turn's combined
tool-result text to `maxMessageOutput` (200000 bytes, ~50K tokens). Shares are
allotted by water-filling, not an equal split: a result already under its share
keeps every byte and the remainder goes to the ones that need it, because
trimming a 200-byte result to an equal share of a budget it was never going to
exhaust loses content to no purpose and frees nothing that matters.

Two things it leaves alone. Image parts, which the model cannot recover from a
log file. And the spill notice of a result the per-result cap already wrote: the
tail keeps that path, and a second spill would only preserve the already-clamped
copy. It runs after each call's events are emitted, so a local frontend still
shows what the tool produced.

### Divergence: persisted summaries

Beyond the JS scheme, each autocompact summary is offered to the CLI via
`agent.Options.OnSummary` and written alongside the transcript in
`~/.klaudia/sessions/<encoded-cwd>/<id>.summary.md`, and the turn's own
transcript gets a boundary line, `{"type":"system","subtype":"compact_boundary",
"content":<summary>}` (Claude Code's name for the same line; `/compact` writes
one too). On resume, Klaudia rebuilds the conversation as it stood live — the
last boundary's summary, then every entry recorded after it — instead of
replaying the whole transcript; `--full` forces a full replay.

Resume used to seed from the summary file **alone**, dropping everything after
the compaction: one restart lost 572 entries, 80 minutes of work, that the
resumed session then could not remember doing. Transcripts written before
boundary lines existed are cut at the summary file's `_Compacted <ts>_` stamp
instead. The boundary is written through the turn's recorder
(`agent.CompactionRecorder`), not `OnSummary`, because `OnSummary` is one per
process and an ACP process records each session to its own transcript. The
seeded summary also ends with an explicit closing line: the next prompt merges
into the same user message, and a summary ending `**Goal m` once reached the
model as `**Goal malright…`. See `internal/session/summary.go` and
`session.ReadForResume`.

`/rewind`'s "summarise up to here" is a partial compaction: the summary
replaces the conversation before a chosen prompt and the prompt and everything
after it stay verbatim. It is recorded as its own line,
`{"type":"system","subtype":"partial_compact","content":<summary>,"kept":N}`,
and resume keeps the last `N` entries before it. Not a `compact_boundary` with
an extra field: a build that predates it would read that as "everything above
is gone" and drop the kept messages, where an unknown subtype is skipped and
the session resumes in full. It writes no `.summary.md`, which is the fallback
for a summary of the whole conversation.

## Other products

`pkg/compaction` is imported by products whose messages aren't the Anthropic
SDK's (Assist's chats are OpenAI-shaped). They get the same microcompact rules
through `MicrocompactResults`, over a `ToolResults` view of their own messages
(count, text, tokens, replace); `Microcompact` is that over the SDK's list.
Both take `Limits`, and Klaudia uses `LimitsFor(window)` like everyone else.
`SummaryText` is the
wrapped summary `ReplaceWithSummary` carries, for a product building its own
message, and `CharTokens` the estimate's rate. The thresholds, `Calibration`,
`SummaryInstruction` and `SummaryEffort` take no messages and are used as they
are.

`CheckSummary` is the rule that a cut-off or blank summary never replaces a
history (see Autocompact). The loop applies it, and so should anything making
its own summary call: on an error keep the history, and do not store the
partial text.

A product must keep the compacted history and pass it to the next round, as the
agent loop does. `MinSave` is what batches elisions, and it only batches when
the earlier placeholders are there to be skipped: compacting the original
history afresh each round moves the elision point with every new result, and
the prompt cache is lost from that point each time.
