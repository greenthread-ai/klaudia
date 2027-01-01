package cli

import "testing"

// A sub-agent may read a git-ignored file at its original path only from a
// command that cannot write; plan mode's classifier decides, and what it
// cannot read counts as a write.
func TestCommandOnlyReads(t *testing.T) {
	for cmd, want := range map[string]bool{
		"cat /repo/.env":                  true,
		"grep API_PORT /repo/.env":        true,
		"echo API_PORT=1 > /repo/.env":    false,
		"sed -i s/1/2/ /repo/.env":        false,
		"rm /repo/.env":                   false,
		"cat /repo/.env | tee /repo/copy": false,
	} {
		if got := commandOnlyReads(cmd); got != want {
			t.Errorf("commandOnlyReads(%q) = %v, want %v", cmd, got, want)
		}
	}
}
