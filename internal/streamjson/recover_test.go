package streamjson

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// A resumed session's unfinished sub-agents: the peer gets one notice event
// straight after init, and the model gets the note with the first turn only.
func TestRecoverNoteOnceAndNotice(t *testing.T) {
	var out bytes.Buffer
	d := NewDriver(&out)
	asked := 0
	d.Recover = func() (string, string) {
		asked++
		return "<system-reminder>run_a</system-reminder>", "A sub-agent of this session did not finish"
	}
	var notes []string
	run := func(ctx context.Context, turn agent.Turn) (agent.Result, error) {
		n := ""
		if turn.Notice != nil {
			n = turn.Notice()
		}
		notes = append(notes, n)
		return agent.Result{Text: "ok"}, nil
	}
	in := strings.NewReader(`{"type":"user","message":{"role":"user","content":"go on"}}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"and again"}}` + "\n")
	if err := d.Run(context.Background(), in, nil, run); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || len(notes) != 2 || notes[0] != "<system-reminder>run_a</system-reminder>" || notes[1] != "" {
		t.Fatalf("asked %d, notes %q", asked, notes)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if second["type"] != "notice" || second["content"] != "A sub-agent of this session did not finish" {
		t.Fatalf("line after init = %s", lines[1])
	}
	if c := strings.Count(out.String(), `"type":"notice"`); c != 1 {
		t.Fatalf("%d notice events, want 1:\n%s", c, out.String())
	}
}
