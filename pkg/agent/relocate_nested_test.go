package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// nestedCheckout makes dir a separate checkout: a .git directory (a nested
// repository) or a .git file (another worktree, or a submodule).
func nestedCheckout(t *testing.T, dir string, asFile bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if asFile {
		if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /somewhere/.git/worktrees/x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// inputOf maps one input through r, as the tool that takes it would send it
// (Bash for a command, Write for a path), and returns the value at key.
func inputOf(t *testing.T, r *relocation, key, value string) string {
	t.Helper()
	tool := "Write"
	if key == "command" {
		tool = "Bash"
	}
	raw, _ := json.Marshal(map[string]string{key: value})
	out, _ := r.input(tool, raw)
	var m map[string]string
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m[key]
}

// Found live: the lead ran `git worktree add .klaudia/wt/render -b
// gaps/render HEAD` inside the repository and sent each sub-agent to that
// absolute path. It is under the parent's checkout, so relocation sent the
// sub-agent to a folder in its own worktree that does not exist. A separate
// checkout nested under the parent's is a place it was deliberately sent.
func TestRelocationLeavesANestedCheckoutAlone(t *testing.T) {
	for _, asFile := range []bool{true, false} {
		root, wt := t.TempDir(), t.TempDir()
		nested := filepath.Join(root, ".klaudia", "wt", "render")
		nestedCheckout(t, nested, asFile)
		r := newRelocation(root, wt)
		file := filepath.Join(nested, "render.go")
		if got := inputOf(t, r, "file_path", file); got != file {
			t.Errorf("asFile=%v: file_path %s became %s", asFile, file, got)
		}
		cmd := "cd " + nested + " && go test ./..."
		if got := inputOf(t, r, "command", cmd); got != cmd {
			t.Errorf("asFile=%v: command became %q", asFile, got)
		}
		prompt := "Work in " + nested + " on branch gaps/render."
		if got := r.prompt(prompt); !strings.Contains(got, "Work in "+nested+" on branch") {
			t.Errorf("asFile=%v: prompt became:\n%s", asFile, got)
		}
		// The rest of the parent's checkout is still mapped.
		if got := inputOf(t, r, "file_path", filepath.Join(root, "main.go")); got != filepath.Join(wt, "main.go") {
			t.Errorf("asFile=%v: the parent's own file was not mapped: %s", asFile, got)
		}
	}
}

// A nested checkout made after the sub-agent started counts too: the check is
// made when the path is used, and a path the prompt already mapped into the
// worktree is sent back to it.
func TestRelocationSeesANestedCheckoutMadeLater(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	nested := filepath.Join(root, "wt", "later")
	r := newRelocation(root, wt)
	prompted := r.prompt("Go to " + nested + ".") // before it exists: mapped
	nestedCheckout(t, nested, true)
	file := filepath.Join(nested, "a.go")
	if got := inputOf(t, r, "file_path", file); got != file {
		t.Errorf("file_path %s became %s", file, got)
	}
	mapped := filepath.Join(wt, "wt", "later", "a.go")
	if !strings.Contains(prompted, filepath.Join(wt, "wt", "later")) {
		t.Fatalf("precondition: the prompt was not mapped:\n%s", prompted)
	}
	if got := inputOf(t, r, "file_path", mapped); got != file {
		t.Errorf("a worktree path standing for the nested checkout, %s, became %s; want %s", mapped, got, file)
	}
}

// readTool reads the file its input names, as the real Read does.
type readTool struct{ got []string }

func (*readTool) Name() string                                { return "Read" }
func (*readTool) Description(context.Context) (string, error) { return "", nil }
func (*readTool) InputSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"}}}`)
}
func (*readTool) ValidateInput(json.RawMessage) error { return nil }
func (*readTool) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}
func (*readTool) CheckPermissions(permission.Context, permission.PermissionRequest) permission.Decision {
	return permission.Decision{Behavior: permission.Allow}
}
func (r *readTool) Execute(_ context.Context, _ tools.Context, raw json.RawMessage) ([]tools.Result, error) {
	var in struct {
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(raw, &in)
	body, err := os.ReadFile(in.FilePath)
	if err != nil {
		r.got = append(r.got, "error: "+err.Error())
		return []tools.Result{{Content: err.Error(), IsError: true}}, nil
	}
	r.got = append(r.got, string(body))
	return []tools.Result{{Content: string(body)}}, nil
}

// ignoredRepo is a repository with a git-ignored .env holding a value.
func ignoredRepo(t *testing.T) string {
	t.Helper()
	root := gitRepo(t)
	for name, body := range map[string]string{".gitignore": ".env\n", ".env": "API_PORT=8123\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", ".gitignore"}, {"commit", "--quiet", "-m", "ignore"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return root
}

// The read-through, case by case: only a read finds the parent's copy of an
// ignored file, and only one the worktree lacks.
func TestRelocationReadsIgnoredFilesThrough(t *testing.T) {
	root, wt := t.TempDir(), t.TempDir()
	env := filepath.Join(root, ".env")
	if err := os.WriteFile(env, []byte("X=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tracked := filepath.Join(root, "main.go")
	if err := os.WriteFile(tracked, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := newRelocation(root, wt)
	r.ignored = func(p string) bool { return p == env }
	r.readOnlyCommand = func(cmd string) bool { return strings.HasPrefix(cmd, "cat ") || strings.HasPrefix(cmd, "grep ") }
	in := func(tool, key, value string) string {
		raw, _ := json.Marshal(map[string]string{key: value})
		out, _ := r.input(tool, raw)
		var m map[string]string
		_ = json.Unmarshal(out, &m)
		return m[key]
	}
	wtEnv := filepath.Join(wt, ".env")
	for _, tc := range []struct{ tool, key, value, want string }{
		{"Read", "file_path", env, env},                                 // read at its original path
		{"Grep", "path", env, env},                                      // so is a search
		{"Bash", "command", "cat " + env, "cat " + env},                 // and a shell command that only reads
		{"Edit", "file_path", env, wtEnv},                               // an edit is mapped: never the parent's copy
		{"Write", "file_path", env, wtEnv},                              // so is a write
		{"Bash", "command", "echo X=2 > " + env, "echo X=2 > " + wtEnv}, // and a command that may write
		{"Read", "file_path", tracked, filepath.Join(wt, "main.go")},    // not ignored: mapped as always
	} {
		if got := in(tc.tool, tc.key, tc.value); got != tc.want {
			t.Errorf("%s %s=%q → %q, want %q", tc.tool, tc.key, tc.value, got, tc.want)
		}
	}
	// Once the worktree has its own copy, reads use it.
	if err := os.WriteFile(wtEnv, []byte("X=3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := in("Read", "file_path", env); got != wtEnv {
		t.Errorf("with a copy in the worktree, Read went to %q", got)
	}
	_ = os.Remove(wtEnv)
	// Without a classifier, every command counts as a write.
	r.readOnlyCommand = nil
	if got := in("Bash", "command", "cat "+env); got != "cat "+wtEnv {
		t.Errorf("with no classifier, %q", got)
	}
	// The prompt keeps the path, so the sub-agent reads it where it is, and
	// says what happens to a write.
	p := r.prompt("Read API_PORT from " + env + " and edit " + tracked + ".")
	if !strings.Contains(p, "from "+env+" and") || !strings.Contains(p, "edit "+filepath.Join(wt, "main.go")) {
		t.Errorf("prompt:\n%s", p)
	}
	if !strings.Contains(p, "not merged back") {
		t.Errorf("the prompt does not say a write to an ignored file stays behind:\n%s", p)
	}
}

// Found live: a sub-agent asked for a value in the project's .env could not
// get it. Git-ignored files are not copied into a worktree, so reading one at
// its original path — mapped into the worktree — found nothing.
func TestSubagentCanReadAnIgnoredFileAtItsOriginalPath(t *testing.T) {
	root := ignoredRepo(t)
	env := filepath.Join(root, ".env")
	rt := &readTool{}
	prov := &textStreamer{reply: []*anthropic.BetaMessage{
		p(toolUseTurn(t, "tu1", "Read", map[string]any{"file_path": env})),
	}}
	s := newTestSpawner(prov, tools.NewRegistry(rt, &absWriteTool{}), "claude-opus-4-8", bypassPerm(), nil, 2).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	if _, err := s.Spawn(context.Background(), "general-purpose", "What is API_PORT in "+env+"?", nil); err != nil {
		t.Fatal(err)
	}
	if len(rt.got) != 1 || rt.got[0] != "API_PORT=8123\n" {
		t.Errorf("read %q, want the .env's contents", rt.got)
	}
}

// But a write to that path never reaches the parent's copy by accident.
func TestSubagentWriteToAnIgnoredFileStaysOutOfTheParent(t *testing.T) {
	root := ignoredRepo(t)
	env := filepath.Join(root, ".env")
	w := &absWriteTool{}
	prov := &textStreamer{reply: []*anthropic.BetaMessage{
		p(toolUseTurn(t, "tu1", "Write", map[string]any{"file_path": env})),
	}}
	s := newTestSpawner(prov, tools.NewRegistry(w), "claude-opus-4-8", bypassPerm(), nil, 2).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	if _, err := s.Spawn(context.Background(), "general-purpose", "Set API_PORT in "+env+".", nil); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(env); string(body) != "API_PORT=8123\n" {
		t.Errorf("the parent's .env = %q: a sub-agent's write went through to it", body)
	}
}

// commitTool commits everything in the sub-agent's working directory.
type commitTool struct{ spendTool }

func (*commitTool) Name() string { return "Commit" }
func (*commitTool) Execute(_ context.Context, tctx tools.Context, _ json.RawMessage) ([]tools.Result, error) {
	if err := os.WriteFile(filepath.Join(tctx.WorkingDir, "feature.go"), []byte("package x\n"), 0o644); err != nil {
		return nil, err
	}
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "add the feature"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = tctx.WorkingDir
		if out, err := cmd.CombinedOutput(); err != nil {
			return []tools.Result{{Content: string(out), IsError: true}}, nil
		}
	}
	return []tools.Result{{Content: "committed"}}, nil
}

// A sub-agent's commits in its worktree do not come back: its changes are
// merged in uncommitted, and the hashes in its report name nothing the user
// has. The lead is told plainly, so that it commits if that was asked.
func TestLeadIsToldWorktreeCommitsWereNotCarriedOver(t *testing.T) {
	root := gitRepo(t)
	prov := &textStreamer{reply: []*anthropic.BetaMessage{
		p(toolUseTurn(t, "tu1", "Commit", map[string]any{})),
		p(textTurn(t, "Done, committed as abc1234.")),
	}}
	// With Write among its tools it is a writer, so it gets a worktree.
	s := newTestSpawner(prov, tools.NewRegistry(&commitTool{}, &absWriteTool{}), "claude-opus-4-8", bypassPerm(), nil, 4).
		WithWorkingDir(root).WithIsolator(testIsolator(true))
	out, err := s.Spawn(context.Background(), "general-purpose", "Add the feature and commit it.", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1 commit", "add the feature", "not carried over", "uncommitted", "commit them yourself"} {
		if !strings.Contains(out, want) {
			t.Errorf("the lead's note lacks %q:\n%s", want, out)
		}
	}
}
