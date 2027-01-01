// An external test package: internal/goal imports pkg/agent, which imports
// this package, so an in-package test that imports goal would be a cycle.
package plan_test

import (
	"os"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/goal"
	"github.com/greenthread-ai/klaudia/pkg/plan"
)

// Writing the plan in goal mode's checkbox format is not cosmetic: it makes
// goal's existing verification machinery apply to a plan that came from plan
// mode. If the format drifts, the two systems are merely adjacent again.
func TestTheArtefactIsReadableByGoalMode(t *testing.T) {
	s := plan.New(plan.PathFor(t.TempDir(), "sess"))
	if err := s.Approve("Rework the gate."); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace([]plan.Item{
		{Content: "classify commands", Status: plan.StatusCompleted},
		{Content: "gate on the verdict", Status: plan.StatusInProgress},
		{Content: "document it", Status: plan.StatusPending},
	}); err != nil {
		t.Fatal(err)
	}
	path := s.Path()

	n, err := goal.CountUnchecked(path)
	if err != nil {
		t.Fatalf("CountUnchecked: %v", err)
	}
	if n != 2 {
		t.Errorf("CountUnchecked = %d, want 2 — the in-progress and pending steps", n)
	}
	// The in-progress marker must not read as a third checkbox state: `- [~]`
	// is not a checkbox to any Markdown renderer, and goal counts only
	// "- [ ]" and "- [x]".
	if body, _ := os.ReadFile(path); strings.Contains(string(body), "[~]") {
		t.Errorf("artefact uses a non-standard checkbox:\n%s", body)
	}

	// Completing everything is what goal reads as done.
	if err := s.Replace([]plan.Item{
		{Content: "classify commands", Status: plan.StatusCompleted},
		{Content: "gate on the verdict", Status: plan.StatusCompleted},
		{Content: "document it", Status: plan.StatusCompleted},
	}); err != nil {
		t.Fatal(err)
	}
	if n, err = goal.CountUnchecked(path); err != nil || n != 0 {
		t.Errorf("CountUnchecked = %d (err %v), want 0", n, err)
	}

	// ProgressHeading has to be one of the headings goal recognises as a
	// tracker. Asserting "nothing missing" would not prove that: an
	// unrecognised heading means no tracker, and no tracker also reports
	// nothing missing. So the proof is positive — put a phase in the prose
	// that the tracker has no row for, and require goal to notice.
	phased := plan.New(plan.PathFor(t.TempDir(), "sess"))
	if err := phased.Approve("## Phase 1 — gate\n\n## Phase 2 — render"); err != nil {
		t.Fatal(err)
	}
	if err := phased.Replace([]plan.Item{{Content: "Phase 1 — gate", Status: plan.StatusCompleted}}); err != nil {
		t.Fatal(err)
	}
	missing, err := goal.RequiresStubFix(phased.Path())
	if err != nil {
		t.Fatalf("RequiresStubFix: %v", err)
	}
	if len(missing) != 1 || !strings.HasPrefix(missing[0], "Phase 2") {
		t.Errorf("RequiresStubFix = %v, want just Phase 2 — %q is not being read as a tracker heading",
			missing, plan.ProgressHeading)
	}

	// And with every phase tracked, it reports nothing.
	if err := phased.Replace([]plan.Item{
		{Content: "Phase 1 — gate", Status: plan.StatusCompleted},
		{Content: "Phase 2 — render", Status: plan.StatusPending},
	}); err != nil {
		t.Fatal(err)
	}
	if missing, err = goal.RequiresStubFix(phased.Path()); err != nil || len(missing) != 0 {
		t.Errorf("RequiresStubFix = %v (err %v), want none", missing, err)
	}
}
