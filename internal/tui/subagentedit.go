package tui

import (
	"time"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// subagentChanges are the files an Agent result says its sub-agent changed
// in the working tree (agent.DataSubagentChanged). Tolerant of the []any a
// round trip through JSON would leave.
func subagentChanges(data map[string]any) []string {
	switch v := data[agent.DataSubagentChanged].(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, p := range v {
			if s, ok := p.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// noteSubagentMerge records a background sub-agent's merged work the way a
// foreground one's tool result records it: its files are the turn's changes,
// and the merge is an edit in the result history, so the finish summary does
// not let a check from before it stand for the code after it. One that
// changed nothing records nothing, and cannot hide a failure that way.
func (m *Model) noteSubagentMerge(t agent.BackgroundTask) {
	if len(t.Changed) == 0 {
		return
	}
	m.results.add(toolResult{id: t.ID, tool: "Agent", at: time.Now(), content: t.Result, changed: true})
	for _, p := range t.Changed {
		m.noteTouched(p)
	}
}
