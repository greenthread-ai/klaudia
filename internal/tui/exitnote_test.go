package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The exit note names the transcript file and says continuing is the default,
// how to start fresh, and what -r adds.
func TestExitNote(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == "/" {
		t.Skip("no usable home directory")
	}
	id := "2f8248d5-946f-4abf-bd6a-f2927ea9fe6b"
	path := filepath.Join(home, ".klaudia", "sessions", "-proj", id+".jsonl")
	got := exitNote(id, path)
	for _, want := range []string{
		"Session saved to ~/.klaudia/sessions/-proj/" + id + ".jsonl",
		"klaudia here continues it",
		"--new-session",
		"klaudia -r " + id,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("exit note missing %q:\n%s", want, got)
		}
	}
}

// With no transcript nothing was saved, so the note says nothing rather than
// claiming a save that did not happen.
func TestExitNoteNotRecorded(t *testing.T) {
	if got := exitNote("2f8248d5", ""); got != "" {
		t.Errorf("no transcript: got %q, want no note", got)
	}
	if got := exitNote("", "/tmp/x.jsonl"); got != "" {
		t.Errorf("no session id: got %q, want no note", got)
	}
}
