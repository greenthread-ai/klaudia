//go:build unix

package tui

import "golang.org/x/sys/unix"

// hungUp reports whether the other end of a terminal has closed. poll is the
// call that says so: measured on macOS, the window size and terminal modes
// still read normally after the terminal has gone. It asks for POLLIN because
// macOS reports no hang-up to a poll for nothing.
func hungUp(fd uintptr) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0 && fds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0
}
