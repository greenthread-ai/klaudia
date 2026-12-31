package cli

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/session"
)

// A session rewound and never compacted resumes without the rewound turns, and
// a fork of it resumes with the history it was forked from.
func TestFullReplayHonoursARewindAndAForkKeepsItsHistory(t *testing.T) {
	t.Setenv("KLAUDIA_CONFIG_DIR", t.TempDir())
	cwd := t.TempDir()
	const id, forkID = "11111111-2222-3333-4444-aaaaaaaaaaaa", "11111111-2222-3333-4444-bbbbbbbbbbbb"
	open := func(id string) *session.Transcript {
		tr, err := session.NewTranscript(session.Meta{SessionID: id, CWD: cwd})
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	say := func(tr *session.Transcript, role, text string) {
		raw, _ := json.Marshal(map[string]any{"role": role, "content": []map[string]string{{"type": "text", "text": text}}})
		if err := tr.Record(role, raw); err != nil {
			t.Fatal(err)
		}
	}
	tr := open(id)
	say(tr, "user", "a")
	say(tr, "assistant", "b")
	say(tr, "user", "undone")
	say(tr, "assistant", "undone too")
	_ = tr.RecordRewind(2)
	say(tr, "user", "c")
	_ = tr.Close()

	history, err := acpLoadHistory(cwd)(id)
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(history); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("replayed %q, want a, b, c", got)
	}

	fork := open(forkID)
	if err := recordFork(fork, history); err != nil {
		t.Fatal(err)
	}
	say(fork, "assistant", "d")
	_ = fork.Close()
	resumed, err := acpLoadHistory(cwd)(forkID)
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(resumed); !reflect.DeepEqual(got, []string{"a", "b", "c", "d"}) {
		t.Errorf("the fork resumed as %q, want a, b, c, d", got)
	}
}
