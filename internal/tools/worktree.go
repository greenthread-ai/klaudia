package tools

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/greenthread-ai/klaudia/internal/gitprobe"
	"github.com/greenthread-ai/klaudia/internal/trust"
)

// Which files did a Bash command change?
//
// Edit and Write name the file they change; a command does not. A session
// that rewrote C sources with python3 heredocs showed each change as an
// opaque command, with no diff, and /changes then counted those files as the
// user's, since only Edit and Write claimed a file for Klaudia. The Bash tool
// takes a snapshot of the working tree's changes before the command and
// compares it after, and returns what moved in Result.Data, which frontends
// read and the model never sees.
//
// The snapshot is `git status` plus, for each path it lists, a size and
// modification time and (for a small text file) its bytes, so a file that was
// already dirty can still be diffed against what it was a moment ago. A file
// that was clean is diffed against HEAD. Commands the trust classifier reads as
// inspect-only skip it, and so does anything outside a git work tree.

const (
	snapMaxFiles   = 200       // dirty paths whose contents are kept before a command
	snapMaxBytes   = 256 << 10 // per file; larger files are reported changed, not diffed
	snapMaxChanges = 20        // files reported per command
	snapGitTimeout = 3 * time.Second
)

// FileChange is one file a command changed. Before and After are set when
// both sides are small text, for a diff; Known reports that they are.
type FileChange struct {
	Path    string `json:"path"` // relative to the working directory
	Before  string `json:"before,omitempty"`
	After   string `json:"after,omitempty"`
	Known   bool   `json:"known"`
	Created bool   `json:"created,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

type fileSnap struct {
	size    int64
	mod     time.Time
	exists  bool
	content []byte // nil when not kept
	kept    bool
}

type treeSnap struct {
	root  string // git top level
	dir   string // the command's working directory
	files map[string]fileSnap
}

// snapshotTree records the working tree's changed files, or returns nil when
// dir is not in a git work tree or the command only inspects.
func snapshotTree(ctx context.Context, dir, command string) *treeSnap {
	if m, _ := trust.InspectCommand(command); m == trust.MutationNone {
		return nil
	}
	root, err := gitOut(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil
	}
	// git reports the top level with symlinks resolved; the working directory
	// may run through one (macOS's /tmp and /var are /private/...), and Rel
	// between the two then climbs out and back in.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	s := &treeSnap{root: strings.TrimSpace(string(root)), dir: dir, files: map[string]fileSnap{}}
	paths, err := statusPaths(ctx, s.root)
	if err != nil {
		return nil
	}
	for i, p := range paths {
		s.files[p] = readSnap(filepath.Join(s.root, p), i < snapMaxFiles)
	}
	return s
}

// changes compares the tree now with the snapshot.
func (s *treeSnap) changes(ctx context.Context) []FileChange {
	if s == nil {
		return nil
	}
	now, err := statusPaths(ctx, s.root)
	if err != nil {
		return nil
	}
	candidates := map[string]bool{}
	for p := range s.files {
		candidates[p] = true
	}
	for _, p := range now {
		candidates[p] = true
	}
	var paths []string
	for p := range candidates {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var out []FileChange
	for _, p := range paths {
		abs := filepath.Join(s.root, p)
		after := readSnap(abs, true)
		before, wasDirty := s.files[p]
		if wasDirty && before.exists == after.exists && before.size == after.size && before.mod.Equal(after.mod) {
			continue // untouched by this command
		}
		if !wasDirty {
			// Clean before: its earlier state is HEAD's.
			before = headSnap(ctx, s.root, p)
		}
		if before.kept && after.kept && before.exists == after.exists && bytes.Equal(before.content, after.content) {
			continue // rewritten with the same bytes
		}
		rel, err := filepath.Rel(s.dir, abs)
		if err != nil {
			rel = p
		}
		c := FileChange{Path: rel, Created: !before.exists && after.exists, Deleted: before.exists && !after.exists}
		if before.kept && after.kept && isText(before.content) && isText(after.content) {
			c.Before, c.After, c.Known = string(before.content), string(after.content), true
		}
		out = append(out, c)
		if len(out) == snapMaxChanges {
			break
		}
	}
	return out
}

// statusPaths lists the paths git reports as changed or untracked, relative
// to root. Renames report their new path.
func statusPaths(ctx context.Context, root string) ([]string, error) {
	out, err := gitOut(ctx, root, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	fields := bytes.Split(out, []byte{0})
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		paths = append(paths, string(f[3:]))
		if f[0] == 'R' || f[0] == 'C' {
			i++ // the source path follows
		}
	}
	return paths, nil
}

func readSnap(abs string, keep bool) fileSnap {
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return fileSnap{}
	}
	s := fileSnap{size: info.Size(), mod: info.ModTime(), exists: true}
	if keep && info.Size() <= snapMaxBytes {
		if b, err := os.ReadFile(abs); err == nil {
			s.content, s.kept = b, true
		}
	}
	return s
}

// headSnap is a path as HEAD has it; not existing when HEAD lacks it (a new
// untracked file).
func headSnap(ctx context.Context, root, p string) fileSnap {
	b, err := gitOut(ctx, root, "show", "HEAD:"+filepath.ToSlash(p))
	if err != nil {
		return fileSnap{kept: true} // absent at HEAD: the file is new
	}
	if len(b) > snapMaxBytes {
		return fileSnap{exists: true}
	}
	return fileSnap{exists: true, content: b, kept: true}
}

func isText(b []byte) bool { return !bytes.Contains(b, []byte{0}) }

// gitOut runs git as Klaudia, outside any sandbox, around a command the model
// ran. So it goes through gitprobe: a repository's own config can name a
// program for git status to run, and a sandboxed command can write that config.
func gitOut(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, snapGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", gitprobe.Args(args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0") // a status must not take the index lock
	return cmd.Output()
}
