package agent

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"
)

// DataSubagentChanged is the tool-result Data key (Event.Data) under which an
// Agent call reports the files its sub-agent changed in the caller's working
// tree: the paths merged back from its worktree, or, on a shared tree, the
// files its own Write, Edit and NotebookEdit calls changed. Repo-relative for
// a worktree, as the sub-agent's tools reported them otherwise. Absent or
// empty when it changed nothing — a read-only sub-agent, one that found
// nothing to do, or one whose changes all conflicted.
//
// It is what lets a frontend treat a sub-agent's merge as an edit: the finish
// summary ignores checks made before the last edit, and before this a test
// run from before the sub-agents wrote any code outranked every later pass.
// A background sub-agent's changes are on BackgroundTask.Changed instead.
const DataSubagentChanged = "subagent_changed"

// changeSink collects what the sub-agents started by one tool call changed.
// Background runs report from their own goroutine, hence the lock.
type changeSink struct {
	mu    sync.Mutex
	paths []string
}

func (s *changeSink) add(paths []string) {
	s.mu.Lock()
	s.paths = append(s.paths, paths...)
	s.mu.Unlock()
}

func (s *changeSink) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

type changeKey struct{}

func withChangeSink(ctx context.Context, s *changeSink) context.Context {
	return context.WithValue(ctx, changeKey{}, s)
}

// recordSubagentChanges tells the tool call (or background run) that started
// a sub-agent which files it changed in the caller's tree.
func recordSubagentChanges(ctx context.Context, paths []string) {
	if len(paths) == 0 {
		return
	}
	if s, _ := ctx.Value(changeKey{}).(*changeSink); s != nil {
		s.add(paths)
	}
}

// fileTools are the tools whose successful call changes the file named by
// their input's file_path (NotebookEdit's notebook_path).
var fileTools = map[string]string{"Write": "file_path", "Edit": "file_path", "NotebookEdit": "notebook_path"}

// writtenFiles are the files a sub-agent on the shared tree changed, read off
// its conversation: each Write, Edit or NotebookEdit call whose result was
// not an error, in first-touched order. A Bash command that changed files is
// not seen — there is no merge to read them from, which is what a worktree is
// for.
func writtenFiles(messages []anthropic.BetaMessageParam) []string {
	pending := map[string]string{} // tool_use id → path
	var out []string
	seen := map[string]bool{}
	for _, m := range messages {
		for _, b := range m.Content {
			if tu := b.OfToolUse; tu != nil {
				key, ok := fileTools[tu.Name]
				if !ok {
					continue
				}
				raw, _ := json.Marshal(tu.Input)
				var in map[string]any
				_ = json.Unmarshal(raw, &in)
				if p, _ := in[key].(string); p != "" {
					pending[tu.ID] = p
				}
			}
			if tr := b.OfToolResult; tr != nil {
				p, ok := pending[tr.ToolUseID]
				if !ok || (tr.IsError.Valid() && tr.IsError.Value) {
					continue
				}
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	return out
}
