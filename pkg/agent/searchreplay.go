package agent

import (
	"encoding/json"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
)

// Web-search results only replay to the organisation that ran the search.
//
// A web_search result's text comes back as encrypted_content, and a citation of
// one as encrypted_index; both have to be sent back on every later request, and
// only the API can read them. Log in under another organisation and it cannot
// read them either:
//
//	messages.269.content.0: Invalid `encrypted_content` in `search_result` block
//
// Every resend is the same 400, so a session holding one old search could not
// be continued after an account change. Observed on a session whose results
// name one organisation while the login belongs to another. The API names only
// the first block it refuses, so the recovery replaces every search result the
// history holds at that point; searches run afterwards replay normally.

// replacedSearchNote opens the text that stands in for a search's results. The
// titles and links were never encrypted, so the model keeps those.
const replacedSearchNote = "[Results of an earlier web search. Their text can no longer be read back " +
	"(it is tied to the account that ran the search); the titles and links are below. " +
	"Fetch a link or re-run the search if you need the contents.]"

// searchResultRefs lists what identifies the encrypted search data in history:
// the tool_use_id of each web_search result, and the encrypted_index of each
// citation of one. A result that is an error has nothing encrypted in it.
func searchResultRefs(messages []anthropic.BetaMessageParam) []string {
	var refs []string
	for _, m := range messages {
		for _, b := range m.Content {
			if r := b.OfWebSearchToolResult; r != nil && len(r.Content.OfResultBlock) > 0 {
				refs = append(refs, r.ToolUseID)
			}
			if tb := b.OfText; tb != nil {
				for _, c := range tb.Citations {
					if w := c.OfWebSearchResultLocation; w != nil {
						refs = append(refs, w.EncryptedIndex)
					}
				}
			}
		}
	}
	return refs
}

// WithoutSearchResultsWhere replaces each web_search exchange whose
// tool_use_id is dropped with a text list of its titles and links, and removes
// each citation whose encrypted_index is. The test is a function because a
// transcript keeps a hash of each. Exported for resume, which has to make the
// same edit the live loop made, or it earns the 400 again and the thinking
// written since is bound to a history that no longer matches.
//
// A message that is edited loses its thinking too: the API refuses a latest
// assistant message whose thinking was kept while its other blocks changed.
// Thinking in later messages is left to drop_block, which removes exactly what
// no longer verifies. The input is never mutated.
func WithoutSearchResultsWhere(messages []anthropic.BetaMessageParam, dropped func(ref string) bool) []anthropic.BetaMessageParam {
	doomed := map[string]bool{}
	for _, ref := range searchResultRefs(messages) {
		if dropped(ref) {
			doomed[ref] = true
		}
	}
	if len(doomed) == 0 {
		return messages
	}
	// The live history was merged by sanitizeMessages; a transcript's was not.
	// Merging here makes "the edited message" the same message in both.
	out := mergeSameRole(messages)
	queries := map[string]string{} // a call can be in an earlier message than its result
	for i, m := range out {
		var kept []anthropic.BetaContentBlockParamUnion
		changed := false
		for _, b := range m.Content {
			if su := b.OfServerToolUse; su != nil && doomed[su.ID] {
				queries[su.ID] = searchQuery(su.Input)
				changed = true
				continue
			}
			if r := b.OfWebSearchToolResult; r != nil && doomed[r.ToolUseID] {
				kept = append(kept, anthropic.NewBetaTextBlock(searchResultsAsText(queries[r.ToolUseID], r.Content.OfResultBlock)))
				changed = true
				continue
			}
			if nb, ok := withoutCitations(b, doomed); ok {
				b, changed = nb, true
			}
			kept = append(kept, b)
		}
		if !changed {
			continue
		}
		var content []anthropic.BetaContentBlockParamUnion
		for _, b := range kept {
			if b.OfThinking == nil && b.OfRedactedThinking == nil {
				content = append(content, b)
			}
		}
		if len(content) == 0 { // held only the call; its result is in a later message
			content = []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaTextBlock("(web search)")}
		}
		out[i].Content = content
	}
	return out
}

// withoutCitations returns b without its doomed web-search citations, and
// whether there were any.
func withoutCitations(b anthropic.BetaContentBlockParamUnion, doomed map[string]bool) (anthropic.BetaContentBlockParamUnion, bool) {
	if b.OfText == nil {
		return b, false
	}
	var kept []anthropic.BetaTextCitationParamUnion
	for _, c := range b.OfText.Citations {
		if w := c.OfWebSearchResultLocation; w != nil && doomed[w.EncryptedIndex] {
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == len(b.OfText.Citations) {
		return b, false
	}
	text := *b.OfText
	text.Citations = kept
	b.OfText = &text
	return b, true
}

// searchQuery reads the query out of a web_search call's input, which is a map
// or raw JSON depending on where the block came from.
func searchQuery(input any) string {
	raw, err := json.Marshal(input)
	if err != nil {
		return ""
	}
	var in struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(raw, &in)
	return in.Query
}

func searchResultsAsText(query string, results []anthropic.BetaWebSearchResultBlockParam) string {
	var sb strings.Builder
	sb.WriteString(replacedSearchNote)
	if query != "" {
		sb.WriteString("\nQuery: " + query)
	}
	for _, r := range results {
		sb.WriteString("\n- " + r.Title + " — " + r.URL)
	}
	return sb.String()
}
