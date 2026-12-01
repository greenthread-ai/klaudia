package prompt

import (
	"strings"
	"testing"
)

func build(branch, date, memory, mcpDown string) string {
	p := "You are Klaudia.\n\n# Tone\nBe concise.\n\n" +
		"Here is useful information about the environment you are running in:\n<env>\n" +
		"Working directory: /w\nIs directory a git repo: Yes\nCurrent git branch: " + branch +
		"\nPlatform: darwin\nToday's date: " + date + "\n</env>" +
		"\n\n# Project instructions (from CLAUDE.md)\nUse tabs."
	if memory != "" {
		p += "\n\n# Recalled memory\nThese are notes.\n\n" + memory
	}
	if mcpDown != "" {
		p += "\n\n" + MCPUnavailableHeading + "\nThese configured MCP servers failed: " + mcpDown + "."
	}
	return p
}

func TestReconcileNewSessionUsesFresh(t *testing.T) {
	fresh := build("main", "2026-12-01", "", "")
	if p, note := Reconcile("", false, fresh); p != fresh || note != "" {
		t.Fatalf("no stored prompt: got note %q", note)
	}
}

func TestReconcileUnchanged(t *testing.T) {
	p0 := build("main", "2026-12-01", "- a", "")
	if p, note := Reconcile(p0, true, p0); p != p0 || note != "" {
		t.Fatalf("identical prompts: got note %q", note)
	}
}

// The measured case: the branch moved and the date rolled over between
// processes. The stored prompt is kept and the change is told, not baked in.
func TestReconcileKeepsStoredAcrossEnvChange(t *testing.T) {
	stored := build("main", "2026-11-30", "- a", "")
	fresh := build("klaudia/goal-x", "2026-12-01", "- a", "")
	p, note := Reconcile(stored, true, fresh)
	if p != stored {
		t.Fatal("env-only change: want the stored prompt kept")
	}
	for _, want := range []string{
		"Current git branch: klaudia/goal-x (was main)",
		"Today's date: 2026-12-01 (was 2026-11-30)",
		"<session-context-changed>",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note missing %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "Platform") {
		t.Errorf("note reports an unchanged env line:\n%s", note)
	}
}

func TestReconcileReportsVolatileSections(t *testing.T) {
	stored := build("main", "2026-12-01", "- a", "godot")
	fresh := build("main", "2026-12-01", "- a\n- b", "")
	p, note := Reconcile(stored, true, fresh)
	if p != stored {
		t.Fatal("volatile-only change: want the stored prompt kept")
	}
	if !strings.Contains(note, "# Recalled memory\nThese are notes.\n\n- a\n- b") {
		t.Errorf("note lacks the current memory section:\n%s", note)
	}
	if !strings.Contains(note, `"MCP servers unavailable" no longer applies`) {
		t.Errorf("note lacks the removed MCP section:\n%s", note)
	}
	if strings.Contains(note, "Project instructions") {
		t.Errorf("note reports an unchanged section:\n%s", note)
	}
}

// Klaudia's own instructions changing (an upgrade) must take effect, at the
// cost of one drop.
func TestReconcileUsesFreshWhenFixedPartChanges(t *testing.T) {
	stored := build("main", "2026-11-30", "", "")
	fresh := strings.Replace(build("main", "2026-12-01", "", ""), "Be concise.", "Be brief.", 1)
	if p, note := Reconcile(stored, true, fresh); p != fresh || note != "" {
		t.Fatalf("fixed-part change: want fresh and no note, got note %q", note)
	}
}

// The real builder's output must split cleanly: nothing volatile left in the
// fixed part, so an env-only change is recognised as one.
func TestReconcileOnRealSystemPrompt(t *testing.T) {
	dir := t.TempDir()
	stored := System(dir, "")
	fresh := strings.Replace(stored, "Today's date: ", "Today's date: 1999-01-01 was ", 1)
	if fresh == stored {
		t.Fatal("System output has no date line to vary")
	}
	if p, note := Reconcile(stored, true, fresh); p != stored || !strings.Contains(note, "Today's date") {
		t.Fatalf("real prompt, date change: kept stored=%v note=%q", p == stored, note)
	}
}
