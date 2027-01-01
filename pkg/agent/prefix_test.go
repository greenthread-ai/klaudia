package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
)

// versionedTool is a tool whose description a release or MCP server can change.
type versionedTool struct {
	hookTool
	desc string
}

func (v versionedTool) Description(context.Context) (string, error) { return v.desc, nil }

func named(name, desc string) tools.Tool {
	return versionedTool{hookTool{name: name, out: "ok"}, desc}
}

// prefixLog is a Recorder that keeps prefix updates, as a transcript does.
type prefixLog struct{ updates []json.RawMessage }

func (*prefixLog) Record(string, json.RawMessage) error { return nil }
func (l *prefixLog) RecordPrefix(u json.RawMessage) error {
	l.updates = append(l.updates, append(json.RawMessage(nil), u...))
	return nil
}

func describeForTest(from, to string) string { return "- was " + from + ", now " + to }

func lastUserText(p anthropic.BetaMessageNewParams) string {
	var b strings.Builder
	for _, m := range p.Messages[len(p.Messages)-1:] {
		for _, c := range m.Content {
			if c.OfText != nil {
				b.WriteString(c.OfText.Text + "\n")
			}
		}
	}
	return b.String()
}

// prefixRun is a conversation driven one prompt at a time, across processes.
type prefixRun struct {
	t      *testing.T
	p      *requestLog
	rec    *prefixLog
	prefix *Prefix
	opts   Options
	reg    *tools.Registry
}

func newPrefixRun(t *testing.T, ts ...tools.Tool) *prefixRun {
	r := &prefixRun{t: t, p: &requestLog{}, rec: &prefixLog{}, prefix: &Prefix{}, reg: tools.NewRegistry(ts...)}
	r.opts = Options{Model: "claude-opus-5-5", System: "v1", DescribeSystemChange: describeForTest}
	return r
}

// say sends a prompt and returns what the model was sent in that message.
func (r *prefixRun) say(prompt string) string {
	r.t.Helper()
	r.opts.Prompt, r.opts.Prefix, r.opts.Recorder = prompt, r.prefix, r.rec
	res, err := New(r.p, r.reg).Run(context.Background(), r.opts, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	r.opts.InitialMessages = res.Messages
	return lastUserText(r.p.reqs[len(r.p.reqs)-1])
}

// restart is a new process that read the transcript back.
func (r *prefixRun) restart(ts ...tools.Tool) {
	r.t.Helper()
	r.prefix = &Prefix{}
	r.prefix.Restore(r.rec.updates)
	r.reg = tools.NewRegistry(ts...)
	raw, err := json.Marshal(r.opts.InitialMessages)
	if err != nil {
		r.t.Fatal(err)
	}
	r.opts.InitialMessages = nil
	if err := json.Unmarshal(raw, &r.opts.InitialMessages); err != nil {
		r.t.Fatal(err)
	}
}

func (r *prefixRun) appendOnly() {
	r.t.Helper()
	if b := appendOnlyBreaks(r.p.reqs); len(b) != 0 {
		r.t.Errorf("the prefix changed: %q", b)
	}
}

// A resume in a later release, which reworded the system prompt and a tool,
// dropped a built-in and added one: the API is sent what it was sent before.
func TestPrefixSurvivesAReleaseAcrossResumes(t *testing.T) {
	r := newPrefixRun(t, named("Edit", "edits v1"), named("Gone", "x"))
	r.say("one")

	r.restart(named("Edit", "edits v2"), named("New", "brand new"))
	r.opts.System = "v2"
	got := r.say("two")
	for _, want := range []string{"two", systemNoteOpen, "was v1, now v2", "Edit has a new definition", "edits v2", "Gone is no longer available"} {
		if !strings.Contains(got, want) {
			t.Errorf("the model was not told %q:\n%s", want, got)
		}
	}
	last := r.p.reqs[len(r.p.reqs)-1]
	if !api.RevealedTools(last.Messages)["New"] {
		t.Error("the new tool was not revealed")
	}
	for _, tl := range last.Tools {
		if tl.OfTool.Name == "New" && !isDeferred(tl) {
			t.Error("a late tool must go out deferred: an ordinary one changes the prefix")
		}
	}
	// Told once, in this process and the next.
	if got := r.say("three"); strings.TrimSpace(got) != "three" {
		t.Errorf("told again: %s", got)
	}
	r.restart(named("Edit", "edits v2"), named("New", "brand new"))
	if got := r.say("four"); strings.TrimSpace(got) != "four" {
		t.Errorf("told again after another resume: %s", got)
	}
	// Only what is new since is told next.
	r.opts.System = "v3"
	if got := r.say("five"); !strings.Contains(got, "was v2, now v3") {
		t.Errorf("want the change since the last note: %s", got)
	}
	// The late tool is deferred, so outside the check; compare the others.
	for i := range r.p.reqs {
		var kept []anthropic.BetaToolUnionParam
		for _, tl := range r.p.reqs[i].Tools {
			if tl.OfTool.Name != "New" {
				kept = append(kept, tl)
			}
		}
		r.p.reqs[i].Tools = kept
	}
	r.appendOnly()
}

// An MCP server gaining a tool mid-run changes ToolSearch's description, which
// counts them; that alone cost a session 220 thinking blocks.
func TestPrefixHoldsWhenAnMCPServerChangesMidRun(t *testing.T) {
	r := newPrefixRun(t)
	search := "holds blender (1)"
	reload := hookTool{name: "Probe", out: "ok", fn: func(tools.Context) {
		r.reg.Replace(hookTool{name: "Probe", out: "ok"}, named("ToolSearch", "holds blender (2)"))
	}}
	r.reg = tools.NewRegistry(reload, named("ToolSearch", search))
	r.p.turns = []anthropic.BetaMessage{thinkingToolTurn(t, "a", "Probe"), thinkingToolTurn(t, "b", "Probe")}
	r.say("go")
	r.appendOnly()
	if all := canonical(r.p.reqs[1].Messages); strings.Count(all, "holds blender (2)") != 1 {
		t.Errorf("the model should be told once, with the next request: %s", all)
	}
}

// breakpointLog marks each request the way the Anthropic client does: in place,
// in the messages and tools it was handed.
type breakpointLog struct{ requestLog }

func (p *breakpointLog) StreamTurn(ctx context.Context, params anthropic.BetaMessageNewParams, s api.StreamSink) (anthropic.BetaMessage, error) {
	m, err := p.requestLog.StreamTurn(ctx, params, s)
	cc := anthropic.NewBetaCacheControlEphemeralParam()
	last := params.Messages[len(params.Messages)-1].Content
	if b := last[len(last)-1].OfText; b != nil {
		b.CacheControl = cc
	}
	params.Tools[0].OfTool.CacheControl = cc
	return m, err
}

// Found live: a marked first message was taken for another conversation, and
// web_search and web_fetch, whose names the SDK leaves blank, for one tool.
func TestPrefixWithBreakpointsAndWebTools(t *testing.T) {
	p := &breakpointLog{requestLog{turns: []anthropic.BetaMessage{thinkingToolTurn(t, "a", "Probe")}}}
	rec := &prefixLog{}
	opts := Options{Prompt: "go", Model: "claude-opus-5-5", System: "v1", WebTools: true, Recorder: rec, Prefix: &Prefix{}, DescribeSystemChange: describeForTest}
	res, err := New(p, tools.NewRegistry(hookTool{name: "Probe", out: "ok"})).Run(context.Background(), opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts.Prompt, opts.InitialMessages, opts.Prefix = "again", res.Messages, &Prefix{}
	opts.Prefix.Restore(rec.updates)
	if _, err := New(p, tools.NewRegistry(hookTool{name: "Probe", out: "ok"})).Run(context.Background(), opts, nil); err != nil {
		t.Fatal(err)
	}
	if len(rec.updates) != 1 {
		t.Errorf("recorded %d times, want once: %s", len(rec.updates), rec.updates)
	}
	if strings.Contains(string(rec.updates[0]), "cache_control") {
		t.Error("a cache breakpoint was recorded")
	}
	for i, r := range p.reqs {
		if got := canonical(r.Tools); !strings.Contains(got, `"web_search"`) || !strings.Contains(got, `"web_fetch"`) || len(r.Tools) != 3 {
			t.Errorf("request %d: want Probe and both web tools, got %s", i+1, got)
		}
	}
	if got := lastUserText(p.reqs[2]); strings.TrimSpace(got) != "again" {
		t.Errorf("told of a change that did not happen: %s", got)
	}
}

// A rewind past the note takes the knowledge with it, so it is told again.
func TestPrefixTellsAgainAfterARewind(t *testing.T) {
	r := newPrefixRun(t, named("Edit", "e1"))
	r.say("one")
	before := r.opts.InitialMessages
	r.opts.System = "v2"
	r.reg = tools.NewRegistry(named("Edit", "e2"))
	r.say("two")
	r.opts.InitialMessages = before
	if got := r.say("two again"); !strings.Contains(got, "was v1, now v2") || !strings.Contains(got, "e2") {
		t.Errorf("not told after the rewind: %s", got)
	}
}

// A different conversation (after /clear or a compaction) has no thinking to
// protect and takes the current prompt and tools; the old one, resumed, does not.
func TestPrefixIsPerConversation(t *testing.T) {
	r := newPrefixRun(t, named("Edit", "e1"))
	r.say("one")
	old := r.opts.InitialMessages
	r.opts.System, r.opts.InitialMessages = "v2", nil
	if got := r.say("fresh start"); strings.TrimSpace(got) != "fresh start" {
		t.Errorf("a new conversation was told of a change: %s", got)
	}
	if got := r.p.reqs[1].System[0].Text; got != "v2" {
		t.Errorf("a new conversation was sent %q", got)
	}
	r.restart(named("Edit", "e1"))
	r.opts.InitialMessages = old
	r.say("back")
	if got := r.p.reqs[2].System[0].Text; got != "v1" {
		t.Errorf("the first conversation was sent %q", got)
	}
}

// A session from before the prefix was recorded has its prompt alone.
func TestPrefixFromAnOlderTranscript(t *testing.T) {
	r := newPrefixRun(t, named("Edit", "e1"))
	r.say("one")
	r.prefix = &Prefix{}
	r.prefix.RestoreSystem("v1")
	r.prefix.RestoreUnrecorded("old release")
	r.opts.System = "v2"
	if got := r.say("two"); !strings.Contains(got, "was v1, now v2") || strings.Contains(got, toolNoteHeader) {
		t.Errorf("got %s", got)
	}
	r.appendOnly()
	// notes() clearing legacy left it, and the run's one send used it up.
	if r.prefix.unrecorded != "" {
		t.Errorf("unrecorded = %q after the first send", r.prefix.unrecorded)
	}
}

// RestoreUnrecorded outlives notes(), which consumes RestoreSystem's prompt,
// and is handed out by the first send alone.
func TestPrefixUnrecordedIsUsedOnce(t *testing.T) {
	p := &Prefix{}
	p.RestoreSystem("v1")
	p.RestoreUnrecorded("old release")
	history := []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("hi"))}
	p.notes(history, "v1", nil, describeForTest)
	if p.legacy != "" {
		t.Fatalf("notes() kept legacy %q", p.legacy)
	}
	if prev, why := p.sent(sentRequest{system: "v1"}); prev != nil || why != "old release" {
		t.Errorf("first send: previous %v, why %q", prev, why)
	}
	if _, why := p.sent(sentRequest{system: "v1"}); why != "" {
		t.Errorf("second send: why %q, want none", why)
	}
}

// An embedder that does not word changes keeps the old behaviour.
func TestPrefixWithoutDescribeSendsTheNewPrompt(t *testing.T) {
	r := newPrefixRun(t, named("Edit", "e1"))
	r.opts.DescribeSystemChange = nil
	r.say("one")
	r.opts.System = "v2"
	r.say("two")
	if got := r.p.reqs[1].System[0].Text; got != "v2" {
		t.Errorf("sent %q", got)
	}
}

// A fork writes to a transcript of its own, which has to stand alone.
func TestPrefixUnsavedIsWrittenWhole(t *testing.T) {
	r := newPrefixRun(t, named("Edit", "e1"))
	r.say("one")
	r.restart(named("Edit", "e2"))
	r.prefix.Unsaved()
	r.rec = &prefixLog{}
	r.opts.System = "v2"
	r.say("two")
	r.restart(named("Edit", "e2"))
	if got := r.say("three"); strings.TrimSpace(got) != "three" {
		t.Errorf("told again: %s", got)
	}
	r.appendOnly()
}

func TestWhyDropped(t *testing.T) {
	msg := func(s string) anthropic.BetaMessageParam {
		return anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(s))
	}
	tool := func(d string) []anthropic.BetaToolUnionParam {
		return []anthropic.BetaToolUnionParam{{OfTool: &anthropic.BetaToolParam{Name: "T", Description: anthropic.String(d)}}}
	}
	base := sentRequest{system: "s", tools: tool("a"), messages: []anthropic.BetaMessageParam{msg("1"), msg("2")}}
	for _, c := range []struct {
		name string
		prev *sentRequest
		now  sentRequest
		want string
	}{
		{"first request", nil, base, "earlier Klaudia process"},
		{"system", &base, sentRequest{system: "x", tools: base.tools, messages: base.messages}, "system prompt"},
		{"tool", &base, sentRequest{system: "s", tools: tool("b"), messages: base.messages}, "tools changed: T"},
		{"message", &base, sentRequest{system: "s", tools: base.tools, messages: []anthropic.BetaMessageParam{msg("1"), msg("x")}}, "message 1 of 2"},
		{"cut", &base, sentRequest{system: "s", tools: base.tools, messages: base.messages[:1]}, "cut from 2"},
	} {
		if got := whyDropped(c.prev, c.now, ""); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := whyDropped(&base, base, ""); got != "" {
		t.Errorf("nothing changed: got %q", got)
	}
	// A resume of a session whose release recorded no prefix says so.
	if got := whyDropped(nil, base, "old release"); got != "old release" {
		t.Errorf("first request of an unrecorded session: got %q", got)
	}
	// It words the first request only: a later one is compared as ever.
	if got := whyDropped(&base, base, "old release"); got != "" {
		t.Errorf("later request: got %q", got)
	}
}
