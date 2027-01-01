package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	"github.com/greenthread-ai/klaudia/pkg/api"
)

// Prefix keeps what comes before a conversation's messages — the system prompt
// and the tool definitions — as the conversation first sent it.
//
// On a preserved-thinking model (api/thinkingbinding.go) a thinking block is
// valid only while everything before it is unchanged, and on every provider an
// unchanged prefix is what the prompt cache matches. Both were rebuilt freely:
// a release that reworded one line of the system prompt, a note added to
// MEMORY.md, an MCP server with one tool more (ToolSearch's description counts
// them), or /model (the prompt names the model) each cost a conversation all
// its earlier reasoning, and the cache with it.
//
// So the first request's system prompt and tools are kept and sent for as long
// as the conversation lasts, and what has changed since is told to the model
// in a note appended to the next message. The state is per conversation,
// recognised by its first message: a compaction or /clear starts a new one,
// which takes the current prompt and tools, there being no earlier thinking
// left to protect. It is written to the transcript (PrefixRecorder) and read
// back with Restore, so a resume, in a later release too, sends the same.
//
// The zero value is ready to use. Safe for concurrent use.
type Prefix struct {
	mu     sync.Mutex
	convs  map[string]*prefixState
	legacy string
	last   *sentRequest
	// unrecorded is RestoreUnrecorded's why, for the first request's
	// whyDropped; sent hands it out once.
	unrecorded string
}

// prefixState is one conversation's kept prefix.
type prefixState struct {
	system string   // sent
	told   string   // what the model knows to be current
	notes  []string // hashes of the notes that told it
	order  []string // every tool sent, in the order first sent
	tools  map[string]*pinnedTool
	saved  savedPrefix
}

// pinnedTool is a tool the model has seen the definition of: one that was
// never deferred, or one revealed since. A deferred tool nobody has referred
// to is outside the prefix check and is sent as it currently is.
type pinnedTool struct {
	def  anthropic.BetaToolUnionParam
	orig string // definition() of def
	told string // the definition the model knows to be current; "" is gone
}

// savedPrefix is what the transcript already holds of a prefixState.
type savedPrefix struct {
	any          bool
	system, told string
	notes        string
	order        int
	toolsTold    map[string]string
}

// sentRequest is the last request, kept to say what changed when the API
// reports that something did (whyDropped).
type sentRequest struct {
	system   string
	tools    []anthropic.BetaToolUnionParam
	messages []anthropic.BetaMessageParam
}

// PrefixRecorder is a Recorder that can also keep a conversation's Prefix.
// Optional, and asserted on the turn's own Recorder, like
// ThinkingDropRecorder. Each update is opaque to the recorder; Restore takes
// them back in the order they were written.
type PrefixRecorder interface {
	RecordPrefix(update json.RawMessage) error
}

// prefixUpdate is one transcript line: what changed since the last.
type prefixUpdate struct {
	Key    string      `json:"key"`
	System *string     `json:"system,omitempty"`
	Told   *string     `json:"told,omitempty"`
	Notes  *[]string   `json:"notes,omitempty"`
	Order  []string    `json:"order,omitempty"` // added names
	Tools  []savedTool `json:"tools,omitempty"`
}

type savedTool struct {
	Name string          `json:"name"`
	Def  json.RawMessage `json:"def,omitempty"`
	Told *string         `json:"told,omitempty"` // omitted when it is Def's own
}

// The notes the loop appends when the prompt or a tool has changed.
// IsContextNote knows both openings.
const (
	systemNoteOpen = "<session-context-changed>"
	toolNoteHeader = "# Tool changes\n"
)

// Restore rebuilds the kept prefixes from a transcript's updates. Call it
// before the first Run. An update that cannot be read is skipped: the
// conversation then takes the current prompt, as one never recorded does.
func (p *Prefix) Restore(updates []json.RawMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, raw := range updates {
		var u prefixUpdate
		if json.Unmarshal(raw, &u) != nil || u.Key == "" {
			continue
		}
		st := p.convs[u.Key]
		if u.System != nil {
			st = &prefixState{system: *u.System, told: *u.System, tools: map[string]*pinnedTool{}}
			p.put(u.Key, st)
		}
		if st == nil {
			continue
		}
		if u.Told != nil {
			st.told = *u.Told
		}
		if u.Notes != nil {
			st.notes = *u.Notes
		}
		st.order = append(st.order, u.Order...)
		for _, t := range u.Tools {
			if t.Def != nil {
				var def anthropic.BetaToolUnionParam
				if json.Unmarshal(t.Def, &def) != nil {
					continue
				}
				d := definition(def)
				st.tools[t.Name] = &pinnedTool{def: def, orig: d, told: d}
			}
			if pin := st.tools[t.Name]; pin != nil && t.Told != nil {
				pin.told = *t.Told
			}
		}
		st.markSaved()
	}
}

// RestoreSystem is Restore for a transcript from before the prefix was
// recorded, which holds the system prompt alone. The tools it ran with are
// unknown, so the current ones are kept from here on.
func (p *Prefix) RestoreSystem(system string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.legacy = system
}

// RestoreUnrecorded says why the transcript being resumed records no prefix
// for its conversation: it was last run by a release that did not record one.
// The API then drops the earlier thinking once, on the first request, and why
// words that notice (whyDropped) instead of the generic "not what an earlier
// process sent". It is used once and applies to nothing after; call it
// alongside RestoreSystem, or alone when the transcript holds neither.
func (p *Prefix) RestoreUnrecorded(why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.unrecorded = why
}

// Unsaved marks everything restored as not yet written, for a fork: it goes on
// in a transcript of its own, which has to hold the prefix too.
func (p *Prefix) Unsaved() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, st := range p.convs {
		st.saved = savedPrefix{}
	}
}

func (p *Prefix) put(key string, st *prefixState) {
	if p.convs == nil {
		p.convs = map[string]*prefixState{}
	}
	p.convs[key] = st
}

// notes returns the blocks that tell the model how system and tools differ
// from what it knows, for the message about to be added to history. Nothing
// for a conversation not yet sent. describe words a system prompt's change; if
// it is nil the prompt cannot be told, so it is sent as it is (see request).
func (p *Prefix) notes(history []anthropic.BetaMessageParam, system string, tools []anthropic.BetaToolUnionParam, describe func(from, to string) string) []anthropic.BetaContentBlockParamUnion {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(history) == 0 {
		return nil
	}
	key := conversationKey(history)
	st := p.convs[key]
	if st == nil && p.legacy != "" {
		st = &prefixState{system: p.legacy, told: p.legacy, tools: map[string]*pinnedTool{}}
		for _, t := range tools {
			if !isDeferred(t) {
				st.pin(t)
			}
			st.order = append(st.order, toolName(t))
		}
		p.put(key, st)
	}
	p.legacy = ""
	if st == nil {
		return nil
	}
	st.forgetUntold(history)

	var out []anthropic.BetaContentBlockParamUnion
	tell := func(text string) {
		st.notes = append(st.notes, noteHash(text))
		out = append(out, anthropic.NewBetaTextBlock(text))
	}
	if describe != nil && system != st.told {
		if d := strings.TrimSpace(describe(st.told, system)); d != "" {
			tell(systemNoteOpen + "\n" +
				"Your system prompt is the one this conversation started with, so the reasoning you recorded " +
				"earlier stays valid. These things have changed since; where they differ from the system prompt, " +
				"they are current:\n" + d + "\n</session-context-changed>")
		}
		st.told = system
	}

	current := map[string]string{}
	for _, t := range tools {
		current[toolName(t)] = definition(t)
	}
	var changes []string
	for _, name := range st.order {
		pin := st.tools[name]
		if pin == nil || pin.told == current[name] {
			continue
		}
		changes = append(changes, toolChange(name, pin, current[name]))
		pin.told = current[name]
	}
	if len(changes) > 0 {
		tell(toolNoteHeader + "Your tool list is the one this conversation started with, so the reasoning you " +
			"recorded earlier stays valid. These tools have changed since; this is what they are now:\n" +
			strings.Join(changes, "\n"))
	}
	// A tool that is now offered outright, but was not when the conversation
	// began, goes out deferred and is revealed here, like one ToolSearch found.
	revealed := api.RevealedTools(history)
	for _, t := range tools {
		name := toolName(t)
		if pin := st.tools[name]; t.OfTool != nil && !isDeferred(t) && !revealed[name] && (pin == nil || isDeferred(pin.def)) {
			out = append(out, api.RevealBlock(name))
		}
	}
	return out
}

// request returns the system prompt and tools to send with messages, and the
// update to record (nil when the transcript already has it all).
func (p *Prefix) request(messages []anthropic.BetaMessageParam, system string, tools []anthropic.BetaToolUnionParam, describe func(from, to string) string) (string, []anthropic.BetaToolUnionParam, json.RawMessage) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := conversationKey(messages)
	st := p.convs[key]
	fresh := st == nil
	if fresh {
		st = &prefixState{system: system, told: system, tools: map[string]*pinnedTool{}}
		p.put(key, st)
	}
	if describe == nil {
		st.system, st.told = system, system
	}
	revealed := api.RevealedTools(messages)
	current := map[string]anthropic.BetaToolUnionParam{}
	for _, t := range tools {
		name := toolName(t)
		if !slices.Contains(st.order, name) {
			st.order = append(st.order, name)
		}
		if st.tools[name] == nil && (!isDeferred(t) || revealed[name]) {
			if !fresh && t.OfTool != nil {
				t = withDefer(t)
			}
			st.pin(t)
		}
		current[name] = t
	}
	out := make([]anthropic.BetaToolUnionParam, 0, len(st.order))
	for _, name := range st.order {
		if pin := st.tools[name]; pin != nil {
			out = append(out, ownCopy(pin.def))
		} else if t, ok := current[name]; ok {
			out = append(out, t)
		}
	}
	return st.system, out, st.update(key)
}

// sent keeps the request that went out, for whyDropped to compare the next to.
// unrecorded is RestoreUnrecorded's why, handed out once.
func (p *Prefix) sent(r sentRequest) (previous *sentRequest, unrecorded string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	previous, p.last = p.last, &r
	unrecorded, p.unrecorded = p.unrecorded, ""
	return previous, unrecorded
}

func (st *prefixState) pin(t anthropic.BetaToolUnionParam) {
	d := definition(t)
	st.tools[toolName(t)] = &pinnedTool{def: ownCopy(t), orig: d, told: d}
}

// forgetUntold starts the telling over when a note is no longer in history (a
// rewind went back past it): the model then knows only what it was sent.
func (st *prefixState) forgetUntold(history []anthropic.BetaMessageParam) {
	if len(st.notes) == 0 {
		return
	}
	have := map[string]bool{}
	for _, m := range history {
		for _, b := range m.Content {
			if b.OfText != nil && isPrefixNote(b.OfText.Text) {
				have[noteHash(b.OfText.Text)] = true
			}
		}
	}
	for _, n := range st.notes {
		if !have[n] {
			st.notes, st.told = nil, st.system
			for _, pin := range st.tools {
				pin.told = pin.orig
			}
			return
		}
	}
}

// update is what st holds that the transcript does not, or nil.
func (st *prefixState) update(key string) json.RawMessage {
	u := prefixUpdate{Key: key, Order: st.order[st.saved.order:]}
	changed := len(u.Order) > 0
	if !st.saved.any || st.saved.system != st.system {
		// A system line starts the record over, so all of it goes with it.
		st.saved = savedPrefix{}
		u.System, u.Order, changed = &st.system, st.order, true
		st.saved.told = st.system
	}
	if st.saved.told != st.told {
		u.Told, changed = &st.told, true
	}
	if st.saved.notes != strings.Join(st.notes, " ") {
		notes := append([]string{}, st.notes...)
		u.Notes, changed = &notes, true
	}
	for _, name := range st.order {
		pin := st.tools[name]
		if pin == nil {
			continue
		}
		told, had := st.saved.toolsTold[name]
		t := savedTool{Name: name}
		if !had {
			raw, err := json.Marshal(pin.def)
			if err != nil {
				continue
			}
			t.Def, told = raw, pin.orig
		}
		if told != pin.told {
			t.Told = &pin.told
		}
		if t.Def != nil || t.Told != nil {
			u.Tools, changed = append(u.Tools, t), true
		}
	}
	if !changed {
		return nil
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return nil
	}
	st.markSaved()
	return raw
}

func (st *prefixState) markSaved() {
	st.saved = savedPrefix{any: true, system: st.system, told: st.told, notes: strings.Join(st.notes, " "),
		order: len(st.order), toolsTold: map[string]string{}}
	for name, pin := range st.tools {
		st.saved.toolsTold[name] = pin.told
	}
}

// toolChange words the difference between what the model knows of a tool and
// now, a definition or "" when there is none.
func toolChange(name string, pin *pinnedTool, now string) string {
	if now == "" {
		return "- " + name + " is no longer available. Do not call it."
	}
	if now == pin.orig {
		return "- " + name + " is as your tool list describes it."
	}
	type def struct {
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"input_schema"`
	}
	var was, is def
	_ = json.Unmarshal([]byte(pin.orig), &was)
	_ = json.Unmarshal([]byte(now), &is)
	var b strings.Builder
	fmt.Fprintf(&b, "- %s has a new definition.", name)
	if is.Description != was.Description {
		b.WriteString("\n  Description: " + strings.ReplaceAll(is.Description, "\n", "\n  "))
	}
	if string(is.Schema) != string(was.Schema) {
		b.WriteString("\n  Input schema: " + string(is.Schema))
	}
	return b.String()
}

// conversationKey identifies the conversation messages belongs to by its first
// message. Images are left out: they can be scaled down part-way through
// (fitImagesForRequest), which a transcript does not record.
func conversationKey(messages []anthropic.BetaMessageParam) string {
	// As sent: two prompts in a row, the first of which got no reply, go out
	// as one message.
	messages = sanitizeMessages(messages)
	if len(messages) == 0 {
		return ""
	}
	h := sha256.New()
	for _, b := range messages[0].Content {
		if b.OfImage == nil {
			h.Write([]byte(withoutCacheControl(b)))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// definition is t's JSON without defer_loading, which says how a tool is
// offered, not what it is.
func definition(t anthropic.BetaToolUnionParam) string {
	t = ownCopy(t)
	if t.OfTool != nil {
		t.OfTool.DeferLoading = param.Opt[bool]{}
	}
	raw, _ := json.Marshal(t)
	return string(raw)
}

// ownCopy is t without the cache breakpoint. The Anthropic client writes
// breakpoints into the tools and messages it is handed, so what is kept must
// not be what is sent.
func ownCopy(t anthropic.BetaToolUnionParam) anthropic.BetaToolUnionParam {
	if t.OfTool == nil {
		return t
	}
	c := *t.OfTool
	c.CacheControl = anthropic.BetaCacheControlEphemeralParam{}
	return anthropic.BetaToolUnionParam{OfTool: &c}
}

// withoutCacheControl is v's JSON less every cache breakpoint, which moves
// from request to request and is not part of the conversation.
func withoutCacheControl(v any) string {
	raw, _ := json.Marshal(v)
	var x any
	if json.Unmarshal(raw, &x) != nil {
		return string(raw)
	}
	var strip func(any)
	strip = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			delete(x, "cache_control")
			for _, v := range x {
				strip(v)
			}
		case []any:
			for _, v := range x {
				strip(v)
			}
		}
	}
	strip(x)
	raw, _ = json.Marshal(x)
	return string(raw)
}

func withDefer(t anthropic.BetaToolUnionParam) anthropic.BetaToolUnionParam {
	c := *t.OfTool
	c.DeferLoading = anthropic.Bool(true)
	return anthropic.BetaToolUnionParam{OfTool: &c}
}

func isDeferred(t anthropic.BetaToolUnionParam) bool {
	return t.OfTool != nil && t.OfTool.DeferLoading.Value
}

func toolName(t anthropic.BetaToolUnionParam) string {
	if t.OfTool != nil {
		return t.OfTool.Name
	}
	// A server tool's name is a constant the SDK fills in only as it encodes.
	var v struct {
		Name string `json:"name"`
	}
	raw, _ := json.Marshal(t)
	_ = json.Unmarshal(raw, &v)
	return v.Name
}

func noteHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

func isPrefixNote(text string) bool {
	return strings.HasPrefix(text, systemNoteOpen) || strings.HasPrefix(text, toolNoteHeader)
}

// whyDropped names what changed between two requests of one process that could
// make the API reject earlier thinking, or "" when nothing here did. previous
// is nil on a process's first request; unrecorded, if set, is why that is
// expected (RestoreUnrecorded).
func whyDropped(previous *sentRequest, now sentRequest, unrecorded string) string {
	if previous == nil {
		if unrecorded != "" {
			return unrecorded
		}
		return "this history is not exactly what an earlier Klaudia process sent"
	}
	if previous.system != now.system {
		return "the system prompt changed"
	}
	defs := func(ts []anthropic.BetaToolUnionParam) map[string]string {
		out := map[string]string{}
		for _, t := range ts {
			if !isDeferred(t) {
				out[toolName(t)] = definition(t)
			}
		}
		return out
	}
	was, is := defs(previous.tools), defs(now.tools)
	var names []string
	for n, d := range was {
		if is[n] != d {
			names = append(names, n)
		}
	}
	for n := range is {
		if _, ok := was[n]; !ok {
			names = append(names, n)
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		return "these tools changed: " + strings.Join(names, ", ")
	}
	for i, m := range previous.messages {
		if i >= len(now.messages) {
			return fmt.Sprintf("the history was cut from %d messages to %d", len(previous.messages), len(now.messages))
		}
		if withoutCacheControl(m) != withoutCacheControl(now.messages[i]) {
			return fmt.Sprintf("message %d of %d (%s) changed", i, len(previous.messages), m.Role)
		}
	}
	return ""
}
