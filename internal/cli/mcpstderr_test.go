package cli

import "testing"

func TestForwardMCPStderr(t *testing.T) {
	cases := []struct {
		name                           string
		interactive, embedded, verbose bool
		want                           bool
	}{
		{"tui", true, false, false, false},
		{"tui verbose", true, false, true, false},
		{"headless", false, false, false, false},
		{"headless verbose", false, false, true, true},
		{"embedded", false, true, false, true},
		{"embedded verbose", false, true, true, true},
	}
	for _, c := range cases {
		if got := forwardMCPStderr(c.interactive, c.embedded, c.verbose); got != c.want {
			t.Errorf("%s: forwardMCPStderr = %v, want %v", c.name, got, c.want)
		}
	}
}
