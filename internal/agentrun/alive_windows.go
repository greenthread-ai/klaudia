package agentrun

import "os"

// pidAlive: on Windows, FindProcess opens a handle to the process, and fails
// when there is none.
var pidAlive = func(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}
