package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
)

// OpenAIProvider talks to an OpenAI-compatible Chat Completions endpoint
// (e.g. GreenThread's GPT-5.5). It implements Provider by translating the
// canonical Anthropic request into the Chat Completions schema, streaming the
// SSE response, and assembling an anthropic.BetaMessage so the rest of Klaudia
// (loop, tools, sessions, compaction) is unchanged.
type OpenAIProvider struct {
	baseURL     string // e.g. https://api.demo.gthread.dev/v1
	apiKey      string
	temperature *float64
	tuning      Tuning
	http        *http.Client
	// headers are sent on every request: an endpoint gated by headers (a
	// Cloudflare Access service token) rather than, or as well as, a key.
	headers map[string]string
}

// WithHeaders adds headers to every request the provider makes, and returns
// it. With headers set, an empty key sends no Authorization at all.
func (p *OpenAIProvider) WithHeaders(h map[string]string) *OpenAIProvider {
	p.headers = h
	return p
}

// setAuth sets Authorization when a key is configured and every extra header,
// for both request paths (a turn and the model list) alike. (From PR #10.)
func (p *OpenAIProvider) setAuth(req *http.Request) {
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	for name, value := range p.headers {
		req.Header.Set(name, value)
	}
}

// NewOpenAIProvider builds the provider. baseURL should include the /v1 suffix.
// temperature may be nil (omit from request) or a pointer to a value.
func NewOpenAIProvider(baseURL, apiKey string, temperature *float64, tuning Tuning) *OpenAIProvider {
	return &OpenAIProvider{
		baseURL:     strings.TrimRight(baseURL, "/"),
		apiKey:      apiKey,
		temperature: temperature,
		tuning:      tuning,
		http:        &http.Client{},
	}
}

// --- Anthropic wire shapes we read from the request params ---

type aMsg struct {
	Role    string   `json:"role"`
	Content []aBlock `json:"content"`
}

type aBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`          // tool_use
	Name      string          `json:"name,omitempty"`        // tool_use
	Input     json.RawMessage `json:"input,omitempty"`       // tool_use
	ToolUseID string          `json:"tool_use_id,omitempty"` // tool_result
	Content   json.RawMessage `json:"content,omitempty"`     // tool_result (string or blocks)
	Source    json.RawMessage `json:"source,omitempty"`      // image
	IsError   bool            `json:"is_error,omitempty"`    // tool_result
}

// --- OpenAI Chat Completions shapes ---

type oaMessage struct {
	Role       string       `json:"role"`
	Content    any          `json:"content,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
	ToolCalls  []oaToolCall `json:"tool_calls,omitempty"`
}

type oaContentPart struct {
	Type     string      `json:"type"`
	Text     string      `json:"text,omitempty"`
	ImageURL *oaImageURL `json:"image_url,omitempty"`
}

type oaImageURL struct {
	URL string `json:"url"`
}

type oaToolCall struct {
	Index    int    `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type oaRequest struct {
	Model               string      `json:"model"`
	Messages            []oaMessage `json:"messages"`
	Tools               []oaTool    `json:"tools,omitempty"`
	Temperature         *float64    `json:"temperature,omitempty"` // optional per OpenAI spec; omitted when nil
	MaxCompletionTokens int64       `json:"max_completion_tokens,omitempty"`
	// ReasoningEffort carries the same five levels Anthropic takes in
	// output_config.effort. The OpenAI-compatible vocabulary is a superset of
	// ours — it adds "none" and "minimal" below "low" — so the value passes
	// through unchanged rather than being mapped, and the two providers stay
	// at matching capability.
	//
	// omitempty is load-bearing: plenty of OpenAI-compatible servers (older
	// vLLM, llama.cpp) reject an unknown field outright, so an unset effort has
	// to leave the request exactly as it was.
	ReasoningEffort string        `json:"reasoning_effort,omitempty"`
	Stream          bool          `json:"stream"`
	StreamOptions   *oaStreamOpts `json:"stream_options,omitempty"`
}

type oaStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

type oaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Parameters  any    `json:"parameters,omitempty"`
	} `json:"function"`
}

// StreamTurn implements Provider.
func (p *OpenAIProvider) StreamTurn(ctx context.Context, params anthropic.BetaMessageNewParams, sink StreamSink) (anthropic.BetaMessage, error) {
	reqBody, err := p.translateRequest(params)
	if err != nil {
		return anthropic.BetaMessage{}, err
	}
	body, _ := json.Marshal(reqBody)

	// Same idle-watchdog + stall-retry policy as the Anthropic provider: a
	// half-open SSE connection would otherwise park bufio.Scanner.Scan() forever
	// with the TUI stuck on "thinking…". See provider.go for the rationale.
	idle := p.tuning.streamIdleTimeout()
	for attempt := 0; ; attempt++ {
		acc, delivered, stalled, serr := p.streamAttempt(ctx, body, string(params.Model), sink, idle)
		if !stalled && errors.Is(serr, errIncomplete) && ctx.Err() == nil {
			if !delivered && attempt < maxStreamStallRetries {
				continue
			}
			if delivered {
				return acc, fmt.Errorf("%w (%w): %w", ErrStreamInterrupted, errStallMidStream, serr)
			}
			return acc, fmt.Errorf("%w: %w", ErrStreamInterrupted, serr)
		}
		if !stalled {
			return acc, annotateNotFound(serr, string(params.Model), p.baseURL)
		}
		if !delivered && attempt < maxStreamStallRetries {
			continue
		}
		return acc, fmt.Errorf("%w: no data for %s: %w", ErrStreamStalled, idle, serr)
	}
}

// streamAttempt issues one Chat Completions request and consumes its SSE
// response under an idle watchdog. It returns the assembled message, whether
// any output reached the sink, whether the watchdog tripped (a stall distinct
// from a user interrupt), and the terminal error. The watchdog cancels only a
// child of ctx, so a tripped watchdog with ctx still live marks a genuine
// stall; a cancelled ctx is the user's interrupt and is returned as-is.
func (p *OpenAIProvider) streamAttempt(ctx context.Context, body []byte, model string, sink StreamSink, idle time.Duration) (acc anthropic.BetaMessage, delivered, stalled bool, err error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(streamCtx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return anthropic.BetaMessage{}, false, false, err
	}
	p.setAuth(httpReq)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := p.doWithRetry(httpReq, body)
	if err != nil {
		return anthropic.BetaMessage{}, false, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		b, _ := readAll(resp.Body, 4096)
		return anthropic.BetaMessage{}, false, false, &OpenAIError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(b)}
	}

	var tripped atomic.Bool
	var timer *time.Timer
	if idle > 0 {
		timer = time.AfterFunc(idle, func() {
			tripped.Store(true)
			cancel() // aborts the in-flight resp.Body read → Scan() unblocks
		})
		defer timer.Stop()
	}
	onActivity := func() {
		if timer != nil {
			timer.Reset(idle)
		}
	}

	acc, delivered, err = p.consumeStream(resp.Body, model, sink, onActivity)
	if tripped.Load() && ctx.Err() == nil {
		return acc, delivered, true, context.DeadlineExceeded
	}
	return acc, delivered, false, err
}

// translateRequest converts the Anthropic params into an OpenAI chat request.
func (p *OpenAIProvider) translateRequest(params anthropic.BetaMessageNewParams) (oaRequest, error) {
	// Chat Completions has no deferred tools: leave out the unrevealed ones
	// and the reveal markers (toolreveal.go).
	shapeReveals(&params, revealByOmission)
	out := oaRequest{
		Model:               string(params.Model),
		Temperature:         p.temperature,
		MaxCompletionTokens: params.MaxTokens,
		ReasoningEffort:     string(params.OutputConfig.Effort),
		Stream:              true,
		StreamOptions:       &oaStreamOpts{IncludeUsage: true},
	}

	// System prompt → a leading system message.
	var sys strings.Builder
	for _, blk := range params.System {
		sys.WriteString(blk.Text)
	}
	if sys.Len() > 0 {
		out.Messages = append(out.Messages, oaMessage{Role: "system", Content: sys.String()})
	}

	// Conversation messages.
	rawMsgs, _ := json.Marshal(params.Messages)
	var amsgs []aMsg
	if err := json.Unmarshal(rawMsgs, &amsgs); err != nil {
		return out, fmt.Errorf("translate messages: %w", err)
	}
	for _, m := range amsgs {
		out.Messages = append(out.Messages, translateMessage(m)...)
	}

	// Custom tools → function tools (skip server-side web tools, which have no
	// input_schema and no OpenAI equivalent).
	rawTools, _ := json.Marshal(params.Tools)
	var atools []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	}
	_ = json.Unmarshal(rawTools, &atools)
	for _, t := range atools {
		if t.Name == "" || len(t.InputSchema) == 0 {
			continue
		}
		var ot oaTool
		ot.Type = "function"
		ot.Function.Name = t.Name
		ot.Function.Description = t.Description
		var schema any
		_ = json.Unmarshal(t.InputSchema, &schema)
		ot.Function.Parameters = schema
		out.Tools = append(out.Tools, ot)
	}
	return out, nil
}

// translateMessage converts one Anthropic message into one or more OpenAI
// messages (tool results become separate role:"tool" messages).
func translateMessage(m aMsg) []oaMessage {
	var text strings.Builder
	var toolCalls []oaToolCall
	var toolResults []oaMessage
	var images []oaContentPart

	for _, b := range m.Content {
		switch b.Type {
		case "text":
			// A user message's text blocks are separate inputs — an
			// interrupted prompt and the one that followed it, an
			// interjection, a reminder — and Chat Completions takes one
			// string. Concatenated bare, "go slow" and "hello again" reached
			// the model as "go slowhello again". An assistant's blocks are one
			// reply split for the API's own reasons, often mid-sentence, so
			// they are still joined as they were.
			if m.Role != "assistant" && text.Len() > 0 {
				text.WriteString("\n\n")
			}
			text.WriteString(b.Text)
		case "tool_use":
			tc := oaToolCall{ID: b.ID, Type: "function"}
			tc.Function.Name = b.Name
			tc.Function.Arguments = string(b.Input)
			if tc.Function.Arguments == "" {
				tc.Function.Arguments = "{}"
			}
			toolCalls = append(toolCalls, tc)
		case "tool_result":
			content, shown := toolResultContent(b.Content)
			if len(shown) > 0 {
				// Say which call each image answers, now that it is apart from it.
				images = append(images, oaContentPart{Type: "text", Text: "[Image returned by tool call " + b.ToolUseID + "]"})
				images = append(images, shown...)
				if content == "" {
					content = "[The image is in the next message.]"
				}
			}
			toolResults = append(toolResults, oaMessage{
				Role:       "tool",
				ToolCallID: b.ToolUseID,
				Content:    markToolError(content, b.IsError),
			})
		case "image":
			if p, ok := imagePart(b); ok {
				images = append(images, p)
			}
		}
	}

	var msgs []oaMessage
	if m.Role == "assistant" {
		am := oaMessage{Role: "assistant", Content: text.String(), ToolCalls: toolCalls}
		msgs = append(msgs, am)
	} else { // user
		// Tool results first. Chat Completions requires the role:"tool"
		// messages to follow the assistant's tool_calls directly; text the
		// user sent alongside them (a steering message delivered after a
		// tool batch) placed in between made the conversation invalid.
		msgs = append(msgs, toolResults...)
		if len(images) > 0 {
			// Tools' images follow in a user message, the one role that may
			// carry them.
			if text.Len() > 0 {
				images = append(images, oaContentPart{Type: "text", Text: text.String()})
			}
			msgs = append(msgs, oaMessage{Role: "user", Content: images})
		} else if text.Len() > 0 {
			msgs = append(msgs, oaMessage{Role: "user", Content: text.String()})
		}
	}
	return msgs
}

// markToolError says in the text that a tool call failed. Chat Completions has
// no is_error, so a refusal or a failure used to arrive looking like a result.
func markToolError(content string, failed bool) string {
	if failed {
		return "[tool error] " + content
	}
	return content
}

// toolResultContent splits an Anthropic tool_result's content into its text and
// its images. They travel separately because Chat Completions takes only text
// in a role:"tool" message.
func toolResultContent(raw json.RawMessage) (string, []oaContentPart) {
	if len(raw) == 0 {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []aBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return "", nil
	}
	var text strings.Builder
	var images []oaContentPart
	for _, blk := range blocks {
		switch blk.Type {
		case "text":
			text.WriteString(blk.Text)
		case "image":
			if p, ok := imagePart(blk); ok {
				images = append(images, p)
			}
		}
	}
	return text.String(), images
}

func imagePart(blk aBlock) (oaContentPart, bool) {
	var source struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
		URL       string `json:"url"`
	}
	if json.Unmarshal(blk.Source, &source) != nil {
		return oaContentPart{}, false
	}
	url := source.URL
	if url == "" && source.Type == "base64" && source.MediaType != "" && source.Data != "" {
		url = "data:" + source.MediaType + ";base64," + source.Data
	}
	if url == "" {
		return oaContentPart{}, false
	}
	return oaContentPart{Type: "image_url", ImageURL: &oaImageURL{URL: url}}, true
}

func readAll(r interface{ Read([]byte) (int, error) }, max int) (string, error) {
	buf := make([]byte, max)
	n, _ := r.Read(buf)
	return string(buf[:n]), nil
}

// OpenAIError is a non-2xx response from the OpenAI-compatible endpoint. It
// carries the status so FriendlyError can classify it like an Anthropic error.
type OpenAIError struct {
	StatusCode int
	Body       string
}

func (e *OpenAIError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("openai endpoint %d: %s", e.StatusCode, e.Body)
	}
	return fmt.Sprintf("openai endpoint %d", e.StatusCode)
}

// OpenAIErrorPayload is the structured error envelope OpenAI-compatible
// providers return inside the response body:
//
//	{"error": {"message": "...", "type": "...", "code": "..."}}
//
// Surfacing it lets FriendlyError pass through the provider's own (often
// actionable) wording instead of a generic guess.
type OpenAIErrorPayload struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	// Code is provider-dependent: most OpenAI-compatible APIs send a string
	// like "insufficient_quota", but some (e.g. gpt-oss-120b hosts) send a
	// numeric HTTP status. json.RawMessage accepts both shapes without
	// erroring the whole envelope parse.
	Code json.RawMessage `json:"code"`
}

// Payload parses the response body for that envelope. Returns nil when the
// body is empty or doesn't match (some providers ship plain-text errors).
func (e *OpenAIError) Payload() *OpenAIErrorPayload {
	if e == nil || e.Body == "" {
		return nil
	}
	var wrap struct {
		Error OpenAIErrorPayload `json:"error"`
	}
	if err := json.Unmarshal([]byte(e.Body), &wrap); err != nil {
		return nil
	}
	if wrap.Error.Message == "" && wrap.Error.Type == "" && len(wrap.Error.Code) == 0 {
		return nil
	}
	return &wrap.Error
}

// doWithRetry issues the request, retrying transient failures (connection
// errors and 429/5xx) with exponential backoff that honors Retry-After. The
// request body is re-created from bodyBytes for each attempt. It mirrors the
// Anthropic SDK's retry behavior for parity across providers.
func (p *OpenAIProvider) doWithRetry(req *http.Request, bodyBytes []byte) (*http.Response, error) {
	max := p.tuning.maxRetries()
	var lastErr error
	var wait time.Duration
	for attempt := 0; attempt <= max; attempt++ {
		if attempt > 0 {
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(wait):
			}
		}
		clone := req.Clone(req.Context())
		clone.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		clone.ContentLength = int64(len(bodyBytes))

		wait = backoff(attempt + 1)
		resp, err := p.http.Do(clone)
		if err != nil {
			lastErr = err
			continue // connection error → retry
		}
		if (resp.StatusCode == 429 || resp.StatusCode >= 500) && attempt < max {
			if w, told := retryAfter(resp.Header.Get("Retry-After"), time.Now()); told {
				// A server asking for a long wait is answered now, not after
				// minutes of silence: its error says when to try again.
				if w > maxRetryAfter {
					return resp, nil
				}
				wait = w
			}
			_ = resp.Body.Close()
			lastErr = &OpenAIError{StatusCode: resp.StatusCode}
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

// maxRetryAfter is the longest Retry-After the provider waits out itself.
const maxRetryAfter = 60 * time.Second

// retryAfter parses a Retry-After value — delay-seconds or an HTTP date —
// into a wait from now. The comment on doWithRetry always said it honoured
// the header; it never read it, so five retries finished in about fifteen
// seconds against a server asking for a minute. told is false when the header
// is absent or unparseable.
func retryAfter(v string, now time.Time) (wait time.Duration, told bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(t.Sub(now), 0), true
	}
	return 0, false
}

// backoff returns an exponential delay for the given (1-based) attempt.
func backoff(attempt int) time.Duration {
	d := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
	if d > 8*time.Second {
		d = 8 * time.Second
	}
	return d
}
