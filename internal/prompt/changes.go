package prompt

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A conversation keeps the system prompt it started with, because a thinking
// block's signature covers it: sending a rebuilt one invalidates every thinking
// block in the history at once (see agent.Prefix). What changed in between is
// told to the model in a note on its next prompt instead, which is appended
// after the signed history and so invalidates nothing. Changes words that note.

// MCPUnavailableHeading starts the section the CLI appends when configured MCP
// servers fail to connect at startup: which ones fail depends on what is
// running on the machine, so it differs from process to process.
const MCPUnavailableHeading = "# MCP servers unavailable"

// volatileHeadings start the sections System (and the CLI) fill from things
// that change between processes: files the user and earlier sessions edit, and
// what happened to be reachable at startup. In the order they are written.
var volatileHeadings = []string{
	"# Project instructions",
	"# Recalled memory",
	"# Project knowledge",
	MCPUnavailableHeading,
}

var (
	envRe   = regexp.MustCompile(`(?s)<env>\n(.*?)</env>`)
	modelRe = regexp.MustCompile(`\n\nYou are powered by the model (.*)\.$`)
)

// Changes describes how the system prompt from differs from to, as a list for
// the model, or "" when it does not in anything that matters: the <env> values
// and the model by name, a section that files fill by the lines added and
// removed, and Klaudia's own instructions (a release changed them) likewise.
func Changes(from, to string) string {
	if from == to {
		return ""
	}
	was, is := split(from), split(to)
	var changes []string
	if was.model != is.model && is.model != "" {
		changes = append(changes, "- You are now powered by the model "+is.model+".")
	}
	for _, line := range envChanges(was.env, is.env) {
		changes = append(changes, "- "+line)
	}
	if was.fixed != is.fixed {
		if d := lineChanges(was.fixed, is.fixed); d != "" {
			changes = append(changes, "- Your general instructions were updated:\n"+d)
		}
	}
	for _, h := range volatileHeadings {
		a, b := was.sections[h], is.sections[h]
		switch {
		case a == b:
		case b.heading == "":
			changes = append(changes, fmt.Sprintf("- %q no longer applies; disregard that section of the system prompt.", strings.TrimPrefix(a.heading, "# ")))
		default:
			d := lineChanges(a.body, b.body)
			if a.heading == "" || len(d) > len(b.body)*2/3 {
				d = b.heading + "\n" + b.body
				changes = append(changes, fmt.Sprintf("- %q is now:\n\n%s", strings.TrimPrefix(b.heading, "# "), d))
			} else if d != "" {
				changes = append(changes, fmt.Sprintf("- %q changed:\n%s", strings.TrimPrefix(b.heading, "# "), d))
			}
		}
	}
	return strings.Join(changes, "\n")
}

// lineChanges lists the lines only from has and the lines only to has. Lines
// that only moved are not a change.
func lineChanges(from, to string) string {
	only := func(a, b string) []string {
		count := map[string]int{}
		for _, l := range strings.Split(b, "\n") {
			count[l]++
		}
		var out []string
		for _, l := range strings.Split(a, "\n") {
			if count[l] > 0 {
				count[l]--
			} else if strings.TrimSpace(l) != "" {
				out = append(out, l)
			}
		}
		return out
	}
	var parts []string
	if gone := only(from, to); len(gone) > 0 {
		parts = append(parts, "These lines no longer apply:\n"+strings.Join(gone, "\n"))
	}
	if added := only(to, from); len(added) > 0 {
		parts = append(parts, "These lines are new:\n"+strings.Join(added, "\n"))
	}
	return strings.Join(parts, "\n")
}

// sections is a system prompt taken apart.
type sections struct {
	env, model, fixed string
	sections          map[string]section // by volatile heading
}

type section struct{ heading, body string }

// split takes a system prompt apart. A volatile section runs to the next
// volatile heading, not to the next heading of any kind: what fills it has
// headings of its own (MEMORY.md opens with "# Memory"), and taking those for
// Klaudia's made every edit to such a file look like a new release.
func split(p string) sections {
	out := sections{sections: map[string]section{}}
	if m := modelRe.FindStringSubmatchIndex(p); m != nil {
		out.model = p[m[2]:m[3]]
		p = p[:m[0]]
	}
	if m := envRe.FindStringSubmatchIndex(p); m != nil {
		out.env = p[m[2]:m[3]]
		p = p[:m[0]] + "<env></env>" + p[m[1]:]
	}
	type mark struct {
		at int
		h  string
	}
	var marks []mark
	from := 0
	for _, h := range volatileHeadings {
		if i := strings.Index(p[from:], "\n\n"+h); i >= 0 {
			marks = append(marks, mark{from + i, h})
			from += i + 2
		}
	}
	end := len(p)
	for _, m := range slices.Backward(marks) {
		heading, body, _ := strings.Cut(p[m.at+2:end], "\n")
		out.sections[m.h] = section{heading, body}
		end = m.at
	}
	out.fixed = p[:end]
	return out
}

// envChanges describes each <env> line whose value differs, by its key.
func envChanges(oldEnv, newEnv string) []string {
	parse := func(s string) ([]string, map[string]string) {
		var keys []string
		vals := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
			k, v, ok := strings.Cut(line, ": ")
			if !ok {
				continue
			}
			if _, seen := vals[k]; !seen {
				keys = append(keys, k)
			}
			vals[k] = v
		}
		return keys, vals
	}
	oldKeys, oldVals := parse(oldEnv)
	newKeys, newVals := parse(newEnv)
	var out []string
	for _, k := range newKeys {
		ov, had := oldVals[k]
		nv := newVals[k]
		switch {
		case !had:
			out = append(out, fmt.Sprintf("%s: %s", k, nv))
		case ov != nv:
			out = append(out, fmt.Sprintf("%s: %s (was %s)", k, nv, ov))
		}
	}
	for _, k := range oldKeys {
		if _, has := newVals[k]; !has {
			out = append(out, fmt.Sprintf("%s: no longer applies (was %s)", k, oldVals[k]))
		}
	}
	return out
}
