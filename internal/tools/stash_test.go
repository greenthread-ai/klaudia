package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/sandbox"
)

// Two worktrees share one stash list. A sub-agent in one must not pop what the
// other put there, and what it is told to do instead has to work.
func TestSubAgentCannotTakeAnotherWorktreesStash(t *testing.T) {
	root := t.TempDir()
	one, two := filepath.Join(root, "one"), filepath.Join(root, "two")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	git(root, "init", "-q", "one")
	write(filepath.Join(one, "a.txt"), "base\n")
	git(one, "add", ".")
	git(one, "commit", "-q", "-m", "base")
	git(one, "worktree", "add", "-q", "--detach", two)
	write(filepath.Join(one, "a.txt"), "one's work\n")
	git(one, "stash")

	b, err := NewBash(sandbox.NewLocal())
	if err != nil {
		t.Fatal(err)
	}
	run := func(sub bool, cmd string) Result {
		t.Helper()
		raw, _ := json.Marshal(BashInput{Command: cmd})
		res, err := b.Execute(context.Background(), Context{WorkingDir: two, SubAgent: sub}, raw)
		if err != nil || len(res) != 1 {
			t.Fatalf("%s: %v, %d results", cmd, err, len(res))
		}
		return res[0]
	}

	if r := run(true, "git stash pop"); !r.IsError || !strings.Contains(r.Content, "shared by all its worktrees") {
		t.Errorf("a sub-agent's pop was not refused: %q", r.Content)
	}
	if got := read(filepath.Join(two, "a.txt")); got != "base\n" {
		t.Errorf("the refused pop changed the tree: %q", got)
	}
	if r := run(true, "git stash list"); r.IsError || !strings.Contains(r.Content, "stash@{0}") {
		t.Errorf("stash list = %q", r.Content)
	}

	// The patch-file route from the message.
	write(filepath.Join(two, "a.txt"), "two's work\n")
	patch := filepath.Join(root, "two.patch")
	if r := run(true, "git diff --binary HEAD > '"+patch+"' && git apply -R '"+patch+"'"); r.IsError {
		t.Fatal(r.Content)
	}
	if got := read(filepath.Join(two, "a.txt")); got != "base\n" {
		t.Errorf("set aside, the file is %q", got)
	}
	if r := run(true, "git apply '"+patch+"'"); r.IsError {
		t.Fatal(r.Content)
	}
	if got := read(filepath.Join(two, "a.txt")); got != "two's work\n" {
		t.Errorf("brought back, the file is %q", got)
	}

	// The main agent is not restricted.
	git(two, "checkout", "-q", "--", ".")
	if r := run(false, "git stash pop"); r.IsError {
		t.Errorf("the main agent's pop failed: %q", r.Content)
	}
}
