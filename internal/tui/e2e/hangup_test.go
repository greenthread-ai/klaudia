//go:build darwin || linux

package e2e

import (
	"testing"
	"time"
)

// Closing the terminal ends Klaudia. The second case is login(1)'s: the
// session's leader outlives the terminal and Klaudia is sent no SIGHUP, which
// left it running a swarm nobody could see.
func TestClosingTheTerminalExits(t *testing.T) {
	for _, tc := range []struct {
		name string
		bin  string
		args []string
	}{
		{"signalled", klaudiaBin, []string{"--new-session"}},
		{"not signalled", "/bin/sh", []string{"-c", `trap '' HUP; "$0" --new-session; exit 0`, klaudiaBin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t)
			tm := startTerm(t, tc.bin, env.Project, env.environ(), tc.args, 100, 30)
			tm.WaitFor(t, "the input box", 20*time.Second, Snapshot.InputBox)
			tm.pty.Close()
			if exited, _ := tm.WaitExit(10 * time.Second); !exited {
				t.Error("still running 10s after its terminal closed")
			}
		})
	}
}
