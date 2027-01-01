package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

func TestAgentSlots(t *testing.T) {
	ctx := context.Background()
	s := newAgentSlots(1)
	if err := s.acquire(ctx, func(int) { t.Error("waited for a free slot") }); err != nil {
		t.Fatal(err)
	}

	// A waiter that gives up leaves the queue, and costs no slot.
	gone, cancel := context.WithCancel(ctx)
	if err := s.acquire(gone, func(int) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancelled", err)
	}

	// Raising the limit lets a waiter in without anything finishing.
	got := make(chan error, 1)
	waiting := make(chan struct{})
	go func() { got <- s.acquire(ctx, func(int) { close(waiting) }) }()
	<-waiting
	s.setLimit(2)
	if err := <-got; err != nil {
		t.Fatal(err)
	}

	// Lowering it stops nothing, but the next has to wait for both.
	s.setLimit(1)
	next := make(chan error, 1)
	queued := make(chan struct{})
	go func() { next <- s.acquire(ctx, func(int) { close(queued) }) }()
	<-queued
	s.release()
	select {
	case <-next:
		t.Fatal("started above the lowered limit")
	case <-time.After(30 * time.Millisecond):
	}
	s.release()
	if err := <-next; err != nil {
		t.Fatal(err)
	}
	s.release()
	if s.inUse != 0 || len(s.waiters) != 0 {
		t.Errorf("left %d in use, %d waiting", s.inUse, len(s.waiters))
	}

	for in, want := range map[int]int{-1: 1, 0: 1, 7: 7, 99: MaxParallelAgents} {
		if s.setLimit(in); s.current() != want {
			t.Errorf("setLimit(%d) = %d, want %d", in, s.current(), want)
		}
	}
}

// agentBatch is one reply launching several sub-agents, kind:name each.
func agentBatch(t *testing.T, calls ...string) anthropic.BetaMessage {
	t.Helper()
	var blocks []string
	for _, c := range calls {
		kind, name, _ := strings.Cut(c, ":")
		blocks = append(blocks, fmt.Sprintf(
			`{"type":"tool_use","id":%q,"name":"Agent","input":{"description":%q,"prompt":%q,"subagent_type":%q}}`, name, name, name, kind))
	}
	var m anthropic.BetaMessage
	if err := json.Unmarshal([]byte(`{"role":"assistant","stop_reason":"tool_use","content":[`+strings.Join(blocks, ",")+`]}`), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// meetingSpawner's runs each wait until `want` of them are running, which only
// happens if they really run together.
type meetingSpawner struct {
	want int
	mu   sync.Mutex
	in   int
	met  chan struct{}
}

func (s *meetingSpawner) Spawn(_ context.Context, _, prompt string, progress func(string)) (string, error) {
	if progress != nil {
		progress("Read " + prompt)
	}
	s.mu.Lock()
	if s.in++; s.in == s.want {
		close(s.met)
	}
	s.mu.Unlock()
	select {
	case <-s.met:
		return "report " + prompt, nil
	case <-time.After(5 * time.Second):
		return "", errors.New("ran alone")
	}
}

// Sub-agents launched in one reply ran one after another, and all but the first
// were invisible until their turn.
func TestReadOnlyAgentsRunTogetherAndAreSeen(t *testing.T) {
	sp := &meetingSpawner{want: 3, met: make(chan struct{})}
	tool, err := tools.NewAgent(sp, []tools.AgentTypeInfo{{Name: "Explore", ReadOnly: true}, {Name: "general-purpose"}})
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	provider := &msgCapture{reply: []anthropic.BetaMessage{agentBatch(t, "Explore:a", "Explore:b", "Explore:c")}}
	res, err := New(provider, tools.NewRegistry(tool)).Run(context.Background(),
		Options{Prompt: "go", Model: "test", Permission: permission.Context{}}, func(ev Event) {
			if ev.ToolUseID != "" {
				events = append(events, ev.Type+":"+ev.ToolUseID)
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	// Every one is announced, in order, before any has a result.
	var order []string
	for _, e := range events {
		if strings.HasPrefix(e, "tool_result") {
			break
		}
		if id, ok := strings.CutPrefix(e, "tool_use:"); ok {
			order = append(order, id)
		}
	}
	if got := strings.Join(order, ""); got != "abc" {
		t.Errorf("announced before the first result: %q, want abc\n%v", got, events)
	}
	// The model gets them in the order it asked.
	var ids []string
	for _, b := range res.Messages[2].Content {
		if b.OfToolResult != nil {
			ids = append(ids, b.OfToolResult.ToolUseID)
			if text := b.OfToolResult.Content[0].OfText.Text; !strings.Contains(text, "report "+b.OfToolResult.ToolUseID) {
				t.Errorf("result of %s = %q", b.OfToolResult.ToolUseID, text)
			}
		}
	}
	if strings.Join(ids, "") != "abc" {
		t.Errorf("results in order %v", ids)
	}
}

// overlapSpawner records the most runs it ever had at once.
type overlapSpawner struct {
	mu        sync.Mutex
	in, worst int
}

func (s *overlapSpawner) Spawn(context.Context, string, string, func(string)) (string, error) {
	s.mu.Lock()
	s.in++
	s.worst = max(s.worst, s.in)
	s.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	s.mu.Lock()
	s.in--
	s.mu.Unlock()
	return "ok", nil
}

// Foreground sub-agents that write still take turns: each one's changes are
// applied to the tree the next one starts from.
func TestWritingAgentsStillTakeTurns(t *testing.T) {
	sp := &overlapSpawner{}
	tool, _ := tools.NewAgent(sp, []tools.AgentTypeInfo{{Name: "Explore", ReadOnly: true}, {Name: "general-purpose"}})
	provider := &msgCapture{reply: []anthropic.BetaMessage{agentBatch(t, "general-purpose:a", "Explore:b", "general-purpose:c")}}
	if _, err := New(provider, tools.NewRegistry(tool)).Run(context.Background(),
		Options{Prompt: "go", Model: "test", Permission: permission.Context{}}, nil); err != nil {
		t.Fatal(err)
	}
	if sp.worst != 1 {
		t.Errorf("%d ran at once, want 1", sp.worst)
	}
}

// slowProvider is a model that takes a moment, counting requests in flight.
type slowProvider struct {
	msgCapture
	flight overlapSpawner
}

func (p *slowProvider) StreamTurn(ctx context.Context, params anthropic.BetaMessageNewParams, sink api.StreamSink) (anthropic.BetaMessage, error) {
	_, _ = p.flight.Spawn(ctx, "", "", nil)
	return p.msgCapture.StreamTurn(ctx, params, sink)
}

// The limit is the spawner's, so background runs count against it too.
func TestSpawnerLimitCoversBackgroundRuns(t *testing.T) {
	p := &slowProvider{}
	s := NewSpawner(p, tools.NewRegistry(), "test", permission.Context{}, nil, 0).
		WithTypes(func(string) (SubagentType, bool) { return SubagentType{SystemPrompt: "x"}, true })
	if s.Parallel() != DefaultParallelAgents {
		t.Errorf("default = %d", s.Parallel())
	}
	s.SetParallel(2)
	done := make(chan BackgroundTask, 6)
	bg := NewBackground(context.Background(), func(b BackgroundTask) { done <- b })
	for i := 0; i < 6; i++ {
		bg.Start("x", func(ctx context.Context, progress func(string)) (string, error) {
			return s.Spawn(ctx, "x", "go", progress)
		})
	}
	waited := false
	for i := 0; i < 6; i++ {
		b := <-done
		if b.Err != nil {
			t.Error(b.Err)
		}
		waited = waited || b.Last == "starting"
	}
	if p.flight.worst != 2 {
		t.Errorf("%d ran at once, want 2", p.flight.worst)
	}
	if !waited {
		t.Error("no run said it was waiting for a slot")
	}
}
