package trust

import (
	"fmt"
	"strings"

	"github.com/greenthread-ai/klaudia/internal/native/bashparser"
)

// Programs this package calls read-only mostly are, until an argument turns
// them into something else: `git log --output=f` writes f, `rg --pre x` runs x,
// `uniq a b` writes b. None of that is visible from the program's name, and a
// security review (2027-01-01) found plan mode calling all of it read-only, and
// the host gate silent when the file written was ~/.zshrc.
//
// This is a list of known ways, not a proof there are no others: see "What it
// is not" in docs/trust.md.

// sideEffect is one thing an otherwise read-only command would do.
type sideEffect struct {
	verdict Mutation
	why     string
	// writes is the file it writes, when it names one.
	writes *bashparser.Word
}

func writesTo(w bashparser.Word, why string) sideEffect {
	return sideEffect{MutationPresent, why, &w}
}

func does(why string) sideEffect { return sideEffect{verdict: MutationPresent, why: why} }

// sideEffects reports what prog's arguments make it do beyond reading.
func sideEffects(prog string, args []bashparser.Word) []sideEffect {
	switch prog {
	case "git":
		rest, _ := afterGitGlobals(args)
		return gitSideEffects(rest)
	case "go":
		return goSideEffects(args)
	case "rg":
		for _, w := range args {
			switch f := flagName(w.Text); f {
			case "--":
				return nil
			case "--pre", "--hostname-bin":
				return []sideEffect{does(fmt.Sprintf("rg was given %s, which runs a program", f))}
			}
		}
	case "sed":
		return sedSideEffects(args)
	case "uniq":
		// uniq [options] [input [output]]
		if ops := operandWords(args, "-f", "-s", "-w", "--skip-fields", "--skip-chars", "--check-chars"); len(ops) > 1 {
			return []sideEffect{writesTo(ops[1], "uniq writes its second file")}
		}
	case "xxd":
		ops := operandWords(args, "-c", "-cols", "-g", "-groupsize", "-l", "-len", "-s", "-seek", "-o", "-n", "-name", "-R")
		if len(ops) > 1 {
			return []sideEffect{writesTo(ops[1], "xxd writes its second file")}
		}
	case "yq":
		// mikefarah's splits its output into files; the jq wrapper of the same
		// name uses -s to slurp. They cannot be told apart from here.
		if f, found := firstFlag(args, []string{"-s", "--split-exp"}); found {
			return []sideEffect{{verdict: MutationUnclear, why: fmt.Sprintf("yq was given %s, which writes files in some versions", f)}}
		}
	}
	return nil
}

// operandWords returns the arguments that are not flags, nor the value of one
// of the flags named. "-" is an operand: it is how standard input is named.
func operandWords(args []bashparser.Word, valued ...string) []bashparser.Word {
	takes := set(valued...)
	var out []bashparser.Word
	for i := 0; i < len(args); i++ {
		t := args[i].Text
		switch {
		case !args[i].Literal || t == "-" || !strings.HasPrefix(t, "-"):
			out = append(out, args[i])
		case t == "--":
			return append(out, args[i+1:]...)
		case takes[t]:
			i++
		}
	}
	return out
}

// afterGitGlobals drops git's own options, leaving the subcommand first. Their
// values are skipped with them: `git --namespace log push` pushes. why is set
// for an option that can itself make git run a program.
func afterGitGlobals(args []bashparser.Word) (rest []bashparser.Word, why string) {
	for i := 0; i < len(args); i++ {
		t := args[i].Text
		if !args[i].Literal || !strings.HasPrefix(t, "-") {
			return args[i:], why
		}
		f := flagName(t)
		switch {
		case f == "-c", f == "--config-env", f == "--exec-path" && f != t:
			why = fmt.Sprintf("git was given %s, which can make it run a program", f)
		}
		if t == "--exec-path" {
			continue // alone it prints the path
		}
		if gitGlobalValueFlags[t] {
			i++
			if i < len(args) && !args[i].Literal {
				// Unquoted, it may be several words, and then the subcommand
				// is not where it looks.
				return args[i:], why
			}
		}
	}
	return nil, why
}

// gitSideEffects reads the words from the subcommand on.
func gitSideEffects(args []bashparser.Word) []sideEffect {
	if len(args) == 0 || !subcommands["git"].reads[args[0].Text] && args[0].Text != "stash" {
		return nil
	}
	sub, args := args[0].Text, args[1:]
	if sub == "symbolic-ref" {
		flags := 0
		for _, w := range args {
			if flagName(w.Text) == "-d" || flagName(w.Text) == "--delete" {
				return []sideEffect{does("`git symbolic-ref -d` deletes a ref")}
			}
			if strings.HasPrefix(w.Text, "-") {
				flags++
			}
		}
		if len(args)-flags > 1 {
			return []sideEffect{does("`git symbolic-ref` with a target moves a ref")}
		}
		return nil
	}
	for i, w := range args {
		t := w.Text
		if t == "--" {
			break
		}
		switch f := flagName(t); {
		case f == "--output":
			if f != t {
				return []sideEffect{writesTo(bashparser.Word{Text: t[len(f)+1:], Literal: w.Literal}, "`git "+sub+" --output` writes a file")}
			}
			if i+1 < len(args) {
				return []sideEffect{writesTo(args[i+1], "`git "+sub+" --output` writes a file")}
			}
		case sub == "ls-remote" && (abbreviates(f, "--upload-pack") || abbreviates(f, "--exec")):
			return []sideEffect{does("`git ls-remote " + f + "` runs a program")}
		case sub == "grep" && (abbreviates(f, "--open-files-in-pager") || grepOpensPager(t)):
			return []sideEffect{does("`git grep -O` runs a program on the files it finds")}
		}
	}
	return nil
}

// abbreviates reports whether f is long, or a shortening of it git accepts.
func abbreviates(f, long string) bool { return len(f) > 3 && strings.HasPrefix(long, f) }

// grepOpensPager finds -O in a cluster of git grep's short flags, stopping at
// one whose value is the rest of the word: -eFOO searches for FOO.
func grepOpensPager(t string) bool {
	if len(t) < 2 || t[0] != '-' || t[1] == '-' {
		return false
	}
	for _, r := range t[1:] {
		if r == 'O' {
			return true
		}
		if strings.ContainsRune("efmABC", r) {
			return false
		}
	}
	return false
}

func goSideEffects(args []bashparser.Word) []sideEffect {
	sub, ok := subcommandOf(args)
	if !ok {
		return nil
	}
	for i, w := range args {
		f := flagName(w.Text)
		if !strings.HasPrefix(f, "-") {
			continue
		}
		f = "-" + strings.TrimLeft(f, "-")
		switch {
		case sub == "env" && (f == "-w" || f == "-u"):
			return []sideEffect{does("`go env " + f + "` changes your Go settings for every project")}
		case sub == "vet" && f == "-fix":
			return []sideEffect{does("`go vet -fix` rewrites source files")}
		case (sub == "vet" || sub == "list") && (f == "-vettool" || f == "-toolexec"):
			return []sideEffect{does("`go " + sub + " " + f + "` runs a program")}
		case sub == "list" && f == "-mod" && (strings.HasSuffix(w.Text, "=mod") || i+1 < len(args) && args[i+1].Text == "mod"):
			return []sideEffect{does("`go list -mod=mod` can rewrite go.mod")}
		}
	}
	return nil
}

// sedSideEffects finds the script commands that write (w, and s///w) and, in
// GNU sed, execute (e, and s///e).
func sedSideEffects(args []bashparser.Word) []sideEffect {
	var scripts []bashparser.Word
	var first *bashparser.Word
	given := false
	for i := 0; i < len(args); i++ {
		w := args[i]
		t := w.Text
		switch {
		case !strings.HasPrefix(t, "-") || t == "-":
			if first == nil {
				first = &args[i]
			}
		case strings.HasPrefix(t, "--expression="):
			given = true
			scripts = append(scripts, bashparser.Word{Text: t[len("--expression="):], Literal: w.Literal})
		case t == "--expression", !strings.HasPrefix(t, "--") && strings.HasSuffix(t, "e"):
			given = true
			if i++; i < len(args) {
				scripts = append(scripts, args[i])
			}
		case strings.HasPrefix(t, "-e"):
			given = true
			scripts = append(scripts, bashparser.Word{Text: t[2:], Literal: w.Literal})
		case flagName(t) == "--file", !strings.HasPrefix(t, "--") && strings.ContainsRune(t, 'f'):
			return []sideEffect{{verdict: MutationUnclear, why: "the sed script is in a file, so what it does is unknown"}}
		}
	}
	if !given && first != nil {
		scripts = append(scripts, *first)
	}
	var out []sideEffect
	for _, s := range scripts {
		if s.Literal { // "${N}p" is how a line range is usually read
			out = append(out, sedScript(s.Text)...)
		}
	}
	return out
}

// sedScript walks a sed script far enough to tell a command from the text
// around it: `/words/p` prints, `w ords` writes.
func sedScript(s string) []sideEffect {
	var out []sideEffect
	i := 0
	line := func() string { // the rest of the line, consumed
		start := i
		for i < len(s) && s[i] != '\n' {
			i++
		}
		return strings.TrimSpace(s[start:i])
	}
	section := func(delim byte) { // past the next unescaped delim
		for ; i < len(s) && s[i] != delim; i++ {
			if s[i] == '\\' {
				i++
			}
		}
		i++
	}
	write := func() {
		out = append(out, writesTo(bashparser.Word{Text: line(), Literal: true}, "the sed script writes a file (w)"))
	}
	const runs = "the sed script runs a command (e)"
	for i < len(s) {
		ch := s[i]
		i++
		switch {
		case strings.IndexByte(" \t\n;{}!,~+$0123456789", ch) >= 0:
		case ch == '/':
			section('/')
			for i < len(s) && (s[i] == 'I' || s[i] == 'M') {
				i++
			}
		case ch == '\\' && i < len(s):
			i++
			section(s[i-1])
		case (ch == 's' || ch == 'y') && i < len(s):
			d := s[i]
			i++
			section(d)
			section(d)
			for i < len(s) && strings.IndexByte(";}\n", s[i]) < 0 {
				f := s[i]
				i++
				if f == 'w' {
					write()
				} else if f == 'e' {
					out = append(out, does(runs))
				}
			}
		case ch == 'w' || ch == 'W':
			write()
		case ch == 'e':
			out = append(out, does(runs))
			line()
		case ch == 'a' || ch == 'i' || ch == 'c':
			for strings.HasSuffix(line(), `\`) && i < len(s) {
				i++ // the text carries on
			}
		case strings.IndexByte("rR#", ch) >= 0:
			line()
		case strings.IndexByte("btT:", ch) >= 0:
			for i < len(s) && s[i] != ';' && s[i] != '\n' && s[i] != '}' {
				i++
			}
		}
	}
	return out
}

// quietVars are variables known not to change what a program does to files.
// Setting any other for a command asks: GIT_EXTERNAL_DIFF, GIT_SSH_COMMAND,
// BASH_ENV, LD_PRELOAD and PATH all name a program to run, and the list of
// those is not one anybody can finish. CDPATH only says where cd looks:
// `CDPATH= cd -- dir` opened 156 of 19,330 recorded commands.
var quietVars = set("LANG", "LANGUAGE", "TZ", "TERM", "COLUMNS", "LINES", "NO_COLOR", "CLICOLOR", "CLICOLOR_FORCE", "FORCE_COLOR",
	"GOOS", "GOARCH", "CGO_ENABLED", "GO111MODULE", "GOWORK", "GOPRIVATE", "CDPATH", "GIT_TERMINAL_PROMPT", "GIT_OPTIONAL_LOCKS")

// commandVars are variables already in most environments, so that a plain
// `PATH=.` on its own reaches the commands after it. Any other plain
// assignment is the shell's own, and `DIR=src; ls $DIR` must not ask.
var commandVars = set("PATH", "HOME", "SHELL", "ENV", "BASH_ENV", "PAGER", "EDITOR", "VISUAL", "XDG_CONFIG_HOME")

func inspectAssignment(name, value string, literal, exported bool) (Mutation, string) {
	if quietVars[name] || strings.HasPrefix(name, "LC_") {
		return MutationNone, ""
	}
	if (name == "PAGER" || name == "GIT_PAGER") && literal && (value == "cat" || value == "") {
		return MutationNone, ""
	}
	if !exported && !commandVars[name] && !strings.HasPrefix(name, "GIT_") && !strings.HasPrefix(name, "LD_") && !strings.HasPrefix(name, "DYLD_") {
		return MutationNone, ""
	}
	return MutationUnclear, fmt.Sprintf("it sets %s, which can change what the command runs", name)
}

// inspectWrapping judges the `NAME=value` words env was given.
func inspectWrapping(c bashparser.Command, unwrapped int) (Mutation, string) {
	for i := 0; i < len(c.ArgWords)-unwrapped-1; i++ {
		w := c.ArgWords[i]
		name, value, ok := strings.Cut(w.Text, "=")
		if !ok || strings.HasPrefix(name, "-") {
			continue
		}
		if m, why := inspectAssignment(name, value, w.Literal, true); m != MutationNone {
			return m, why
		}
	}
	return MutationNone, ""
}
