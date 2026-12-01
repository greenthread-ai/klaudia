package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	write(t, dir, "clean.c", "int a;\n")
	write(t, dir, "dirty.c", "int b;\n")
	run("add", ".")
	run("commit", "-q", "-m", "init")
	write(t, dir, "dirty.c", "int b = 1;\n") // dirty before the command
	return dir
}

func write(t *testing.T, dir, name, s string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeChanges(t *testing.T) {
	dir := gitRepo(t)
	ctx := context.Background()
	s := snapshotTree(ctx, dir, "python3 fix.py")
	if s == nil {
		t.Fatal("no snapshot in a git repo")
	}
	// The "command": edit a clean file, edit the dirty one again, add one.
	write(t, dir, "clean.c", "int a = 2;\n")
	write(t, dir, "dirty.c", "int b = 3;\n")
	write(t, dir, "new.c", "int c;\n")
	got := map[string]FileChange{}
	for _, c := range s.changes(ctx) {
		got[c.Path] = c
	}
	if c := got["clean.c"]; !c.Known || c.Before != "int a;\n" || c.After != "int a = 2;\n" {
		t.Errorf("clean.c diffed against HEAD: %+v", c)
	}
	if c := got["dirty.c"]; !c.Known || c.Before != "int b = 1;\n" {
		t.Errorf("dirty.c diffed against its state before the command, not HEAD: %+v", c)
	}
	if c := got["new.c"]; !c.Created {
		t.Errorf("new.c not reported created: %+v", c)
	}
	if len(got) != 3 {
		t.Errorf("got %d changes, want 3: %+v", len(got), got)
	}
}

func TestWorktreeUntouchedDirtyFileIsNotReported(t *testing.T) {
	dir := gitRepo(t)
	ctx := context.Background()
	s := snapshotTree(ctx, dir, "make")
	if c := s.changes(ctx); len(c) != 0 {
		t.Errorf("nothing changed, got %+v", c)
	}
}

func TestWorktreeSkipsInspectOnlyAndNonRepos(t *testing.T) {
	ctx := context.Background()
	if s := snapshotTree(ctx, gitRepo(t), "git log --oneline"); s != nil {
		t.Error("an inspect-only command took a snapshot")
	}
	if s := snapshotTree(ctx, t.TempDir(), "make"); s != nil {
		t.Error("a non-repo took a snapshot")
	}
}
