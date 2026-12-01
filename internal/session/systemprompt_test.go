package session

import (
	"encoding/json"
	"testing"
)

func TestSystemPromptRoundTripLastWins(t *testing.T) {
	tr := newTestTranscript(t)
	if err := tr.RecordSystemPrompt("first"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Record("user", json.RawMessage(`{"role":"user","content":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if err := tr.RecordSystemPrompt("second"); err != nil {
		t.Fatal(err)
	}
	got, ok, err := SystemPrompt(tr.w.Path())
	if err != nil || !ok || got != "second" {
		t.Fatalf("SystemPrompt = %q, %v, %v; want \"second\", true, nil", got, ok, err)
	}
}

func TestSystemPromptAbsent(t *testing.T) {
	tr := newTestTranscript(t)
	if err := tr.Record("user", json.RawMessage(`{"role":"user","content":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := SystemPrompt(tr.w.Path()); err != nil || ok {
		t.Fatalf("SystemPrompt on a transcript without one: ok=%v err=%v", ok, err)
	}
}

// The entry must be invisible to every reader that rebuilds a conversation.
func TestSystemPromptSkippedByReaders(t *testing.T) {
	tr := newTestTranscript(t)
	if err := tr.RecordSystemPrompt("You are Klaudia."); err != nil {
		t.Fatal(err)
	}
	if err := tr.Record("user", json.RawMessage(`{"role":"user","content":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	entries, err := Read(tr.w.Path())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Type != "user" {
		t.Fatalf("Read = %+v, want the one user entry", entries)
	}
	rp, err := ReadForResume(tr.w.Path())
	if err != nil {
		t.Fatal(err)
	}
	if len(rp.After) != 1 || rp.Summary != "" {
		t.Fatalf("ReadForResume = %+v, want one entry and no summary", rp)
	}
	if title, _, ok := firstPrompt(tr.w.Path()); !ok || title != "hi" {
		t.Fatalf("firstPrompt = %q, %v; want the user's prompt", title, ok)
	}
}
