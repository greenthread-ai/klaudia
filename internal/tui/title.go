package tui

import (
	"os"
	"path/filepath"
	"sync"
)

// The terminal's tab and window title. Left to itself the terminal names the
// foreground process, so a tab running Klaudia read "memorydb — Python ‹
// klaudia" while a tool ran and said nothing about whether the session was
// working or waiting on the user. With ten tabs open, the one that needs an
// answer is the one worth finding: that state leads the title, since tabs cut
// long titles short.

var titleProject = sync.OnceValue(func() string {
	if wd, err := os.Getwd(); err == nil {
		return filepath.Base(wd)
	}
	return ""
})

// windowTitle is the title for the current state, or "" while quitting, which
// hands the title back to the terminal.
func (m *Model) windowTitle() string {
	if m.quitting {
		return ""
	}
	return titleFor(m.state, titleProject())
}

func titleFor(st uiState, project string) string {
	if project == "" {
		project = "klaudia"
	}
	switch st {
	case stateIdle:
		return project + " · ready"
	case stateRunning:
		return project + " · working"
	default:
		// Every other state is a question put to the user: a permission, an
		// answer, a plan, a confirmation or a choice.
		return "● " + project + " · needs you"
	}
}
