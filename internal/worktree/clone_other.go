//go:build !darwin && !linux

package worktree

import (
	"errors"
	"os"
)

func cloneTree(_, _ string) error   { return errors.ErrUnsupported }
func cloneFile(_, _ *os.File) error { return errors.ErrUnsupported }
