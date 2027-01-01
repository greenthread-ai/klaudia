package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// absWriteTool is a Write that goes where its input says, as the real one
// does, and keeps what it was asked: the path, and (as a stand-in for Bash)
// a command.
type absWriteTool struct {
	paths, commands []string
}

func (absWriteTool) Name() string                                { return "Write" }
func (absWriteTool) Description(context.Context) (string, error) { return "", nil }
func (absWriteTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"},"command":{"type":"string"}}}`)
}
func (absWriteTool) ValidateInput(json.RawMessage) error { return nil }
func (absWriteTool) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}
func (absWriteTool) CheckPermissions(permission.Context, permission.PermissionRequest) permission.Decision {
	return permission.Decision{Behavior: permission.Allow}
}
func (w *absWriteTool) Execute(_ context.Context, _ tools.Context, raw json.RawMessage) ([]tools.Result, error) {
	var in struct {
		FilePath string `json:"file_path"`
		Command  string `json:"command"`
	}
	_ = json.Unmarshal(raw, &in)
	w.paths = append(w.paths, in.FilePath)
	w.commands = append(w.commands, in.Command)
	if err := os.WriteFile(in.FilePath, []byte("child\n"), 0o644); err != nil {
		return nil, err
	}
	return []tools.Result{{Content: "wrote " + in.FilePath}}, nil
}

// Found live: the lead wrote the main checkout's absolute path into the
// prompt, and the sub-agent edited and committed there rather than in its own
// worktree — with several at once, they overwrite each other. A sub-agent
// with a worktree works in it even when it is handed the parent's paths.
func TestSubagentWithAWorktreeStaysInItEvenWhenGivenTheParentsPath(t *testing.T) {
	root := gitRepo(t)
	parentPath := filepath.Join(root, "made.txt")
	w := &absWriteTool{}
	prov := &textStreamer{reply: []*anthropic.BetaMessage{
		p(toolUseTurn(t, "tu1", "Write", map[string]any{"file_path": parentPath, "command": "cd " + root + " && go test ./..."})),
	}}
	s := newTestSpawner(prov, tools.NewRegistry(w), "claude-opus-4-8", bypassPerm(), nil, 2).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	sink := &changeSink{}
	out, err := s.Spawn(withChangeSink(context.Background(), sink), "general-purpose",
		"Edit "+parentPath+" in "+root+" and commit.", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.paths) != 1 {
		t.Fatalf("writes = %q", w.paths)
	}
	for _, r := range []string{root, mustEval(t, root)} {
		if strings.HasPrefix(w.paths[0], r+string(filepath.Separator)) {
			t.Errorf("the sub-agent wrote %s, in the parent's checkout, not its worktree", w.paths[0])
		}
	}
	if strings.Contains(w.commands[0], "cd "+root+" ") {
		t.Errorf("its command still runs in the parent's checkout: %q", w.commands[0])
	}
	// So the work arrives the ordinary way: merged from the worktree.
	if got := sink.list(); len(got) != 1 || filepath.Base(got[0]) != "made.txt" {
		t.Errorf("merged = %q, out:\n%s", got, out)
	}
	if body, _ := os.ReadFile(parentPath); string(body) != "child\n" {
		t.Errorf("the parent's made.txt = %q after the merge", body)
	}
	// And its prompt says where it is, rather than where the lead is.
	if first := firstUserText(prov.msgs[0]); strings.Contains(first, "in "+root+" and commit") {
		t.Errorf("the prompt still sends it to the parent's checkout:\n%s", first)
	}
}

// A sub-agent deliberately sent somewhere else is left to go there.
func TestSubagentSentToAnotherDirectoryIsLeftAlone(t *testing.T) {
	root := gitRepo(t)
	other := filepath.Join(t.TempDir(), "elsewhere.txt")
	w := &absWriteTool{}
	prov := &textStreamer{reply: []*anthropic.BetaMessage{
		p(toolUseTurn(t, "tu1", "Write", map[string]any{"file_path": other, "command": "ls " + filepath.Dir(other)})),
	}}
	s := newTestSpawner(prov, tools.NewRegistry(w), "claude-opus-4-8", bypassPerm(), nil, 2).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	if _, err := s.Spawn(context.Background(), "general-purpose", "Write "+other+".", nil); err != nil {
		t.Fatal(err)
	}
	if len(w.paths) != 1 || w.paths[0] != other || w.commands[0] != "ls "+filepath.Dir(other) {
		t.Errorf("paths %q commands %q: a directory outside the checkout was rewritten", w.paths, w.commands)
	}
	if first := firstUserText(prov.msgs[0]); !strings.Contains(first, "Write "+other+".") {
		t.Errorf("the prompt's other path was rewritten:\n%s", first)
	}
}

// The mapping matches the checkout whole, and nothing else.
func TestRelocationText(t *testing.T) {
	r := newRelocation("/repo", "/wt/child")
	nested := newRelocation("/repo", "/repo/.wt/child") // a worktree inside the checkout
	for _, tc := range []struct {
		r        *relocation
		in, want string
	}{
		{r, "/repo/a.go", "/wt/child/a.go"},
		{r, "/repo", "/wt/child"},
		{r, "cd /repo && go test ./...", "cd /wt/child && go test ./..."},
		{r, `git -C "/repo" status`, `git -C "/wt/child" status`},
		{r, "/repo2/a.go", "/repo2/a.go"},       // another directory
		{r, "/x/repo/a.go", "/x/repo/a.go"},     // not at a path start
		{r, "/tmp/elsewhere", "/tmp/elsewhere"}, // deliberately elsewhere
		{r, "a.go in /repo/sub", "a.go in /wt/child/sub"},
		{nested, "/repo/a.go", "/repo/.wt/child/a.go"},
		{nested, "/repo/.wt/child/a.go", "/repo/.wt/child/a.go"}, // already in the worktree
		{(*relocation)(nil), "/repo/a.go", "/repo/a.go"},
	} {
		if got := tc.r.text(tc.in, false); got != tc.want {
			t.Errorf("text(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// A file's content is not a place to work.
	out, changed := r.input("Write", json.RawMessage(`{"file_path":"/repo/doc.md","content":"see /repo/a.go"}`))
	if !changed || !strings.Contains(string(out), `"file_path":"/wt/child/doc.md"`) || !strings.Contains(string(out), `see /repo/a.go`) {
		t.Errorf("input = %s", out)
	}
	if newRelocation("/repo", "/repo/") != nil {
		t.Error("a checkout mapped onto itself")
	}
}

// The symlinked spelling of the checkout is the same checkout.
func TestRelocationFollowsTheSymlinkedSpelling(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	r := newRelocation(link, "/wt")
	resolved := mustEval(t, link)
	if got := r.text(resolved+"/a.go", false); got != "/wt/a.go" {
		t.Errorf("text(resolved) = %q", got)
	}
	if got := r.text(link+"/a.go", false); got != "/wt/a.go" {
		t.Errorf("text(link) = %q", got)
	}
}

// firstUserText is the text of a request's first message.
func firstUserText(req []anthropic.BetaMessageParam) string {
	var b strings.Builder
	for _, blk := range req[0].Content {
		if blk.OfText != nil {
			b.WriteString(blk.OfText.Text)
		}
	}
	return b.String()
}
