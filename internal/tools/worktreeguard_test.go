package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The status taken around a command is Klaudia's own and runs outside the
// sandbox, so the repository's config must not name a program for it to run.
func TestTreeSnapshotRunsNothingFromTheRepository(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.fsmonitor", "touch '" + mark + "' #"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	plain := exec.Command("git", "status")
	plain.Dir = dir
	_ = plain.Run()
	if _, err := os.Stat(mark); err != nil {
		t.Skip("this git does not run core.fsmonitor, so there is nothing to guard")
	}
	_ = os.Remove(mark)

	snap := snapshotTree(context.Background(), dir, "mkdir build")
	if snap == nil {
		t.Fatal("no snapshot taken")
	}
	snap.changes(context.Background())
	if _, err := os.Stat(mark); err == nil {
		t.Error("the repository's fsmonitor program ran")
	}
}
