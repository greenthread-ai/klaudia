package worktree

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneTree clones a whole folder in one call (APFS).
func cloneTree(src, dst string) error { return unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW) }

// cloneFile is unused where cloneTree works, and where it does not (another
// volume, another file system) a single file would not clone either.
func cloneFile(_, _ *os.File) error { return errors.ErrUnsupported }
