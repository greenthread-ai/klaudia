package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// carryRepo is a repository with ignored build folders in the shapes that
// matter: nested, linked, dated, and one that hides itself.
func carryRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("KLAUDIA_CONFIG_DIR", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for rel, text := range map[string]string{
		".gitignore":                     "node_modules/\nout/\nlinked\n",
		"main.js":                        "main\n",
		"node_modules/a/index.js":        "a\n",
		"packages/one/node_modules/x.js": "x\n",
		"packages/one/src.js":            "one\n",
		"packages/two/node_modules/y.js": "y\n",
		"packages/two/src.js":            "two\n",
		"out/bin/tool":                   "tool\n",
		".venv/.gitignore":               "*\n",
		".venv/lib.py":                   "lib\n",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "out/bin/tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"node_modules/rel": "a/index.js",
		"node_modules/abs": filepath.Join(root, "node_modules/a"),
		"linked":           filepath.Join(root, "out"),
	} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "first"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root
}

func TestCarryCopiesIgnoredFolders(t *testing.T) {
	root := carryRepo(t)
	ctx := context.Background()
	tree, err := New(ctx, root, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Remove(ctx)
	in := func(rel string) string { return filepath.Join(tree.Dir, rel) }
	if _, err := os.Stat(in("node_modules")); err == nil {
		t.Fatal("ignored folders are copied without being asked for")
	}
	// The second time everything is there already, and is left alone.
	for range 2 {
		tree.carried = nil
		got, problems := tree.Carry(ctx, []string{"node_modules", "packages/*/node_modules", "out/", ".venv"})
		want := []string{"node_modules", "packages/one/node_modules", "packages/two/node_modules", "out", ".venv"}
		if !slices.Equal(got, want) || len(problems) != 0 {
			t.Fatalf("carried %q, problems %v", got, problems)
		}
		if err := os.WriteFile(in("node_modules/a/index.js"), []byte("the child's\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(in("node_modules/a/index.js")); string(b) != "the child's\n" {
		t.Errorf("a file the checkout had was replaced: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "node_modules/a/index.js")); string(b) != "a\n" {
		t.Errorf("the child's write reached the parent: %q", b)
	}
	if l, _ := os.Readlink(in("node_modules/rel")); l != "a/index.js" {
		t.Errorf("relative link = %q", l)
	}
	if l, _ := os.Readlink(in("node_modules/abs")); l != in("node_modules/a") {
		t.Errorf("a link into the parent's checkout = %q, want it in the child's", l)
	}
	// None of it is the child's work.
	if clean, err := tree.Untouched(ctx); err != nil || !clean {
		t.Errorf("untouched = %v, %v", clean, err)
	}
	// Its own copy is the one to read now, and only there.
	if tree.Ignored(ctx, filepath.Join(root, "node_modules/a/index.js")) {
		t.Error("a carried path still sends the child to the parent's copy")
	}
	if !tree.Ignored(ctx, filepath.Join(root, "linked")) {
		t.Error("an ignored path that was not carried is no longer ignored")
	}
}

// Without cloning the copy is made file by file; times and modes come with it.
func TestCarryKeepsTimesAndModes(t *testing.T) {
	root := carryRepo(t)
	tree := &Tree{Root: root, top: root, rel: ".", Dir: t.TempDir()}
	for name, fresh := range map[string]bool{"cloned": true, "walked": false} {
		dst := filepath.Join(tree.Dir, name)
		if err := tree.copyTree(context.Background(), filepath.Join(root, "out"), dst, fresh); err != nil {
			t.Fatal(name, err)
		}
		info, err := os.Stat(filepath.Join(dst, "bin/tool"))
		if err != nil {
			t.Fatal(name, err)
		}
		if info.Mode().Perm() != 0o755 || info.ModTime().UTC().Year() != 2020 {
			t.Errorf("%s: mode %v, time %v", name, info.Mode(), info.ModTime())
		}
	}
}

// The list can come from a repository's config: it may not reach outside the
// project, and a bad entry does not stop the others.
func TestCarryRefuses(t *testing.T) {
	root := carryRepo(t)
	ctx := context.Background()
	tree, err := New(ctx, root, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Remove(ctx)
	bad := []string{"", ".", "..", "../x", "/etc", "a/../../x", ".git", ".git/hooks", "linked", "linked/bin", "absent", "[", "~/x"}
	got, problems := tree.Carry(ctx, append(bad, "out"))
	if !slices.Equal(got, []string{"out"}) || len(problems) != len(bad) {
		t.Errorf("carried %q with %d problems, want only out and %d:\n%v", got, len(problems), len(bad), problems)
	}
}

func TestCarryStopsWhenCancelled(t *testing.T) {
	root := carryRepo(t)
	tree := &Tree{Root: root, top: root, rel: ".", Dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, problems := tree.Carry(ctx, []string{"out", "node_modules"})
	if len(got) != 0 || len(problems) != 1 || !strings.Contains(problems[0].Error(), "cancel") {
		t.Errorf("carried %q, %v", got, problems)
	}
	if _, err := os.Stat(filepath.Join(tree.Dir, "out")); err == nil {
		t.Error("a cancelled copy was left half done")
	}
}
