package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/google/uuid"
)

// oaChunk is one streamed Chat Completions SSE event.
type oaChunk struct {
	Choices []struct {
		Delta struct {
			Content   string       `json:"content"`
			ToolCalls []oaToolCall `json:"tool_calls"`
			// Reasoning is a reasoning model's thinking, which vLLM streams
			// as "reasoning" and DeepSeek (and older vLLM) as
			// "reasoning_content". It is counted, not kept: nothing renders
			// thinking yet, and sending it back as content would put the
			// model's scratch work into its own history as if it had said it.
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
	// Error is how a gateway reports a failure after it has answered 200. It
	// was ignored, so a refused request read as a cut-off or an empty reply,
	// and a context overflow never led to compaction.
	Error json.RawMessage `json:"error"`
}

// streamError turns an error event into the error a non-2xx response would
// have been, or nil. The status is the event's own code when that is one.
func (c oaChunk) streamError(data string) error {
	if len(c.Error) == 0 || string(c.Error) == "null" {
		return nil
	}
	var e struct {
		Code json.Number `json:"code"`
	}
	status := http.StatusInternalServerError
	if json.Unmarshal(c.Error, &e) == nil {
		if n, err := e.Code.Int64(); err == nil && n >= 400 && n < 600 {
			status = int(n)
		}
	}
	return &OpenAIError{StatusCode: status, Body: data}
}

// toolAccum accumulates a streamed tool call across delta fragments.
type toolAccum struct {
	id   string
	name string
	args strings.Builder
}

// consumeStream reads the SSE response, forwards text deltas and a synthesized
// Anthropic-shaped raw-event sequence to sink, and assembles the result into an
// anthropic.BetaMessage. The synthesized events (message_start →
// content_block_delta… → message_stop) are best-effort — there is no native
// Anthropic SSE to forward — but they let partial-message consumers (SDKs,
// editors) receive incremental chunks regardless of provider.
//
// onActivity (nil-safe) fires once per received line so the caller's idle
// watchdog can push its deadline out. The returned bool reports whether any
// observable output (text or, with a raw sink, synthesized events) reached the
// sink — the caller uses it to decide whether a stalled attempt is safe to
// retry transparently.
func (p *OpenAIProvider) consumeStream(body io.Reader, model string, sink StreamSink, onActivity func()) (anthropic.BetaMessage, bool, error) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var text strings.Builder
	tools := map[int]*toolAccum{}
	finish := ""
	var inTok, outTok int64
	delivered := false
	reasoned := 0 // characters of reasoning seen, for the empty-reply placeholder

	// Synthesize the opening events for a single text content block. We emit a
	// message_start with a placeholder message, then a text content_block_start;
	// text deltas follow as content_block_delta. Tool-call blocks are not
	// streamed incrementally (assembled at the end), matching the shim's
	// existing non-streaming assembly of tool_use.
	msgID := "msg_" + uuid.NewString()
	started := false
	startBlocks := func() {
		if started {
			return
		}
		started = true
		if sink.OnRawEvent != nil {
			delivered = true
		}
		sink.raw(synthEvent(map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id": msgID, "type": "message", "role": "assistant",
				"model": model, "content": []any{}, "stop_reason": nil,
				"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
			},
		}))
		sink.raw(synthEvent(map[string]any{
			"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""},
		}))
	}

	sawDone := false
	var failed error
	for sc.Scan() {
		if onActivity != nil {
			onActivity() // a line arrived — reset the idle watchdog
		}
		line := strings.TrimSpace(sc.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			sawDone = true
			break
		}
		var chunk oaChunk
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if failed = chunk.streamError(data); failed != nil {
			break
		}
		if chunk.Usage != nil {
			inTok, outTok = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
		}
		for _, ch := range chunk.Choices {
			reasoned += utf8.RuneCountInString(ch.Delta.Reasoning) + utf8.RuneCountInString(ch.Delta.ReasoningContent)
			if ch.Delta.Content != "" {
				startBlocks()
				delivered = true
				text.WriteString(ch.Delta.Content)
				sink.text(ch.Delta.Content)
				sink.raw(synthEvent(map[string]any{
					"type": "content_block_delta", "index": 0,
					"delta": map[string]any{"type": "text_delta", "text": ch.Delta.Content},
				}))
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc := tools[tc.Index]
				if acc == nil {
					acc = &toolAccum{}
					tools[tc.Index] = acc
				}
				if tc.ID != "" {
					acc.id = tc.ID
				}
				if tc.Function.Name != "" {
					acc.name = tc.Function.Name
				}
				acc.args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != "" {
				finish = ch.FinishReason
			}
		}
	}
	if failed == nil {
		failed = sc.Err()
	}
	if err := failed; err != nil {
		// Hand back the text already shown so the caller can keep it in the
		// history. Tool calls are dropped: their arguments may be incomplete.
		if text.Len() == 0 {
			return anthropic.BetaMessage{}, delivered, err
		}
		partial, _ := assembleMessage(model, text.String(), nil, finish, inTok, outTok, reasoned)
		return partial, delivered, err
	}
	// A connection closed cleanly mid-reply ends the scan with no error. With
	// neither [DONE] nor a finish_reason, the reply was cut off, not finished.
	if !sawDone && finish == "" {
		return anthropic.BetaMessage{}, delivered, errIncomplete
	}

	// Close out the synthesized event sequence (only if we opened it — a
	// tool-only turn with no text never emits a text block).
	if started {
		sink.raw(synthEvent(map[string]any{"type": "content_block_stop", "index": 0}))
		sink.raw(synthEvent(map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": mapFinishReason(finish, len(tools) > 0)},
			"usage": map[string]any{"output_tokens": outTok},
		}))
		sink.raw(synthEvent(map[string]any{"type": "message_stop"}))
	}

	msg, err := assembleMessage(model, text.String(), tools, finish, inTok, outTok, reasoned)
	return msg, delivered, err
}

// synthEvent builds a BetaRawMessageStreamEventUnion from a payload map by
// marshaling then unmarshaling it, which populates the union's JSON.raw so
// downstream RawJSON() (used by the partial-message emitter) works.
func synthEvent(payload map[string]any) anthropic.BetaRawMessageStreamEventUnion {
	var ev anthropic.BetaRawMessageStreamEventUnion
	b, _ := json.Marshal(payload)
	_ = ev.UnmarshalJSON(b)
	return ev
}

// assembleMessage builds an anthropic.BetaMessage from the accumulated stream
// by constructing the Messages-API JSON and unmarshaling it (robustly handles
// the content-block union types).
//
// reasoned is how much reasoning the model streamed. It only changes the
// placeholder for an empty reply: a reasoning model that spends its whole
// output budget thinking answers with nothing, and "no content" alone reads
// as a server fault rather than as the budget it is (measured: gpt-oss-20b at
// max_tokens=50 returned content null, finish_reason length, and a paragraph
// of reasoning).
func assembleMessage(model, text string, tools map[int]*toolAccum, finish string, inTok, outTok int64, reasoned int) (anthropic.BetaMessage, error) {
	var content []map[string]any
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	// A refusal / empty response (the model returned no text AND no tool calls)
	// otherwise marshals to "content": null, which the Anthropic API later
	// rejects on resume ("messages.<i>.content: Field required"). Synthesize a
	// visible placeholder block so the refusal is recorded honestly, the
	// transcript stays well-formed, and the model can see what happened.
	if text == "" && len(tools) == 0 {
		reason := finish
		if reason == "" {
			reason = "empty response"
		}
		placeholder := "[Provider returned no content — finish_reason=" + reason + "]"
		if reasoned > 0 {
			placeholder = fmt.Sprintf("[Provider returned no content — the model reasoned (%d characters, not shown) and stopped before answering; finish_reason=%s]", reasoned, reason)
		}
		content = append(content, map[string]any{"type": "text", "text": placeholder})
	}
	// Emit tool_use blocks in ascending index order.
	idxs := make([]int, 0, len(tools))
	for i := range tools {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	for _, i := range idxs {
		t := tools[i]
		var input any = map[string]any{}
		if s := strings.TrimSpace(t.args.String()); s != "" {
			_ = json.Unmarshal([]byte(s), &input) // tolerate malformed; leave {}
		}
		id := t.id
		if id == "" {
			id = "toolu_" + uuid.NewString()
		}
		content = append(content, map[string]any{
			"type":  "tool_use",
			"id":    id,
			"name":  t.name,
			"input": input,
		})
	}

	msg := map[string]any{
		"id":          "msg_" + uuid.NewString(),
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"content":     content,
		"stop_reason": mapFinishReason(finish, len(tools) > 0),
		"usage": map[string]any{
			"input_tokens":  inTok,
			"output_tokens": outTok,
		},
	}

	raw, _ := json.Marshal(msg)
	var out anthropic.BetaMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}

// mapFinishReason maps an OpenAI finish_reason to an Anthropic stop_reason.
func mapFinishReason(finish string, hasTools bool) string {
	switch finish {
	case "tool_calls":
		return "tool_use"
	case "length":
		return "max_tokens"
	case "stop":
		return "end_turn"
	default:
		if hasTools {
			return "tool_use"
		}
		return "end_turn"
	}
}
