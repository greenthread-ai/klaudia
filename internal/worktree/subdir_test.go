package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func mustEval(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// subdirCheckout cuts a checkout for a project that is the subdirectory "sub"
// of its repository, with an untracked file in the parent's project, and has
// the child change one file in the project and one outside it.
func subdirCheckout(t *testing.T) (top, sub string, tr *Tree) {
	t.Helper()
	top = repo(t)
	sub = filepath.Join(top, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(sub, "untracked.txt"), []byte("u\n"), 0o644)
	tr, err := New(context.Background(), sub, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tr.Dir, "sub", "in.txt"), []byte("in\n"), 0o644)
	os.WriteFile(filepath.Join(tr.Dir, "out.txt"), []byte("out\n"), 0o644)
	return top, sub, tr
}

// A project that is a subdirectory of its repository. The checkout mirrors
// the whole working tree, so the parent's untracked files go to their own
// place in it, and the child's changes come back wherever in the tree they
// are: `git apply` run from the subdirectory drops every path outside it
// without an error, and `ls-files` there lists paths relative to it.
func TestASubdirectoryProjectSeedsAndAdoptsTheWholeTree(t *testing.T) {
	top, sub, tr := subdirCheckout(t)
	if tr.Root != sub {
		t.Errorf("root = %q, want the project %q", tr.Root, sub)
	}
	if mustEval(t, tr.Top()) != mustEval(t, top) {
		t.Errorf("top = %q, want %q", tr.Top(), top)
	}
	if !exists(filepath.Join(tr.Dir, "sub", "untracked.txt")) {
		t.Error("the parent's untracked file is not at its place in the checkout")
	}
	if exists(filepath.Join(tr.Dir, "untracked.txt")) {
		t.Error("the parent's untracked file was seeded at the checkout's top")
	}
	rep, err := tr.Adopt(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(sub, "in.txt"), filepath.Join(top, "out.txt")} {
		if !exists(p) {
			t.Errorf("%s did not come back (report %+v)", p, rep)
		}
	}
	if s := tr.Rewrite(filepath.Join(tr.Dir, "sub", "in.txt")); mustEval(t, s) != mustEval(t, filepath.Join(sub, "in.txt")) {
		t.Errorf("rewrite maps the checkout to %q", s)
	}
}
