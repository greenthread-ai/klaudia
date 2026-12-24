// Package compaction manages conversation length to stay within the model's
// context window, mirroring the JS two-stage scheme (docs/compaction.md):
//
//   - Microcompact: fast, local, no model call. Elides old tool results when
//     they dominate the context.
//   - Autocompact: model-based summarization when nearing the window limit.
//
// Token counts here are estimates (the JS uses a real tokenizer); they are
// close enough to drive the same thresholds.
package compaction

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go"
)

// Microcompact constants (05-app-core.js).
const (
	KeepLastNResults         = 3
	ToolResultTokenThreshold = 40000
	MinTokensToSave          = 20000
	EstimatedTokensPerImage  = 2000
)

// Autocompact threshold offsets (05-app-core.js calculateTokenThresholds).
const (
	MaxReservedTokens   = 20000
	CompactBufferTokens = 13000
	BlockingLimitOffset = 3000
)

// DefaultContextWindow is the assumed window when the model's is unknown.
const DefaultContextWindow = 200000

// Spiller writes an elided tool result somewhere durable and returns a path
// the model can read. It is injected rather than imported so this package
// stays dependency-free; the agent loop supplies the same on-disk spill the
// per-result cap uses. A nil Spiller means "nowhere to put it", and the
// placeholder then promises no file.
type Spiller func(content string) (path string, ok bool)

// elidedPreviewBytes is how much of the original result survives in the
// placeholder. Enough to identify which call it was — a grep's first match, a
// test run's first line — and not enough to matter against what is saved.
const elidedPreviewBytes = 120

// elidedPlaceholder builds the text that replaces an old tool result.
//
// It used to be a single fixed string, which saved the most tokens possible
// and told the model nothing: three elided results were indistinguishable
// from each other, and there was no way to recover any of them. A result the
// model cannot identify is one it must either re-run or reason without. The
// first line and a path cost a few dozen tokens against the thousands this
// reclaims.
func elidedPlaceholder(content, path string) string {
	var b strings.Builder
	b.WriteString(elidedMarker)
	if n := len(content); n > 0 {
		fmt.Fprintf(&b, "; %d bytes", n)
	}
	if p := firstLine(content, elidedPreviewBytes); p != "" {
		b.WriteString("; began: ")
		b.WriteString(p)
	}
	if path != "" {
		b.WriteString("; full text: ")
		b.WriteString(path)
	}
	b.WriteString("]")
	return b.String()
}

// firstLine returns the first non-empty line of s, truncated to max bytes on a
// rune boundary.
func firstLine(s string, max int) string {
	for _, ln := range strings.SplitN(s, "\n", 4) {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if len(ln) > max {
			ln = ln[:max]
			for len(ln) > 0 && !utf8.ValidString(ln) {
				ln = ln[:len(ln)-1]
			}
			ln += "…"
		}
		return ln
	}
	return ""
}

// EstimateTokens approximates the token count of a message list. Text is
// charged at ~4 chars/token; images/documents at a flat per-item estimate.
func EstimateTokens(messages []anthropic.BetaMessageParam) int {
	total := 0
	for _, m := range messages {
		for _, b := range m.Content {
			total += blockTokens(b)
		}
	}
	return total
}

func blockTokens(b anthropic.BetaContentBlockParamUnion) int {
	switch {
	case b.OfText != nil:
		return CharTokens(b.OfText.Text)
	case b.OfToolUse != nil:
		// Rough: the serialized input.
		return CharTokens(b.OfToolUse.Name) + 50
	case b.OfToolResult != nil:
		return toolResultTokens(b.OfToolResult)
	case b.OfImage != nil, b.OfDocument != nil:
		return EstimatedTokensPerImage
	case b.OfThinking != nil:
		return CharTokens(b.OfThinking.Thinking)
	default:
		return 0
	}
}

func toolResultTokens(tr *anthropic.BetaToolResultBlockParam) int {
	n := 0
	for _, c := range tr.Content {
		if c.OfText != nil {
			n += CharTokens(c.OfText.Text)
		} else {
			n += EstimatedTokensPerImage
		}
	}
	return n
}

// CharTokens is the estimate EstimateTokens charges text at, about four
// characters a token. Exported for a product estimating its own messages the
// same way.
func CharTokens(s string) int { return (len(s) + 3) / 4 }

// Result reports what a microcompact pass did.
type Result struct {
	Compacted   bool
	TokensSaved int
	ElidedCount int
}

// Microcompact elides the content of tool results older than the most recent
// lim.KeepLast, but only when tool-result tokens exceed lim.Threshold and the
// savings clear lim.MinSave (LimitsFor sizes them to the model's window). It
// never calls the model. The returned slice is a new slice; inputs are not
// mutated.
//
// spill, when non-nil, receives each elided result's full text and returns a
// path named in the placeholder, so an elision is recoverable rather than a
// deletion. See Spiller.
func Microcompact(messages []anthropic.BetaMessageParam, lim Limits, spill Spiller) ([]anthropic.BetaMessageParam, Result) {
	r := &sdkResults{in: messages}
	for mi, m := range messages {
		for bi, blk := range m.Content {
			if blk.OfToolResult != nil {
				r.locs = append(r.locs, [2]int{mi, bi})
			}
		}
	}
	res := MicrocompactResults(r, lim, spill)
	if r.out == nil {
		return messages, res
	}
	return r.out, res
}

// sdkResults is ToolResults over the SDK's message list. Replace copies the
// list, and each message it touches, the first time: the input is never
// changed.
type sdkResults struct {
	in, out []anthropic.BetaMessageParam
	locs    [][2]int // tool_result blocks, as (message, block)
	touched map[int]bool
}

func (r *sdkResults) Len() int { return len(r.locs) }

func (r *sdkResults) block(i int) *anthropic.BetaToolResultBlockParam {
	l := r.locs[i]
	return r.in[l[0]].Content[l[1]].OfToolResult
}

func (r *sdkResults) Text(i int) string { return toolResultText(r.block(i)) }

func (r *sdkResults) Tokens(i int) int { return toolResultTokens(r.block(i)) }

func (r *sdkResults) Replace(i int, text string) {
	if r.out == nil {
		r.out = make([]anthropic.BetaMessageParam, len(r.in))
		copy(r.out, r.in)
		r.touched = map[int]bool{}
	}
	l := r.locs[i]
	if !r.touched[l[0]] {
		nc := make([]anthropic.BetaContentBlockParamUnion, len(r.in[l[0]].Content))
		copy(nc, r.in[l[0]].Content)
		r.out[l[0]].Content = nc
		r.touched[l[0]] = true
	}
	orig := r.block(i)
	r.out[l[0]].Content[l[1]] = anthropic.NewBetaToolResultBlock(orig.ToolUseID, text, orig.IsError.Or(false))
}

// spillPathAllowance stands in for a spill path when pricing a placeholder
// before anything is spilled. Its length is what matters: a little longer than
// a real ~/.klaudia/outputs/elided-<n>.log path, so the floor errs towards no.
var spillPathAllowance = strings.Repeat("x", 80)

// elidedMarker opens every placeholder elidedPlaceholder builds, old and new.
const elidedMarker = "[Old tool result elided to save context"

// toolResultText concatenates the text blocks of a tool result. Images carry
// no text and are not recoverable through a spill file, so they are skipped.
func toolResultText(tr *anthropic.BetaToolResultBlockParam) string {
	var b strings.Builder
	for _, c := range tr.Content {
		if c.OfText != nil {
			b.WriteString(c.OfText.Text)
		}
	}
	return b.String()
}

// Thresholds holds the computed autocompact thresholds for a context window.
type Thresholds struct {
	EffectiveWindow  int
	CompactThreshold int // autocompact triggers above this
	BlockingLimit    int // hard stop
}

// ComputeThresholds mirrors calculateTokenThresholds (05-app-core.js:117395),
// with floors for small windows. The offsets are fixed sizes chosen for 200k;
// taken from a window under about 33k they left a compact threshold below
// zero, so every turn asked for a summary, an empty conversation included.
// Compaction now never triggers below half the window. The floors take over
// at 66k (compact), 60k (effective) and 57.5k (blocking); from 66k up the
// figures are what they always were.
func ComputeThresholds(contextWindow int) Thresholds {
	if contextWindow <= 0 {
		contextWindow = DefaultContextWindow
	}
	eff := contextWindow - MaxReservedTokens
	return Thresholds{
		EffectiveWindow:  max(eff, contextWindow*2/3),
		CompactThreshold: max(eff-CompactBufferTokens, contextWindow/2),
		BlockingLimit:    max(eff-BlockingLimitOffset, contextWindow*3/5),
	}
}

// ShouldAutocompact reports whether the token count has crossed the compact
// threshold for the given context window.
func ShouldAutocompact(tokenCount, contextWindow int) bool {
	return tokenCount > ComputeThresholds(contextWindow).CompactThreshold
}

// Calibration corrects the local estimate against what the API actually
// charged for the request.
//
// EstimateTokens only sees the message list, at ~4 chars/token. A real request
// also carries the system prompt, the project instructions and every tool's
// JSON schema, and code tokenises closer to 3 chars/token — so the estimate
// runs low, and in a large window it runs low by more than the safety buffer.
// That is how a 1M-token session reached "prompt is too long: 1000464 tokens >
// 1000000 maximum" with the 967k autocompact threshold never tripping.
//
// Every response reports the true input size, so after one turn we know the
// ratio between estimate and reality and can scale subsequent estimates by it.
// The ratio only ever grows: a turn whose cache made the reported figure look
// small must not talk us out of a correction we have already earned.
type Calibration struct {
	ratio float64
}

// maxCalibrationRatio bounds the correction, so one anomalous turn (a giant
// image, a pathological schema) cannot make every later estimate absurd.
const maxCalibrationRatio = 4.0

// Observe records an estimate and the reported input tokens for the same
// request. Zero or negative values are ignored.
func (c *Calibration) Observe(estimated, reported int) {
	if estimated <= 0 || reported <= 0 {
		return
	}
	r := float64(reported) / float64(estimated)
	if r > maxCalibrationRatio {
		r = maxCalibrationRatio
	}
	if r > c.ratio {
		c.ratio = r
	}
}

// Scale applies the correction. Before any observation it returns the estimate
// unchanged, so behaviour on turn one is what it always was.
func (c *Calibration) Scale(estimate int) int {
	if c.ratio <= 1 {
		return estimate
	}
	return int(float64(estimate) * c.ratio)
}

// Ratio reports the current correction factor (1 when uncalibrated), for
// diagnostics.
func (c *Calibration) Ratio() float64 {
	if c.ratio <= 1 {
		return 1
	}
	return c.ratio
}
