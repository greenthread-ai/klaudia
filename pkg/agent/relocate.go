package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A sub-agent with a worktree stays in it.
//
// Found live: the lead wrote the main checkout's absolute path into a
// sub-agent's prompt, and the sub-agent — whose working directory was its own
// worktree — edited and committed in the main checkout instead. With several
// at once they overwrite each other, and the worktree merge finds nothing.
// The system prompt is not the place to fix it (the lead chose the path, and
// said it plainly), so the spawner maps the parent's checkout onto the
// worktree: in the prompt, and in the paths and commands the sub-agent's
// tools are given. What it leaves alone matters as much:
//
//   - A path anywhere else — a directory it was deliberately sent to.
//   - A path inside a separate checkout nested under the parent's: another git
//     worktree, a submodule, a nested repository. Found live: the lead ran
//     `git worktree add .klaudia/wt/render -b gaps/render HEAD` in the
//     repository and sent each sub-agent there; mapping that path sent them to
//     a folder in their own worktree that did not exist. A checkout is known
//     by a .git entry (directory or file) in it, looked for when the path is
//     used, so one made after the sub-agent started counts — and a worktree
//     path that stands for one (the prompt was mapped before it existed) is
//     sent back to it.
//   - Reading a git-ignored file (.env, node_modules, local data) at its
//     original path. Ignored files are not copied into a worktree, so the
//     mapped path names nothing; found live, a sub-agent asked for a value in
//     the project's .env could not get it. Only reads go through to the
//     parent's copy — a tool that only reads, or a shell command the caller's
//     classifier (Spawner.WithReadOnlyCommand) says only inspects. A write or
//     an edit is mapped as always, so it cannot reach the parent's copy by
//     accident; without a classifier every command counts as a write.

// relocation maps one checkout onto another.
type relocation struct {
	name string   // the parent's checkout, as given
	from []string // it, as spelled and symlink-resolved; longest first
	to   []string // the worktree, likewise
	dest string   // the spelling to map onto

	// ignored reports whether an absolute path in the parent's checkout is
	// git-ignored there (the Workspace answers it). nil: nothing is.
	ignored func(path string) bool
	// carried are the ignored folders the worktree has a copy of.
	carried []string
	// readOnlyCommand reports whether a shell command only reads. nil: none
	// is taken to.
	readOnlyCommand func(cmd string) bool

	// also maps the project as the lead spells it, when that spelling is not
	// under name: a project opened through a symlink to a subdirectory from
	// outside its repository (/other/link -> /repo/sub). Its paths go to the
	// project's place in the checkout. Applied first; nil: nothing extra.
	also *relocation
}

// newRelocation maps from onto to, or nil when there is nothing to map.
func newRelocation(from, to string) *relocation {
	if from == "" || to == "" || filepath.Clean(from) == filepath.Clean(to) {
		return nil
	}
	return &relocation{name: filepath.Clean(from), from: spellings(from), to: spellings(to), dest: filepath.Clean(to)}
}

// spellings are a directory's path and its symlink-resolved form (on macOS a
// temp or home path commonly resolves elsewhere), longest first, so a match
// prefers the fuller form.
func spellings(dir string) []string {
	out := []string{filepath.Clean(dir)}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != out[0] {
		out = append(out, real)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// pathByte reports whether c can be part of a path, for the boundaries of a
// match: "/repo" is not in "/repo2" or "/x/repo".
func pathByte(c byte) bool {
	return c == '/' || c == '.' || c == '_' || c == '-' || c == '~' ||
		'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// text maps the mentions of the parent's checkout in s onto the worktree,
// leaving those that name a nested checkout, and — when reads is set — those
// that name a git-ignored file only the parent has.
func (r *relocation) text(s string, reads bool) string {
	if r == nil {
		return s
	}
	s = r.also.text(s, reads)
	var b strings.Builder
	for i := 0; i < len(s); {
		if i == 0 || !pathByte(s[i-1]) {
			if n := r.under(s[i:], r.to); n > 0 {
				end := tokenEnd(s, i+n)
				rest := s[i+n : end]
				// Already in the worktree — unless it stands for a nested
				// checkout of the parent's, made after the prompt was mapped.
				if parent := r.name + rest; r.nested(r.name, rest) {
					b.WriteString(parent)
				} else {
					b.WriteString(s[i:end])
				}
				i = end
				continue
			}
			if n := r.under(s[i:], r.from); n > 0 {
				end := tokenEnd(s, i+n)
				prefix, rest := s[i:i+n], s[i+n:end]
				if r.nested(prefix, rest) || reads && r.parentOnly(prefix, rest) {
					b.WriteString(s[i:end])
				} else {
					b.WriteString(r.dest + rest)
				}
				i = end
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// tokenEnd is where the path that reaches i in s ends.
func tokenEnd(s string, i int) int {
	for i < len(s) && pathByte(s[i]) {
		i++
	}
	return i
}

// under is the length of the spelling in dirs that s starts with, matched
// whole (followed by a separator or a non-path character), or 0.
func (r *relocation) under(s string, dirs []string) int {
	for _, d := range dirs {
		if !strings.HasPrefix(s, d) {
			continue
		}
		if len(s) == len(d) || s[len(d)] == '/' || !pathByte(s[len(d)]) {
			return len(d)
		}
	}
	return 0
}

// trimProse drops the sentence punctuation a path in prose ends with, for
// looking at the file system ("see /repo/a.go." names /repo/a.go).
func trimProse(rest string) string { return strings.TrimRight(rest, ".") }

// nested reports whether the path root+rest lies in a separate checkout
// under root — another worktree, a submodule, a nested repository — known by
// a .git entry in one of its directories below root. Looked at now, not when
// the relocation was made.
func (r *relocation) nested(root, rest string) bool {
	rest = trimProse(rest)
	dir := root
	for _, part := range strings.Split(strings.Trim(rest, "/"), "/") {
		if part == "" {
			return false
		}
		dir = filepath.Join(dir, part)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return false
		}
	}
	return false
}

// parentOnly reports whether root+rest is a git-ignored path the parent's
// checkout has and the worktree does not: one a read must find at its
// original path.
func (r *relocation) parentOnly(root, rest string) bool {
	if r.ignored == nil {
		return false
	}
	rest = trimProse(rest)
	path := root + rest
	if _, err := os.Stat(path); err != nil {
		return false
	}
	if _, err := os.Stat(r.dest + rest); err == nil {
		return false
	}
	return r.ignored(path)
}

// relocatedKeys are the tool inputs that name where to work: file and
// directory paths, and a shell command. A file's content is not among them —
// a path written into a document is the author's business.
var relocatedKeys = map[string]bool{
	"file_path": true, "notebook_path": true, "path": true, "cwd": true, "directory": true, "command": true,
}

// readOnlyTools only read what their paths name, so a git-ignored file may be
// read at its original path. Anything not listed counts as writing.
var readOnlyTools = map[string]bool{
	"Read": true, "Glob": true, "Grep": true,
	"Definition": true, "References": true, "Hover": true, "DocumentSymbols": true, "WorkspaceSymbol": true, "Diagnostics": true,
}

// input maps a tool call's input, reporting whether anything changed.
func (r *relocation) input(tool string, raw json.RawMessage) (json.RawMessage, bool) {
	if r == nil {
		return raw, false
	}
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return raw, false
	}
	reads := readOnlyTools[tool]
	if cmd, ok := in["command"].(string); ok && tool == "Bash" {
		reads = r.readOnlyCommand != nil && r.readOnlyCommand(cmd)
	}
	changed := false
	for k, v := range in {
		if s, ok := v.(string); ok && relocatedKeys[k] {
			if m := r.text(s, reads); m != s {
				in[k], changed = m, true
			}
		}
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(in)
	if err != nil {
		return raw, false
	}
	return out, true
}

// prompt maps the sub-agent's prompt, and when it named the parent's
// checkout says why the paths in it are not the ones the lead wrote. A path
// to a git-ignored file only the parent has is left as written, so the
// sub-agent reads it where it is.
func (r *relocation) prompt(p string) string {
	m := r.text(p, true)
	if r == nil || m == p {
		return m
	}
	carried := ""
	if len(r.carried) > 0 {
		carried = " These ignored folders were copied into your worktree, so use them there: " + strings.Join(r.carried, ", ") + "."
	}
	return m + "\n\n[The paths above that named " + r.name + " — the lead's checkout — now name " +
		"the same places in your own git worktree, " + r.dest + ", where you are working. Stay in it: other " +
		"sub-agents may be changing the lead's checkout, and your changes are merged back into it when you " +
		"finish. Paths there given to your tools are mapped to the worktree too. Git-ignored files (such as " +
		".env or node_modules) are not in your worktree: read them at their original paths, but anything you " +
		"write to one stays in your worktree and is not merged back." + carried + "]"
}

// workspaceOrigin is implemented by a Workspace that knows the checkout it
// was cut from, so the spawner can keep the sub-agent out of it (relocation).
// One without it is not relocated; the method is optional so that an
// embedder's Workspace keeps compiling.
type workspaceOrigin interface {
	Origin() string
}

// workspaceIgnores is implemented by a Workspace that can say whether a path
// in the checkout it was cut from is git-ignored there, so a sub-agent can
// read such a file at its original path. Optional, like workspaceOrigin.
type workspaceIgnores interface {
	Ignored(path string) bool
}

// workspaceProject is implemented by a Workspace whose project, as the lead
// spells it, is not under its Origin — one opened through a symlink to a
// subdirectory from outside its repository. Project gives that spelling and
// the project's place in the workspace; ok is false when Origin covers it.
// Optional, like workspaceOrigin.
type workspaceProject interface {
	Project() (spelled, inWorkspace string, ok bool)
}

// relocationFor is how the spawner keeps a sub-agent in its workspace: the
// parent's checkout mapped onto it, and the project as the lead spells it
// when that is somewhere else. nil for a workspace that cannot say where it
// was cut from.
func relocationFor(ws Workspace, readOnlyCommand func(string) bool) *relocation {
	o, ok := ws.(workspaceOrigin)
	if !ok {
		return nil
	}
	r := newRelocation(o.Origin(), ws.Dir())
	if r == nil {
		return nil
	}
	if p, ok := ws.(workspaceProject); ok {
		if from, to, ok := p.Project(); ok {
			r.also = newRelocation(from, to)
		}
	}
	for _, x := range []*relocation{r, r.also} {
		if x == nil {
			continue
		}
		if ig, ok := ws.(workspaceIgnores); ok {
			x.ignored = ig.Ignored
		}
		x.readOnlyCommand = readOnlyCommand
	}
	if c, ok := ws.(workspaceCarried); ok {
		r.carried = c.Carried()
	}
	return r
}
