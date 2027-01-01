package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
)

// A sub-agent in its own worktree reports the files that landed in the
// caller's tree, as absolute paths there.
func TestWorktreeSubagentReportsWhatLanded(t *testing.T) {
	root := gitRepo(t)
	w := &relWriteTool{rel: "made.txt", body: "work\n"}
	sink := &changeSink{}
	if _, err := writingSpawner(t, w, root).WithIsolator(testIsolator(true)).
		Spawn(withChangeSink(context.Background(), sink), "general-purpose", "write it", nil); err != nil {
		t.Fatal(err)
	}
	got := sink.list()
	if len(got) != 1 || !filepath.IsAbs(got[0]) || filepath.Base(got[0]) != "made.txt" {
		t.Fatalf("changed = %q, want the absolute path of made.txt", got)
	}
	if real, _ := filepath.EvalSymlinks(filepath.Dir(got[0])); real != mustEval(t, root) {
		t.Errorf("changed %q is not in the caller's tree %q", got[0], root)
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// On a shared tree there is no merge to read, so what the sub-agent's own
// successful file tools wrote is what it changed.
func TestSharedTreeSubagentReportsItsWrites(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "made.txt")
	w := &relWriteTool{rel: "made.txt", body: "x\n"}
	s := newTestSpawner(&scriptedProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "tu1", "Write", map[string]any{"file_path": path}),
	}}, tools.NewRegistry(w), "claude-opus-4-8", bypassPerm(), nil, 2).WithWorkingDir(root)
	sink := &changeSink{}
	if _, err := s.Spawn(withChangeSink(context.Background(), sink), "general-purpose", "go", nil); err != nil {
		t.Fatal(err)
	}
	if got := sink.list(); !reflect.DeepEqual(got, []string{path}) {
		t.Errorf("changed = %q, want %q", got, []string{path})
	}
}

// A read-only sub-agent changed nothing and says so by saying nothing.
func TestReadOnlySubagentReportsNoChanges(t *testing.T) {
	root := gitRepo(t)
	s := newTestSpawner(&scriptedProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "tu1", "Capture", map[string]any{}),
	}}, tools.NewRegistry(&captureTool{}), "claude-opus-4-8", bypassPerm(), nil, 2).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	sink := &changeSink{}
	if _, err := s.Spawn(withChangeSink(context.Background(), sink), "general-purpose", "look", nil); err != nil {
		t.Fatal(err)
	}
	if got := sink.list(); len(got) != 0 {
		t.Errorf("changed = %q, want none", got)
	}
}

// changeTool stands in for the Agent tool: its "sub-agent" reports changes
// from the context it was given, foreground or background.
type changeTool struct {
	spendTool
	paths []string
}

func (*changeTool) Name() string { return "Agent" }
func (c *changeTool) Execute(ctx context.Context, tctx tools.Context, _ json.RawMessage) ([]tools.Result, error) {
	if c.background {
		tctx.Background.Start("bg", func(ctx context.Context, _ func(string)) (string, error) {
			recordSubagentChanges(ctx, c.paths)
			return "ok", nil
		})
	} else {
		recordSubagentChanges(ctx, c.paths)
	}
	return []tools.Result{{Content: "ok"}}, nil
}

// The loop puts a foreground sub-agent's changes on its tool result's Data,
// where every frontend reads tool results from.
func TestAgentResultCarriesTheChangedFiles(t *testing.T) {
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Agent", map[string]any{}),
		textTurn(t, "done"),
	}}
	var data map[string]any
	_, err := New(provider, tools.NewRegistry(&changeTool{paths: []string{"/r/a.go"}})).Run(context.Background(),
		Options{Prompt: "go", Permission: bypassPerm()}, func(e Event) {
			if e.Type == EventToolResult {
				data = e.Data
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := data[DataSubagentChanged].([]string); !reflect.DeepEqual(got, []string{"/r/a.go"}) {
		t.Errorf("Data[%q] = %#v", DataSubagentChanged, data[DataSubagentChanged])
	}
}

// A background sub-agent's changes ride on its task, to the owner's onDone.
func TestBackgroundTaskCarriesTheChangedFiles(t *testing.T) {
	provider := &syncProvider{turns: []anthropic.BetaMessage{
		toolUseTurn(t, "t1", "Agent", map[string]any{}),
		textTurn(t, "done"),
	}}
	var mu sync.Mutex
	var got []BackgroundTask
	bg := NewBackground(context.Background(), func(t BackgroundTask) {
		mu.Lock()
		got = append(got, t)
		mu.Unlock()
	})
	ct := &changeTool{paths: []string{"/r/b.go"}}
	ct.background = true
	if _, err := New(provider, tools.NewRegistry(ct)).Run(context.Background(),
		Options{Prompt: "go", Permission: bypassPerm(), Background: bg, AwaitBackground: always}, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || !reflect.DeepEqual(got[0].Changed, []string{"/r/b.go"}) {
		t.Errorf("onDone = %+v, want Changed [/r/b.go]", got)
	}
}
