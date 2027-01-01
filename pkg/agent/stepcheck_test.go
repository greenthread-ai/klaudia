package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/plan"
)

// textStreamer is msgCapture that streams each reply's text through the sink,
// as a real provider does, so a test can see what the user was shown. A nil
// reply in the script is a failed request.
type textStreamer struct {
	mu    sync.Mutex
	msgs  [][]anthropic.BetaMessageParam
	reply []*anthropic.BetaMessage
}

func (c *textStreamer) StreamTurn(_ context.Context, p anthropic.BetaMessageNewParams, sink api.StreamSink) (anthropic.BetaMessage, error) {
	c.mu.Lock()
	c.msgs = append(c.msgs, p.Messages)
	i := len(c.msgs) - 1
	c.mu.Unlock()
	if i >= len(c.reply) {
		return anthropic.BetaMessage{StopReason: "end_turn"}, nil
	}
	if c.reply[i] == nil {
		return anthropic.BetaMessage{}, errors.New("overloaded")
	}
	for _, b := range c.reply[i].Content {
		if b.Type == "text" && sink.OnText != nil {
			sink.OnText(b.Text)
		}
	}
	return *c.reply[i], nil
}

// mixedTurn is a reply with text and one tool call.
func mixedTurn(t *testing.T, text, id, name, input string) anthropic.BetaMessage {
	t.Helper()
	m := toolTurn(t, id, name, input)
	withText := textTurn(t, text)
	m.Content = append(withText.Content, m.Content...)
	return m
}

const (
	twoOpen  = `{"todos":[{"content":"write it","status":"in_progress","activeForm":"Writing it"},{"content":"test it","status":"pending","activeForm":"Testing it"}]}`
	oneTick  = `{"todos":[{"content":"write it","status":"completed","activeForm":"Writing it"},{"content":"test it","status":"in_progress","activeForm":"Testing it"}]}`
	allTicks = `{"todos":[{"content":"write it","status":"completed","activeForm":"Writing it"},{"content":"test it","status":"completed","activeForm":"Testing it"}]}`
)

type stepCheckRun struct {
	res      Result
	err      error
	shown    string // every assistant delta the user was shown
	provider *textStreamer
	store    *plan.Store
	flips    int
}

func runStepCheck(t *testing.T, ctx context.Context, opts Options, replies ...*anthropic.BetaMessage) stepCheckRun {
	t.Helper()
	r := stepCheckRun{provider: &textStreamer{reply: replies}, store: plan.New("")}
	tw, err := tools.NewTodoWrite(r.store)
	if err != nil {
		t.Fatal(err)
	}
	l := New(r.provider, tools.NewRegistry(tw, flipTool{onRun: func() { r.flips++ }}))
	opts.Prompt, opts.Model, opts.Permission, opts.Plan = "go", "test", permission.Context{}, r.store
	var b strings.Builder
	r.res, r.err = l.Run(ctx, opts, func(e Event) {
		if e.Type == EventAssistant {
			b.WriteString(e.Text)
		}
	})
	r.shown = b.String()
	return r
}

func p(m anthropic.BetaMessage) *anthropic.BetaMessage { return &m }

// lastText is the text of the last message of request i.
func (r stepCheckRun) lastText(i int) string {
	req := r.provider.msgs[i]
	var b strings.Builder
	for _, blk := range req[len(req)-1].Content {
		if blk.OfText != nil {
			b.WriteString(blk.OfText.Text)
		}
	}
	return b.String()
}

// Measured over 149 recorded turns that used TodoWrite: 105 ended with steps
// open, only 3 of those had been reminded (the reminder waits 20 rounds), and
// most ran more tools after the last TodoWrite. So the end of the turn is
// checked: a final reply with steps open, after tools ran since the list was
// written, is asked once to bring the list up to date — and the user sees
// nothing of it, and Result.Text is the reply they did see.
func TestEndOfTurnStepCheck(t *testing.T) {
	r := runStepCheck(t, context.Background(), Options{},
		p(toolTurn(t, "t1", "TodoWrite", twoOpen)),
		p(toolTurn(t, "t2", "Flip", `{}`)),
		p(textTurn(t, "All done: it is written.")),
		p(mixedTurn(t, "Updated.", "t3", "TodoWrite", oneTick)),
	)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if n := len(r.provider.msgs); n != 4 {
		t.Fatalf("requests = %d, want 4: the turn ended without checking the list", n)
	}
	note := r.lastText(3)
	for _, want := range []string{planNudgeHeader, "- [ ] write it _(in progress)_", "leave", "not done"} {
		if !strings.Contains(note, want) {
			t.Errorf("the check lacks %q:\n%s", want, note)
		}
	}
	if !IsContextNote(note) {
		t.Error("the check would read as something the user typed")
	}
	if items := r.store.Snapshot().Items; items[0].Status != plan.StatusCompleted {
		t.Errorf("the list was not updated: %+v", items)
	}
	if r.res.Text != "All done: it is written." {
		t.Errorf("Result.Text = %q, want the reply the user saw", r.res.Text)
	}
	if r.shown != "All done: it is written." {
		t.Errorf("the user was shown %q: a second answer", r.shown)
	}
	for _, m := range r.res.Messages {
		for _, b := range m.Content {
			if b.OfText != nil && strings.Contains(b.OfText.Text, "Updated.") {
				t.Error("the check's reply text is in the history, where a replay would show it")
			}
		}
	}
}

// Many open lists are right: waiting for the user, for background work, or
// left for later. Answering without a TodoWrite leaves it, and leaves no trace.
func TestStepCheckCanLeaveTheList(t *testing.T) {
	r := runStepCheck(t, context.Background(), Options{},
		p(toolTurn(t, "t1", "TodoWrite", twoOpen)),
		p(toolTurn(t, "t2", "Flip", `{}`)),
		p(textTurn(t, "Waiting for you to choose.")),
		p(textTurn(t, "ok")),
	)
	if r.err != nil || len(r.provider.msgs) != 4 {
		t.Fatalf("err %v, requests %d", r.err, len(r.provider.msgs))
	}
	if items := r.store.Snapshot().Items; items[0].Status != plan.StatusInProgress {
		t.Errorf("the list changed: %+v", items)
	}
	last := r.res.Messages[len(r.res.Messages)-1]
	if last.Role != anthropic.BetaMessageParamRoleAssistant || last.Content[0].OfText.Text != "Waiting for you to choose." {
		t.Errorf("the history does not end on the reply: %+v", last)
	}
	if r.res.Text != "Waiting for you to choose." || r.shown != "Waiting for you to choose." {
		t.Errorf("text %q, shown %q", r.res.Text, r.shown)
	}
}

// The check is for the list only: nothing else it asks for runs, and it gets
// no second round.
func TestStepCheckRunsOnlyTodoWrite(t *testing.T) {
	check := toolTurn(t, "t3", "TodoWrite", oneTick)
	flip := toolTurn(t, "t4", "Flip", `{}`)
	check.Content = append(check.Content, flip.Content...)
	r := runStepCheck(t, context.Background(), Options{},
		p(toolTurn(t, "t1", "TodoWrite", twoOpen)),
		p(toolTurn(t, "t2", "Flip", `{}`)),
		p(textTurn(t, "Done.")),
		p(check),
		p(textTurn(t, "should never be asked for")),
	)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.flips != 1 {
		t.Errorf("flips = %d: the check ran a tool other than TodoWrite", r.flips)
	}
	if n := len(r.provider.msgs); n != 4 {
		t.Errorf("requests = %d, want 4: at most one check, and no round after it", n)
	}
	// Every tool_use has its result, or the next request fails.
	last := r.res.Messages[len(r.res.Messages)-1]
	results := 0
	for _, b := range last.Content {
		if b.OfToolResult != nil {
			results++
		}
	}
	if results != 2 {
		t.Errorf("tool results = %d, want 2", results)
	}
}

// When it does not apply.
func TestStepCheckSkipped(t *testing.T) {
	tests := []struct {
		name    string
		opts    Options
		replies []*anthropic.BetaMessage
		want    int // requests
	}{
		{name: "no tools since the list was written", want: 2, replies: []*anthropic.BetaMessage{
			p(toolTurn(t, "t1", "TodoWrite", twoOpen)), p(textTurn(t, "Planned."))}},
		{name: "every step done", want: 3, replies: []*anthropic.BetaMessage{
			p(toolTurn(t, "t1", "TodoWrite", allTicks)), p(toolTurn(t, "t2", "Flip", `{}`)), p(textTurn(t, "Done."))}},
		{name: "out of turns", want: 2, opts: Options{MaxTurns: 2}, replies: []*anthropic.BetaMessage{
			p(toolTurn(t, "t1", "TodoWrite", twoOpen)), p(toolTurn(t, "t2", "Flip", `{}`)), p(textTurn(t, "Done."))}},
		// A sub-agent's list is its own, in memory, and watched by nobody: a
		// check would only cost it a request.
		{name: "sub-agent", want: 3, opts: Options{SubAgent: true}, replies: []*anthropic.BetaMessage{
			p(toolTurn(t, "t1", "TodoWrite", twoOpen)), p(toolTurn(t, "t2", "Flip", `{}`)), p(textTurn(t, "Report."))}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := runStepCheck(t, context.Background(), tc.opts, tc.replies...)
			if r.err != nil {
				t.Fatal(r.err)
			}
			if n := len(r.provider.msgs); n != tc.want {
				t.Errorf("requests = %d, want %d", n, tc.want)
			}
		})
	}
}

// A halted turn is not checked: the user asked it to stop.
func TestStepCheckSkippedWhenHalted(t *testing.T) {
	halt := true
	r := runStepCheck(t, context.Background(), Options{Interject: func() Interjection {
		if halt {
			halt = false
			return Interjection{Halt: true}
		}
		return Interjection{}
	}},
		p(toolTurn(t, "t1", "TodoWrite", twoOpen)),
		p(toolTurn(t, "t2", "Flip", `{}`)),
		p(textTurn(t, "Stopped.")),
		p(textTurn(t, "ok")),
	)
	if r.err != nil {
		t.Fatal(r.err)
	}
	for i := range r.provider.msgs {
		if strings.Contains(r.lastText(i), planNudgeHeader) {
			t.Fatalf("request %d checked the list of a halted turn", i)
		}
	}
}

// The check cannot cost the turn its answer: a failed or cancelled check
// request leaves the reply as it was, with no error.
func TestStepCheckFailureKeepsTheReply(t *testing.T) {
	r := runStepCheck(t, context.Background(), Options{},
		p(toolTurn(t, "t1", "TodoWrite", twoOpen)),
		p(toolTurn(t, "t2", "Flip", `{}`)),
		p(textTurn(t, "Done.")),
		nil, // the check request fails
	)
	if r.err != nil {
		t.Fatalf("err = %v: a failed check failed the turn", r.err)
	}
	if r.res.Text != "Done." {
		t.Errorf("Result.Text = %q", r.res.Text)
	}
	last := r.res.Messages[len(r.res.Messages)-1]
	if last.Role != anthropic.BetaMessageParamRoleAssistant {
		t.Error("the failed check left its note in the history")
	}
}
