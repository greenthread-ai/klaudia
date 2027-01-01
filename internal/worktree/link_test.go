package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A project opened through a symlink. The spelled top (the project's path
// with its place in the working tree walked back off it, as text) names a
// different folder when the link points at a subdirectory from somewhere
// else. Found by the maintainer: with /other/link -> /real/repo/sub and
// /other a repository of its own, the top came out as /other and Adopt wrote
// the child's change into that unrelated repository.

type linkCase struct {
	name    string
	project string // as the lead spells it
	real    string // the repository's top, resolved
	realSub string // where the project really is
	decoy   string // a directory that must never receive the work ("" none)
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "T"},
		{"config", "user.email", "t@e"}, {"config", "commit.gpgsign", "false"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
}

func commitEverything(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
}

func linkCases(t *testing.T) []linkCase {
	t.Helper()
	t.Setenv("KLAUDIA_CONFIG_DIR", t.TempDir())
	base := mustEval(t, t.TempDir())
	repoTop := filepath.Join(base, "real", "repo")
	os.MkdirAll(filepath.Join(repoTop, "sub"), 0o755)
	os.WriteFile(filepath.Join(repoTop, "top"), []byte("1\n"), 0o644)
	os.WriteFile(filepath.Join(repoTop, "sub", "in"), []byte("1\n"), 0o644)
	gitInit(t, repoTop)
	commitEverything(t, repoTop)
	sub := filepath.Join(repoTop, "sub")

	// A link to the subdirectory, inside another repository.
	other := filepath.Join(base, "other")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "top"), []byte("1\n"), 0o644)
	gitInit(t, other)
	commitEverything(t, other)
	must(t, os.Symlink(sub, filepath.Join(other, "link")))

	// A link to the subdirectory, in a plain folder.
	plain := filepath.Join(base, "plain")
	os.MkdirAll(plain, 0o755)
	must(t, os.Symlink(sub, filepath.Join(plain, "link")))

	// A link to the repository's top.
	must(t, os.Symlink(repoTop, filepath.Join(base, "toplink")))

	// A link in a parent component of the path.
	must(t, os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "parentlink")))

	return []linkCase{
		{"link to a subdirectory inside another repository", filepath.Join(other, "link"), repoTop, sub, other},
		{"link to a subdirectory in a plain folder", filepath.Join(plain, "link"), repoTop, sub, plain},
		{"link to the repository's top", filepath.Join(base, "toplink"), repoTop, repoTop, ""},
		{"link in a parent component", filepath.Join(base, "parentlink", "repo", "sub"), repoTop, sub, ""},
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// checkLinked checks a Tree cut (or reopened) for c: its top is the real
// repository's, the child's change in the project and at the top both land
// in the real repository, nothing reaches the decoy, and a checkout path is
// rewritten to one the lead can follow to the same file.
func checkLinked(t *testing.T, c linkCase, tr *Tree) {
	t.Helper()
	if got := mustEval(t, tr.Top()); got != c.real {
		t.Errorf("top = %s (resolves to %s), want the repository %s", tr.Top(), got, c.real)
	}
	rel, err := filepath.Rel(c.real, c.realSub)
	must(t, err)
	inCheckout := filepath.Join(tr.Dir, rel)
	must(t, os.WriteFile(filepath.Join(inCheckout, "made.txt"), []byte("child\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(tr.Dir, "top"), []byte("child\n"), 0o644))
	if _, err := tr.Adopt(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(c.realSub, "made.txt")); string(b) != "child\n" {
		t.Error("the change in the project did not land in it")
	}
	if b, _ := os.ReadFile(filepath.Join(c.real, "top")); string(b) != "child\n" {
		t.Error("the change at the checkout's top did not land at the repository's top")
	}
	if c.decoy != "" {
		if b, _ := os.ReadFile(filepath.Join(c.decoy, "top")); len(b) > 0 && string(b) != "1\n" {
			t.Errorf("the change was written into %s, an unrelated directory", c.decoy)
		}
		if _, err := os.Stat(filepath.Join(c.decoy, "made.txt")); err == nil {
			t.Errorf("made.txt landed in %s", c.decoy)
		}
	}
	back := tr.Rewrite(filepath.Join(inCheckout, "made.txt"))
	if got := mustEval(t, back); got != filepath.Join(c.realSub, "made.txt") {
		t.Errorf("rewrite gives %s, which is %s, not the project's file", back, got)
	}
}

func TestNewThroughALink(t *testing.T) {
	for _, c := range linkCases(t) {
		t.Run(c.name, func(t *testing.T) {
			tr, err := New(context.Background(), c.project, "general-purpose")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { tr.Remove(context.Background()) })
			checkLinked(t, c, tr)
		})
	}
}
