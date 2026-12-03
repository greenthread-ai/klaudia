package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/greenthread-ai/klaudia/pkg/permission"
	"github.com/greenthread-ai/klaudia/pkg/schema"
)

// ToolInfo is a searchable catalog entry for a deferred tool.
type ToolInfo struct {
	Name        string
	Description string
}

// ToolSearchInput is the ToolSearch tool's input.
type ToolSearchInput struct {
	Query string `json:"query" jsonschema:"description=keywords describing the capability you need"`
}

// ToolSearch lets the model discover and load deferred tools by capability.
type ToolSearch struct {
	schema  *schema.Schema
	catalog []ToolInfo
	// loaded names the tools already in every request. They are not searched
	// — revealing them would be a no-op — but a query that names one is told
	// so, rather than being answered with whatever deferred tool scores best.
	loaded []string
}

// WithLoaded records the names of the tools that are not deferred, so a query
// for one of them can say it is already available. A session asked to log in
// to a site searched "browser click type fill form" while the Browser tools
// were loaded, and got an LSP hover tool and two Godot tools back.
func (t *ToolSearch) WithLoaded(names []string) *ToolSearch {
	t.loaded = append([]string(nil), names...)
	sort.Strings(t.loaded)
	return t
}

// NewToolSearch constructs the ToolSearch tool with a catalog of deferred tools.
func NewToolSearch(catalog []ToolInfo) (*ToolSearch, error) {
	s, err := schema.For[ToolSearchInput]()
	if err != nil {
		return nil, fmt.Errorf("toolsearch: build schema: %w", err)
	}
	return &ToolSearch{schema: s, catalog: catalog}, nil
}

func (t *ToolSearch) Name() string { return "ToolSearch" }

func (t *ToolSearch) Description(context.Context) (string, error) {
	return "Many tools are not loaded by default. Call ToolSearch with keywords describing the capability you need " +
		"to find and load relevant tools; matching tools become available on the next step." + t.holds(), nil
}

// holds says what the deferred catalog contains, so the model can tell whether
// a search is worth making: ToolSearch that does not name what it holds is a
// capability the model has no reason to expect (media.go). MCP tools are named
// by server, which is shorter than listing them and is what the user called
// them when configuring them; built-ins are listed by name.
func (t *ToolSearch) holds() string {
	servers := map[string]int{}
	var builtins []string
	for _, e := range t.catalog {
		if server, _, ok := strings.Cut(strings.TrimPrefix(e.Name, "mcp__"), "__"); ok && strings.HasPrefix(e.Name, "mcp__") {
			servers[server]++
			continue
		}
		builtins = append(builtins, e.Name)
	}
	if len(servers) == 0 && len(builtins) == 0 {
		return ""
	}
	var parts []string
	if len(servers) > 0 {
		names := make([]string, 0, len(servers))
		for n := range servers {
			names = append(names, fmt.Sprintf("%s (%d)", n, servers[n]))
		}
		sort.Strings(names)
		parts = append(parts, "tools from the MCP servers "+strings.Join(names, ", "))
	}
	if len(builtins) > 0 {
		sort.Strings(builtins)
		parts = append(parts, strings.Join(builtins, ", "))
	}
	return " Not loaded yet: " + strings.Join(parts, "; ") + "."
}

func (t *ToolSearch) InputSchema() json.RawMessage { return t.schema.Raw }

func (t *ToolSearch) ValidateInput(raw json.RawMessage) error {
	if err := t.schema.Validate(raw); err != nil {
		return err
	}
	var in ToolSearchInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Query) == "" {
		return fmt.Errorf("query is required")
	}
	return nil
}

// PermissionRequest: ToolSearch only reveals already-available local tools.
func (t *ToolSearch) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}

func (t *ToolSearch) CheckPermissions(pctx permission.Context, _ permission.PermissionRequest) permission.Decision {
	return allowAlways(pctx)
}

// dropIncidental removes matches that rest on one word of their description
// when another tool answered more of the query. Ranking already puts them
// last, but a match reveals a tool, so last is not harmless: "browser click
// type fill form" put the two browser tools first and then loaded Hover,
// whose description says "its type". Alone, such a match is kept — a
// one-word query that only a description answers is the "markdown" case.
func dropIncidental(matches []scored) []scored {
	if len(matches) == 0 || matches[0].hits < 2 {
		return matches
	}
	kept := matches[:0:0]
	for _, m := range matches {
		if m.hits == 1 && !m.named {
			continue
		}
		kept = append(kept, m)
	}
	return kept
}

// loadedMatches returns the loaded tools whose names contain a query term.
// Names only: a loaded tool's description is in the request already, and the
// point is to catch a model searching for something it was handed.
func (t *ToolSearch) loadedMatches(terms []string) []string {
	var out []string
	for _, name := range t.loaded {
		lower := strings.ToLower(name)
		for _, term := range terms {
			if len(term) >= wholeWordBelow+1 && strings.Contains(lower, term) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}

// maxToolSearchResults caps how many tools a single search reveals. Deferred
// tools exist to keep the context small, and a broad query must not undo that
// by loading an entire MCP server's surface at once; the reply says so when it
// truncates, which is the model's cue to ask something narrower.
const maxToolSearchResults = 25

// scored pairs a catalog entry with its relevance to a query.
type scored struct {
	info  ToolInfo
	hits  int // how many query terms matched at all
	score int
	named bool // some term matched the tool's name, not only its description
}

// wholeWordBelow is the term length at which substring matching stops being a
// convenience and becomes noise. "is" is a substring of "disk" and of "this",
// so a query containing it matched a scene-management tool and a job lister on
// the strength of two letters. Above this length a bare substring is still
// wanted — it is what lets "runtime" find godot_runtime_state.
const wholeWordBelow = 3

// termScore rates one query term against one tool, in tiers: naming the tool
// beats describing it, and an exact substring beats a fuzzy one.
//
// The fuzzy tier is deliberately last and small. It is what lets "gametime"
// find godot_game_time and absorbs the odd typo, but it matches loosely enough
// that letting it outrank a real description hit would bury the obvious answer.
func termScore(term, name, desc string) int {
	if len(term) < wholeWordBelow {
		// Whole words only, and no fuzzy tier: a two-character subsequence
		// appears in almost every name.
		switch {
		case name == term:
			return 120
		case hasWord(name, term):
			return 40
		case hasWord(desc, term):
			return 12
		}
		return 0
	}
	switch {
	case name == term:
		return 120
	case strings.Contains(name, term):
		return 40
	case hasWordPrefix(desc, term):
		// The start of a word, not anywhere in one: "click" finds "clicks",
		// but "form" no longer finds "information" or "type" "prototype".
		return 12
	}
	// Only names are matched fuzzily. Descriptions are long enough that almost
	// any short pattern appears in them as some scattered subsequence.
	if segmentPrefixes(term, nameSegments(name)) {
		return 4
	}
	return 0
}

// hasWordPrefix reports whether term occurs in s starting at a word boundary.
func hasWordPrefix(s, term string) bool {
	for i := 0; i+len(term) <= len(s); {
		j := strings.Index(s[i:], term)
		if j < 0 {
			return false
		}
		if at := i + j; isBoundary(s, at-1) {
			return true
		} else {
			i = at + 1
		}
	}
	return false
}

// nameSegments splits a lowercased tool name at separators.
func nameSegments(name string) []string {
	return strings.FieldsFunc(name, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
}

// segmentPrefixes reports whether term is the concatenation of prefixes of
// consecutive name segments: "gametime" is game+time in godot_game_time.
//
// It replaced a plain subsequence match, which accepted letters picked from
// anywhere: "page" matched blender_assign_material (p, a, g, e scattered
// through it) and revealed a Blender tool to a browser query. Requiring each
// piece to start a segment keeps the missing-separator case it was for and
// drops the scatter.
func segmentPrefixes(term string, segs []string) bool {
	if term == "" {
		return true
	}
	for i, seg := range segs {
		for n := min(len(seg), len(term)); n >= 1; n-- {
			if seg[:n] == term[:n] && segmentPrefixes(term[n:], segs[i+1:]) {
				return true
			}
		}
	}
	return false
}

// queryTerms splits a query into lowercased terms. A camelCase word is split
// into its words as well: a model looking for a tool it expects to exist
// writes its guess at the name, BrowserClick, and as one term that matched
// nothing a tool called BrowserClick did not already contain.
func queryTerms(query string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(w string) {
		w = strings.ToLower(w)
		if w != "" && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	for _, field := range strings.Fields(query) {
		parts := splitCamel(field)
		if len(parts) < 2 {
			add(field)
			continue
		}
		for _, p := range parts {
			add(p)
		}
	}
	return out
}

// splitCamel splits "BrowserClick" into Browser and Click, and leaves a word
// with no lower-to-upper change whole (so "MCP" and "godot_docs" stay as they are).
func splitCamel(w string) []string {
	var parts []string
	start := 0
	for i := 1; i < len(w); i++ {
		if w[i] >= 'A' && w[i] <= 'Z' && w[i-1] >= 'a' && w[i-1] <= 'z' {
			parts = append(parts, w[start:i])
			start = i
		}
	}
	return append(parts, w[start:])
}

// hasWord reports whether term occurs in s bounded by non-alphanumeric
// characters on both sides. Underscores count as boundaries, so "run" is a
// word in "godot_run".
func hasWord(s, term string) bool {
	for i := 0; i+len(term) <= len(s); {
		j := strings.Index(s[i:], term)
		if j < 0 {
			return false
		}
		at := i + j
		if isBoundary(s, at-1) && isBoundary(s, at+len(term)) {
			return true
		}
		i = at + 1
	}
	return false
}

// isBoundary reports whether position i falls outside s or on a character that
// cannot be part of a word.
func isBoundary(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return true
	}
	c := s[i]
	return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9')
}

// A term that matches more than half the catalog has not narrowed anything, so
// it is dropped before qualifying matches. minCatalogForNoise keeps the rule
// off tiny catalogs, where "more than half" is two entries and means nothing.
const minCatalogForNoise = 4

// informativeTerms drops the query terms that match most of the catalog.
//
// OR-matching made descriptive queries work, and brought this with it: a term
// like "the" or "running" qualifies tools that have nothing to do with the
// request, and because a match *reveals* a tool, every one of those spends part
// of the budget deferred loading exists to protect. Asked to "stop the
// background job that is running", Klaudia loaded a Godot screenshot tool — it
// contains the word "running" — and a project runner, for "the".
//
// Which terms are noise is decided against this catalog rather than from a list
// of English stopwords, because it depends on what is loaded: with 65 Godot
// tools present, "godot" narrows nothing either.
//
// If every term is noise the whole query is kept. That is the bare "godot"
// case, where returning all 65 is the honest answer to a question that broad,
// and returning nothing was the original bug.
func informativeTerms(catalog []ToolInfo, terms []string) []string {
	if len(catalog) < minCatalogForNoise || len(terms) < 2 {
		return terms
	}
	df := make(map[string]int, len(terms))
	for _, entry := range catalog {
		name := strings.ToLower(entry.Name)
		desc := strings.ToLower(entry.Description)
		for _, term := range terms {
			if termScore(term, name, desc) > 0 {
				df[term]++
			}
		}
	}
	kept := make([]string, 0, len(terms))
	for _, term := range terms {
		if df[term]*2 <= len(catalog) {
			kept = append(kept, term)
		}
	}
	if len(kept) == 0 {
		return terms
	}
	return kept
}

// rank scores the catalog against the query terms and returns the best matches,
// most relevant first, along with the total number that matched.
//
// Matching is OR, ranked, not AND. Requiring every term to appear in the same
// tool meant a descriptive query returned nothing at all: "godot game time
// freeze runtime state digest" found none of the 65 loaded Godot tools, while
// the bare word "godot" found all of them — including godot_game_time, whose
// own description contains freeze, step and state. The more terms a tool
// matches the higher it ranks, so precision survives without the cliff.
func rank(catalog []ToolInfo, terms []string) (top []ToolInfo, total int) {
	terms = informativeTerms(catalog, terms)
	matches := make([]scored, 0, len(catalog))
	for _, entry := range catalog {
		name := strings.ToLower(entry.Name)
		desc := strings.ToLower(entry.Description)
		s := scored{info: entry}
		for _, term := range terms {
			if ts := termScore(term, name, desc); ts > 0 {
				s.hits++
				s.score += ts
				s.named = s.named || ts != 12
			}
		}
		if s.hits > 0 {
			matches = append(matches, s)
		}
	}

	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].hits != matches[j].hits {
			return matches[i].hits > matches[j].hits // covering more of the query wins
		}
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].info.Name < matches[j].info.Name // stable, readable ties
	})

	matches = dropIncidental(matches)
	total = len(matches)
	if len(matches) > maxToolSearchResults {
		matches = matches[:maxToolSearchResults]
	}
	top = make([]ToolInfo, len(matches))
	for i, m := range matches {
		top[i] = m.info
	}
	return top, total
}

func (t *ToolSearch) Execute(_ context.Context, tctx Context, raw json.RawMessage) ([]Result, error) {
	var in ToolSearchInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}

	terms := queryTerms(in.Query)
	matches, total := rank(t.catalog, terms)
	loaded := t.loadedMatches(terms)

	matchedNames := make([]string, 0, len(matches))
	for _, entry := range matches {
		matchedNames = append(matchedNames, entry.Name)
	}
	if tctx.Reveal != nil {
		tctx.Reveal(matchedNames...)
	}
	var b strings.Builder
	if len(loaded) > 0 {
		fmt.Fprintf(&b, "Already loaded — call these directly, no search needed: %s.", strings.Join(loaded, ", "))
		if len(matches) == 0 {
			return []Result{{Content: b.String()}}, nil
		}
		b.WriteString("\n")
	}
	if len(matches) == 0 {
		return []Result{{Content: fmt.Sprintf("No tools matched %s.", in.Query)}}, nil
	}

	if total > len(matches) {
		fmt.Fprintf(&b, "Loaded the %d best of %d matching tool(s); search again with more specific terms for the rest:", len(matches), total)
	} else {
		fmt.Fprintf(&b, "Loaded %d tool(s):", len(matches))
	}
	for _, entry := range matches {
		fmt.Fprintf(&b, "\n- %s: %s", entry.Name, entry.Description)
	}
	return []Result{{Content: b.String()}}, nil
}
