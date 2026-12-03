package tools

import (
	"slices"
	"testing"
)

// The interaction tools are latched: deferred, and revealed by the tools that
// put the browser on a page. A latch that reveals a name nothing defers, or a
// tool missing from the deferred set, would load them in every request again.
func TestBrowserActionsAreLatched(t *testing.T) {
	for _, name := range browserActions {
		if !DeferredBuiltins[name] {
			t.Errorf("%s is latched but not deferred", name)
		}
	}
	var got []string
	latchBrowserActions(Context{Reveal: func(names ...string) { got = append(got, names...) }})
	if !slices.Equal(got, browserActions) {
		t.Fatalf("revealed %v, want %v", got, browserActions)
	}
	latchBrowserActions(Context{}) // no Reveal wired: must not panic
}
