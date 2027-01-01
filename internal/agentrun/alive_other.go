//go:build !windows

package agentrun

import (
	"errors"
	"os"
	"syscall"
)

// pidAlive reports whether pid is running; a process that is not ours
// (EPERM) is. Used only where there is no flock.
var pidAlive = func(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
