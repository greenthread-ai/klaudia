package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// A gateway that answers 200 and then fails says so in the stream.
func TestStreamErrorEventIsAnError(t *testing.T) {
	for _, tc := range []struct {
		name, events, text string
		status             int
		overflow           bool
	}{
		{name: "overflow", status: 400, overflow: true,
			events: `data: {"error":{"message":"maximum context length is 8192 tokens","code":400}}`},
		{name: "a named code, after some text", status: 500, text: "Hel",
			events: "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\ndata: {\"error\":{\"message\":\"upstream died\",\"code\":\"server_error\"}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &OpenAIProvider{}
			msg, _, err := p.consumeStream(strings.NewReader(tc.events+"\n\ndata: [DONE]\n\n"), "m", StreamSink{}, nil)
			var oe *OpenAIError
			if !errors.As(err, &oe) || oe.StatusCode != tc.status {
				t.Fatalf("err = %v, want an OpenAIError with status %d", err, tc.status)
			}
			if IsContextOverflow(err) != tc.overflow {
				t.Errorf("context overflow = %v, want %v", !tc.overflow, tc.overflow)
			}
			if tc.text != "" && (len(msg.Content) == 0 || msg.Content[0].Text != tc.text) {
				t.Errorf("the text already shown was lost: %+v", msg.Content)
			}
		})
	}
}

func TestFailedToolResultSaysSo(t *testing.T) {
	for failed, want := range map[bool]string{true: "[tool error] denied", false: "denied"} {
		raw, _ := json.Marshal(markToolError(toolResultContent(json.RawMessage(`"denied"`)), failed))
		if string(raw) != `"`+want+`"` {
			t.Errorf("failed=%v: %s, want %q", failed, raw, want)
		}
	}
}
