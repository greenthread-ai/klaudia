package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Carry copies the project's folders that patterns name into the checkout, so
// a child does not rebuild what the parent already has (node_modules, target).
// New leaves ignored files out; this is the user naming the ones worth it.
//
// Patterns are slash-separated, relative to the project (Root), and may use
// the wildcards of path.Match: "packages/*/node_modules". It returns what was
// copied, relative to the project, and what could not be and why. A problem is
// never fatal: the child can still build for itself.
//
// Copied and not linked, so two children's builds do not write into one folder.
// Where the file system can clone (APFS, Btrfs, XFS) a copy shares its blocks
// with the original until one of them changes. Times are kept, because build
// tools judge freshness by them. Anything already in the checkout is left: the
// seed put it there.
//
// Call it after New and before the child starts. It takes no repository lock:
// it reads files git is not tracking, and can be slow.
func (t *Tree) Carry(ctx context.Context, patterns []string) (carried []string, problems []error) {
	root, err := filepath.EvalSymlinks(t.Root)
	if err != nil {
		return nil, []error{err}
	}
	for _, p := range patterns {
		rels, err := carryMatches(root, p)
		if err != nil {
			problems = append(problems, fmt.Errorf("%q: %w", p, err))
			continue
		}
		for _, rel := range rels {
			if err := t.carryOne(ctx, root, filepath.FromSlash(rel)); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", rel, err))
				continue
			}
			carried = append(carried, rel)
		}
		if ctx.Err() != nil {
			break
		}
	}
	t.carried = append(t.carried, carried...)
	return carried, problems
}

// Recarried tells a reopened checkout what Carry gave it when it was made.
func (t *Tree) Recarried(patterns []string) {
	root, err := filepath.EvalSymlinks(t.Root)
	if err != nil {
		return
	}
	for _, p := range patterns {
		rels, _ := carryMatches(root, p)
		for _, rel := range rels {
			if _, err := os.Lstat(filepath.Join(t.WorkDir(), filepath.FromSlash(rel))); err == nil {
				t.carried = append(t.carried, rel)
			}
		}
	}
}

// Carried is what Carry copied, relative to the project.
func (t *Tree) Carried() []string { return t.carried }

// carryMatches is the paths pattern names under root. The pattern can come
// from a repository's config, so it may not reach outside the project.
func carryMatches(root, pattern string) ([]string, error) {
	p := path.Clean(filepath.ToSlash(strings.TrimSpace(pattern)))
	if strings.TrimSpace(pattern) == "" || p == "." || !fs.ValidPath(p) {
		return nil, errors.New("must name a folder inside the project")
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".git") {
			return nil, errors.New("git's own folder cannot be copied")
		}
	}
	rels, err := fs.Glob(os.DirFS(root), p)
	if err != nil {
		return nil, err
	}
	if len(rels) == 0 {
		return nil, errors.New("nothing there to copy")
	}
	out := rels[:0]
	for _, rel := range rels {
		if !strings.EqualFold(path.Base(rel), ".git") {
			out = append(out, rel)
		}
	}
	return out, nil
}

func (t *Tree) carryOne(ctx context.Context, root, rel string) error {
	src, dst := filepath.Join(root, rel), filepath.Join(t.WorkDir(), rel)
	// Through a link the folder may be anywhere, and a copied link would have
	// every child write into the one place it names.
	if real, err := filepath.EvalSymlinks(src); err != nil {
		return err
	} else if real != src {
		return errors.New("is, or is inside, a symbolic link; only real folders are copied")
	}
	_, err := os.Lstat(dst)
	fresh := errors.Is(err, fs.ErrNotExist)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := t.copyTree(ctx, src, dst, fresh); err != nil {
		if fresh {
			_ = os.RemoveAll(dst) // half a cache is worse than none
		}
		return err
	}
	return nil
}

// copyTree copies src to dst, leaving whatever dst already has.
func (t *Tree) copyTree(ctx context.Context, src, dst string, fresh bool) error {
	cloned := false
	if fresh {
		if cloned = cloneTree(src, dst) == nil; !cloned {
			_ = os.RemoveAll(dst)
		}
	}
	type dirTime struct {
		path string
		info fs.FileInfo
	}
	var dirs []dirTime
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return t.copyLink(p, to, cloned)
		}
		if cloned {
			return nil // all but the links is right already
		}
		if d.IsDir() {
			if _, err := os.Lstat(to); err == nil {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			// Writable until it is filled; then as the original.
			dirs = append(dirs, dirTime{to, info})
			return os.Mkdir(to, 0o700)
		}
		if !d.Type().IsRegular() {
			return nil // a socket or a pipe
		}
		if _, err := os.Lstat(to); err == nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := carryFile(p, to, info.Mode().Perm()); err != nil {
			return err
		}
		return os.Chtimes(to, info.ModTime(), info.ModTime())
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- { // innermost first: filling one changes its time
		if err := os.Chmod(dirs[i].path, dirs[i].info.Mode().Perm()); err != nil {
			return err
		}
		if err := os.Chtimes(dirs[i].path, dirs[i].info.ModTime(), dirs[i].info.ModTime()); err != nil {
			return err
		}
	}
	return nil
}

// copyLink recreates a link. An absolute one into the parent's checkout is
// pointed at the same place in this one, or the child would write through it.
func (t *Tree) copyLink(src, dst string, exists bool) error {
	target, err := os.Readlink(src)
	if err != nil {
		return err
	}
	mapped := target
	if filepath.IsAbs(target) {
		for _, top := range aliases(t.top) {
			if rel, err := filepath.Rel(top, target); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				mapped = filepath.Join(t.Dir, rel)
				break
			}
		}
	}
	if exists {
		if mapped == target {
			return nil
		}
		if err := os.Remove(dst); err != nil {
			return err
		}
	} else if _, err := os.Lstat(dst); err == nil {
		return nil
	}
	return os.Symlink(mapped, dst)
}

func carryFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if cloneFile(out, in) != nil {
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
	}
	if err := out.Chmod(mode); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
