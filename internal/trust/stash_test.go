package trust

import "testing"

func TestUsesSharedStash(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git stash":                               true,
		"git stash -u":                            true,
		"git stash push -m wip -- a.go":           true,
		"git stash pop":                           true,
		"git stash drop stash@{1}":                true,
		"git stash clear":                         true,
		"git stash apply":                         true,
		"git stash apply stash@{0}":               true,
		"git -C /w/one stash pop":                 true,
		"cd /w/one && git stash && go test ./...": true,
		"go test ./... || (git stash pop; false)": true,
		"bash -c 'git stash pop'":                 true,
		"env GIT_PAGER=cat git stash":             true,

		"git stash list":                  false,
		"git stash show -p stash@{0}":     false,
		"git stash create":                false,
		"git stash apply 3424c34":         false,
		"git stash apply --index 3424c34": false,
		"git status":                      false,
		"git log --grep stash":            false,
		"git commit -m 'stash pop fix'":   false,
		"echo git stash pop":              false,
		"grep -rn 'git stash' .":          false,
	} {
		if got := UsesSharedStash(cmd); got != want {
			t.Errorf("UsesSharedStash(%q) = %v, want %v", cmd, got, want)
		}
	}
}
