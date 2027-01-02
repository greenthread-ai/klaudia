package trust

import (
	"regexp"

	"github.com/greenthread-ai/klaudia/internal/native/bashparser"
)

var commitHash = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// UsesSharedStash reports whether cmd adds to, takes from or removes from git's
// stash list.
//
// A repository has one list (refs/stash), whichever of its worktrees the
// command runs in, and "the latest entry" is whoever's came last. So two
// agents in separate worktrees still pop each other's work. Forms that leave
// the list alone are not reported: list, show, create, and apply of a commit
// named by its hash, which cannot turn out to be a different entry.
//
// A line that does not parse is not reported, and nor is a stash inside a
// script file: this prevents a mistake, it is not a boundary.
func UsesSharedStash(cmd string) bool { return usesSharedStash(cmd, 0) }

func usesSharedStash(cmd string, depth int) bool {
	if depth > 3 {
		return false
	}
	a, err := bashparser.Parse(cmd)
	if err != nil {
		return false
	}
	for _, p := range a.ShellPayloads() {
		if usesSharedStash(p, depth+1) {
			return true
		}
	}
	for _, c := range a.Commands {
		name, args, _, ok := unwrap(c)
		if !ok || base(name) != "git" {
			continue
		}
		rest, _ := afterGitGlobals(args)
		if len(rest) > 0 && rest[0].Text == "stash" && !leavesStashList(rest[1:]) {
			return true
		}
	}
	return false
}

// leavesStashList reads the words after `git stash`. With none, or only
// flags, it is a push.
func leavesStashList(args []bashparser.Word) bool {
	ops := operandWords(args)
	if len(ops) == 0 {
		return false
	}
	switch ops[0].Text {
	case "list", "show", "create":
		return true
	case "apply":
		return len(ops) == 2 && ops[1].Literal && commitHash.MatchString(ops[1].Text)
	}
	return false
}
