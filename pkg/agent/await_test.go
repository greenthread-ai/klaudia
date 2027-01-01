package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

// launchTool starts a background run through tools.Context.Background, the
// way the Agent tool's run_in_background does; the run blocks until release
// is closed and then returns "report from <note>".
type launchTool struct {
	release chan struct{}
	started chan string
}

func (*launchTool) Name() string                                { return "Launch" }
func (*launchTool) Description(context.Context) (string, error) { return "launches", nil }
func (*launchTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}}}`)
}
func (*launchTool) ValidateInput(json.RawMessage) error { return nil }
func (*launchTool) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}
func (*launchTool) CheckPermissions(permission.Context, permission.PermissionRequest) permission.Decision {
	return permission.Decision{Behavior: permission.Allow}
}
func (l *launchTool) Execute(_ context.Context, tctx tools.Context, raw json.RawMessage) ([]tools.Result, error) {
	var in struct {
		Note string `json:"note"`
	}
	_ = json.Unmarshal(raw, &in)
	if tctx.Background == nil {
		return []tools.Result{{Content: "no background runner"}}, nil
	}
	id := tctx.Background.Start(in.Note, func(ctx context.Context, _ func(string)) (string, error) {
		select {
		case <-l.release:
			return "report from " + in.Note, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if l.started != nil {
		l.started <- id
	}
	return []tools.Result{{Content: "started " + id}}, nil
}

// syncProvider is recordingProvider with a lock and a hook per request, for
// tests where the loop blocks between requests.
type syncProvider struct {
	mu       sync.Mutex
	turns    []anthropic.BetaMessage
	requests [][]anthropic.BetaMessageParam
}

func (p *syncProvider) StreamTurn(_ context.Context, params anthropic.BetaMessageNewParams, _ api.StreamSink) (anthropic.BetaMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, params.Messages)
	n := len(p.requests) - 1
	if n >= len(p.turns) {
		return anthropic.BetaMessage{StopReason: "end_turn"}, nil
	}
	return p.turns[n], nil
}

func (p *syncProvider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.requests)
}

type doneLog struct {
	mu    sync.Mutex
	tasks []BackgroundTask
}

func (d *doneLog) add(t BackgroundTask) {
	d.mu.Lock()
	d.tasks = append(d.tasks, t)
	d.mu.Unlock()
}

func (d *doneLog) snapshot() []BackgroundTask {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]BackgroundTask(nil), d.tasks...)
}

// The bug this exists for: a goal round replied "done" while the sub-agents
// it had launched were still changing files, and the next round started on
// top of them. With AwaitBackground the Run does not return until they have
// finished, and their reports are in the request after the wait.
func TestAwaitBackgroundHoldsTheTurnUntilItsRunsFinish(t *testing.T) {
	launch := &launchTool{release: make(chan struct{})}
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "alpha"}),
		textTurn(t, "launched; waiting"),
		textTurn(t, "all merged and committed"),
	}}
	var done doneLog
	bg := NewBackground(context.Background(), done.add)

	type out struct {
		res Result
		err error
	}
	ch := make(chan out, 1)
	var notices []string
	var nmu sync.Mutex
	go func() {
		res, err := New(provider, tools.NewRegistry(launch)).Run(context.Background(), Options{
			Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: always,
		}, func(e Event) {
			if e.Type == EventNotice {
				nmu.Lock()
				notices = append(notices, e.Content)
				nmu.Unlock()
			}
		})
		ch <- out{res, err}
	}()

	// It must be waiting, not finished, after the tool-less reply.
	deadline := time.Now().Add(5 * time.Second)
	for provider.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case o := <-ch:
		t.Fatalf("the run ended under a running background sub-agent: %+v", o)
	case <-time.After(100 * time.Millisecond):
	}
	close(launch.release)
	o := <-ch
	if o.err != nil {
		t.Fatal(o.err)
	}
	if o.res.Text != "all merged and committed" {
		t.Errorf("final text = %q, want the reply after the results", o.res.Text)
	}
	if len(provider.requests) != 3 {
		t.Fatalf("requests = %d, want 3", len(provider.requests))
	}
	if third := marshalMessages(t, provider.requests[2]); !strings.Contains(third, "report from alpha") {
		t.Errorf("the request after the wait lacks the report:\n%s", third)
	}
	nmu.Lock()
	if len(notices) == 0 || !strings.Contains(notices[0], "agent_1") {
		t.Errorf("no waiting notice naming the run: %q", notices)
	}
	nmu.Unlock()
	// The owner still hears it finished, marked delivered so it does not
	// deliver it again.
	got := done.snapshot()
	if len(got) != 1 || !got[0].Delivered {
		t.Errorf("onDone = %+v, want one Delivered task", got)
	}
}

// A run that finishes while the turn is still busy is handed to the model at
// the next poll point, not to the owner's route.
func TestAwaitBackgroundDeliversAtThePollPoint(t *testing.T) {
	launch := &launchTool{release: make(chan struct{}), started: make(chan string, 1)}
	close(launch.release) // finishes at once
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "quick"}),
		textTurn(t, "done"),
	}}
	var done doneLog
	bg := NewBackground(context.Background(), done.add)
	if _, err := New(provider, tools.NewRegistry(launch)).Run(context.Background(), Options{
		Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: always,
	}, nil); err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, r := range provider.requests {
		all += marshalMessages(t, r)
	}
	if strings.Count(all, "report from quick") == 0 {
		t.Fatalf("the report never reached the model:\n%s", all)
	}
	for _, d := range done.snapshot() {
		if !d.Delivered {
			t.Errorf("a claimed run went to onDone undelivered: %+v", d)
		}
	}
}

// Esc and /goal stop cancel the turn: the wait must end at once, and the run
// — which nobody is left to wait for — reports through onDone as before.
func TestAwaitBackgroundCancelEndsTheWait(t *testing.T) {
	launch := &launchTool{release: make(chan struct{})}
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "slow"}),
		textTurn(t, "waiting"),
	}}
	var done doneLog
	bg := NewBackground(context.Background(), done.add)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := New(provider, tools.NewRegistry(launch)).Run(ctx, Options{
			Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: always,
		}, nil)
		errc <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for provider.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling did not end the wait")
	}
	if n := bg.Running(); n != 1 {
		t.Fatalf("running = %d: stopping the turn must not stop its sub-agents", n)
	}
	close(launch.release)
	deadline = time.Now().Add(5 * time.Second)
	for len(done.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := done.snapshot()
	if len(got) != 1 || got[0].Delivered || !strings.Contains(got[0].Notice(), "report from slow") {
		t.Errorf("onDone = %+v, want the report, undelivered, through the owner's route", got)
	}
}

// Review finding: while a round waited for its sub-agents, a message the user
// typed sat in the queue until every one had finished. It must reach the
// model promptly, and the round must go on waiting afterwards.
func TestSteeringReachesTheModelDuringTheWait(t *testing.T) {
	launch := &launchTool{release: make(chan struct{})}
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "slow"}),
		textTurn(t, "launched; waiting"),
		textTurn(t, "noted, still waiting"),
		textTurn(t, "all done"),
	}}
	bg := NewBackground(context.Background(), nil)
	var mu sync.Mutex
	var queued string
	interject := func() Interjection {
		mu.Lock()
		defer mu.Unlock()
		in := Interjection{Text: queued}
		queued = ""
		return in
	}
	type out struct {
		res Result
		err error
	}
	ch := make(chan out, 1)
	go func() {
		res, err := New(provider, tools.NewRegistry(launch)).Run(context.Background(), Options{
			Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: always,
			Interject: interject,
		}, nil)
		ch <- out{res, err}
	}()
	waitFor(t, func() bool { return provider.count() >= 2 })
	time.Sleep(50 * time.Millisecond) // into the wait
	mu.Lock()
	queued = "also update the README"
	mu.Unlock()

	// The sub-agent is still running: the message must get there anyway.
	waitFor(t, func() bool { return provider.count() >= 3 })
	provider.mu.Lock()
	third := marshalMessages(t, provider.requests[2])
	provider.mu.Unlock()
	if !strings.Contains(third, "also update the README") {
		t.Fatalf("the request after the message lacks it:\n%s", third)
	}
	select {
	case o := <-ch:
		t.Fatalf("the round ended with its sub-agent still running: %+v", o)
	case <-time.After(100 * time.Millisecond):
	}
	close(launch.release)
	o := <-ch
	if o.err != nil || o.res.Text != "all done" {
		t.Fatalf("res = %q, err = %v", o.res.Text, o.err)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if last := marshalMessages(t, provider.requests[3]); !strings.Contains(last, "report from slow") {
		t.Errorf("the report did not follow:\n%s", last)
	}
}

// waitFor polls cond for up to five seconds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// always is an AwaitBackground that always waits.
func always() bool { return true }

// The predicate is read as the turn ends: a turn that starts as an ordinary
// one and becomes a run's first round ("keep going" on plan approval) still
// holds what it started before then, and waits for it.
func TestAwaitBackgroundIsDecidedWhenTheTurnEnds(t *testing.T) {
	launch := &launchTool{release: make(chan struct{})}
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "early"}),
		textTurn(t, "launched"),
		textTurn(t, "done"),
	}}
	var done doneLog
	bg := NewBackground(context.Background(), done.add)
	var inRun atomic.Bool // false when the turn starts
	ch := make(chan error, 1)
	go func() {
		_, err := New(provider, tools.NewRegistry(launch)).Run(context.Background(), Options{
			Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: inRun.Load,
			Interject: func() Interjection {
				inRun.Store(true) // the approval lands mid-turn
				return Interjection{}
			},
		}, nil)
		ch <- err
	}()
	waitFor(t, func() bool { return provider.count() >= 2 })
	select {
	case err := <-ch:
		t.Fatalf("the turn ended under its sub-agent (err %v)", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(launch.release)
	if err := <-ch; err != nil {
		t.Fatal(err)
	}
	if n := provider.count(); n != 3 {
		t.Errorf("requests = %d, want 3: the report goes to the model", n)
	}
}

// A predicate that says no lets the turn end; what it started reports
// through the owner as if never held.
func TestAwaitBackgroundFalseLetsGo(t *testing.T) {
	launch := &launchTool{release: make(chan struct{})}
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "bg"}),
		textTurn(t, "started it"),
	}}
	var done doneLog
	bg := NewBackground(context.Background(), done.add)
	if _, err := New(provider, tools.NewRegistry(launch)).Run(context.Background(), Options{
		Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: func() bool { return false },
	}, nil); err != nil {
		t.Fatal(err)
	}
	close(launch.release)
	waitFor(t, func() bool { return len(done.snapshot()) == 1 })
	if got := done.snapshot(); got[0].Delivered {
		t.Errorf("a released run was marked delivered: %+v", got)
	}
}

// Without AwaitBackground nothing changes: the turn ends and the owner hears.
func TestWithoutAwaitBackgroundTheTurnEnds(t *testing.T) {
	launch := &launchTool{release: make(chan struct{})}
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Launch", map[string]any{"note": "bg"}),
		textTurn(t, "started it"),
	}}
	var done doneLog
	bg := NewBackground(context.Background(), done.add)
	res, err := New(provider, tools.NewRegistry(launch)).Run(context.Background(), Options{
		Prompt: "go", Permission: bypassPerm(), Background: bg,
	}, nil)
	if err != nil || res.Text != "started it" {
		t.Fatalf("res = %q, err = %v", res.Text, err)
	}
	if bg.Running() != 1 {
		t.Fatal("the run should still be going")
	}
	close(launch.release)
	deadline := time.Now().Add(5 * time.Second)
	for len(done.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := done.snapshot(); len(got) != 1 || got[0].Delivered {
		t.Errorf("onDone = %+v", got)
	}
}

// Release hands back what finished but was never taken, exactly once.
func TestClaimReleaseHandsBackUntaken(t *testing.T) {
	var done doneLog
	bg := NewBackground(context.Background(), done.add)
	c := bg.Claim()
	c.Start("x", func(context.Context, func(string)) (string, error) { return "r", nil })
	if idle, err := c.waitFor(context.Background(), 5*time.Second); err != nil || !idle {
		t.Fatalf("waitFor = %v, %v; want idle", idle, err)
	}
	if len(done.snapshot()) != 0 {
		t.Fatal("a claimed run went to onDone while the claim was held")
	}
	c.Release()
	c.Release()
	if got := done.snapshot(); len(got) != 1 || got[0].Delivered {
		t.Fatalf("onDone after Release = %+v", got)
	}
}

// waitFor's three ways out, which awaitClaimed tells apart: the slice runs
// out while a run is going (look for user input, then wait again), the last
// run finishes (woken, not left to the timer), and ctx ends (stop).
func TestClaimWaitFor(t *testing.T) {
	bg := NewBackground(context.Background(), nil)
	c := bg.Claim()
	release := make(chan struct{})
	c.Start("x", func(context.Context, func(string)) (string, error) {
		<-release
		return "r", nil
	})

	if idle, err := c.waitFor(context.Background(), 20*time.Millisecond); idle || err != nil {
		t.Fatalf("with a run going: waitFor = %v, %v; want the slice to run out", idle, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if idle, err := c.waitFor(ctx, time.Minute); idle || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: waitFor = %v, %v; want context.Canceled", idle, err)
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		close(release)
	}()
	start := time.Now()
	if idle, err := c.waitFor(context.Background(), time.Minute); !idle || err != nil {
		t.Fatalf("run finishing: waitFor = %v, %v; want idle", idle, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("waitFor took %v: the finish did not wake it", d)
	}
	// Idle stays idle, at once.
	if idle, err := c.waitFor(context.Background(), time.Minute); !idle || err != nil {
		t.Fatalf("after: waitFor = %v, %v", idle, err)
	}
}
