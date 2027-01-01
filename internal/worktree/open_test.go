package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A recovered checkout can be merged (Adopt) or discarded (Remove) by a
// process that did not cut it, and a run mark keeps it from the prune.
func TestOpenRecoversACheckoutForAdoptAndRemove(t *testing.T) {
	ctx := context.Background()
	root := repo(t)
	tr, err := New(ctx, root, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tr.Dir, "new.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := MarkRecorded(tr.Dir, "run_x"); err != nil {
		t.Fatal(err)
	}
	prune(t, tr)
	if !exists(tr.Dir) {
		t.Fatal("pruned a checkout a run record refers to")
	}
	got, err := Open(ctx, root, tr.Dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Baseline() != tr.base {
		t.Errorf("baseline = %q, want %q", got.Baseline(), tr.base)
	}
	if r1, _ := filepath.EvalSymlinks(got.Root); r1 != mustEval(t, root) {
		t.Errorf("root = %q, want %q", got.Root, root)
	}
	rep, err := got.Adopt(ctx)
	if err != nil || len(rep.Adopted) != 1 {
		t.Fatalf("adopt = %+v, %v", rep, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "new.txt")); string(b) != "work\n" {
		t.Errorf("merged file = %q", b)
	}
	if err := got.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(tr.Dir) || exists(runFile(tr.Dir)) {
		t.Error("remove left the checkout or its run mark")
	}
	if _, err := Open(ctx, root, tr.Dir, tr.base); err == nil {
		t.Error("opened a checkout that is gone")
	}
}

// A checkout that cannot be removed loses its run mark, so the stale prune
// can take it later, and keeps its owner record, which the prune needs to
// judge it abandoned: without one it never would be.
func TestARemoveThatFailsLeavesTheCheckoutToThePrune(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can delete a read-only directory's entries")
	}
	ctx := context.Background()
	root := repo(t)
	tr, err := New(ctx, root, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	if err := MarkRecorded(tr.Dir, "run_x"); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(tr.Dir, "stuck")
	os.MkdirAll(stuck, 0o755)
	os.WriteFile(filepath.Join(stuck, "f"), []byte("x"), 0o644)
	os.Chmod(stuck, 0o555)
	t.Cleanup(func() { os.Chmod(stuck, 0o755) })

	if err := tr.Remove(ctx); err == nil {
		t.Skip("the checkout could be removed after all; nothing to test here")
	}
	if exists(runFile(tr.Dir)) {
		t.Error("the run mark survived a failed remove: the prune would keep the checkout for good")
	}
	if !exists(ownerFile(tr.Dir)) {
		t.Error("the owner record went with a failed remove: the prune can never judge the checkout abandoned")
	}
}

// A subdirectory project's checkout, reopened as a recovery merge or a
// resume does, has the same Root and Top as New gave it, and adopts the
// whole tree's changes into the project's working tree.
func TestASubdirectoryCheckoutReopensAsNewMadeIt(t *testing.T) {
	ctx := context.Background()
	top, sub, tr := subdirCheckout(t)
	got, err := Open(ctx, sub, tr.Dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Root != sub || got.Top() != tr.Top() {
		t.Errorf("reopened root/top = %q/%q, want %q/%q", got.Root, got.Top(), sub, tr.Top())
	}
	rep, err := got.Adopt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(sub, "in.txt"), filepath.Join(top, "out.txt")} {
		if !exists(p) {
			t.Errorf("%s did not come back (report %+v)", p, rep)
		}
	}
}
