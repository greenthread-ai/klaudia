package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/plan"
	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

// Spawner runs sub-agents. It implements tools.Spawner so the Agent tool can
// launch a child loop with a filtered toolset and the type's system prompt.
type Spawner struct {
	context    func(dir string) string // shared context after each role prompt (WithContext)
	types      func(name string) (SubagentType, bool)
	hints      api.Hints
	provider   api.Provider
	base       *tools.Registry
	model      anthropic.Model
	permission permission.Context
	approver   Approver
	maxTurns   int

	// mu guards deferredTools, which an MCP config reload replaces while the
	// agent loop is reading it to spawn a sub-agent. The map is swapped
	// wholesale and never mutated in place, so a reader that has taken a
	// reference may safely use it after releasing the lock.
	mu            sync.RWMutex
	deferredTools map[string]bool

	workingDir string
	gate       Gate
	hooks      Hooks
	isolator   Isolator
	// readOnlyCommand tells a shell command that only reads (WithReadOnlyCommand).
	readOnlyCommand func(cmd string) bool
	sharedTree      *agentSlots // held by a writing child that could not be isolated
	effort          api.Effort
	limits          api.ModelLimits
	spill           tools.SpillStore
	fallbacks       []anthropic.Model
	slots           *agentSlots // how many run at once (slots.go)
	starts          stagger     // spaces out their starts (stagger.go)
	setup           setupOnce   // the WorktreeSetup hook (worktreesetup.go)
	runs            RunRecorder // told as each run starts and ends (runrecord.go)
}

// SetDeferred replaces the deferred-tool set. A config reload can add or drop
// MCP tools mid-session, and a sub-agent spawned afterwards should inherit the
// set as it is now, not as it was at startup.
func (s *Spawner) SetDeferred(deferred map[string]bool) {
	next := make(map[string]bool, len(deferred))
	for name, ok := range deferred {
		next[name] = ok
	}
	s.mu.Lock()
	s.deferredTools = next
	s.mu.Unlock()
}

// deferred returns the current deferred-tool set.
func (s *Spawner) deferred() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.deferredTools
}

// WithWorkingDir sets the project root sub-agents inherit. Without it a
// sub-agent's tools would run in the process cwd while the parent's run in the
// project — the kind of split that makes path-based policy meaningless.
func (s *Spawner) WithWorkingDir(dir string) *Spawner {
	s.workingDir = dir
	return s
}

// WithGate gives sub-agents the parent's gate.
//
// Sharing the gate — and therefore the ledger — is the point: a sub-agent must
// not be a way around the boundary, and an approval the user gave the parent
// should cover the child doing the work. Without this a sub-agent's Bash calls
// would be unclassified, which is the easiest hole to leave and the hardest to
// notice.
func (s *Spawner) WithGate(g Gate) *Spawner {
	s.gate = g
	return s
}

// WithHooks gives sub-agents the parent's hooks.
//
// Same argument as the host gate: a sub-agent must not be the way around a rule
// the user set. A PostToolUse formatter that does not run on a child's writes is
// a formatter with an exception nobody can see from the config file. Only the
// tool events fire for a child — see Options.SubAgent.
func (s *Spawner) WithHooks(h Hooks) *Spawner {
	s.hooks = h
	return s
}

// Isolator gives a sub-agent that can write a place of its own to work, so two
// children running at once do not edit one tree. Klaudia's is a git worktree
// (worktree.Isolator); nil — the default — shares the parent's directory.
type Isolator interface {
	// Isolate prepares a workspace for a child working on dir. A nil
	// Workspace with a nil error means dir cannot be isolated (not a git
	// repository, say) and the child shares it; an error is reported, and the
	// child shares it too — isolation is an improvement, never a precondition.
	Isolate(ctx context.Context, dir, label string) (Workspace, error)
}

// Workspace is one child's isolated copy of the working directory.
type Workspace interface {
	// Dir is where the child works.
	Dir() string
	// Rewrite turns paths in the workspace back into the paths the user has.
	Rewrite(text string) string
	// Adopt applies the child's changes to the real working directory.
	Adopt(ctx context.Context) (AdoptResult, error)
	// Remove deletes the workspace.
	Remove(ctx context.Context) error
}

// Inspector is the optional half of a Workspace that can tell whether the
// child left anything in it. Untouched is true only when it is sure: no
// changes, no commits beyond where the workspace started. Without it, or on
// an error, a stopped child's workspace is kept — it may hold work.
type Inspector interface {
	Untouched(ctx context.Context) (bool, error)
}

// ExitAware is the optional half of a RunRecorder that knows the process is
// shutting down. A run an exit cuts off is still offered for recovery, so its
// workspace is kept even when it is empty; one stopped on purpose that left
// nothing is not.
type ExitAware interface {
	Exiting() bool
}

// workspaceWorkDir is implemented by a Workspace whose project sits below its
// top — a subdirectory of its working tree. WorkDir is that place inside the
// workspace, where the child starts so that a relative path from the lead
// names the same file; Dir stays the whole workspace. Optional, like
// workspaceOrigin.
type workspaceWorkDir interface {
	WorkDir() string
}

// startDir is where a child working in w starts.
func startDir(w Workspace) string {
	if wd, ok := w.(workspaceWorkDir); ok && wd.WorkDir() != "" {
		return wd.WorkDir()
	}
	return w.Dir()
}

// workspaceRoot is the whole workspace when the child starts below its top,
// so the sandbox lets it write there too; "" when its directory is all of it.
func workspaceRoot(ws Workspace, dir string) string {
	if ws == nil || ws.Dir() == dir {
		return ""
	}
	return ws.Dir()
}

// nothingLeftIn reports whether a stopped child's workspace can go: it was
// stopped on purpose, not by the exit, and it is certainly untouched.
func (s *Spawner) nothingLeftIn(ctx context.Context, ws Workspace) bool {
	if ea, ok := s.runs.(ExitAware); ok && ea.Exiting() {
		return false
	}
	in, ok := ws.(Inspector)
	if !ok {
		return false
	}
	untouched, err := in.Untouched(ctx)
	return err == nil && untouched
}

// AdoptResult is what landing a child's changes did.
type AdoptResult struct {
	Summary    string // for the user and the model, e.g. "applied a.go, b.go"
	Conflicted bool   // some changes could not be applied; the workspace holds them
	Empty      bool   // the child changed nothing
	// Applied are the files that landed in the caller's tree, absolute. A
	// conflicted file is not among them: it stayed as it was.
	Applied []string
	// Commits are the commits the child made in the workspace, newest first
	// ("<short hash> <subject>"). Only their changes come back; the lead is
	// told so (commitsNote).
	Commits []string
}

// WithIsolator decides whether a sub-agent that can write gets a workspace
// of its own to write in, rather than sharing the user's directory.
//
// It applies to children that can write only. Explore and Plan run in plan
// mode, so there is nothing to isolate them from — and their whole output is
// paths, which an isolated copy would make wrong.
func (s *Spawner) WithIsolator(iso Isolator) *Spawner {
	s.isolator = iso
	return s
}

// WithReadOnlyCommand gives the spawner a way to tell a shell command that
// only reads from one that may write. A sub-agent with a worktree may then
// read a git-ignored file at its original path in the parent's checkout from
// the shell too (relocate.go); without it, every command counts as a write
// and its paths are mapped into the worktree.
func (s *Spawner) WithReadOnlyCommand(readOnly func(cmd string) bool) *Spawner {
	s.readOnlyCommand = readOnly
	return s
}

// WithEffort sets the effort level sub-agents run at, independently of the
// parent session's.
//
// The default is inherit — the parent passes its own level — because a silent
// downgrade is the kind of change that degrades results months later with
// nothing to attribute it to. The knob exists so the trade can be measured:
// Explore fan-outs are the canonical low-effort workload (many short,
// mechanical searches), and running them below the main loop is a real saving
// for anyone who has checked it holds on their own work.
func (s *Spawner) WithEffort(e api.Effort) *Spawner {
	s.effort = e
	return s
}

// WithLimits gives sub-agents the parent's resolved sizing for the model they
// share, rather than letting the child re-derive it from the offline tables.
//
// The child runs the parent's model, so re-deriving can only produce a worse
// answer: a figure the provider reported, or a maxTokens override from the
// config, is lost and the child falls back to the table — or, for a model the
// table does not know, to the 8192 floor. A sub-agent writing a large file is
// exactly where that truncates. Unset (the zero value) keeps the old table
// lookup, so a Spawner built without this still behaves sanely.
func (s *Spawner) WithLimits(l api.ModelLimits) *Spawner {
	s.limits = l
	return s
}

// WithFallbacks gives sub-agents the parent's fallback chain
// (Options.FallbackModels). Without it, a 529 that the parent survived by
// switching model failed every sub-agent it started, which in a long
// autonomous run is most of the work.
func (s *Spawner) WithFallbacks(models []anthropic.Model) *Spawner {
	s.fallbacks = models
	return s
}

// WithHints gives sub-agents the host's wording for its settings (api.Hints),
// so a child's notes point at the same place the parent's do.
func (s *Spawner) WithHints(h api.Hints) *Spawner {
	s.hints = h
	return s
}

// SubagentType is what the spawner needs to know about one kind of sub-agent.
// The kinds themselves — their names, prompts and toolsets — are the host's:
// Klaudia's are in internal/subagent, supplied through WithTypes.
type SubagentType struct {
	// SystemPrompt is the child's role, followed by WithContext's text.
	SystemPrompt string
	// Mode, when set, holds the child to that permission mode (plan, for a
	// read-only researcher) unless the session is in bypassPermissions.
	Mode permission.Mode
	// Tools picks the child's tools from the spawner's base registry; nil
	// gives it all of them.
	Tools func(*tools.Registry) *tools.Registry
}

// WithTypes sets how a subagent_type name resolves. Without it every Spawn
// fails as an unknown type.
func (s *Spawner) WithTypes(lookup func(name string) (SubagentType, bool)) *Spawner {
	s.types = lookup
	return s
}

// WithContext sets what follows each child's role prompt: fn receives the
// child's working directory (an isolated checkout's, when it has one) and
// returns the shared context — environment, project instructions, the rules
// that bind the parent. A function rather than a string because that directory
// is only known at spawn time; and supplied by the host so this package does
// not decide what a product's prompt says.
func (s *Spawner) WithContext(fn func(dir string) string) *Spawner {
	s.context = fn
	return s
}

// WithSpill gives sub-agents the parent's spill store, so a child's clamped
// output and elided results stay recoverable from the same directory as the
// parent's. Unset, a child clamps without writing (see tools.SpillStore).
func (s *Spawner) WithSpill(store tools.SpillStore) *Spawner {
	s.spill = store
	return s
}

// NewSpawner builds a Spawner. base is the registry sub-agents draw tools from
// (typically the local tools without the Agent tool itself, to bound recursion).
// approver resolves permission asks for sub-agents (inherited from the parent
// frontend); nil falls back to DenyAll.
func NewSpawner(provider api.Provider, base *tools.Registry, model anthropic.Model, perm permission.Context, approver Approver, maxTurns int) *Spawner {
	return NewSpawnerWithDeferred(provider, base, model, perm, approver, maxTurns, nil)
}

// NewSpawnerWithDeferred builds a Spawner that also respects the parent's
// deferred tool map after applying the sub-agent type allowlist.
func NewSpawnerWithDeferred(provider api.Provider, base *tools.Registry, model anthropic.Model, perm permission.Context, approver Approver, maxTurns int, deferred map[string]bool) *Spawner {
	copyDeferred := make(map[string]bool, len(deferred))
	for name, ok := range deferred {
		copyDeferred[name] = ok
	}
	return &Spawner{provider: provider, base: base, model: model, permission: perm, approver: approver, maxTurns: maxTurns, deferredTools: copyDeferred,
		slots: newAgentSlots(DefaultParallelAgents), sharedTree: newAgentSlots(1)}
}

// defaultSubagentMaxTurns bounds a sub-agent when the CLI sets no explicit
// --max-turns (its default is 0, "unlimited"). Unlimited is a defensible
// default for the main loop, where the user watches each step and can interrupt;
// for a child it means an invisible loop that can run until someone notices.
// Generous enough for real research, finite enough to end.
//
// One whose job is changing files gets twice that (defaultWriterMaxTurns). It
// has to read, edit, test and fix, and 50 was too few: of 22 recorded
// background runs that changed files, 6 used 45 turns or more, against 2 of
// the 35 that did not. A job cut at the limit is handed to a fresh sub-agent,
// which starts by reading everything again.
const (
	defaultSubagentMaxTurns = 50
	defaultWriterMaxTurns   = 100
)

// turnLimit is how many turns a sub-agent of type t with these tools gets:
// limit (--max-turns) when it is set, otherwise the default for its job. A
// type with a mode of its own (Explore, Plan) is there to read, whatever its
// tools could do under bypass.
func turnLimit(limit int, t SubagentType, childTools *tools.Registry) int {
	switch {
	case limit > 0:
		return limit
	case t.Mode == "" && writesFiles(childTools):
		return defaultWriterMaxTurns
	}
	return defaultSubagentMaxTurns
}

// Spawn runs a sub-agent of the named type to completion and returns its final
// text. It satisfies tools.Spawner.
//
// progress, when non-nil, receives a short line per child tool call. Passing
// nil (as headless callers do) restores the previous silent behaviour.
func (s *Spawner) Spawn(ctx context.Context, subagentType, prompt string, progress func(string)) (string, error) {
	return s.spawn(ctx, subagentType, prompt, nil, progress)
}

// SpawnFork is Spawn for a fork: the child starts from conversation (the
// parent's messages, as tools.Context.Conversation carries them) rather than
// from the prompt alone, so it knows what has been read, decided and ruled out
// without being told again. The parent's thread is not touched — the child
// works on a copy — and only its final answer comes back, as for any child.
func (s *Spawner) SpawnFork(ctx context.Context, subagentType, prompt string, conversation any, progress func(string)) (string, error) {
	history, _ := conversation.([]anthropic.BetaMessageParam)
	if len(history) == 0 {
		return s.spawn(ctx, subagentType, prompt, nil, progress)
	}
	history = append([]anthropic.BetaMessageParam(nil), history...)
	// The conversation ends with the main agent's turn that made this call,
	// and an API conversation cannot stop at a tool call: each one gets its
	// result. The Agent call's says the fork is this sub-agent; the rest ran
	// in the main agent. The task then joins that same message. Forking from
	// before the turn instead put the task in the same message as the user's
	// original instruction, and a live run's fork obeyed that instruction —
	// it tried to call the Agent tool itself.
	if results := forkToolResults(history[len(history)-1]); len(results) > 0 {
		history = append(history, anthropic.NewBetaUserMessage(results...))
	}
	return s.spawn(ctx, subagentType, forkPrompt+prompt, history, progress)
}

// forkPrompt frames a fork's task: the conversation above is shared context,
// not its own to continue.
const forkPrompt = "You are a fork of the conversation above, running as a sub-agent the main agent just " +
	"started. Everything above is context you share with it and has already been acted on: do not continue " +
	"it, repeat its tool calls, or answer earlier requests. Do only this task, then reply with what the main " +
	"agent needs from it:\n\n"

// forkToolResults answers each tool call in the parent's last turn, so the
// fork's history is a valid conversation: the Agent call (this fork) and
// anything else in the batch, which the main agent is running.
func forkToolResults(last anthropic.BetaMessageParam) []anthropic.BetaContentBlockParamUnion {
	if last.Role != anthropic.BetaMessageParamRoleAssistant {
		return nil
	}
	var out []anthropic.BetaContentBlockParamUnion
	for _, b := range last.Content {
		tu := b.OfToolUse
		if tu == nil {
			continue
		}
		text := "Running in the main agent; not available to this fork."
		if tu.Name == "Agent" {
			text = "This sub-agent is you. Your task follows."
		}
		out = append(out, anthropic.NewBetaToolResultBlock(tu.ID, text, false))
	}
	return out
}

func (s *Spawner) spawn(ctx context.Context, subagentType, prompt string, history []anthropic.BetaMessageParam, progress func(string)) (string, error) {
	req := tools.SpawnRequestFrom(ctx)
	// The task as the model wrote it, for the run record: a resumed run is
	// given this again, not the fork framing or the relocation notes.
	task := prompt
	startedResume := func() {}
	var prev RunStart
	if req.Resume != "" {
		claimer, ok := s.runs.(RunClaimer)
		if !ok {
			return "", fmt.Errorf("cannot resume %s: sub-agent runs are not recorded here", req.Resume)
		}
		var err error
		if prev, err = claimer.ClaimRun(req.Resume); err != nil {
			return "", fmt.Errorf("cannot resume %s: %w", req.Resume, err)
		}
		// Until Started records the continuation, the claim is given back on
		// any way out: a slot wait cancelled, a checkout that will not reopen.
		claimed := true
		defer func() {
			if claimed {
				claimer.UnclaimRun(prev.ID)
			}
		}()
		startedResume = func() { claimed = false }
		// Its own type and task, whatever the call said: the checkout holds
		// work done under them. What the call did say goes in as extra
		// instructions.
		subagentType, task = prev.Type, prev.Prompt
		prompt, history = resumeTask(prev, prompt), nil
	}
	var t SubagentType
	ok := false
	if s.types != nil {
		t, ok = s.types(subagentType)
	}
	if !ok {
		return "", fmt.Errorf("unknown subagent_type %q", subagentType)
	}
	// Before the checkout: one made now would be stale by the time a queued
	// sub-agent started. Sub-agents cannot start their own, so nothing holds a
	// slot while waiting for another.
	queued := false
	if err := s.slots.acquire(ctx, func(limit int) {
		queued = true
		reportf(progress, "waiting for a free slot (%d at once)", limit)
	}); err != nil {
		return "", err
	}
	defer s.slots.release()
	if queued {
		reportf(progress, "starting")
	}

	childTools := s.base
	if t.Tools != nil {
		childTools = t.Tools(s.base)
	}

	// A read-only sub-agent is held to it by mode, not by a short tool list.
	// Bypass is left alone: it means the user has taken responsibility for the
	// session, and a child gate they could not switch off would be the single
	// exception to that.
	childPerm := s.permission
	readOnly := t.Mode != "" && permission.CurrentMode(s.permission) != permission.ModeBypassPermissions
	if readOnly {
		childPerm = permission.Context{Mode: permission.StaticMode(t.Mode)}
	}

	// Give a writing child its own checkout, so two of them running at once do
	// not edit one tree. Isolation is an improvement on sharing, never a
	// precondition for working: every way it can fail falls back to the shared
	// tree with a note, because refusing the task would be worse.
	//
	// A child that cannot write needs none of it. writesFiles answers from the
	// registry, and the registry now says "has Bash" for the two research
	// agents, which would buy them a checkout to do nothing in.
	dir := s.workingDir
	var ws Workspace
	why := "not a git repository, or one with no commit yet"
	if prev.Worktree != "" {
		// Continuing a run: its checkout, not a fresh one. Failing to get it
		// back is an error rather than a fallback — a fresh tree would have
		// the child redo the work the user asked it to keep.
		ro, ok := s.isolator.(Reopener)
		if !ok {
			return "", fmt.Errorf("cannot resume %s: its work is in the checkout %s, and this Klaudia cannot reopen checkouts", prev.ID, prev.Worktree)
		}
		// Its own project's checkout: Reopen refuses one that is not.
		project := prev.Dir
		if project == "" {
			project = dir
		}
		w, err := ro.Reopen(ctx, project, prev.Worktree, prev.Baseline)
		if err != nil {
			return "", fmt.Errorf("cannot resume %s: its checkout %s: %w", prev.ID, prev.Worktree, err)
		}
		ws, dir = w, startDir(w)
		reportf(progress, "  ↳ resuming in %s", w.Dir())
	} else if s.isolator != nil && !readOnly && writesFiles(childTools) {
		// Before the checkout is made, for the reason the slot is.
		if err := s.starts.wait(ctx, func(d time.Duration) {
			reportf(progress, "waiting %s to start: this machine is busy", d.Round(time.Second))
		}); err != nil {
			return "", err
		}
		switch w, err := s.isolator.Isolate(ctx, dir, subagentType); {
		case err != nil:
			why = err.Error()
			reportf(progress, "  (sharing the working tree: %v)", err)
		case w != nil:
			ws, dir = w, startDir(w)
			reportf(progress, "  ↳ isolated checkout %s", w.Dir())
			if c, ok := w.(workspaceCarrier); ok {
				for _, note := range c.Carry(ctx) {
					reportf(progress, "  %s", note)
				}
			}
		}
	}
	// With nowhere of their own to write, children that change files take
	// turns in the one tree, and the model is told: it may have split the work
	// expecting each part to be merged back. A host with no isolator chose
	// sharing and is left to it, and a research type is not held up (Mode is
	// set, though bypass does not bind it).
	shared := s.isolator != nil && ws == nil && t.Mode == "" && writesFiles(childTools)
	if shared {
		if err := s.sharedTree.acquire(ctx, func(int) {
			reportf(progress, "waiting: no worktrees here, so sub-agents that change files take turns")
		}); err != nil {
			return "", err
		}
		defer s.sharedTree.release()
	}

	// Recorded before the child's first turn, so a process killed while it
	// works leaves a trace of it: the assistant message that launched it is
	// only written once its tools return.
	runID := newRunID()
	ended := false
	end := func(st RunStatus, msg string) {
		if s.runs != nil && !ended {
			s.runs.Ended(runID, RunEnd{Status: st, Error: msg, Time: time.Now()})
		}
		ended = true
	}
	if s.runs != nil {
		start := RunStart{
			ID: runID, Session: req.Session, ToolUseID: req.ToolUseID, Type: subagentType, Description: req.Description,
			Prompt: task, Dir: s.workingDir, ReadOnly: readOnly || !writesFiles(childTools),
			ResumedFrom: prev.ID, Time: time.Now(),
		}
		if ws != nil {
			start.Worktree = ws.Dir()
			if b, ok := ws.(workspaceBaseline); ok {
				start.Baseline = b.Baseline()
			}
		}
		s.runs.Started(start)
		startedResume()
		defer func() {
			if ended {
				return
			}
			if p := recover(); p != nil {
				end(RunPanicked, fmt.Sprint(p))
				panic(p)
			}
			// A return path that did not say how it ended. Not
			// RunInterrupted: that reads as a stop, and a stop that left
			// nothing behind counts as finished.
			end(RunError, "the sub-agent ended without reporting how")
		}()
	}
	rewrite := func(s string) string {
		if ws == nil {
			return s
		}
		return ws.Rewrite(s)
	}
	// Paths the lead wrote into the prompt name its checkout; a sub-agent
	// with a worktree is sent to the same places in that (relocate.go).
	reloc := relocationFor(ws, s.readOnlyCommand)
	if reloc != nil {
		prompt = reloc.prompt(prompt)
	}

	// Relay the child's activity upward. Without an emitter the child ran
	// completely dark: the frontend saw one Agent tool call and nothing until it
	// returned, so a twenty-minute research run and a hang looked identical.
	var emit Emitter
	sink := usageSinkFrom(ctx)
	var spent int64
	if progress != nil || sink != nil {
		emit = func(ev Event) {
			if ev.Type == EventUsage && sink != nil {
				spent += ev.ContextTokens + ev.OutputDelta
				sink(spent)
				return
			}
			if progress == nil {
				return
			}
			if line := subagentProgressLine(ev); line != "" {
				// Paths in the child's own checkout are paths the user cannot
				// open; say where the file really is.
				progress(rewrite(line))
			}
		}
	}

	maxTurns := turnLimit(s.maxTurns, t, childTools)
	// Give the child the model's real window. Leaving this 0 fell back to the
	// 200k compaction default, so a sub-agent on a 1M model summarised its
	// history at a fifth of the room it actually had. The parent's resolved
	// figures win when it supplied them (WithLimits); the table lookup is the
	// fallback for a Spawner wired without them.
	ctxWindow, maxTokens := s.limits.ContextWindow, s.limits.MaxOutputTokens
	if ctxWindow == 0 {
		ctxWindow, _ = api.ContextWindow(string(s.model), 0)
	}

	loop := New(s.provider, childTools)
	started := time.Now()
	res, err := loop.Run(ctx, Options{
		Prompt:          prompt,
		InitialMessages: history,
		Model:           s.model,
		System:          t.SystemPrompt + s.contextFor(dir),
		MaxTurns:        maxTurns,
		Permission:      childPerm,
		Gate:            s.gate,
		WorkingDir:      dir,
		WorkspaceRoot:   workspaceRoot(ws, dir),
		Approver:        s.approver,
		ContextWindow:   ctxWindow,
		MaxTokens:       int64(maxTokens),
		MaxTokensSource: s.limits.MaxOutputSource,
		// Its own list, in memory and never written. A general-purpose child
		// gets every tool, TodoWrite included, and without this it wrote to
		// the store the registry was built with — the user's — replacing the
		// approved plan with the child's working notes.
		Plan:           plan.New(""),
		Effort:         s.effort,
		DeferredTools:  filterDeferred(s.deferred(), childTools),
		Hooks:          s.hooks,
		SubAgent:       true,
		Spill:          s.spill,
		Hints:          s.hints,
		FallbackModels: s.fallbacks,
		relocate:       reloc,
		worktree:       ws != nil,
	}, emit)
	// Counted whether it succeeded or not: a failed sub-agent spent tokens too.
	recordSubagentSpend(ctx, res)
	if ws == nil {
		// No worktree, so no merge to read: what it wrote, it wrote here.
		recordSubagentChanges(ctx, writtenFiles(res.Messages))
	}
	if err != nil {
		if ctx.Err() != nil {
			end(RunInterrupted, err.Error())
		} else {
			end(RunError, err.Error())
		}
		// What the child had already worked out goes back with the error,
		// marked as partial: returning "" threw away everything it found
		// before a stream error or an overload ended its run. (PR #42.)
		var partial string
		if res.Text != "" {
			text := res.Text
			if ws != nil {
				text = ws.Rewrite(text)
			}
			partial = fmt.Sprintf("[Sub-agent failed after %d turn(s); its last completed reply follows and may be incomplete.]\n\n%s", res.NumTurns, text)
		}
		// Whatever the child wrote stays where it is. A failed or interrupted
		// run left the checkout in a state nobody has inspected, and applying
		// half a change to the user's tree is the one outcome isolation exists
		// to prevent — so the error says where to look instead.
		if ws != nil {
			// Stopped on purpose (Esc, /stopjob, KillShell) having changed
			// nothing: there is no work to keep, so no checkout to leave
			// behind or to point at. Its run is recorded as stopped and
			// finished. A Remove that fails still drops the run mark, so the
			// stale prune can take the checkout later.
			if ctx.Err() != nil {
				wctx := context.WithoutCancel(ctx)
				if s.nothingLeftIn(wctx, ws) {
					_ = ws.Remove(wctx)
					return partial, err
				}
			}
			return partial, fmt.Errorf("%w (the sub-agent's changes are left in %s)", err, ws.Dir())
		}
		if shared {
			return partial, fmt.Errorf("%w (it had no worktree, so anything it changed is already in the working directory)", err)
		}
		return partial, err
	}
	text := res.Text
	status := RunOK
	if res.StopReason == "max_turns" {
		status = RunMaxTurns
	}
	adoptErr := ""
	if ws != nil {
		text = ws.Rewrite(text)
		// Cleanup must still happen when the turn's context has just been
		// cancelled, hence a context detached from it.
		done, cancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeCleanupTimeout)
		defer cancel()
		var st RunStatus
		text, st, adoptErr = s.collect(done, ws, text, progress)
		if st != RunOK {
			status = st
		}
	}
	end(status, adoptErr)
	if shared {
		text += fmt.Sprintf(sharedTreeNote, why)
	}
	usage := subagentUsage(res, time.Since(started))
	// Say so rather than passing back a truncated answer as if it were
	// complete, and say what the lead can do with it. Nothing is restarted on
	// its behalf: whether the rest is worth another sub-agent is its call.
	if res.StopReason == "max_turns" {
		note := fmt.Sprintf("[Sub-agent stopped at its %d-turn limit before finishing. Its work is "+
			"unfinished, and the report below is its handover. You can finish it yourself, or give the "+
			"handover to a fresh sub-agent as its prompt. Nothing has been started for you.", maxTurns)
		if ws != nil {
			note += " Where the handover names its worktree, the line at the end says where those files are now."
		}
		note += "]"
		if text == "" {
			return note + usage, nil
		}
		return note + "\n\n" + text + usage, nil
	}
	return text + usage, nil
}

// sharedTreeNote tells the model there was no merge, so no conflict would have
// been reported.
const sharedTreeNote = "\n\n[No worktree could be made here (%s), " +
	"so any changes were made directly in the working directory.]"

// subagentUsage renders what a sub-agent run cost, appended to its result as
// Claude Code appends one to a Task result, so the parent (and the user
// reading the tool result) can see how much work a delegation took. Input
// counts every prompt token the child sent over its turns, and the cached part
// is given as well: it is most of a long run and costs far less, so the total
// alone makes a sub-agent look dearer than it was.
// (From PR #75.)
func subagentUsage(res Result, elapsed time.Duration) string {
	in := res.InputTokens + res.CacheReadInputTokens + res.CacheCreationInputTokens
	return fmt.Sprintf("\n\n<usage>turns: %d\ninput_tokens: %d (%d read from cache)\noutput_tokens: %d\nduration_ms: %d</usage>",
		res.NumTurns, in, res.CacheReadInputTokens, res.OutputTokens, elapsed.Milliseconds())
}

// worktreeCleanupTimeout bounds adoption and removal. Both are a handful of git
// commands on a tree that is already on disk; a limit this generous only ever
// fires on a repository that has gone wrong, and the alternative is a tool call
// that never returns.
const worktreeCleanupTimeout = 2 * time.Minute

// collect applies the child's work to the user's tree and tells the model what
// landed.
//
// The model is told because it has to be: it asked a child to change files, and
// "b.txt was not applied" changes what it should do next. A silent conflict
// would have it carry on describing work that is not in the tree.
func (s *Spawner) collect(ctx context.Context, ws Workspace, text string, progress func(string)) (string, RunStatus, string) {
	rep, err := ws.Adopt(ctx)
	// Whatever landed is reported as changed, conflicts or not: those files
	// are different now, and a check run before them is out of date.
	recordSubagentChanges(ctx, rep.Applied)
	if err != nil {
		reportf(progress, "  (could not apply the sub-agent's changes: %v)", err)
		return text + fmt.Sprintf("\n\n[The sub-agent's file changes could not be applied to the "+
			"working tree (%v). They are in %s.]", err, ws.Dir()), RunAdoptFailed, err.Error()
	}
	if rep.Conflicted {
		// The conflicting version exists only in the checkout, so removing it
		// would destroy the only copy of work the user may want.
		reportf(progress, "  ↳ %s", rep.Summary)
		return text + fmt.Sprintf("\n\n[Working tree: %s. The sub-agent's versions of those files "+
			"are in %s.]", rep.Summary, ws.Dir()) + commitsNote(rep.Commits, ws.Dir()), RunConflicted, rep.Summary
	}
	if err := ws.Remove(ctx); err != nil {
		reportf(progress, "  (left the sub-agent's checkout at %s: %v)", ws.Dir(), err)
	}
	if rep.Empty {
		return text + commitsNote(rep.Commits, ""), RunOK, ""
	}
	reportf(progress, "  ↳ %s", rep.Summary)
	return text + fmt.Sprintf("\n\n[Working tree: %s.]", rep.Summary) + commitsNote(rep.Commits, ""), RunOK, ""
}

// commitsNote tells the lead that the commits a sub-agent made in its
// worktree did not come back. The merge brings its changes, not its history:
// they arrive uncommitted, and the hashes in its report name nothing on the
// user's branches (the worktree is removed; kept names where it still is).
// Transferring commits is deliberately not attempted — the lead's tree has
// moved on, and a cherry-pick there is a decision, not bookkeeping — so the
// note says plainly what to do if a commit was wanted.
func commitsNote(commits []string, kept string) string {
	if len(commits) == 0 {
		return ""
	}
	noun := "commits"
	if len(commits) == 1 {
		noun = "commit"
	}
	where := "They were not carried over: their changes are in your working tree above, uncommitted, " +
		"and those hashes are on none of your branches — do not cite them."
	if kept != "" {
		where = "They were not carried over: the changes that applied are in your working tree, uncommitted, " +
			"and the commits themselves exist only in its checkout at " + kept + "."
	}
	return fmt.Sprintf("\n\n[The sub-agent made %d %s in its worktree (%s). %s If the task asked for a "+
		"commit, commit them yourself.]", len(commits), noun, strings.Join(commits, "; "), where)
}

// writesFiles reports whether this toolset can change the working tree.
//
// Four names rather than a capability on the Tool interface: these are the
// local tools that touch files, and the list is short and stable. MCP tools are
// deliberately not counted even when they are not read-only — their writes land
// on a server, which a second checkout does not isolate, and counting them
// would hand a research agent a pointless copy of the repository.
func writesFiles(r *tools.Registry) bool {
	for _, name := range []string{"Write", "Edit", "NotebookEdit", "Bash"} {
		if _, ok := r.Lookup(name); ok {
			return true
		}
	}
	return false
}

// reportf sends one formatted progress line, if anyone is listening.
func reportf(progress func(string), format string, args ...any) {
	if progress == nil {
		return
	}
	progress(fmt.Sprintf(format, args...))
}

func filterDeferred(deferred map[string]bool, registry *tools.Registry) map[string]bool {
	if len(deferred) == 0 {
		return nil
	}
	out := map[string]bool{}
	for name, ok := range deferred {
		if !ok {
			continue
		}
		if _, exists := registry.Lookup(name); exists {
			out[name] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Spawner) contextFor(dir string) string {
	if s.context == nil {
		return ""
	}
	return s.context(dir)
}
