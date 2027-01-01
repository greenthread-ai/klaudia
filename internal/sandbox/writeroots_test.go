package sandbox

import (
	"slices"
	"strings"
	"testing"
)

// A sub-agent whose project is a subdirectory of its checkout starts there,
// but the whole checkout is its workspace: every confining executor lets it
// write in the request's WriteRoots as well as its working directory.

func TestSeatbeltAllowsTheRequestsWriteRoots(t *testing.T) {
	s := NewSeatbelt(nil, "")
	profile := s.profile(Request{WorkingDir: "/co/sub", WriteRoots: []string{"/co"}})
	if !strings.Contains(profile, `(subpath "/co")`) {
		t.Errorf("profile does not allow writing the whole checkout\n%s", profile)
	}
}

func TestBwrapBindsTheRequestsWriteRoots(t *testing.T) {
	b := NewBwrap(nil, "")
	args := strings.Join(b.buildArgs(Request{Command: "true", WorkingDir: "/co/sub", WriteRoots: []string{"/co"}}), " ")
	if !strings.Contains(args, "--bind /co /co") {
		t.Errorf("the whole checkout is not bound writable: %s", args)
	}
}

// A container mounts the write root that holds the working directory in its
// place, so the rest of the checkout is there, and still starts in the
// working directory.
func TestContainerMountsTheWholeCheckout(t *testing.T) {
	c := NewContainer("docker", "alpine", true, false, "")
	args := c.buildArgs(Request{Command: "ls", WorkingDir: "/co/sub", WriteRoots: []string{"/co"}})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-v /co:/co") || !strings.Contains(joined, "-w /co/sub") {
		t.Errorf("want the checkout mounted and the command started in the project: %s", joined)
	}
	if slices.Contains(args, "/co/sub:/co/sub") {
		t.Errorf("the working directory is mounted on its own as well: %s", joined)
	}
	// A root that does not hold the working directory is mounted beside it.
	args = c.buildArgs(Request{Command: "ls", WorkingDir: "/w", WriteRoots: []string{"/other"}})
	if !slices.Contains(args, "/w:/w") || !slices.Contains(args, "/other:/other") {
		t.Errorf("want both mounted: %v", args)
	}
}
