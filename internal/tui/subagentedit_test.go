package tui

import (
	"testing"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// summaryOfTurn is the finish summary for everything recorded so far.
func summaryOfTurn(m *Model) turnSummary {
	return buildSummary(m.turnTouched, m.results.since(0), nil)
}

// Found live: a swarm round ran the tests before any code existed (red),
// sub-agents then wrote the code and it was merged, and later runs were
// green — but the summary said "✗ tests failed", because a merge from a
// sub-agent did not count as an edit, so the red run was still "after the
// last edit". A sub-agent whose changes landed in the working tree is an
// edit at the moment they land.
func TestForegroundSubagentMergeIsAnEdit(t *testing.T) {
	m := newTestModel()
	m.resize(100, 30)
	m.results.add(bashResult("go test ./...", "no Go files", true))
	m.renderEvent(agent.Event{
		Type: "tool_result", ToolUseID: "a1", ToolName: "Agent",
		Content: "done\n\n[Working tree: 2 files applied to the working tree.]",
		Data:    map[string]any{agent.DataSubagentChanged: []string{"a.go", "a_test.go"}},
	})
	m.results.add(bashResult("go test ./...", "ok", false))
	s := summaryOfTurn(m)
	if len(s.Checks) != 1 || !s.Checks[0].OK {
		t.Fatalf("checks = %+v, want one passing run: the failure predates the merge", s.Checks)
	}
	for _, f := range []string{"a.go", "a_test.go"} {
		if !m.turnTouched[f] {
			t.Errorf("%s, merged from the sub-agent, is not among the turn's changed files", f)
		}
	}
}

// The same for a background sub-agent: its merge is an edit at the moment it
// is reported, whether the round delivered it or it went through the queue.
func TestBackgroundSubagentMergeIsAnEdit(t *testing.T) {
	for _, delivered := range []bool{true, false} {
		m := newTestModel()
		m.resize(100, 30)
		m.state = stateRunning
		m.results.add(bashResult("go test ./...", "no Go files", true))
		m.onBackgroundDone(agent.BackgroundTask{ID: "agent_1", Label: "x", Result: "done",
			Delivered: delivered, Changed: []string{"b.go"}})
		m.results.add(bashResult("go test ./...", "ok", false))
		s := summaryOfTurn(m)
		if len(s.Checks) != 1 || !s.Checks[0].OK {
			t.Errorf("delivered=%v: checks = %+v, want one passing run", delivered, s.Checks)
		}
		if !m.turnTouched["b.go"] {
			t.Errorf("delivered=%v: b.go is not among the turn's changed files", delivered)
		}
	}
}

// A background sub-agent that changed nothing is not an edit.
func TestBackgroundSubagentThatChangedNothingDoesNotHideAFailure(t *testing.T) {
	m := newTestModel()
	m.resize(100, 30)
	m.state = stateRunning
	m.results.add(bashResult("go test ./...", "--- FAIL: TestA", true))
	m.onBackgroundDone(agent.BackgroundTask{ID: "agent_1", Label: "x", Result: "found it", Delivered: true})
	m.results.add(bashResult("go test ./...", "ok", false))
	if s := summaryOfTurn(m); len(s.Checks) != 1 || s.Checks[0].OK {
		t.Errorf("checks = %+v, want the failure to stand", s.Checks)
	}
}

// A sub-agent that changed nothing — read-only, or a writer that found
// nothing to do — is not an edit: the failure before it still stands.
func TestSubagentThatChangedNothingDoesNotHideAFailure(t *testing.T) {
	for _, data := range []map[string]any{nil, {agent.DataSubagentChanged: []string{}}} {
		m := newTestModel()
		m.resize(100, 30)
		m.results.add(bashResult("go test ./...", "--- FAIL: TestA", true))
		m.renderEvent(agent.Event{Type: "tool_result", ToolUseID: "a1", ToolName: "Agent", Content: "looked around", Data: data})
		m.results.add(bashResult("go test ./...", "ok", false))
		s := summaryOfTurn(m)
		if len(s.Checks) != 1 || s.Checks[0].OK {
			t.Errorf("data %v: checks = %+v, want the failure to stand", data, s.Checks)
		}
	}
}
