package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
)

func TestSwarmModeIsToldWhenItChanges(t *testing.T) {
	var history []anthropic.BetaMessageParam
	send := func(on func() bool) (notes int) {
		msg := anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("do it"))
		tellSwarm(history, &msg, on)
		history = append(history, msg)
		for _, b := range msg.Content[1:] {
			if !IsContextNote(b.OfText.Text) {
				t.Errorf("not recognised as a note: %q", b.OfText.Text)
			}
		}
		return len(msg.Content) - 1
	}
	on, off := func() bool { return true }, func() bool { return false }
	for i, step := range []struct {
		mode  func() bool
		notes int
		after bool
	}{
		{off, 0, false}, // the default needs no saying
		{on, 1, true},
		{on, 0, true},
		{nil, 0, true}, // a frontend without the setting leaves it be
		{off, 1, false},
		{off, 0, false},
		{on, 1, true},
	} {
		if n := send(step.mode); n != step.notes {
			t.Errorf("step %d: %d notes, want %d", i, n, step.notes)
		}
		if SwarmMode(history) != step.after {
			t.Errorf("step %d: conversation says %v", i, !step.after)
		}
	}
	history = nil // compacted or cleared: told again
	if send(on) != 1 {
		t.Error("not told again in a new conversation")
	}
	quoted := []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("it printed # Swarm mode: on\n"))}
	if SwarmMode(quoted) {
		t.Error("the user's own text turned it on")
	}
}

// One implementation, two formats: the same conversation through the Anthropic
// client and the OpenAI shim carries the same notes at the same points — on
// with the prompt, off with the tool result during which it was switched off.
func TestSwarmModeReachesBothFormats(t *testing.T) {
	anthropicReply := func(w http.ResponseWriter, first bool) {
		block, delta, stop := `{"type":"text","text":""}`, `{"type":"text_delta","text":"done"}`, "end_turn"
		if first {
			block, delta, stop = `{"type":"tool_use","id":"c1","name":"Flip","input":{}}`, `{"type":"input_json_delta","partial_json":"{}"}`, "tool_use"
		}
		for _, ev := range []string{
			`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":` + block + `}`,
			`{"type":"content_block_delta","index":0,"delta":` + delta + `}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"` + stop + `"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			var e struct{ Type string }
			_ = json.Unmarshal([]byte(ev), &e)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, ev)
		}
	}
	openAIReply := func(w http.ResponseWriter, first bool) {
		delta, stop := `{"content":"done"}`, "stop"
		if first {
			delta, stop = `{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"Flip","arguments":"{}"}}]}`, "tool_calls"
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":%s}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":%q}]}\n\ndata: [DONE]\n\n", delta, stop)
	}
	for _, tc := range []struct {
		name     string
		reply    func(http.ResponseWriter, bool)
		provider func(url string) api.Provider
	}{
		{"anthropic", anthropicReply, func(url string) api.Provider {
			return api.New(api.Credential{APIKey: "k"}, url, api.Tuning{})
		}},
		{"openai", openAIReply, func(url string) api.Provider {
			return api.NewOpenAIProvider(url+"/v1", "k", nil, api.Tuning{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(b))
				w.Header().Set("Content-Type", "text/event-stream")
				tc.reply(w, len(bodies) == 1)
			}))
			defer srv.Close()
			on := true
			l := New(tc.provider(srv.URL), tools.NewRegistry(flipTool{onRun: func() { on = false }}))
			if _, err := l.Run(context.Background(), Options{Prompt: "go", Model: "m", Swarm: func() bool { return on }}, nil); err != nil {
				t.Fatal(err)
			}
			if len(bodies) != 2 {
				t.Fatalf("%d requests, want 2", len(bodies))
			}
			for i, want := range [][2]int{{1, 0}, {1, 1}} {
				if got := [2]int{strings.Count(bodies[i], swarmHeader+"on"), strings.Count(bodies[i], swarmHeader+"off")}; got != want {
					t.Errorf("request %d has %v on and off notes, want %v:\n%s", i+1, got, want, bodies[i])
				}
			}
			if on, off := strings.Index(bodies[1], swarmHeader+"on"), strings.Index(bodies[1], swarmHeader+"off"); on > off {
				t.Error("off was sent before on")
			}
		})
	}
}
