package version

import (
	"os"
	"strings"
	"testing"
)

// Every heading in CHANGELOG.md has a blank line before it. Without one,
// CommonMark still makes it a heading, but the line above (the last bullet of
// the previous release) reads on into it in plain-text views and in the
// release notes cut from the file — the Unreleased section ran into v0.12.0
// that way.
func TestChangelogHeadingsAreSeparated(t *testing.T) {
	body, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	for i := 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "#") && strings.TrimSpace(lines[i-1]) != "" {
			t.Errorf("CHANGELOG.md:%d: %q has no blank line before it", i+1, lines[i])
		}
	}
}
