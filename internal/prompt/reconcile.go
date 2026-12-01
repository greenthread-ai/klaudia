package prompt

import (
	"fmt"
	"regexp"
	"strings"
)

// A resumed session keeps the system prompt it started with, where it safely
// can, because a thinking block's signature covers the system prompt: sending
// a rebuilt one invalidates every thinking block in the history at once (see
// session.SubtypeSystemPrompt for the measurement). What changed in between is
// told to the model in a note on its next prompt instead, which is appended
// after the signed history and so invalidates nothing.

// MCPUnavailableHeading starts the section the CLI appends when configured MCP
// servers fail to connect at startup: which ones fail depends on what is
// running on the machine, so it differs from process to process.
const MCPUnavailableHeading = "# MCP servers unavailable"

// volatileHeadings start the sections System (and the CLI) fill from things
// that change between processes: files the user and earlier sessions edit, and
// what happened to be reachable at startup.
var volatileHeadings = []string{
	"# Project instructions",
	"# Recalled memory",
	"# Project knowledge",
	MCPUnavailableHeading,
}

var envRe = regexp.MustCompile(`(?s)<env>\n(.*?)</env>`)

// Reconcile picks the system prompt for a session whose transcript recorded
// stored (ok false when it recorded none) and whose freshly built prompt is
// fresh. It returns the prompt to send and, when it kept stored although
// fresh differs, a note for the model's next prompt saying what changed.
//
// stored is kept only when the two differ in nothing but the <env> lines and
// the volatile sections. Any other difference is Klaudia's own instructions
// changing (an upgrade, or a different mode baked in), and those must take
// effect: fresh is used and the history's thinking blocks are dropped once.
func Reconcile(stored string, ok bool, fresh string) (prompt, note string) {
	if !ok || stored == fresh {
		return fresh, ""
	}
	oldEnv, oldSecs, oldFixed := split(stored)
	newEnv, newSecs, newFixed := split(fresh)
	if oldFixed != newFixed {
		return fresh, ""
	}
	var changes []string
	for _, line := range envChanges(oldEnv, newEnv) {
		changes = append(changes, "- "+line)
	}
	for _, h := range volatileHeadings {
		oldHead, oldBody := oldSecs[h][0], oldSecs[h][1]
		newHead, newBody := newSecs[h][0], newSecs[h][1]
		switch {
		case oldHead == newHead && oldBody == newBody:
		case newHead == "":
			changes = append(changes, fmt.Sprintf("- %q no longer applies; disregard that section of the system prompt.", strings.TrimPrefix(oldHead, "# ")))
		default:
			changes = append(changes, fmt.Sprintf("- %q is now:\n\n%s\n%s", strings.TrimPrefix(newHead, "# "), newHead, newBody))
		}
	}
	if len(changes) == 0 {
		// Differences that neither side's sections account for (whitespace a
		// heading split moved) are not worth a note.
		return stored, ""
	}
	return stored, "<session-context-changed>\n" +
		"This session was resumed in a new process. Your system prompt is the one the session started with, " +
		"so the reasoning you recorded earlier stays valid. These things changed since; where they differ " +
		"from the system prompt, they are current:\n" +
		strings.Join(changes, "\n") +
		"\n</session-context-changed>"
}

// split separates a system prompt into its <env> body, its volatile sections
// keyed by heading prefix ([heading line, body]), and everything else.
func split(p string) (env string, secs map[string][2]string, fixed string) {
	if m := envRe.FindStringSubmatchIndex(p); m != nil {
		env = p[m[2]:m[3]]
		p = p[:m[0]] + "<env></env>" + p[m[1]:]
	}
	secs = map[string][2]string{}
	parts := strings.Split(p, "\n\n# ")
	var kept []string
	for i, part := range parts {
		if i > 0 {
			part = "# " + part
		}
		head, body, _ := strings.Cut(part, "\n")
		matched := false
		if i > 0 {
			for _, h := range volatileHeadings {
				if strings.HasPrefix(head, h) {
					secs[h] = [2]string{head, body}
					matched = true
					break
				}
			}
		}
		if !matched {
			kept = append(kept, part)
		}
	}
	return env, secs, strings.Join(kept, "\n\n")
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
