// Package streamjson implements the bidirectional stream-json frontend: a
// persistent agent driven over stdin/stdout with newline-delimited JSON. This
// is the embedding channel used by SDKs and editor integrations — no terminal
// required. (An ACP editor integration speaks ACP instead; see internal/acp.)
//
// Protocol (matching the JS reference):
//
//	in:  {"type":"user","message":{"role":"user","content":"..."}}
//	in:  {"type":"control_response","response":{"subtype":"success",
//	      "request_id":"<id>","response":{...}}}
//	out: assistant / tool_use / tool_result / compaction / notice /
//	     permission_mode / plan events (agent.Event)
//	out: {"type":"plan","plan":{"items":[{"content","status","active_form"}],
//	      "approved":bool,"path","rev"}} — the whole list, sent whenever it
//	      changes; "items":[] is a cleared plan. A Klaudia extension.
//	out: {"type":"control_request","request_id":"<id>","request":{...}}
//	out: {"type":"result", ...}
//
// Three control_request subtypes, all answered on the same request_id channel:
//
//	can_use_tool: {"tool_name","input","tool_use_id","specifier","suggestion",
//	               "host_change":{...}} -> {"behavior":"allow"|"deny","message"}
//	ask_user:     {"question","options":[{"label","description"}]} -> {"label"}
//	exit_plan:    {"plan"} -> {"approved":bool,"message"}
//
// can_use_tool is the one the JS reference defines. ask_user and exit_plan are
// Klaudia extensions, added because without them AskUserQuestion and
// ExitPlanMode were dead over this transport: the CLI had no wire form to put
// them in, so it passed no Asker and no Planner and the model was told there was
// nobody to ask — on the channel whose whole purpose is a client with a user in
// front of it. A peer that does not implement them should answer with an error,
// which is read as "cancelled" and leaves the model where it was before.
//
// Every control_request waits at most Driver.AskTimeout for its answer
// (DefaultAskTimeout unless --ask-timeout says otherwise). An unanswered
// can_use_tool is denied, and an unanswered ask_user or exit_plan fails, with
// a message saying the client did not answer, so a peer that does not
// implement the control protocol sees a finished turn, not a hung process.
package streamjson

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/google/uuid"

	"github.com/greenthread-ai/klaudia/internal/config"
	"github.com/greenthread-ai/klaudia/internal/hostgate"
	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/agent"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// RunFunc runs one user turn to completion. It is the shared frontend contract
// — see agent.Turn.
type RunFunc = agent.RunFunc

// inMessage is a decoded stdin line.
type inMessage struct {
	Type     string          `json:"type"`
	Message  json.RawMessage `json:"message,omitempty"`
	Response *controlResp    `json:"response,omitempty"`
}

type controlResp struct {
	Subtype   string          `json:"subtype"`
	RequestID string          `json:"request_id"`
	Response  json.RawMessage `json:"response,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// ok reports whether the peer answered rather than failed. A missing subtype is
// treated as success so that a peer which only ever echoes request_id and a
// payload still works; an explicit error, or an unparseable payload, is not.
func (r *controlResp) ok() bool {
	return r != nil && r.Error == "" && (r.Subtype == "" || r.Subtype == "success")
}

// permissionAnswer is the payload inside a can_use_tool control response.
type permissionAnswer struct {
	Behavior string `json:"behavior"`
	Message  string `json:"message,omitempty"`
}

// askAnswer is the payload inside an ask_user control response.
type askAnswer struct {
	Label string `json:"label"`
}

// planAnswer is the payload inside an exit_plan control response.
type planAnswer struct {
	Approved bool   `json:"approved"`
	Message  string `json:"message,omitempty"`
}

// Driver runs the stream-json protocol over a reader/writer pair.
type Driver struct {
	// Init is added to the system/init line Run writes first (session id,
	// model, cwd — whatever the host knows).
	Init map[string]any
	// Interject, if set, is each turn's source of reports that arrive while
	// it runs (a background job exiting); see agent.Inbox.
	Interject func() agent.Interjection
	// Background, if set, runs the Agent tool's run_in_background work past
	// the turn; see agent.Background.
	Background tools.BackgroundRunner
	// Recover, if set, is asked once, as Run starts, what the session it
	// continues left unfinished: the sub-agents whose work or answer never
	// reached the conversation. A non-empty note goes to the model with the
	// first turn (Turn.Notice) so it resumes them rather than starting again;
	// a non-empty notice is written to the peer straight after the init line
	// as a notice event ({"type":"notice","content":...}). Nil, or a session
	// with nothing unfinished, changes nothing.
	Recover func() (note, notice string)
	// AskTimeout bounds the wait for the answer to each control_request; an
	// unanswered one is denied or fails when it elapses. Zero or negative
	// waits until the turn ends, as the JS reference does.
	AskTimeout time.Duration
	out        io.Writer
	mu         sync.Mutex // serializes writes to out
	pending    sync.Map   // request_id -> chan *controlResp
}

// DefaultAskTimeout bounds how long a control_request waits for its answer
// when the CLI does not say otherwise.
//
// The JS reference waits forever, and so did this driver. Forever is the wrong
// default for an embedding channel: the peer is a program, and one that never
// answers (it never implemented control responses, or it stalled) left the
// agent wedged mid-turn with no output and no exit. Ten minutes is a
// judgement, not a measurement: long enough for a person behind an editor
// integration to read a prompt and decide, short enough that an unattended
// pipeline fails inside the run rather than at whatever outer timeout kills
// it. (From PR #7.)
const DefaultAskTimeout = 10 * time.Minute

// NewDriver builds a Driver writing to w, waiting DefaultAskTimeout for each
// control_response.
func NewDriver(w io.Writer) *Driver {
	return &Driver{out: w, AskTimeout: DefaultAskTimeout}
}

// Run reads messages from r until EOF, running the agent for each user message.
// history seeds a resumed conversation (may be nil). Permission asks, questions
// and plan approvals are emitted as control_request lines and block until the
// peer sends the matching control_response.
func (d *Driver) Run(ctx context.Context, r io.Reader, history []anthropic.BetaMessageParam, run RunFunc) error {
	// The first line says what follows: a peer checks schema_version before
	// it parses an event, and an unknown version is its cue to stop rather
	// than misread renamed fields (agent.EventSchemaVersion).
	d.write(initLine(d.Init))
	var note string
	if d.Recover != nil {
		var notice string
		note, notice = d.Recover()
		if notice != "" {
			d.write(agent.Event{Type: agent.EventNotice, Content: notice})
		}
	}
	lines := make(chan inMessage, 8)

	// Reader goroutine: route control responses to waiters, user messages to
	// the run loop.
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for sc.Scan() {
			var m inMessage
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				continue
			}
			if m.Type == "control_response" {
				d.deliverControlResponse(m.Response)
				continue
			}
			lines <- m
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-lines:
			if !ok {
				return nil // stdin closed
			}
			if m.Type != "user" {
				continue
			}
			prompt := decodeUserContent(m.Message)
			if prompt == "" {
				continue
			}
			// The note rides the first turn only: Apply asks for it once per
			// turn, and a second asking would repeat it to the model.
			var notice func() string
			if note != "" {
				n := note
				note = ""
				notice = func() string { return n }
			}
			res, err := run(ctx, agent.Turn{
				Notice:     notice,
				Prompt:     prompt,
				History:    history,
				Emit:       func(ev agent.Event) { d.write(ev) },
				Approver:   &controlApprover{driver: d},
				Asker:      &controlAsker{driver: d},
				Planner:    &controlPlanner{driver: d},
				Interject:  d.Interject,
				Background: d.Background,
			})
			if res.Messages != nil {
				history = res.Messages // carry conversation forward
			}
			d.write(resultEvent(res, err))
		}
	}
}

// Notify writes a system line outside any turn — {"type":"system",
// "subtype":subtype, ...fields} — for something the peer should know about
// between turns, such as a background job exiting. Safe from any goroutine.
func (d *Driver) Notify(subtype string, fields map[string]any) {
	line := map[string]any{"type": "system", "subtype": subtype}
	for k, v := range fields {
		line[k] = v
	}
	d.write(line)
}

// write emits one JSON line, serialized against concurrent writers.
func (d *Driver) write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, _ = d.out.Write(b)
	_, _ = d.out.Write([]byte("\n"))
}

// deliverControlResponse resolves a pending control request.
func (d *Driver) deliverControlResponse(resp *controlResp) {
	if resp == nil || resp.RequestID == "" {
		return
	}
	ch, ok := d.pending.LoadAndDelete(resp.RequestID)
	if !ok {
		return
	}
	ch.(chan *controlResp) <- resp
}

// errNoAnswer is returned when the turn was cancelled before the peer replied.
var errNoAnswer = errors.New("cancelled")

// request emits one control_request and blocks until the peer answers it, ctx
// is cancelled, or AskTimeout passes. The payload's "subtype" selects the
// request kind. An answer that arrives after the timeout finds no waiter (the
// deferred Delete has run) and is dropped, not applied to a later request.
func (d *Driver) request(ctx context.Context, payload map[string]any) (*controlResp, error) {
	id := uuid.NewString()
	ch := make(chan *controlResp, 1)
	d.pending.Store(id, ch)
	defer d.pending.Delete(id)

	d.write(map[string]any{
		"type":       "control_request",
		"request_id": id,
		"request":    payload,
	})

	// A nil channel never fires, so no timeout is the unbounded wait.
	var timeout <-chan time.Time
	if d.AskTimeout > 0 {
		timer := time.NewTimer(d.AskTimeout)
		defer timer.Stop()
		timeout = timer.C
	}

	select {
	case <-ctx.Done():
		return nil, errNoAnswer
	case resp := <-ch:
		return resp, nil
	case <-timeout:
		return nil, fmt.Errorf("the client was sent a %v control_request but no control_response arrived within %s; "+
			"a stream-json client must answer control requests", payload["subtype"], d.AskTimeout)
	}
}

// controlApprover emits a can_use_tool request and waits for the peer's answer.
type controlApprover struct {
	driver *Driver
}

func (a *controlApprover) Approve(ctx context.Context, req agent.ApprovalRequest) permission.Decision {
	payload := map[string]any{
		"subtype":   "can_use_tool",
		"tool_name": req.ToolName,
		"input":     json.RawMessage(req.Input),
	}
	// The fields below used to be dropped on the floor, which made every ask
	// look the same. The host-change one is the damaging omission: "allow Bash?"
	// is the wrong question to put to someone about `systemctl restart nginx`,
	// and a peer that cannot tell the two apart cannot render the right card.
	if req.ToolUseID != "" {
		payload["tool_use_id"] = req.ToolUseID
	}
	if req.Specifier != "" {
		payload["specifier"] = req.Specifier
	}
	if req.Suggestion != "" {
		payload["suggestion"] = req.Suggestion
	}
	if hostgate.CardOf(req) != nil {
		// Fields lives on hostgate.HostChange because ACP needs the same
		// rendering, and two copies of "which fields to omit" would drift.
		payload["host_change"] = hostgate.CardOf(req).Fields()
	}

	resp, err := a.driver.request(ctx, payload)
	if err != nil {
		return permission.Decision{Behavior: permission.Deny, Message: err.Error()}
	}
	decision := permission.Decision{Behavior: permission.Deny, Message: "denied"}
	if resp.ok() && len(resp.Response) > 0 {
		var ans permissionAnswer
		if json.Unmarshal(resp.Response, &ans) == nil {
			if ans.Behavior == "allow" {
				decision = permission.Decision{Behavior: permission.Allow}
			} else {
				decision = permission.Decision{Behavior: permission.Deny, Message: ans.Message}
			}
		}
	}
	return decision
}

// controlAsker emits an ask_user request for AskUserQuestion and for MCP
// elicitation, which is pointed at the same Asker.
type controlAsker struct {
	driver *Driver
}

func (a *controlAsker) Ask(ctx context.Context, question string, options []tools.AskOption) (string, error) {
	opts := make([]map[string]string, 0, len(options))
	for _, o := range options {
		entry := map[string]string{"label": o.Label}
		if o.Description != "" {
			entry["description"] = o.Description
		}
		opts = append(opts, entry)
	}
	resp, err := a.driver.request(ctx, map[string]any{
		"subtype":  "ask_user",
		"question": question,
		"options":  opts,
	})
	if err != nil {
		return "", err
	}
	if !resp.ok() {
		// A peer that has not implemented ask_user lands here. Returning an
		// error rather than picking the first option matters: the model is told
		// the question could not be put, and carries on without inventing an
		// answer the user never gave.
		msg := resp.Error
		if msg == "" {
			msg = "the client could not ask the user"
		}
		return "", errors.New(msg)
	}
	var ans askAnswer
	if err := json.Unmarshal(resp.Response, &ans); err != nil || ans.Label == "" {
		return "", errors.New("the client returned no answer")
	}
	return ans.Label, nil
}

// controlPlanner emits an exit_plan request for ExitPlanMode.
type controlPlanner struct {
	driver *Driver
}

func (p *controlPlanner) ExitPlan(ctx context.Context, plan string) (bool, error) {
	resp, err := p.driver.request(ctx, map[string]any{
		"subtype": "exit_plan",
		"plan":    plan,
	})
	if err != nil {
		return false, err
	}
	if !resp.ok() {
		msg := resp.Error
		if msg == "" {
			msg = "the client could not review the plan"
		}
		return false, errors.New(msg)
	}
	var ans planAnswer
	if err := json.Unmarshal(resp.Response, &ans); err != nil {
		return false, errors.New("the client returned no decision")
	}
	if !ans.Approved && ans.Message != "" {
		return false, errors.New(ans.Message)
	}
	return ans.Approved, nil
}

// decodeUserContent extracts the text of a user message whose content is either
// a string or an array of content blocks.
func decodeUserContent(raw json.RawMessage) string {
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return ""
	}
	var s string
	if json.Unmarshal(msg.Content, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(msg.Content, &blocks) == nil {
		var out string
		for _, b := range blocks {
			if b.Type == "text" {
				out += b.Text
			}
		}
		return out
	}
	return ""
}

// resultEvent builds the terminal result line for a turn.
//
// It carries the turn's token usage in the same shape as the -p path's
// ResultMessage (cli/headless.go), so an embedder can account for a turn from
// the result line alone. Before this the embedding channel's result had no
// usage at all; the per-call "usage" delta events were the only counts an
// embedder ever saw, and one that only read the result (msp-agent) reported
// 0→0 tokens for every turn.
func resultEvent(res agent.Result, err error) map[string]any {
	m := map[string]any{
		"type":        "result",
		"subtype":     "success",
		"is_error":    err != nil,
		"num_turns":   res.NumTurns,
		"result":      res.Text,
		"stop_reason": res.StopReason,
		"usage": map[string]any{
			"input_tokens":                res.InputTokens,
			"output_tokens":               res.OutputTokens,
			"cache_read_input_tokens":     res.CacheReadInputTokens,
			"cache_creation_input_tokens": res.CacheCreationInputTokens,
		},
	}
	switch {
	case err != nil:
		m["subtype"] = "error_during_execution"
		m["result"] = "Error: " + config.Hints.FriendlyError(err)
	case agent.TurnEndedEmpty(res.Text):
		// A refusal or a limit completes cleanly at the protocol level and says
		// nothing. Reporting subtype "success" with an empty result let a
		// pipeline treat a refusal as a finished task — the same bug the
		// headless path already fixes, which this one had not inherited.
		if note := agent.TurnNote(res.StopReason, false); note != "" {
			m["subtype"] = res.StopReason
			m["is_error"] = true
			m["result"] = note
		}
	}
	return m
}

// initLine is the system/init line that opens a stream-json session, as
// Claude Code's does, carrying the Event schema version.
func initLine(extra map[string]any) map[string]any {
	m := map[string]any{"type": "system", "subtype": "init", "schema_version": agent.EventSchemaVersion}
	for k, v := range extra {
		if _, taken := m[k]; !taken {
			m[k] = v
		}
	}
	return m
}
