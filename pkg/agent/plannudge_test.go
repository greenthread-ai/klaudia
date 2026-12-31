package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/plan"
)

// A live session went 172 tool calls without touching a list that had three
// finished steps on it. These pin when the model is told, and when it is not.
func TestStaleStepListReminder(t *testing.T) {
	const open = `{"todos":[{"content":"Rounds 1-5","status":"in_progress"}]}`
	const finished = `{"todos":[{"content":"Rounds 1-5","status":"completed"}]}`
	calls := func(n int, name, input string) []anthropic.BetaMessage {
		var out []anthropic.BetaMessage
		for i := 0; i < n; i++ {
			out = append(out, toolTurn(t, fmt.Sprintf("%s%d_%d", name, n, i), name, input))
		}
		return out
	}
	join := func(parts ...[]anthropic.BetaMessage) (out []anthropic.BetaMessage) {
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	flips := func(n int) []anthropic.BetaMessage { return calls(n, "Flip", `{}`) }

	tests := []struct {
		name    string
		replies []anthropic.BetaMessage
		want    int
	}{
		{name: "no list", replies: flips(3 * planNudgeAfter)},
		{name: "a finished list", replies: join(calls(1, "TodoWrite", finished), flips(3*planNudgeAfter))},
		{name: "one short of the limit", replies: join(calls(1, "TodoWrite", open), flips(planNudgeAfter-1))},
		{name: "at the limit", replies: join(calls(1, "TodoWrite", open), flips(planNudgeAfter)), want: 1},
		{name: "not again until as many more", replies: join(calls(1, "TodoWrite", open), flips(2*planNudgeAfter-1)), want: 1},
		{name: "then again", replies: join(calls(1, "TodoWrite", open), flips(2*planNudgeAfter)), want: 2},
		{
			name: "an update starts the count over",
			replies: join(calls(1, "TodoWrite", open), flips(planNudgeAfter-1),
				calls(1, "TodoWrite", open), flips(planNudgeAfter-1)),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := plan.New("")
			tw, err := tools.NewTodoWrite(store)
			if err != nil {
				t.Fatal(err)
			}
			l := New(&msgCapture{reply: tc.replies}, tools.NewRegistry(tw, flipTool{onRun: func() {}}))
			res, err := l.Run(context.Background(), Options{Prompt: "go", Model: "test", Plan: store, Permission: permission.Context{}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := 0
			for _, m := range res.Messages {
				for i, b := range m.Content {
					if b.OfText == nil || !strings.HasPrefix(b.OfText.Text, planNudgeHeader) {
						continue
					}
					got++
					if i == 0 || m.Content[0].OfToolResult == nil {
						t.Error("the reminder is not beside the tool results")
					}
					if !strings.Contains(b.OfText.Text, "- [ ] Rounds 1-5 _(in progress)_") {
						t.Errorf("the reminder does not show the list:\n%s", b.OfText.Text)
					}
					if !IsContextNote(b.OfText.Text) {
						t.Error("the reminder would read as something the user typed")
					}
				}
			}
			if got != tc.want {
				t.Errorf("reminders = %d, want %d", got, tc.want)
			}
		})
	}
}

// A TUI turn is a Run, and long work is often many of them. The count has to
// carry over, or a session of short turns would never be reminded.
func TestStaleStepCountCarriesAcrossRuns(t *testing.T) {
	store := plan.New("")
	_ = store.Replace([]plan.Item{{Content: "a", Status: plan.StatusPending}})
	var hist []anthropic.BetaMessageParam
	for run := 0; run < planNudgeAfter; run++ {
		l := New(&msgCapture{reply: []anthropic.BetaMessage{toolTurn(t, fmt.Sprintf("t%d", run), "Flip", `{}`)}},
			tools.NewRegistry(flipTool{onRun: func() {}}))
		res, err := l.Run(context.Background(), Options{Prompt: "go", Model: "test", Plan: store, InitialMessages: hist}, nil)
		if err != nil {
			t.Fatal(err)
		}
		hist = res.Messages
	}
	if n := repliesSincePlanTouched(hist); n != 0 {
		t.Errorf("replies since the last reminder = %d, want 0: none was given", n)
	}
}

// The model knows the list only from its own calls, which a compaction drops.
func TestSummaryCarriesTheOpenSteps(t *testing.T) {
	store := plan.New("")
	if got := SummaryWithSteps("sum", store); got != "sum" {
		t.Errorf("no list: %q", got)
	}
	if got := SummaryWithSteps("sum", nil); got != "sum" {
		t.Errorf("no store: %q", got)
	}
	_ = store.Replace([]plan.Item{{Content: "a", Status: plan.StatusCompleted}, {Content: "b", Status: plan.StatusInProgress}})
	got := SummaryWithSteps("sum", store)
	for _, want := range []string{"sum\n\n", "- [x] a", "- [ ] b _(in progress)_"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	_ = store.Replace([]plan.Item{{Content: "a", Status: plan.StatusCompleted}})
	if got := SummaryWithSteps("sum", store); got != "sum" {
		t.Errorf("finished list: %q", got)
	}
}

// End to end: what the loop carries forward and what it hands the transcript
// have to be the same text, or a resume rebuilds a different conversation.
func TestAutocompactKeepsTheStepList(t *testing.T) {
	store := plan.New("")
	_ = store.Replace([]plan.Item{{Content: "Round 2: hair", Status: plan.StatusInProgress}})
	history := []anthropic.BetaMessageParam{
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(strings.Repeat("u", 20000))),
	}
	var saved string
	res, err := New(&sizeLimitedProvider{limit: 15000}, tools.NewRegistry()).Run(context.Background(), Options{
		InitialMessages: history,
		Prompt:          "carry on",
		ContextWindow:   1_000_000,
		Plan:            store,
		OnSummary:       func(s string) { saved = s },
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(saved, "- [ ] Round 2: hair _(in progress)_") {
		t.Errorf("the saved summary has no step list:\n%s", saved)
	}
	if got := res.Messages[0].Content[0].OfText; got == nil || !strings.Contains(got.Text, saved) {
		t.Error("the conversation carries a different summary from the one saved")
	}
}

// The reminder is the loop's, so both backends get it. The one that could lose
// it is Chat Completions, which has no message holding both tool results and
// text: it has to arrive as a user message after the tool's, on the wire.
func TestStaleStepListReminderReachesAnOpenAIBackend(t *testing.T) {
	type wireMsg struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	var last []wireMsg
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []wireMsg `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		last = body.Messages
		w.Header().Set("Content-Type", "text/event-stream")
		n++
		if n <= planNudgeAfter {
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c%d","type":"function","function":{"name":"Flip","arguments":"{}"}}]}}]}`+"\n\n", n)
			fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	store := plan.New("")
	_ = store.Replace([]plan.Item{{Content: "Round 2: hair", Status: plan.StatusInProgress}})
	l := New(api.NewOpenAIProvider(srv.URL+"/v1", "k", nil, api.Tuning{}), tools.NewRegistry(flipTool{onRun: func() {}}))
	if _, err := l.Run(context.Background(), Options{Prompt: "go", Model: "m", Plan: store}, nil); err != nil {
		t.Fatal(err)
	}
	if n != planNudgeAfter+1 || len(last) < 2 {
		t.Fatalf("%d requests, last with %d messages", n, len(last))
	}
	tool, note := last[len(last)-2], last[len(last)-1]
	if tool.Role != "tool" || note.Role != "user" {
		t.Errorf("the request ends %s, %s; want tool, user", tool.Role, note.Role)
	}
	if !strings.Contains(string(note.Content), planNudgeHeader) || !strings.Contains(string(note.Content), "Round 2: hair") {
		t.Errorf("the reminder did not reach the wire: %s", note.Content)
	}
}
