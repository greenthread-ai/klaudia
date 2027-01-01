package worktree

import (
	"context"
	"testing"
)

// The same links, for a checkout reopened by a recovery merge or a resume:
// Open must choose the same top New would have, not the spelled one.
func TestOpenThroughALink(t *testing.T) {
	for _, c := range linkCases(t) {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			// Cut and reopened through the same spelling, as a run record
			// keeps it: Open works out its own top, which must match New's.
			made, err := New(ctx, c.project, "general-purpose")
			if err != nil {
				t.Fatal(err)
			}
			tr, err := Open(ctx, c.project, made.Dir, made.Baseline())
			if err != nil {
				t.Fatalf("reopen through %s: %v", c.project, err)
			}
			t.Cleanup(func() { tr.Remove(ctx) })
			checkLinked(t, c, tr)
		})
	}
}
