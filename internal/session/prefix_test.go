package session

import (
	"encoding/json"
	"testing"
)

func TestRequestPrefixRoundTrip(t *testing.T) {
	tr := newTestTranscript(t)
	if err := tr.Record("user", json.RawMessage(`{"role":"user","content":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	want := []string{`{"key":"a","system":"one <b> \"two\""}`, `{"key":"a","told":"x"}`}
	for _, u := range want {
		if err := tr.RecordPrefix(json.RawMessage(u)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := RequestPrefix(tr.w.Path())
	if err != nil || len(got) != 2 || string(got[0]) != want[0] || string(got[1]) != want[1] {
		t.Fatalf("RequestPrefix = %q, %v; want %q", got, err, want)
	}
	// Invisible to the readers that rebuild a conversation.
	if entries, err := Read(tr.w.Path()); err != nil || len(entries) != 1 {
		t.Fatalf("Read = %+v, %v; want the one user entry", entries, err)
	}
	if rp, err := ReadForResume(tr.w.Path()); err != nil || len(rp.After) != 1 || rp.Summary != "" {
		t.Fatalf("ReadForResume = %+v, %v", rp, err)
	}
}
