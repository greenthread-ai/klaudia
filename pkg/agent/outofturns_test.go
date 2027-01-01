package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// A sub-agent out of turns gets one request to report, and no more tools.
func TestSubAgentOutOfTurnsReports(t *testing.T) {
	var report anthropic.BetaMessage
	if err := json.Unmarshal([]byte(`{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"found two bugs"}]}`), &report); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		sub      bool
		last     anthropic.BetaMessage
		requests int
		text     string
	}{
		{name: "reports", sub: true, last: report, requests: 3, text: "found two bugs"},
		{name: "asks for more tools anyway", sub: true, last: agentBatch(t, "Explore:c"), requests: 3},
		{name: "the main loop stops at the limit", last: report, requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp := &overlapSpawner{}
			tool, err := tools.NewAgent(sp, []tools.AgentTypeInfo{{Name: "Explore", ReadOnly: true}})
			if err != nil {
				t.Fatal(err)
			}
			p := &msgCapture{reply: []anthropic.BetaMessage{agentBatch(t, "Explore:a"), agentBatch(t, "Explore:b"), tc.last}}
			ran := 0
			res, err := New(p, tools.NewRegistry(tool)).Run(context.Background(),
				Options{Prompt: "go", Model: "test", MaxTurns: 2, SubAgent: tc.sub, Permission: permission.Context{}},
				func(ev Event) {
					if ev.Type == "tool_result" {
						ran++
					}
				})
			if err != nil {
				t.Fatal(err)
			}
			if p.n != tc.requests || ran != 2 {
				t.Errorf("%d requests and %d tool runs, want %d and 2", p.n, ran, tc.requests)
			}
			if res.StopReason != "max_turns" || res.Text != tc.text {
				t.Errorf("stop %q text %q, want max_turns and %q", res.StopReason, res.Text, tc.text)
			}
			sent := p.msgs[len(p.msgs)-1]
			told := false
			for _, b := range sent[len(sent)-1].Content {
				told = told || b.OfText != nil && strings.HasPrefix(b.OfText.Text, outOfTurnsHeader) && IsContextNote(b.OfText.Text)
			}
			if told != tc.sub {
				t.Errorf("told it was out of turns = %v, want %v", told, tc.sub)
			}
		})
	}
}
