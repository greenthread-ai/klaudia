package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A project the lead names through a symlink to a subdirectory of another
// repository. The parent's top (the real repository) is mapped onto the
// checkout as before, but the lead spells paths through the link, which is
// not under that top; they must still reach the project's place in the
// checkout, not the parent's files through the link, and come back.
func TestRelocationThroughALinkToASubdirectory(t *testing.T) {
	top := gitRepo(t)
	sub := filepath.Join(top, "sub")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(sub, "tracked.txt"), []byte("t\n"), 0o644)
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	git(top, "add", "-A")
	git(top, "commit", "-q", "-m", "sub")
	other := filepath.Join(t.TempDir(), "other")
	os.MkdirAll(other, 0o755)
	git(other, "init", "-q")
	link := filepath.Join(other, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}

	ws, err := gitTestIsolator{}.Isolate(context.Background(), link, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Remove(context.Background()) })
	r := relocationFor(ws, nil)

	inCheckout := filepath.Join(ws.Dir(), "sub", "tracked.txt")
	if got := r.text(filepath.Join(link, "tracked.txt"), false); got != inCheckout {
		t.Errorf("the lead's path through the link maps to %s, want %s", got, inCheckout)
	}
	// The real repository, as git names it (resolved), maps as well.
	realSub, err := filepath.EvalSymlinks(sub)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.text(filepath.Join(realSub, "tracked.txt"), false); got != inCheckout {
		t.Errorf("the real path maps to %s, want %s", got, inCheckout)
	}
	if back := ws.Rewrite(inCheckout); back != filepath.Join(link, "tracked.txt") {
		t.Errorf("rewrite gives %s, want the lead's own spelling %s", back, filepath.Join(link, "tracked.txt"))
	}
}
