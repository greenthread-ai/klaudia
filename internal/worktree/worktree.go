// Package worktree gives an agent its own checkout to write in, and brings the
// result back.
//
// Two agents editing one working tree is not a race in the usual sense — no
// data is corrupted — it is worse: both succeed. One writes a file, the other
// reads a half-finished version of it and reasons about it, a third rewrites
// the first one's edit, and every step reports success. Running children
// sequentially is the alternative, and it is the thing concurrency was for.
//
// So a sub-agent that can write gets a `git worktree` of its own. That is the
// now-standard answer: a second checkout is cheap (git shares the object
// database), it is a real directory so every tool works unchanged, and git
// already knows how to compare two of them.
//
// # The worktree is the parent's state, not HEAD's
//
// `git worktree add <dir> HEAD` alone would hand the child the last commit,
// which is the one state nobody asked about: the user's uncommitted work would
// be missing. A child told to "test the function I just wrote" would look at a
// tree without it, find nothing, and say so convincingly. So the worktree is
// seeded with the parent's tracked delta (`git diff HEAD`) and its untracked,
// non-ignored files, and that state is committed — in the worktree, on its
// detached HEAD, so no branch of the user's moves. That commit is the baseline
// the child's changes are measured against.
//
// Ignored files are deliberately not copied. node_modules and target/ are
// build output, they are what makes a copy expensive, and a tree that builds is
// not the same promise as a tree that matches. Carry copies the ones the user
// names.
//
// # Coming back
//
// Adopt diffs the child's work against the baseline and applies that patch to
// the parent tree with `git apply`, which touches the working tree and not the
// index — the index is the user's, the same reason /undo writes loose objects
// instead of stashing.
//
// `git apply` is all-or-nothing, which is the behaviour worth having: a patch
// that no longer fits is one whose file changed underneath us, and the honest
// answer is to say so rather than overwrite. On failure it is retried file by
// file, so one collision does not discard four good files, and the ones that
// did not fit are reported with their checkout left in place.
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/greenthread-ai/klaudia/internal/gitprobe"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/greenthread-ai/klaudia/internal/session"
)

// Tree is one isolated checkout.
type Tree struct {
	// Root is the directory the checkout was cut for: the one New was given,
	// and the one Open is given back. It may be a subdirectory of a working
	// tree, or a linked worktree of its own; it is never taken from git's
	// common dir, which names the main checkout, not the project.
	Root string
	// Dir is the checkout itself.
	Dir string

	// top is the top of Root's working tree, where repository-wide work is
	// done: seeding, applying the child's changes, and mapping paths. From a
	// subdirectory, `git apply` silently skips every path outside it and
	// `ls-files` lists paths relative to it, so none of that runs at Root.
	top string
	// rel is Root's place under top ("." for top itself), and so WorkDir's
	// under Dir.
	rel string
	// base is the commit holding the parent's working state at creation. The
	// child's changes are everything that differs from it.
	base string
	// carried is what Carry copied in, relative to Root.
	carried []string
	// aliases are the spellings of Dir that may appear in the child's output:
	// the path itself and its symlink-resolved form (on macOS a temp or home
	// path commonly resolves elsewhere, and a tool that canonicalises would
	// otherwise report a path the parent cannot find).
	aliases []string
}

// Report is what Adopt did.
type Report struct {
	// Adopted are paths, relative to the repository root, now in the parent
	// tree.
	Adopted []string
	// Conflicted are paths left behind because the parent's copy no longer
	// matches what the child started from.
	Conflicted []string
	// Commits are the commits the child made in its checkout ("<short hash>
	// <subject>", newest first). They are not transferred: their changes are
	// among Adopted, uncommitted, and the hashes are on no branch of the
	// parent's.
	Commits []string
}

// Empty reports whether the child changed nothing.
func (r Report) Empty() bool { return len(r.Adopted) == 0 && len(r.Conflicted) == 0 }

// AdoptedIn are the adopted paths made absolute under top, the top of the
// working tree the checkout was cut from (Tree.Top).
func (r Report) AdoptedIn(top string) []string {
	var out []string
	for _, p := range r.Adopted {
		out = append(out, filepath.Join(top, filepath.FromSlash(p)))
	}
	return out
}

// Summary is one line for a human or a model: what came back, and what did not.
func (r Report) Summary() string {
	if r.Empty() {
		return "no file changes"
	}
	parts := make([]string, 0, 2)
	if n := len(r.Adopted); n > 0 {
		parts = append(parts, plural(n, "file")+" applied to the working tree")
	}
	if n := len(r.Conflicted); n > 0 {
		parts = append(parts, plural(n, "file")+" NOT applied (changed meanwhile): "+
			strings.Join(r.Conflicted, ", "))
	}
	return strings.Join(parts, "; ")
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// Supported reports whether root can have a worktree cut from it.
//
// Three ways it cannot, all of them ordinary: git is not installed, root is not
// a repository, or the repository has no commit yet — `git worktree add` needs
// something to check out, and a fresh `git init` has no HEAD. Each is a reason
// to share the tree as before, never a reason to refuse the work.
func Supported(ctx context.Context, root string) bool {
	if root == "" {
		return false
	}
	if _, err := exec.LookPath("git"); err != nil {
		return false
	}
	out, err := run(ctx, root, nil, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return false
	}
	_, err = run(ctx, root, nil, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

// staleAfter is how long an abandoned checkout survives. Adoption removes the
// checkout, so one that is still here was left by a session that was
// interrupted or crashed — and the useful window for looking at it by hand is
// days, not forever. Pruned lazily, when the next New is already doing git
// work, so nothing is paid at startup.
const staleAfter = 7 * 24 * time.Hour

// New cuts a checkout from root holding the same working state, and returns it.
// label is a human hint used in the directory name (the sub-agent type).
func New(ctx context.Context, root, label string) (*Tree, error) {
	top, err := toplevel(ctx, root)
	if err != nil {
		return nil, err
	}
	rel, err := projectRel(top, root)
	if err != nil {
		return nil, err
	}
	top = chooseTop(root, rel, top)
	// A git-ignored project cannot be carried by a checkout: nothing the
	// child wrote there would ever be seen to change, so none of it would
	// come back. The caller works without one instead.
	if rel != "." {
		if _, err := run(ctx, top, nil, "check-ignore", "--quiet", "--", filepath.ToSlash(rel)+"/"); err == nil {
			return nil, fmt.Errorf("%s is git-ignored in its repository: a worktree cannot carry its changes back", root)
		}
	}
	// One at a time, and not while another child's work is being applied: the
	// seed would hold half of it.
	defer lockRepo(top)()
	dir, err := reserve(root, label)
	if err != nil {
		return nil, err
	}
	// Claimed before anything else, so no other process's prune can take it
	// for abandoned; the baseline is added once there is one.
	_ = writeOwner(dir, "")
	pruneStale(ctx, root, filepath.Dir(dir), staleAfter)

	if _, err := run(ctx, root, nil, "worktree", "add", "--detach", "--quiet", dir, "HEAD"); err != nil {
		_ = os.Remove(dir) // reserved, and still empty if git never got to it
		_ = os.Remove(ownerFile(dir))
		return nil, fmt.Errorf("git worktree add: %w", err)
	}
	t := &Tree{Root: root, Dir: dir, top: top, rel: rel, aliases: aliases(dir)}
	if err := t.seed(ctx); err != nil {
		// A checkout that does not hold the parent's state is worse than none:
		// the child would silently work against the last commit.
		_ = t.Remove(ctx)
		return nil, err
	}
	// The project's place in the checkout, where the child starts. git makes
	// no directory for one with nothing tracked in it, nor does the seed for
	// one that is empty.
	if err := os.MkdirAll(t.WorkDir(), 0o755); err != nil {
		_ = t.Remove(ctx)
		return nil, err
	}
	_ = writeOwner(dir, t.base)
	return t, nil
}

// chooseTop is the top repository-wide work runs at. The spelled top keeps
// the project's spelling, which the lead's paths use — but only when, with
// symlinks resolved, it is the top git reported. Walking a path up as text
// is not walking the directory up: with /other/link -> /repo/sub, the
// spelled top of /other/link is /other, an unrelated folder (found by the
// maintainer: Adopt wrote the child's change into /other, a repository of its
// own). Then git's top is used, and Project maps the lead's spelling.
func chooseTop(project, rel, gitTop string) string {
	spelled := spelledTop(project, rel)
	rs, err1 := filepath.EvalSymlinks(spelled)
	rg, err2 := filepath.EvalSymlinks(gitTop)
	if err1 == nil && err2 == nil && rs == rg {
		return spelled
	}
	return gitTop
}

// spelledTop is the working tree's top spelled the way project is: project
// with rel's components walked back off it. git reports the top with
// symlinks resolved (/private/var/… for /var/…), and paths from the lead are
// spelled like the project, so relocation and Rewrite must match that
// spelling, not git's. Only chooseTop may use it, since it is text.
func spelledTop(project, rel string) string {
	top := filepath.Clean(project)
	if rel == "." {
		return top
	}
	for range strings.Split(rel, string(filepath.Separator)) {
		top = filepath.Dir(top)
	}
	return top
}

// projectRel is where project sits in the working tree whose top is top:
// "." for the top itself. Both sides are resolved, since git reports the top
// with symlinks resolved and the project may be spelled through one.
func projectRel(top, project string) (string, error) {
	rt, err1 := filepath.EvalSymlinks(top)
	rp, err2 := filepath.EvalSymlinks(project)
	if err1 != nil || err2 != nil {
		return "", fmt.Errorf("cannot place %s in its working tree %s", project, top)
	}
	rel, err := filepath.Rel(rt, rp)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is not inside its working tree %s", project, top)
	}
	return rel, nil
}

// WorkDir is the project's place in the checkout: where the child starts, so
// a relative path from the lead names the same file in both. It is Dir
// unless Root is a subdirectory of its working tree; the whole of Dir is the
// child's workspace either way.
func (t *Tree) WorkDir() string {
	if t.rel == "" || t.rel == "." {
		return t.Dir
	}
	return filepath.Join(t.Dir, t.rel)
}

// seed copies the parent's uncommitted work in and commits it as the baseline.
func (t *Tree) seed(ctx context.Context) error {
	// Tracked changes, staged and unstaged together: `diff HEAD` is the whole
	// delta, and it reads the parent's index without writing to it.
	patch, err := run(ctx, t.top, nil, "diff", "HEAD", "--binary", "--no-renames")
	if err != nil {
		return fmt.Errorf("git diff HEAD: %w", err)
	}
	if len(bytes.TrimSpace(patch)) > 0 {
		if _, err := run(ctx, t.Dir, patch, "apply", "--binary", "--whitespace=nowarn", "-"); err != nil {
			return fmt.Errorf("seeding uncommitted changes: %w", err)
		}
	}
	if err := t.copyUntracked(ctx); err != nil {
		return err
	}

	if _, err := run(ctx, t.Dir, nil, "add", "-A"); err != nil {
		return fmt.Errorf("git add: %w", err)
	}
	// --no-verify because the repository's pre-commit hook is the user's, aimed
	// at the user's commits; running their linter every time a sub-agent spawns
	// is both slow and a side effect nobody asked for. gpgsign off for the same
	// reason, and because a signing prompt would hang the spawn.
	// --allow-empty: a clean parent tree has nothing to commit, and the
	// baseline still has to exist.
	commit := []string{
		"-c", "user.name=Klaudia", "-c", "user.email=noreply@greenthread.ai",
		"-c", "commit.gpgsign=false",
		"commit", "--quiet", "--no-verify", "--allow-empty",
		"-m", "klaudia: parent working tree at spawn",
	}
	if _, err := run(ctx, t.Dir, nil, commit...); err != nil {
		return fmt.Errorf("recording the baseline: %w", err)
	}
	head, err := run(ctx, t.Dir, nil, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("git rev-parse: %w", err)
	}
	t.base = strings.TrimSpace(string(head))
	return nil
}

// copyUntracked brings over files git is not tracking and not ignoring —
// typically source the user created a minute ago and has not added. They are
// invisible to `git diff`, so without this a child asked about a brand-new file
// would report that it does not exist.
func (t *Tree) copyUntracked(ctx context.Context) error {
	out, err := run(ctx, t.top, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return fmt.Errorf("git ls-files: %w", err)
	}
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" {
			continue
		}
		src := filepath.Join(t.top, rel)
		info, err := os.Lstat(src)
		if err != nil || !info.Mode().IsRegular() {
			// Gone between listing and copying, or a symlink/socket. Not worth
			// failing a spawn over.
			continue
		}
		if err := copyFile(src, filepath.Join(t.Dir, rel), info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

// Managed checks that dir is one of the checkouts New cuts for project (the
// directory New was given): a direct child of project's directory under the
// config root's worktrees, with symlinks resolved on both sides. It returns
// dir resolved.
//
// A run record can name any path — damaged, hand-edited, or from another
// project — and what Klaudia does with a checkout includes deleting it. So a
// path is trusted for that by where it really is, never by what a record
// says it is.
func Managed(project, dir string) (string, error) {
	if project == "" || dir == "" {
		return "", fmt.Errorf("checkout %q: no project recorded for it", dir)
	}
	base := filepath.Join(session.ConfigRoot(), "worktrees", session.EncodePath(project))
	notOurs := fmt.Errorf("%s is not a checkout Klaudia made for %s (those are in %s)", dir, project, base)
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", notOurs
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("checkout %s: %w", dir, err)
	}
	if filepath.Dir(real) != realBase || filepath.Base(real) == "." {
		return "", notOurs
	}
	return real, nil
}

// ErrNoBaseline is Open's refusal for a checkout of the right repository, in
// the right place, with no usable baseline to diff it against. It is the one
// refusal after which deleting the directory is still safe (Managed and the
// repository check have passed), which is what a discard does with it.
var ErrNoBaseline = errors.New("no usable baseline")

// Open takes back an existing checkout — one an earlier process cut for
// project and never finished with — so its work can be adopted (Adopt),
// thrown away (Remove) or continued. baseline is the commit it was seeded at;
// "" reads it from the owner record beside the checkout. The checkout is
// claimed for this process, so no other process's prune takes it for
// abandoned.
//
// Only a checkout Managed accepts is opened, and only one that git says
// belongs to project's repository: a path from a record is not trusted to
// be one. The returned Tree's Root is project, as New's was.
func Open(ctx context.Context, project, dir, baseline string) (*Tree, error) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("checkout %s is gone", dir)
	}
	if _, err := Managed(project, dir); err != nil {
		return nil, err
	}
	common, err := commonDir(ctx, dir)
	if err != nil {
		return nil, fmt.Errorf("checkout %s is not a git worktree: %w", dir, err)
	}
	// The same repository: the checkout and the project share a common dir.
	// Not path containment — a project may be a linked worktree anywhere (its
	// common dir names the main checkout, or a bare repository, or a
	// separate git dir), and only the common dir says which repository a
	// working tree belongs to.
	want, err := commonDir(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("project %s is not in a git repository: %w", project, err)
	}
	if common != want {
		return nil, fmt.Errorf("checkout %s belongs to the repository at %s, not to %s's (%s)", dir, common, project, want)
	}
	if baseline == "" {
		if _, b, ok := readOwner(dir); ok {
			baseline = b
		}
	}
	if baseline == "" {
		return nil, fmt.Errorf("checkout %s: %w recorded", dir, ErrNoBaseline)
	}
	if _, err := run(ctx, dir, nil, "rev-parse", "--verify", "--quiet", baseline+"^{commit}"); err != nil {
		return nil, fmt.Errorf("checkout %s: %w (%s is not a commit there)", dir, ErrNoBaseline, baseline)
	}
	top, err := toplevel(ctx, project)
	if err != nil {
		return nil, err
	}
	rel, err := projectRel(top, project)
	if err != nil {
		return nil, err
	}
	top = chooseTop(project, rel, top)
	// Root is the project, as New had it: the Tree a continuation or a merge
	// works with must be the one the run was cut with.
	t := &Tree{Root: project, Dir: dir, top: top, rel: rel, base: baseline, aliases: aliases(dir)}
	if err := os.MkdirAll(t.WorkDir(), 0o755); err != nil {
		return nil, err
	}
	_ = writeOwner(dir, baseline)
	return t, nil
}

// commonDir is dir's repository, as git's common dir, absolute with symlinks
// resolved: the one thing every working tree of a repository shares.
func commonDir(ctx context.Context, dir string) (string, error) {
	out, err := run(ctx, dir, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	p := filepath.Clean(strings.TrimSpace(string(out)))
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p, nil
}

// toplevel is the top of the working tree dir is in.
func toplevel(ctx context.Context, dir string) (string, error) {
	out, err := run(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not in a git working tree: %w", dir, err)
	}
	return filepath.Clean(strings.TrimSpace(string(out))), nil
}

// Top is the top of the working tree the checkout was cut from, which Dir
// mirrors: a path under Dir has its counterpart at the same place under Top.
// It is Root unless Root is a subdirectory.
func (t *Tree) Top() string {
	if t.top == "" {
		return t.Root
	}
	return t.top
}

// Baseline is the commit the checkout was seeded at.
func (t *Tree) Baseline() string { return t.base }

// Commits are the commits made in the checkout beyond its baseline, newest
// first, as "<short hash> <subject>".
func (t *Tree) Commits(ctx context.Context) []string { return t.commitsBeyondBase(ctx) }

// MarkRecorded notes beside the checkout that a sub-agent run record refers
// to it, so pruneStale keeps it however old and clean it looks: the record is
// the user's to resolve. Remove deletes the mark with the checkout.
func MarkRecorded(dir, runID string) error {
	return os.WriteFile(runFile(dir), []byte(runID+"\n"), 0o600)
}

func runFile(dir string) string { return dir + ".run" }

// Changed lists what the child changed, relative to the repository root.
func (t *Tree) Changed(ctx context.Context) ([]string, error) {
	if _, err := run(ctx, t.Dir, nil, "add", "-A"); err != nil {
		return nil, fmt.Errorf("git add: %w", err)
	}
	out, err := run(ctx, t.Dir, nil, "diff", "--cached", "--name-only", "--no-renames", "-z", t.base)
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}
	var names []string
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel != "" {
			names = append(names, rel)
		}
	}
	return names, nil
}

// Untouched reports whether the child left nothing in the checkout: no
// change from the baseline, staged or not, and no commit beyond it. It is
// true only when git could say so; with no baseline, or any git failure, it
// returns an error and the caller keeps the checkout.
func (t *Tree) Untouched(ctx context.Context) (bool, error) {
	if t.base == "" {
		return false, fmt.Errorf("checkout %s: %w", t.Dir, ErrNoBaseline)
	}
	changed, err := t.Changed(ctx)
	if err != nil {
		return false, err
	}
	out, err := run(ctx, t.Dir, nil, "rev-list", "--count", t.base+"..HEAD")
	if err != nil {
		return false, fmt.Errorf("git rev-list: %w", err)
	}
	return len(changed) == 0 && strings.TrimSpace(string(out)) == "0", nil
}

// adoptLocks serialises adoption, and making a checkout, per repository.
//
// Two children finishing at once would otherwise both run `git apply` against
// one tree. For different files that is harmless, but for the same file each
// apply reads, computes and writes — so the loser's version could land on top
// of the winner's with neither reporting a conflict. That is the precise
// failure the whole package exists to remove, so the last step does not get to
// reintroduce it. Held across a handful of git invocations, never across the
// child's run.
var adoptLocks sync.Map // repository root -> *sync.Mutex

func lockRepo(root string) func() {
	v, _ := adoptLocks.LoadOrStore(root, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// Adopt applies the child's changes to the parent tree.
//
// Nothing is staged and nothing is committed: `git apply` without --index
// touches files only, so the user's staging area is exactly as they left it.
func (t *Tree) Adopt(ctx context.Context) (Report, error) {
	defer lockRepo(t.top)()
	rep, err := t.adopt(ctx)
	rep.Commits = t.commitsBeyondBase(ctx)
	return rep, err
}

// commitsBeyondBase are the commits the child made in the checkout, newest
// first, as "<short hash> <subject>". Their changes come back with the rest
// (adopt diffs against the baseline, not HEAD); the commits do not — see
// Report.Commits.
func (t *Tree) commitsBeyondBase(ctx context.Context) []string {
	if t.base == "" {
		return nil
	}
	out, err := run(ctx, t.Dir, nil, "log", "--format=%h %s", t.base+"..HEAD")
	if err != nil {
		return nil
	}
	var commits []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			commits = append(commits, line)
		}
	}
	return commits
}

func (t *Tree) adopt(ctx context.Context) (Report, error) {
	names, err := t.Changed(ctx)
	if err != nil {
		return Report{}, err
	}
	if len(names) == 0 {
		return Report{}, nil
	}
	patch, err := run(ctx, t.Dir, nil, "diff", "--binary", "--no-renames", "--cached", t.base)
	if err != nil {
		return Report{}, fmt.Errorf("git diff: %w", err)
	}
	if len(bytes.TrimSpace(patch)) == 0 {
		// Changed can report a path whose content is identical (a mode or
		// mtime-only touch); there is then nothing to apply.
		return Report{}, nil
	}
	if _, err := run(ctx, t.top, patch, "apply", "--binary", "--whitespace=nowarn", "-"); err == nil {
		return Report{Adopted: names}, nil
	}
	// The whole patch did not fit. Retry per file: usually one file moved
	// underneath us and the rest are fine.
	var rep Report
	for _, rel := range names {
		_, err := run(ctx, t.top, patch, "apply", "--binary", "--whitespace=nowarn", "--include="+rel, "-")
		if err != nil {
			// Already there: the file's change reverses cleanly, so the parent
			// has it — a second adoption of a conflicted run (recovery's
			// merge) re-applies the files that went through the first time.
			if _, rerr := run(ctx, t.top, patch, "apply", "--binary", "--whitespace=nowarn",
				"--reverse", "--check", "--include="+rel, "-"); rerr == nil {
				rep.Adopted = append(rep.Adopted, rel)
				continue
			}
			rep.Conflicted = append(rep.Conflicted, rel)
			continue
		}
		rep.Adopted = append(rep.Adopted, rel)
	}
	return rep, nil
}

// Remove deletes the checkout. It is best-effort by design: a leaked directory
// is a tidiness problem, and failing a sub-agent that has already done its work
// to report one would be a worse trade.
func (t *Tree) Remove(ctx context.Context) error {
	// The run mark goes either way: nothing is left to keep the checkout for,
	// so the stale prune may take what a failed removal leaves.
	defer os.Remove(runFile(t.Dir)) //nolint:errcheck // nor any record to keep it for
	if _, err := run(ctx, t.Root, nil, "worktree", "remove", "--force", t.Dir); err == nil {
		_ = os.Remove(ownerFile(t.Dir))
		return nil
	}
	// `git worktree remove` can refuse (a locked or already-broken checkout).
	// Delete the directory and let git reconcile its administrative entry,
	// otherwise the repository keeps a reference to a tree nobody can use.
	err := os.RemoveAll(t.Dir)
	run(ctx, t.Root, nil, "worktree", "prune") //nolint:errcheck // best effort
	if err == nil {
		_ = os.Remove(ownerFile(t.Dir))
	}
	// On failure the owner record stays: the prune judges a checkout
	// abandoned by it (owner gone, clean, old), and without one it never
	// would, keeping the leftover for good.
	return err
}

// Ignored reports whether path, absolute in the checkout the tree was cut
// from, is git-ignored there. Ignored files are not copied into the tree
// (seed), so a child reading one must read the parent's copy. Any failure
// answers false: the caller then treats the path as an ordinary one. So does
// one under a folder Carry copied, which the child has its own copy of.
func (t *Tree) Ignored(ctx context.Context, path string) bool {
	// Through the link, as the lead may spell it, the path is not inside the
	// repository as far as git is concerned: resolve its directory first.
	if real, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		path = filepath.Join(real, filepath.Base(path))
	}
	if root, err := filepath.EvalSymlinks(t.Root); err == nil {
		for _, c := range t.carried {
			if have := filepath.Join(root, filepath.FromSlash(c)); path == have || strings.HasPrefix(path, have+string(filepath.Separator)) {
				return false
			}
		}
	}
	_, err := run(ctx, t.Root, nil, "check-ignore", "--quiet", "--", path)
	return err == nil
}

// Project is the project as the lead spells it and its place in the
// checkout, when that spelling is not under Top — a project opened through a
// symlink to a subdirectory from outside its repository. ok is false when Top
// covers it, which is every other case.
func (t *Tree) Project() (spelled, inCheckout string, ok bool) {
	rel := t.rel
	if rel == "" {
		rel = "."
	}
	if filepath.Clean(t.Root) == filepath.Join(t.Top(), rel) {
		return "", "", false
	}
	return filepath.Clean(t.Root), filepath.Join(t.Dir, rel), true
}

// Rewrite maps checkout paths in text back to the parent repository.
//
// The child reports real findings at paths that exist only inside its
// checkout, and both the parent model and the user would follow them to
// nothing. The directory name is long and unique enough that substituting it
// cannot collide with prose.
func (t *Tree) Rewrite(s string) string {
	if t == nil {
		return s
	}
	// Longest first. The resolved spelling usually *contains* the unresolved
	// one (/private/var/... holds /var/...), so substituting the short alias
	// first leaves the prefix behind: "/private/var/x/main.go" became
	// "/private<root>/main.go". A project reached through a link from outside
	// its repository maps back to the lead's spelling of it first.
	if spelled, inCheckout, ok := t.Project(); ok {
		for _, a := range longestFirst(aliases(inCheckout)) {
			s = strings.ReplaceAll(s, a, spelled)
		}
	}
	for _, a := range longestFirst(t.aliases) {
		s = strings.ReplaceAll(s, a, t.Top())
	}
	return s
}

func longestFirst(in []string) []string {
	out := append([]string(nil), in...)
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// reserve picks a directory for a new checkout and creates its parent.
//
// Checkouts live under ~/.klaudia/worktrees/<project>/, never inside the
// project: a checkout in the project would be walked by the parent's own Glob
// and Grep, so the model would find two of every file and read a copy of the
// code it is editing. ~/.klaudia rather than TMPDIR so an interrupted run
// leaves something a person can still find, and because the trust classifier
// treats a plain path in $HOME as project work — a checkout under /etc-shaped
// policy would ask the user to approve every write.
//
// The leaf is created here, empty, which `git worktree add` accepts. Only
// looking for a free name let sub-agents launched together all find the same
// one: one got the checkout, and the rest failed and shared the user's tree.
// Measured 2027-01-01 with three launched in one reply.
func reserve(root, label string) (string, error) {
	base := filepath.Join(session.ConfigRoot(), "worktrees", session.EncodePath(root))
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("worktree directory: %w", err)
	}
	slug := sanitize(label)
	if slug == "" {
		slug = "agent"
	}
	// A timestamp plus a counter: two children of the same type spawned in the
	// same second must not collide, and a bare timestamp did.
	stamp := time.Now().UTC().Format("20060102-150405")
	for i := 0; i < 100; i++ {
		dir := filepath.Join(base, fmt.Sprintf("%s-%s", slug, stamp))
		if i > 0 {
			dir = filepath.Join(base, fmt.Sprintf("%s-%s-%d", slug, stamp, i))
		}
		switch err := os.Mkdir(dir, 0o755); {
		case err == nil:
			return dir, nil
		case !errors.Is(err, os.ErrExist):
			return "", fmt.Errorf("worktree directory: %w", err)
		}
	}
	return "", errors.New("no free worktree directory")
}

// pruneStale clears checkouts abandoned by earlier runs — only those with
// nothing to lose.
//
// It used to delete every checkout older than age. But a checkout outlives its
// run on purpose when the work in it never reached the user's tree — the
// sub-agent failed, was interrupted, or its changes conflicted — and the error
// the user saw said where it was; a week later the work was gone. So a
// checkout is cleared only when all of these are known:
//
//   - its owner record names a process that is not running (a live one, even
//     another Klaudia, is still using it; no record, or one that cannot be
//     read, and it is kept — that includes checkouts made before owners were
//     recorded);
//   - HEAD is still the baseline it was cut at, so nothing was committed; and
//   - git reports no change in it, untracked files included.
//
// Anything git cannot answer about is kept: losing work is the failure this
// exists to prevent, and a directory left behind is only disk. An empty
// directory (a reservation git never filled) holds nothing and is removed.
func pruneStale(ctx context.Context, root, base string, age time.Duration) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-age)
	removed := false
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		dir := filepath.Join(base, e.Name())
		if os.Remove(dir) == nil { // only succeeds when empty
			_ = os.Remove(ownerFile(dir))
			continue
		}
		if _, err := os.Stat(runFile(dir)); err == nil {
			continue // a run record still refers to it (MarkRecorded)
		}
		if !abandonedClean(ctx, dir) {
			continue
		}
		if _, err := run(ctx, root, nil, "worktree", "remove", "--force", dir); err != nil {
			if os.RemoveAll(dir) != nil {
				continue
			}
		}
		_ = os.Remove(ownerFile(dir))
		removed = true
	}
	if removed {
		run(ctx, root, nil, "worktree", "prune") //nolint:errcheck // best effort
	}
}

// abandonedClean reports whether the checkout at dir is known to be unowned
// and to hold nothing beyond its baseline. Every doubt answers false.
func abandonedClean(ctx context.Context, dir string) bool {
	pid, baseline, ok := readOwner(dir)
	if !ok || baseline == "" {
		return false
	}
	if alive, known := processAlive(pid); alive || !known {
		return false
	}
	head, err := run(ctx, dir, nil, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != baseline {
		return false
	}
	status, err := run(ctx, dir, nil, "status", "--porcelain", "--untracked-files=all")
	return err == nil && len(bytes.TrimSpace(status)) == 0
}

// ownerFile is where a checkout's owner is recorded: beside it, not in it,
// where it would read as a change the child made.
func ownerFile(dir string) string { return dir + ".owner" }

// writeOwner records this process as the checkout's owner, with its baseline
// commit once there is one.
func writeOwner(dir, baseline string) error {
	return os.WriteFile(ownerFile(dir), []byte(fmt.Sprintf("%d\n%s\n", os.Getpid(), baseline)), 0o644)
}

// readOwner reads a checkout's owner record: the owner's pid and the
// baseline. ok is false when there is none or it does not parse.
func readOwner(dir string) (pid int, baseline string, ok bool) {
	body, err := os.ReadFile(ownerFile(dir))
	if err != nil {
		return 0, "", false
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	pid, err = strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || pid <= 0 {
		return 0, "", false
	}
	if len(lines) > 1 {
		baseline = strings.TrimSpace(lines[1])
	}
	return pid, baseline, true
}

// processAlive reports whether pid is a running process, and whether that
// could be told at all. A process that exists but is not ours (EPERM) is
// alive. Where signal 0 is not supported (Windows), it is not known — and an
// unknown owner keeps its checkout. A reused pid reads as alive, which keeps
// a checkout a while longer; never the other way round.
var processAlive = func(pid int) (alive, known bool) {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, false
	}
	switch err := p.Signal(syscall.Signal(0)); {
	case err == nil, errors.Is(err, syscall.EPERM):
		return true, true
	case errors.Is(err, os.ErrProcessDone):
		return false, true
	default:
		return false, false
	}
}

// sanitize reduces a label to something safe in a path.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func aliases(dir string) []string {
	out := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		out = append(out, real)
	}
	return out
}

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// run executes git in dir, returning stdout. stderr is folded into the error so
// a caller can report what git actually said; callers that print output must
// not have it polluted with warnings.
func run(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	// Guarded: these are Klaudia's own commands, and `git worktree add` runs
	// the repository's post-checkout hook (see gitprobe).
	cmd := exec.CommandContext(ctx, "git", gitprobe.Args(args...)...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	// A pager or an editor would block forever with no terminal to draw on.
	cmd.Env = append(os.Environ(), "GIT_PAGER=cat", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	err := cmd.Run()
	if err != nil && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), err
}
