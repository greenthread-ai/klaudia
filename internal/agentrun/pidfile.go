package agentrun

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// The pid-file form of a session lock, for where there is no flock
// (lock_pid.go; Windows among others): the file holds the owner's pid, and an
// owner whose process is gone owns nothing. A reused pid reads as a live
// owner, which hides a run for a while; never the other way round. Kept
// untagged so it is tested on every platform.

func pidAcquire(path string) error {
	if pidHeld(path) {
		return errOwned
	}
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
}

func pidRelease(path string) {
	if pid, ok := readPID(path); ok && pid == os.Getpid() {
		_ = os.Remove(path)
	}
}

// pidHeld reports whether path names another process that is still running.
func pidHeld(path string) bool {
	pid, ok := readPID(path)
	return ok && pid != os.Getpid() && pidAlive(pid)
}

func readPID(path string) (int, bool) {
	body, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	return pid, err == nil && pid > 0
}

// pidExclusive takes path by creating it, waiting up to wait while a live
// process holds it. A holder that has gone is cleared, and so is a file that
// never got its pid written and is more than a few seconds old. Goroutines
// of one process are kept apart by the caller (actMu): a pid cannot tell
// them apart.
func pidExclusive(path string, wait time.Duration) (func(), error) {
	deadline := time.Now().Add(wait)
	for {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, werr := fmt.Fprintf(f, "%d\n", os.Getpid())
			f.Close()
			if werr != nil {
				_ = os.Remove(path)
				return nil, werr
			}
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if pid, ok := readPID(path); ok && !pidAlive(pid) {
			_ = os.Remove(path)
			continue
		} else if !ok {
			if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > 5*time.Second {
				_ = os.Remove(path)
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, errors.New("another Klaudia has been acting on the sub-agent record for too long")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
