package tui

import (
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// A command that changes files shows each one, with its hunk, under its
// block, and the files count as Klaudia's: before, only Edit and Write
// claimed a file, so /changes listed a scripted edit as the user's.
func TestBashShowsAndClaimsTheFilesItChanged(t *testing.T) {
	m := newTestModel()
	m.sess.CWD = "/proj"
	in := map[string]any{"command": "python3 fix.py"}
	m.renderEvent(agent.Event{Type: "tool_use", ToolUseID: "1", ToolName: "Bash", Input: in})
	m.renderEvent(agent.Event{Type: "tool_result", ToolUseID: "1", ToolName: "Bash", Content: "patched",
		Data: map[string]any{"changed": []tools.FileChange{
			{Path: "src/engine.c", Known: true, Before: "a\nb\nc\n", After: "a\nB\nc\n"},
			{Path: "src/new.c", Known: true, Created: true, After: "x\ny\n"},
		}}})
	out := stripANSI(m.transcript.String())
	for _, want := range []string{"● Bash(python3 fix.py)", "  ⎿  patched", "✎ src/engine.c · +1 -1", "- b", "+ B", "✎ src/new.c · new, 2 lines"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "- b") > strings.Index(out, "+ B") {
		t.Errorf("the removal should come before the addition:\n%s", out)
	}
	if !m.touched["src/engine.c"] || !m.touched["src/new.c"] {
		t.Errorf("changed files not claimed as Klaudia's: %v", m.touched)
	}
}

// Through a transport, Data arrives JSON-shaped.
func TestBashChangesDecodeFromJSONShape(t *testing.T) {
	got := bashChanges(map[string]any{"changed": []any{map[string]any{"path": "a.c", "known": false}}})
	if len(got) != 1 || got[0].Path != "a.c" {
		t.Fatalf("got %+v", got)
	}
}
