package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/agent"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
)

// stalePrefixProvider plays the API after a resume whose earlier thinking no
// longer matches: the first request reports a block dropped.
type stalePrefixProvider struct{ n int }

func (p *stalePrefixProvider) StreamTurn(_ context.Context, _ anthropic.BetaMessageNewParams, sink api.StreamSink) (anthropic.BetaMessage, error) {
	if p.n == 0 && sink.OnTransformations != nil {
		sink.OnTransformations([]api.InputTransformation{{
			Type: "thinking_dropped", Reason: "prefix_binding_mismatch", Path: "messages.1.content.0", Signature: "stale",
		}})
	}
	p.n++
	var end anthropic.BetaMessage
	err := json.Unmarshal([]byte(`{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`), &end)
	return end, err
}

// droppedNoticeAfterResume is the dropped-thinking notice a resume of the
// transcript lines would show, or "" for none.
func droppedNoticeAfterResume(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	history := []anthropic.BetaMessageParam{
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("start")),
		{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{
			anthropic.NewBetaThinkingBlock("stale", "reasoning"), anthropic.NewBetaTextBlock("earlier answer"),
		}},
	}
	var notices []string
	_, err := agent.New(&stalePrefixProvider{}, tools.NewRegistry()).Run(context.Background(), agent.Options{
		Prompt:          "continue",
		System:          "prompt",
		InitialMessages: history,
		Prefix:          recordedPrefix(path, "claude-opus-5-5"),
		Permission:      permission.Context{Mode: permission.StaticMode(permission.ModeAutonomous)},
	}, func(e agent.Event) {
		if e.Type == agent.EventNotice && strings.Contains(e.Content, "thinking") {
			notices = append(notices, e.Content)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 {
		t.Fatalf("notices = %q, want one", notices)
	}
	return notices[0]
}

// After resuming a session last run before v0.11.1, which recorded no
// request_prefix, the API's one drop of the earlier thinking is expected, and
// the notice says so; otherwise it reads as it always has.
func TestRecordedPrefixWordsTheNoticeForAnUnrecordedSession(t *testing.T) {
	const (
		user     = `{"type":"user","message":{"role":"user","content":"start"}}`
		asst     = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"earlier answer"}]}}`
		sysOnly  = `{"type":"system","subtype":"system_prompt","content":"prompt"}`
		prefixed = `{"type":"system","subtype":"request_prefix","content":"{}"}`
		generic  = "this history is not exactly what an earlier Klaudia process sent"
	)
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"request_prefix", []string{prefixed, user, asst}, generic},
		{"system_prompt only (v0.11.0)", []string{sysOnly, user, asst}, unrecordedPrefixWhy},
		{"neither (before v0.11.0)", []string{user, asst}, unrecordedPrefixWhy},
		{"no conversation", []string{sysOnly}, generic},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := droppedNoticeAfterResume(t, c.lines...)
			want := "1 earlier thinking block(s) dropped: " + c.want +
				" (first at messages.1.content.0). The messages and results are all still there; only the reasoning behind them is lost"
			if got != want {
				t.Errorf("notice:\n got %q\nwant %q", got, want)
			}
		})
	}
}
