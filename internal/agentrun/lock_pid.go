//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package agentrun

import "time"

// lock is a session's ownership where there is no flock: a pid file
// (pidfile.go).
type lock struct{ path string }

func acquire(path string) (*lock, error) {
	if err := pidAcquire(path); err != nil {
		return nil, err
	}
	return &lock{path: path}, nil
}

func (l *lock) release() { pidRelease(l.path) }

func heldElsewhere(path string) bool { return pidHeld(path) }

func exclusive(path string) (func(), error) { return pidExclusive(path, 30*time.Second) }
