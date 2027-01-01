package acp

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// fakeRecovery records what ACP asked of the run record.
type fakeRecovery struct {
	mu       sync.Mutex
	claimed  []string
	asked    []string
	released []string
}

func (f *fakeRecovery) Claim(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimed = append(f.claimed, s)
	return nil
}

func (f *fakeRecovery) Unfinished(s string) (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, s)
	return "NOTE for " + s, "NOTICE for " + s
}

func (f *fakeRecovery) Release(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, s)
}

func TestLoadSessionReportsUnfinishedRunsOnce(t *testing.T) {
	rec := &fakeRecovery{}
	var mu sync.Mutex
	var notes, sessions []string
	cwd := t.TempDir()
	p := serveAgent(t, Options{
		CWD:      cwd,
		Recovery: rec,
		LoadHistory: func(string) ([]anthropic.BetaMessageParam, error) {
			return []anthropic.BetaMessageParam{userText("hello"), assistantText("hi")}, nil
		},
		Run: func(_ context.Context, turn agentTurn) (agentResult, error) {
			mu.Lock()
			defer mu.Unlock()
			n := ""
			if turn.Notice != nil {
				n = turn.Notice()
			}
			notes = append(notes, n)
			sessions = append(sessions, turn.Session)
			return agentResult{Text: "ok", StopReason: "end_turn"}, nil
		},
	})
	p.call("initialize", initializeParams{ProtocolVersion: protocolVersion})

	id := p.send("session/load", loadSessionParams{SessionID: "sess_old", CWD: cwd})
	res, updates, _ := p.await(id)
	if res.Error != nil {
		t.Fatalf("session/load: %+v", res.Error)
	}
	noticed := 0
	for _, u := range updates {
		m, _ := u.Update.(map[string]any)
		if m["sessionUpdate"] == "agent_thought_chunk" && strings.Contains(mustString(m), "NOTICE for sess_old") {
			noticed++
		}
	}
	if noticed != 1 {
		t.Errorf("client got %d recovery notices, want 1: %+v", noticed, updates)
	}
	for i := 0; i < 2; i++ {
		if res := p.call("session/prompt", promptParams{
			SessionID: "sess_old", Prompt: []contentBlock{textBlock("go")},
		}); res.Error != nil {
			t.Fatalf("session/prompt: %+v", res.Error)
		}
	}
	mu.Lock()
	if len(notes) != 2 || notes[0] != "NOTE for sess_old" || notes[1] != "" {
		t.Errorf("notes per turn = %q, want the note on the first only", notes)
	}
	for _, s := range sessions {
		if s != "sess_old" {
			t.Errorf("turn filed its runs under %q, want the thread's id", s)
		}
	}
	mu.Unlock()
	if res := p.call("session/close", closeSessionParams{SessionID: "sess_old"}); res.Error != nil {
		t.Fatalf("session/close: %+v", res.Error)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.asked) != 1 || rec.asked[0] != "sess_old" {
		t.Errorf("Unfinished asked for %q", rec.asked)
	}
	if len(rec.released) != 1 || rec.released[0] != "sess_old" {
		t.Errorf("released %q, want the closed thread", rec.released)
	}
}

func TestNewSessionClaimsWithoutReporting(t *testing.T) {
	rec := &fakeRecovery{}
	cwd := t.TempDir()
	p := serveAgent(t, Options{
		CWD: cwd, Recovery: rec, SessionID: "sess_a",
		Run: func(context.Context, agentTurn) (agentResult, error) {
			return agentResult{Text: "ok", StopReason: "end_turn"}, nil
		},
	})
	p.call("initialize", initializeParams{ProtocolVersion: protocolVersion})
	if res := p.call("session/new", newSessionParams{CWD: cwd}); res.Error != nil {
		t.Fatalf("session/new: %+v", res.Error)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.claimed) != 1 || rec.claimed[0] != "sess_a" || len(rec.asked) != 0 {
		t.Errorf("claimed %q asked %q, want sess_a claimed and nothing reported", rec.claimed, rec.asked)
	}
}

type (
	agentTurn   = agent.Turn
	agentResult = agent.Result
)

func mustString(m map[string]any) string {
	var b strings.Builder
	for _, v := range m {
		if s, ok := v.(string); ok {
			b.WriteString(s)
		} else if mm, ok := v.(map[string]any); ok {
			b.WriteString(mustString(mm))
		}
	}
	return b.String()
}
