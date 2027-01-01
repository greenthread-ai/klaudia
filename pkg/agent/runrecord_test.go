package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

type memRuns struct {
	mu       sync.Mutex
	starts   []RunStart
	ends     map[string]RunEnd
	refuse   map[string]error
	claims   int
	unclaims int
	exiting  bool
}

func (m *memRuns) Exiting() bool { return m.exiting }

func (m *memRuns) Started(r RunStart) { m.mu.Lock(); m.starts = append(m.starts, r); m.mu.Unlock() }
func (m *memRuns) Ended(id string, e RunEnd) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ends == nil {
		m.ends = map[string]RunEnd{}
	}
	if _, dup := m.ends[id]; dup {
		panic("ended twice")
	}
	m.ends[id] = e
}

// ClaimRun hands out a recorded run, or the refusal set for it; claims and
// unclaims are counted.
func (m *memRuns) ClaimRun(id string) (RunStart, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err, ok := m.refuse[id]; ok {
		return RunStart{}, err
	}
	for _, s := range m.starts {
		if s.ID == id {
			m.claims++
			return s, nil
		}
	}
	return RunStart{}, errors.New("has no record here")
}
func (m *memRuns) UnclaimRun(string) { m.mu.Lock(); m.unclaims++; m.mu.Unlock() }

type failProvider struct{ err error }

func (p failProvider) StreamTurn(context.Context, anthropic.BetaMessageNewParams, api.StreamSink) (anthropic.BetaMessage, error) {
	return anthropic.BetaMessage{}, p.err
}

// cancelProvider cancels the run mid-turn, as Esc or a shutdown does.
type cancelProvider struct{ cancel context.CancelFunc }

func (p cancelProvider) StreamTurn(ctx context.Context, _ anthropic.BetaMessageNewParams, _ api.StreamSink) (anthropic.BetaMessage, error) {
	p.cancel()
	return anthropic.BetaMessage{}, ctx.Err()
}

func recSpawner(p api.Provider, runs RunRecorder) *Spawner {
	return NewSpawner(p, tools.NewRegistry(), "test", permission.Context{}, nil, 0).
		WithTypes(func(string) (SubagentType, bool) { return SubagentType{SystemPrompt: "x"}, true }).
		WithRunRecorder(runs)
}

func TestRunRecorderStartAndEnd(t *testing.T) {
	runs := &memRuns{}
	ctx := tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{ToolUseID: "toolu_1", Description: "probe"})
	if _, err := recSpawner(&scriptedProvider{turns: []anthropic.BetaMessage{textTurn(t, "done")}}, runs).Spawn(ctx, "x", "do it", nil); err != nil {
		t.Fatal(err)
	}
	// An API failure, as running out of credit is.
	credit := errors.New("402: Your credit balance is too low")
	if _, err := recSpawner(failProvider{credit}, runs).Spawn(ctx, "x", "do more", nil); err == nil {
		t.Fatal("want the provider's error")
	}
	// Cancelled: interrupted, not failed.
	cctx, cancel := context.WithCancel(ctx)
	_, _ = recSpawner(cancelProvider{cancel}, runs).Spawn(cctx, "x", "stop", nil)

	if len(runs.starts) != 3 {
		t.Fatalf("starts = %d", len(runs.starts))
	}
	s0 := runs.starts[0]
	if s0.ToolUseID != "toolu_1" || s0.Description != "probe" || s0.Prompt != "do it" || s0.Type != "x" {
		t.Errorf("start = %+v", s0)
	}
	want := []RunStatus{RunOK, RunError, RunInterrupted}
	for i, st := range want {
		e := runs.ends[runs.starts[i].ID]
		if e.Status != st {
			t.Errorf("run %d: status %q, want %q (%s)", i, e.Status, st, e.Error)
		}
	}
	if !strings.Contains(runs.ends[runs.starts[1].ID].Error, "credit") {
		t.Errorf("error text lost: %q", runs.ends[runs.starts[1].ID].Error)
	}
	if RunMaxTurns.Unfinished() || RunOK.Unfinished() || !RunConflicted.Unfinished() || !RunError.Unfinished() {
		t.Error("Unfinished() disagrees with the definition")
	}
}

// Resume reuses the recorded type and task and links the new run to the old.
func TestRunResumeReusesTheRecordedTask(t *testing.T) {
	runs := &memRuns{starts: []RunStart{{ID: "run_old", Type: "x", Prompt: "original task"}}}
	ctx := tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{Resume: "run_old"})
	if _, err := recSpawner(&scriptedProvider{}, runs).Spawn(ctx, "ignored", "also check y", nil); err != nil {
		t.Fatal(err)
	}
	got := runs.starts[1]
	if got.ResumedFrom != "run_old" || got.Prompt != "original task" || got.Type != "x" {
		t.Errorf("resumed start = %+v", got)
	}
	if !strings.Contains(resumeTask(runs.starts[0], "also check y"), "also check y") {
		t.Error("extra instructions dropped")
	}
	ctx = tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{Resume: "run_nope"})
	if _, err := recSpawner(&scriptedProvider{}, runs).Spawn(ctx, "x", "", nil); err == nil {
		t.Error("resumed a run with no record")
	}
}

// A refused claim reaches the model with the recorder's reason, and nothing
// starts.
func TestRunResumeRefusalReachesTheModel(t *testing.T) {
	runs := &memRuns{
		starts: []RunStart{{ID: "run_done", Type: "x", Prompt: "t"}},
		refuse: map[string]error{"run_done": errors.New("sub-agent run run_done was already merged into the working tree")},
	}
	ctx := tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{Resume: "run_done"})
	_, err := recSpawner(&scriptedProvider{}, runs).Spawn(ctx, "x", "", nil)
	if err == nil || !strings.Contains(err.Error(), "already merged") {
		t.Fatalf("resume of a merged run: %v, want the reason", err)
	}
	if len(runs.starts) != 1 {
		t.Errorf("a refused resume started a run: %+v", runs.starts)
	}
}

// A claim whose continuation never starts is given back; one that starts is
// kept.
func TestRunResumeGivesBackAClaimThatNeverStarted(t *testing.T) {
	runs := &memRuns{starts: []RunStart{{ID: "run_old", Type: "x", Prompt: "t", Worktree: "/nowhere", Baseline: "abc"}}}
	// No isolator can reopen /nowhere: the continuation fails before it starts.
	ctx := tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{Resume: "run_old"})
	if _, err := recSpawner(&scriptedProvider{}, runs).Spawn(ctx, "x", "", nil); err == nil {
		t.Fatal("resumed into a checkout nothing can reopen")
	}
	if runs.claims != 1 || runs.unclaims != 1 {
		t.Errorf("claims %d, unclaims %d; want the claim given back", runs.claims, runs.unclaims)
	}

	runs = &memRuns{starts: []RunStart{{ID: "run_ro", Type: "x", Prompt: "t"}}}
	ctx = tools.WithSpawnRequest(context.Background(), tools.SpawnRequest{Resume: "run_ro"})
	if _, err := recSpawner(&scriptedProvider{}, runs).Spawn(ctx, "x", "", nil); err != nil {
		t.Fatal(err)
	}
	if runs.claims != 1 || runs.unclaims != 0 {
		t.Errorf("claims %d, unclaims %d; a started continuation keeps its claim", runs.claims, runs.unclaims)
	}
}
