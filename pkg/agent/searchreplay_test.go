package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/internal/tools"
	"github.com/greenthread-ai/klaudia/pkg/api"
)

const unreadableSearch400 = "messages.269.content.0: Invalid `encrypted_content` in `search_result` block"

// searchRejectProvider refuses any request that carries encrypted search data,
// as the API does after the login moved to another organisation.
type searchRejectProvider struct{ sent []string }

func (p *searchRejectProvider) StreamTurn(_ context.Context, params anthropic.BetaMessageNewParams, _ api.StreamSink) (anthropic.BetaMessage, error) {
	raw, _ := json.Marshal(params.Messages)
	p.sent = append(p.sent, string(raw))
	if strings.Contains(string(raw), `"encrypted_`) {
		return anthropic.BetaMessage{}, errors.New(unreadableSearch400)
	}
	return anthropic.BetaMessage{
		StopReason: "end_turn",
		Content:    []anthropic.BetaContentBlockUnion{{Type: "text", Text: "carried on"}},
	}, nil
}

type searchDropRecorder struct{ refs []string }

func (r *searchDropRecorder) Record(string, json.RawMessage) error { return nil }
func (r *searchDropRecorder) RecordSearchDropped(_ string, refs []string) error {
	r.refs = append(r.refs, refs...)
	return nil
}

func citedText(text, index string) anthropic.BetaContentBlockParamUnion {
	b := anthropic.NewBetaTextBlock(text)
	b.OfText.Citations = []anthropic.BetaTextCitationParamUnion{{
		OfWebSearchResultLocation: &anthropic.BetaCitationWebSearchResultLocationParam{
			URL: "https://example.com", EncryptedIndex: index, CitedText: "x",
		},
	}}
	return b
}

func searchedHistory() []anthropic.BetaMessageParam {
	return []anthropic.BetaMessageParam{
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("look it up")),
		{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{
			anthropic.NewBetaThinkingBlock("sig", "thinking"),
			webSearchUse("s1"), webSearchResult("s1"),
			citedText("the answer", "idx1"),
		}},
	}
}

// Reported from a live session: after an account change every send was this
// 400, so the conversation could not be continued at all.
func TestUnreadableSearchResultsAreReplaced(t *testing.T) {
	history := searchedHistory()
	before, _ := json.Marshal(history)
	p, rec := &searchRejectProvider{}, &searchDropRecorder{}
	notices := 0
	_, err := New(p, tools.NewRegistry()).Run(context.Background(), Options{
		Prompt: "continue", InitialMessages: history, Recorder: rec,
	}, func(e Event) {
		if e.Type == EventNotice {
			notices++
		}
	})
	if err != nil {
		t.Fatalf("the session must continue, got %v", err)
	}
	if len(p.sent) != 2 || notices != 1 {
		t.Fatalf("%d requests and %d notices, want 2 and 1", len(p.sent), notices)
	}
	for _, want := range []string{"https://example.com", "Query: anything", "the answer"} {
		if !strings.Contains(p.sent[1], want) {
			t.Errorf("retry lost %q", want)
		}
	}
	for _, gone := range []string{"server_tool_use", `"signature"`} {
		if strings.Contains(p.sent[1], gone) {
			t.Errorf("retry still carries %s", gone)
		}
	}
	if got := strings.Join(rec.refs, ","); got != "s1,idx1" {
		t.Errorf("recorded %q, want the result and its citation", got)
	}
	if after, _ := json.Marshal(history); string(after) != string(before) {
		t.Error("the caller's history was mutated")
	}
}

// A resume replaces only what was recorded: a search run since, by the new
// account, is readable and stays.
func TestOnlyRecordedSearchResultsAreReplaced(t *testing.T) {
	history := append(searchedHistory(),
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("again")),
		anthropic.BetaMessageParam{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{
			webSearchUse("s2"), webSearchResult("s2"), citedText("newer", "idx2"),
		}})
	out := WithoutSearchResultsWhere(history, func(ref string) bool { return ref == "s1" || ref == "idx1" })
	if got := strings.Join(searchResultRefs(out), ","); got != "s2,idx2" {
		t.Errorf("left %q, want s2,idx2", got)
	}
}

// A call whose result is in a later message leaves neither half behind, and no
// empty message.
func TestSplitSearchPairIsReplaced(t *testing.T) {
	out := WithoutSearchResultsWhere([]anthropic.BetaMessageParam{
		{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{webSearchUse("s1")}},
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("answer")),
		{Role: anthropic.BetaMessageParamRoleAssistant, Content: []anthropic.BetaContentBlockParamUnion{webSearchResult("s1")}},
	}, func(string) bool { return true })
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "server_tool_use") || !strings.Contains(string(raw), "Query: anything") {
		t.Errorf("split pair not replaced: %s", raw)
	}
	for i, m := range out {
		if len(m.Content) == 0 {
			t.Errorf("message %d is empty", i)
		}
	}
}

func TestUnreadableSearchResultClassifier(t *testing.T) {
	if !api.IsUnreadableSearchResult(errors.New(unreadableSearch400)) {
		t.Error("should match the reported wording")
	}
	for _, err := range []error{nil, errors.New("messages.0.content: Field required"),
		errors.New("Invalid `signature` in `thinking` block")} {
		if api.IsUnreadableSearchResult(err) {
			t.Errorf("should not match %v", err)
		}
	}
}
