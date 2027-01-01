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
		"\n\n# Project instructions (from CLAUDE.md)\n# The project\n\nUse tabs. " + strings.Repeat("Much more about the project. ", 10) + "\n\n# Tests\n\nRun them."
	if memory != "" {
		p += "\n\n# Recalled memory\nThese are notes.\n\n# Memory\n\n" + memory
	}
	if mcpDown != "" {
		p += "\n\n" + MCPUnavailableHeading + "\nThese configured MCP servers failed: " + mcpDown + "."
	}
	return p
}

func TestChanges(t *testing.T) {
	base := build("main", "2026-12-01", "- a\n- b\n- c", "")
	for _, c := range []struct {
		name, to  string
		want, not []string
	}{
		{"nothing", base, nil, nil},
		{"branch and date", build("goal-x", "2026-12-02", "- a\n- b\n- c", ""),
			[]string{"Current git branch: goal-x (was main)", "Today's date: 2026-12-02 (was 2026-12-01)"},
			[]string{"Platform", "instructions", "memory"}},
		// The measured case: MEMORY.md has a heading of its own, and a note
		// added under it was taken for a change to Klaudia's instructions.
		{"a memory note", build("main", "2026-12-01", "- a\n- b\n- c\n- d", ""),
			[]string{`"Recalled memory" changed`, "These lines are new:\n- d"},
			[]string{"general instructions", "- a\n", "no longer"}},
		{"CLAUDE.md under its own heading", strings.Replace(base, "Run them.", "Run them twice.", 1),
			[]string{`"Project instructions (from CLAUDE.md)" changed`, "no longer apply:\nRun them.", "new:\nRun them twice."},
			[]string{"general instructions", "Use tabs"}},
		// The other measured case: a release rewords one line.
		{"a release", strings.Replace(base, "Be concise.", "Be brief.", 1),
			[]string{"general instructions were updated", "no longer apply:\nBe concise.", "new:\nBe brief."},
			[]string{"Tone", "memory"}},
		{"a section appears", build("main", "2026-12-01", "- a\n- b\n- c", "godot"),
			[]string{`"MCP servers unavailable" is now:`, "failed: godot."}, nil},
		{"the model", base + ModelLine("m-2"), []string{"now powered by the model m-2."}, []string{"memory"}},
	} {
		got := Changes(base, c.to)
		if len(c.want) == 0 && got != "" {
			t.Errorf("%s: got %q, want nothing", c.name, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: lacks %q:\n%s", c.name, w, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: should not mention %q:\n%s", c.name, n, got)
			}
		}
	}
	if got := Changes(build("main", "2026-12-01", "- a", "godot"), build("main", "2026-12-01", "- a", "")); !strings.Contains(got, `"MCP servers unavailable" no longer applies`) {
		t.Errorf("a section gone: %q", got)
	}
}

// The real builder's output must come apart: a date change is told as one.
func TestChangesOnRealSystemPrompt(t *testing.T) {
	from := System(t.TempDir(), "") + ModelLine("m-1")
	to := strings.Replace(strings.Replace(from, "Today's date: ", "Today's date: 1999-01-01 was ", 1), "m-1", "m-2", 1)
	got := Changes(from, to)
	if !strings.Contains(got, "Today's date: 1999") || !strings.Contains(got, "model m-2") || strings.Contains(got, "general instructions") {
		t.Fatalf("got %q", got)
	}
}
