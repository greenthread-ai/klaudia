package trust

import (
	"strings"
	"testing"
)

// TestInspectCommand is the plan-mode gate's whole decision surface.
//
// The first group is the measured regression: these are the commands a real
// planning session in this repository was refused, which left the plan it
// produced carrying the caveat "`main` is behind 13, I have not looked at what
// landed". Every one of them must now run.
func TestInspectCommand(t *testing.T) {
	tests := []struct {
		name   string
		cmd    string
		want   Mutation
		reason string // substring of the explanation; "" skips the check
	}{
		// Refused in the measured session. All research, all read-only.
		{name: "git status", cmd: "git status --short", want: MutationNone},
		{name: "git log", cmd: "git log --oneline -13", want: MutationNone},
		{name: "git diff against a ref", cmd: "git diff HEAD~13 --stat", want: MutationNone},
		{name: "sed as a ranged read", cmd: "sed -n '1,40p' internal/trust/trust.go", want: MutationNone},
		{name: "grep", cmd: "grep -rn ClassifyCommand internal", want: MutationNone},
		{name: "go list", cmd: "go list -m all", want: MutationNone},
		{name: "go doc", cmd: "go doc permission.Check", want: MutationNone},

		// Plainly read-only, via the shared program catalog.
		{name: "cat", cmd: "cat go.mod", want: MutationNone},
		{name: "a read-only pipeline", cmd: "git log --format=%an | sort | uniq -c", want: MutationNone},
		{name: "a read-only chain", cmd: "git rev-parse HEAD && git status", want: MutationNone},
		{name: "find as a glob", cmd: "find . -name '*.go' -newer go.mod", want: MutationNone},
		{name: "go mod why reads", cmd: "go mod why mvdan.cc/sh/v3", want: MutationNone},
		{name: "a wrapper around a read", cmd: "timeout 5 git log -1", want: MutationNone},
		{name: "an inline shell that only reads", cmd: `bash -c 'git log -1 && cat go.mod'`, want: MutationNone},

		// Known to change the project. Denied, and the reason has to name it.
		{name: "rm", cmd: "rm -rf build", want: MutationPresent, reason: "rm writes"},
		{name: "git commit", cmd: "git commit -m x", want: MutationPresent, reason: "writes a commit"},
		{name: "git checkout", cmd: "git checkout main", want: MutationPresent, reason: "working tree"},
		{name: "go mod tidy", cmd: "go mod tidy", want: MutationPresent, reason: "go.sum"},
		{name: "go generate", cmd: "go generate ./...", want: MutationPresent, reason: "write files"},
		{name: "sed in place", cmd: "sed -i '' s/a/b/ main.go", want: MutationPresent, reason: "which makes it write"},
		{name: "sed in place, bundled", cmd: "sed -ni s/a/b/ main.go", want: MutationPresent, reason: "which makes it write"},
		{name: "sed in place with a backup suffix", cmd: "sed -i.bak s/a/b/ main.go", want: MutationPresent, reason: "which makes it write"},
		{name: "find that deletes", cmd: "find . -name '*.tmp' -delete", want: MutationPresent, reason: "which makes it write"},
		{name: "find that execs", cmd: "find . -name '*.go' -exec touch {} ;", want: MutationPresent, reason: "which makes it write"},
		{name: "sort writing its output", cmd: "sort -o sorted.txt in.txt", want: MutationPresent, reason: "which makes it write"},

		// The build-and-test class. Denied on the user's call: plan mode is for
		// anything that does not modify files, and these can both land one.
		{name: "go build", cmd: "go build ./...", want: MutationPresent, reason: "binary"},
		{name: "go test", cmd: "go test ./internal/...", want: MutationPresent, reason: "test code"},
		{name: "go run", cmd: "go run ./cmd/klaudia", want: MutationPresent, reason: "executes"},
		{name: "go install", cmd: "go install ./cmd/klaudia", want: MutationPresent, reason: "GOBIN"},

		// Redirections disqualify the line whatever the program runs.
		{name: "a redirection off a read-only program", cmd: "echo hi > f.txt", want: MutationPresent, reason: "f.txt"},
		{name: "an append off a read-only program", cmd: "git log >> log.txt", want: MutationPresent, reason: "log.txt"},
		{name: "a redirection at the end of a chain", cmd: "git status && git log > out", want: MutationPresent, reason: "out"},
		{name: "a redirection to an unreadable target", cmd: "git log > $OUT", want: MutationPresent, reason: "redirects output"},

		// The list-only forms of subcommands that otherwise write. Measured:
		// `git tag --sort=… --format=…` asked in a planning session, and
		// `git stash list` was refused outright because bare stash writes.
		{name: "git tag listing", cmd: "git tag --sort=-creatordate --format='%(refname:short) %(creatordate:short)'", want: MutationNone},
		{name: "git tag with a list pattern", cmd: "git tag -l 'v0.*'", want: MutationNone},
		{name: "git tag containing a commit", cmd: "git tag --contains HEAD", want: MutationNone},
		{name: "git tag creating a tag", cmd: "git tag v1.0", want: MutationUnclear},
		{name: "git tag deleting a tag", cmd: "git tag -d v1.0", want: MutationUnclear},
		{name: "git branch listing", cmd: "git branch -vv --sort=-committerdate", want: MutationNone},
		{name: "git branch merged into main", cmd: "git branch --merged main", want: MutationNone},
		{name: "git branch creating a branch", cmd: "git branch feature", want: MutationUnclear},
		{name: "git branch deleting a branch", cmd: "git branch -d old", want: MutationUnclear},
		{name: "git remote -v", cmd: "git remote -v", want: MutationNone},
		{name: "git remote get-url", cmd: "git remote get-url origin", want: MutationNone},
		{name: "git remote add", cmd: "git remote add x https://example.com/x.git", want: MutationUnclear},
		{name: "git stash list", cmd: "git stash list", want: MutationNone},
		{name: "git stash show", cmd: "git stash show -p stash@{0}", want: MutationNone},
		{name: "git stash still stashes", cmd: "git stash", want: MutationPresent, reason: "stashes"},
		{name: "git stash pop still writes", cmd: "git stash pop", want: MutationPresent, reason: "stashes"},
		{name: "git config getter", cmd: "git config --get remote.origin.url", want: MutationNone},
		{name: "git config get subcommand", cmd: "git config get user.email", want: MutationNone},
		{name: "git config setter", cmd: "git config user.email x@y.z", want: MutationUnclear},
		{name: "git config unset", cmd: "git config --get x --unset y", want: MutationUnclear},
		{name: "a list form built from an expansion", cmd: "git tag $FLAGS", want: MutationUnclear},

		// Changing directory writes nothing. Its absence made plan mode ask
		// about `cd <repo> && grep …`, the commonest research line there is.
		{name: "cd before a read", cmd: `cd /repo && grep -n "^T1" docs/BACKLOG.md | cut -c1-230; grep -n Kind internal/*.go | head`, want: MutationNone},
		{name: "pushd and popd", cmd: "pushd internal && git log -1 && popd", want: MutationNone},
		{name: "cd does not launder a write", cmd: "cd /etc && echo x > passwd", want: MutationPresent, reason: "passwd"},
		{name: "cd before a mutating program", cmd: "cd build && rm -rf out", want: MutationPresent, reason: "rm writes"},

		// Discarding output writes nothing. `2>/dev/null` was refused in a real
		// planning session; /tmp is a real file and stays a write, and a
		// traversal out of /dev/fd must not pass as a descriptor.
		{name: "stderr discarded", cmd: "grep -rn x internal 2>/dev/null", want: MutationNone},
		{name: "all output discarded", cmd: "git log &>/dev/null", want: MutationNone},
		{name: "stderr folded into a pipe", cmd: "git log 2>&1 | head", want: MutationNone},
		{name: "a redirection into /tmp", cmd: "git log > /tmp/x", want: MutationPresent, reason: "/tmp/x"},
		{name: "a traversal out of /dev/fd", cmd: "git log > /dev/fd/../../etc/x", want: MutationPresent, reason: "/dev/fd/../../etc/x"},
		{name: "a block device", cmd: "git log > /dev/sda", want: MutationPresent, reason: "/dev/sda"},

		// One mutating component condemns the whole line.
		{name: "a read piped into a writer", cmd: "git log | tee log.txt", want: MutationPresent, reason: "tee writes"},
		{name: "a read chained before a write", cmd: "git status && rm -rf build", want: MutationPresent, reason: "rm writes"},
		{name: "an inline shell that writes", cmd: `bash -c 'rm -rf build'`, want: MutationPresent, reason: "rm writes"},

		// Arguments that make a reader write or run something. All of these
		// were called read-only until a review on 2027-01-01.
		{name: "git log --output", cmd: "git log -1 --format=format:x --output=main.go", want: MutationPresent, reason: "writes a file"},
		{name: "git diff --output, separate", cmd: "git diff --output main.go", want: MutationPresent},
		{name: "git stash show --output", cmd: "git stash show -p --output=f", want: MutationPresent},
		{name: "git grep -O", cmd: "git grep -nO'touch p;' -e x", want: MutationPresent, reason: "runs a program"},
		{name: "git grep for a pattern with an O", cmd: "git grep -n -eFOO", want: MutationNone},
		{name: "git ls-remote --upload-pack", cmd: "git ls-remote --upload-pack='touch p;' .", want: MutationPresent},
		{name: "git symbolic-ref that sets", cmd: "git symbolic-ref HEAD refs/heads/x", want: MutationPresent},
		{name: "git symbolic-ref that reads", cmd: "git symbolic-ref --short HEAD", want: MutationNone},
		{name: "a git option's value is not the subcommand", cmd: "git --namespace log push origin main", want: MutationPresent, reason: "publishes"},
		{name: "git -C named after a subcommand", cmd: "git -C log commit -am x", want: MutationPresent, reason: "writes a commit"},
		{name: "git -C before a read", cmd: "git -C /repo log --oneline", want: MutationNone},
		{name: "git -c", cmd: "git -c core.pager=x log", want: MutationUnclear},
		{name: "git --config-env", cmd: "git --config-env=diff.external=X diff", want: MutationUnclear},
		{name: "git log flags that look alike", cmd: "git log --oneline --output-indicator-new=+ --no-pager", want: MutationNone},
		{name: "rg --pre", cmd: "rg --pre sh x .", want: MutationPresent, reason: "runs a program"},
		{name: "rg --pretty", cmd: "rg --pretty x .", want: MutationNone},
		{name: "sed w", cmd: "sed -n '1w main.go' /dev/null", want: MutationPresent, reason: "writes a file"},
		{name: "sed s///w", cmd: "sed 's/a/b/gw out' f", want: MutationPresent},
		{name: "sed e", cmd: "sed '1e touch p' f", want: MutationPresent, reason: "runs a command"},
		{name: "sed -e w", cmd: "sed -n -e '/x/w out' f", want: MutationPresent},
		{name: "BSD sed in place", cmd: "sed -I '' s/a/b/ f", want: MutationPresent},
		{name: "sed script in a file", cmd: "sed -f s.sed f", want: MutationUnclear},
		{name: "sed with w and e only in text", cmd: `sed -n -e '/we were/,/where/p' -e 's/we/ew/g' -e '$!{/e/d;}' f`, want: MutationNone},
		{name: "sed with a line range from variables", cmd: `sed -n "${A},${B}p" f`, want: MutationNone},
		{name: "sed with an odd delimiter", cmd: "sed 's|/w/e|x|; \\,w,d' f", want: MutationNone},
		{name: "uniq with an output file", cmd: "uniq in out", want: MutationPresent},
		{name: "uniq skipping fields", cmd: "uniq -f 2 in", want: MutationNone},
		{name: "xxd with an output file", cmd: "xxd -l 16 in out", want: MutationPresent},
		{name: "xxd reading", cmd: "xxd -l 16 in", want: MutationNone},
		{name: "yq split", cmd: "yq -s .name x.yaml", want: MutationUnclear},
		{name: "go env -w", cmd: "go env -w GOFLAGS=-x", want: MutationPresent, reason: "Go settings"},
		{name: "go env", cmd: "go env GOFLAGS", want: MutationNone},
		{name: "go vet -vettool", cmd: "go vet -vettool=./tool ./...", want: MutationPresent},
		{name: "xargs -E", cmd: "ls | xargs -E cat rm -rf", want: MutationPresent, reason: "rm writes"},
		{name: "env -S", cmd: "env '-Srm -rf build' cat", want: MutationUnclear},
		{name: ">& to a file", cmd: "echo x >&main.go", want: MutationPresent, reason: "main.go"},
		{name: ">& to a descriptor", cmd: "echo x >&2", want: MutationNone},
		{name: "a closed descriptor", cmd: "git log 2>&-", want: MutationNone},
		{name: "a variable naming a program", cmd: "GIT_EXTERNAL_DIFF=./x git diff", want: MutationUnclear, reason: "GIT_EXTERNAL_DIFF"},
		{name: "the same through env", cmd: "env GIT_EXTERNAL_DIFF=./x git diff", want: MutationUnclear},
		{name: "the same exported", cmd: "export GIT_EXTERNAL_DIFF=./x; git diff", want: MutationUnclear},
		{name: "PATH set first", cmd: "PATH=.; ls", want: MutationUnclear, reason: "PATH"},
		{name: "a shell variable", cmd: "DIR=src; ls $DIR", want: MutationNone},
		{name: "quiet variables", cmd: "LC_ALL=C GIT_PAGER=cat git log && GOOS=linux go vet ./...", want: MutationNone},
		{name: "CDPATH cleared for a cd", cmd: "CDPATH= cd -- /repo && git status --short", want: MutationNone},
		{name: "a variable does not soften a write", cmd: "FOO=1 rm -rf build", want: MutationPresent, reason: "rm writes"},

		// Not determinable. These ask the user rather than being refused — the
		// property that keeps a stale allowlist from recreating the original
		// bug, where an unlisted program meant research was impossible.
		{name: "an unclassified program", cmd: "cargo check", want: MutationUnclear, reason: "classifies cargo"},
		{name: "an unclassified git subcommand", cmd: "git branch -d old", want: MutationUnclear, reason: "git branch"},
		{name: "an unclassified go subcommand", cmd: "go telemetry off", want: MutationUnclear, reason: "go telemetry"},
		{name: "an interpreter", cmd: "python3 script.py", want: MutationUnclear, reason: "classifies python3"},
		{name: "a program name from an expansion", cmd: "$TOOL --version", want: MutationUnclear, reason: "not statically known"},
		{name: "a subcommand from an expansion", cmd: "git $SUB", want: MutationUnclear, reason: "not statically known"},
		{name: "an inline script assembled at runtime", cmd: `bash -c "$SCRIPT"`, want: MutationUnclear, reason: "assembled at runtime"},
		{name: "an unparseable line", cmd: "git log 'unterminated", want: MutationUnclear, reason: "could not be parsed"},
		{name: "an empty line", cmd: "   ", want: MutationUnclear, reason: "no command"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := InspectCommand(tc.cmd)
			if got != tc.want {
				t.Fatalf("InspectCommand(%q) = %s (%q), want %s", tc.cmd, got, reason, tc.want)
			}
			if tc.reason != "" && !strings.Contains(reason, tc.reason) {
				t.Errorf("InspectCommand(%q) reason = %q, want it to mention %q", tc.cmd, reason, tc.reason)
			}
			// A refusal the user cannot act on is a dead end, and plan mode's
			// original message — identical for every command — is exactly what
			// that looks like.
			if got != MutationNone && strings.TrimSpace(reason) == "" {
				t.Errorf("InspectCommand(%q) = %s with no explanation", tc.cmd, got)
			}
		})
	}
}

// TestInspectCommandAgreesWithTheHostGateOnWrites is a cross-check between the
// two classifiers, in the one place they overlap.
//
// They answer different questions — ClassifyCommandIn guards the machine, this
// guards the working tree — and the whole reason this function exists is that
// the first cannot be used for the second. But a command the host gate has
// positively identified as writing a project path is not something this may
// call read-only. Disagreement there means one of the two catalogs has drifted.
func TestInspectCommandAgreesWithTheHostGateOnWrites(t *testing.T) {
	roots := Roots{Project: []string{"/repo"}}
	for _, cmd := range []string{
		"echo hi > /repo/f.txt",
		"rm -rf /repo/build",
		"cp a.txt /repo/b.txt",
		"mkdir /repo/new",
		"chmod +x /repo/script.sh",
	} {
		t.Run(cmd, func(t *testing.T) {
			as := ClassifyCommandIn(cmd, "/repo", roots)
			sawWrite := false
			for _, e := range as.Effects {
				if e.Kind.Mutating() {
					sawWrite = true
				}
			}
			m, reason := InspectCommand(cmd)
			if m == MutationNone {
				t.Fatalf("InspectCommand called %q read-only (host gate saw a write: %v)", cmd, sawWrite)
			}
			if m != MutationPresent {
				t.Errorf("InspectCommand(%q) = %s (%q), want %s", cmd, m, reason, MutationPresent)
			}
		})
	}
}
