package agent

import (
	"context"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/plan"
	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

// Turn is everything a frontend varies from one user turn to the next: the
// prompt, the history it continues, and the callbacks through which the loop
// reaches back out to whoever is driving it.
//
// It is a struct and not a parameter list, and that is the whole point of the
// type. Each frontend used to declare its own RunFunc — tui.RunFunc took nine
// positional parameters, streamjson.RunFunc took five — and the CLI wrote a
// separate closure per mode that assigned the fields of Options by hand. Two
// consequences, both of which were live bugs rather than hypotheticals:
//
//   - A frontend that *omitted* a capability was indistinguishable from one that
//     did not want it. The stream-json closure never set Asker or Planner, so
//     AskUserQuestion and ExitPlanMode were silently dead over that transport:
//     the model called them and got told there was nobody to ask, on a channel
//     whose entire purpose is an editor with a user sitting in front of it.
//   - Adding a parameter meant touching every frontend, so nobody did. The
//     capability gap between the TUI and the embedding channel only ever widened.
//
// With a struct the loop does the copying (see Apply) and a frontend states what
// it supports by setting fields. A new capability is a new field that existing
// frontends leave zero, which is exactly the behaviour they had before it existed.
type Turn struct {
	// Prompt is the user's new input for this turn. It is appended after History.
	Prompt string
	// History is the conversation so far — Result.Messages from the previous
	// turn, or a resumed transcript for the first.
	History []anthropic.BetaMessageParam
	// Emit receives the loop's event stream. Required: a nil Emit means the
	// frontend shows the user nothing.
	Emit Emitter
	// Approver resolves permission asks, including host changes. Nil means
	// DenyAll.
	Approver Approver
	// Asker, if set, lets AskUserQuestion (and MCP elicitation, which is pointed
	// at the same prompt) reach the user.
	Asker tools.Asker
	// Planner, if set, handles ExitPlanMode approval.
	Planner tools.Planner
	// Interject is polled for input the user typed while the turn was running.
	// Nil means nothing can interrupt — correct for a one-shot transport.
	Interject func() Interjection
	// BeforeEdit is called with the paths a mutating tool is about to change,
	// synchronously, just before it runs. Nil means no undo checkpointing.
	BeforeEdit func(tool string, paths []string)
	// Mode, if set, is the live permission mode for this turn, overriding
	// whatever the caller put in Options.Permission.
	//
	// A function and not a value, for the same reason permission.Context uses
	// one: the mode can change in the middle of a turn — /mode bypass, or
	// ExitPlanMode being approved — and every tool dispatch after that should
	// see the new one rather than waiting for the next turn boundary.
	//
	// It is here rather than left to the caller because the frontend is the
	// only thing that knows which conversation a turn belongs to, and the ACP
	// frontend has more than one: its permission mode is per editor session,
	// so a single mode resolved by the CLI at startup cannot be right for all
	// of them. Nil keeps the caller's own Permission context, which is what a
	// frontend with one fixed mode wants.
	Mode func() permission.Mode
	// Swarm, if set, reports whether the user has asked for work to be split
	// between sub-agents (swarmmode.go), read live as Mode is. Nil is a
	// frontend without the setting.
	Swarm func() bool
	// Recorder, if set, is the transcript this turn belongs to, overriding the
	// process-wide one the caller opened.
	//
	// Here for the same reason Mode is: a frontend with more than one
	// conversation is the only thing that knows which. With one process-wide
	// transcript, two ACP threads appended to the same file — interleaving two
	// conversations into one, so session/load replayed something that never
	// happened. Nil keeps the caller's recorder.
	Recorder Recorder
	// Plan, if set, is this conversation's plan store, overriding the
	// process-wide one the caller built. The same reason again: the ACP
	// frontend holds several conversations, and with one store they shared
	// one step list and one plan file. Nil keeps the caller's store.
	Plan *plan.Store
	// Prefix, if set, is this conversation's kept system prompt and tools,
	// overriding the process-wide one, for the reason Plan is here.
	Prefix *Prefix
	// Session, if set, is this conversation's session id, overriding the
	// caller's (Options.Session) — for the reason Recorder is here: one ACP
	// process holds several conversations, and the sub-agent runs each one
	// launches are recorded under its id, not under the process's.
	Session string
	// ReadText, if set, reads a text file on the frontend's behalf instead of
	// from disk: path, a 1-based start line and a line limit (0 for "all"),
	// returning the requested window.
	//
	// The ACP frontend sets it so Read goes through the editor, which hands back
	// the user's *unsaved buffer*. Reading disk while the user looks at
	// unsaved edits is how the model ends up reasoning about text that is no
	// longer there. Nil — every other frontend — reads disk.
	ReadText func(ctx context.Context, path string, line, limit int) (string, error)
	// Background, if set, runs the Agent tool's run_in_background work past
	// the end of the call and reports it back to this frontend (see
	// Background in background.go). Nil — a frontend with no one left to
	// report to, like a one-shot headless run — keeps every sub-agent in the
	// foreground.
	Background tools.BackgroundRunner
	// AwaitBackground makes the turn wait for the background sub-agents it
	// started before it ends, and hand their results to the model first (see
	// Options.AwaitBackground). The goal and plan loops set it, so a round
	// cannot end — or the next start — while its sub-agents still change
	// files; an interactive turn answers false and keeps talking. It is read
	// when the turn is about to end, not when it starts: approving a plan with
	// "keep going" makes the turn already running the run's first round.
	AwaitBackground func() bool
	// Notice, if set, is called as the turn starts; a non-empty answer is put
	// ahead of the prompt for the model. It is how a resumed conversation
	// learns what the process before it never saw finish — sub-agent runs
	// whose work sits in a worktree (RunRecorder) — so it picks that up rather
	// than starting the job again. The frontend's function answers once and
	// then "": the model is told on the first turn after a resume, not on
	// every one.
	Notice func() string
}

// Apply copies the turn onto opts, leaving every other field of opts alone.
//
// Frontends and the CLI call this instead of assigning the fields themselves.
// The assignment list is written once, here, next to the struct it mirrors —
// which is the property the old per-frontend lists did not have.
func (t Turn) Apply(opts *Options) {
	opts.Prompt = t.Prompt
	opts.InitialMessages = t.History
	opts.Approver = t.Approver
	opts.Asker = t.Asker
	opts.Planner = t.Planner
	opts.Interject = t.Interject
	opts.BeforeEdit = t.BeforeEdit
	opts.ReadText = t.ReadText
	opts.Background = t.Background
	opts.AwaitBackground = t.AwaitBackground
	opts.Swarm = t.Swarm
	if t.Notice != nil {
		if n := t.Notice(); n != "" {
			if opts.Prompt == "" {
				opts.Prompt = n
			} else {
				opts.Prompt = n + "\n\n" + opts.Prompt
			}
		}
	}
	// Overridden, not cleared: a nil Mode leaves whatever permission context
	// the caller built, so a frontend with one fixed mode need not restate it
	// on every turn.
	if t.Mode != nil {
		opts.Permission.Mode = t.Mode
	}
	// Same again: a nil Recorder leaves the caller's process-wide transcript
	// rather than turning persistence off.
	if t.Recorder != nil {
		opts.Recorder = t.Recorder
	}
	if t.Plan != nil {
		opts.Plan = t.Plan
	}
	if t.Prefix != nil {
		opts.Prefix = t.Prefix
	}
	if t.Session != "" {
		opts.Session = t.Session
	}
}

// RunFunc runs one turn to completion and reports the result. The CLI supplies
// it, closing over the provider, tools, model, system prompt and permission
// context; the frontend calls it once per prompt and carries Result.Messages
// forward as the next Turn's History.
type RunFunc func(ctx context.Context, turn Turn) (Result, error)
