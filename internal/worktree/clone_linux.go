package worktree

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneTree: Linux clones files, not folders.
func cloneTree(_, _ string) error { return errors.ErrUnsupported }

// cloneFile shares src's blocks with dst (Btrfs, XFS).
func cloneFile(dst, src *os.File) error {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
}
