package api

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

func TestTranslateRequest(t *testing.T) {
	p := NewOpenAIProvider("https://x/v1", "k", nil, Tuning{})
	params := anthropic.BetaMessageNewParams{
		Model:     "openai/gpt-5.5",
		MaxTokens: 1024,
		System:    []anthropic.BetaTextBlockParam{{Text: "be terse"}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("hello")),
		},
		Tools: []anthropic.BetaToolUnionParam{
			{OfTool: &anthropic.BetaToolParam{
				Name:        "Read",
				Description: anthropic.String("read a file"),
				InputSchema: anthropic.BetaToolInputSchemaParam{
					Properties: map[string]any{"file_path": map[string]any{"type": "string"}},
					Required:   []string{"file_path"},
				},
			}},
			// A server-side web tool must be dropped (no input_schema).
			{OfWebSearchTool20250305: &anthropic.BetaWebSearchTool20250305Param{}},
		},
	}

	req, err := p.translateRequest(params)
	if err != nil {
		t.Fatal(err)
	}
	if req.Model != "openai/gpt-5.5" || !req.Stream || req.MaxCompletionTokens != 1024 {
		t.Errorf("bad scalar fields: %+v", req)
	}
	if len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Role != "user" {
		t.Fatalf("messages = %+v", req.Messages)
	}
	if req.Messages[1].Content != "hello" {
		t.Errorf("user content = %q", req.Messages[1].Content)
	}
	if len(req.Tools) != 1 || req.Tools[0].Function.Name != "Read" {
		t.Errorf("expected only the custom Read tool, got %+v", req.Tools)
	}
}

func TestTranslateToolResultMessage(t *testing.T) {
	// An assistant tool_use followed by a user tool_result must become an
	// assistant message with tool_calls and a role:"tool" message.
	id := "toolu_1"
	assistant := anthropic.BetaMessageParam{
		Role:    anthropic.BetaMessageParamRoleAssistant,
		Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaToolUseBlock(id, map[string]any{"file_path": "/x"}, "Read")},
	}
	toolRes := anthropic.NewBetaUserMessage(anthropic.NewBetaToolResultBlock(id, "file contents", false))

	p := NewOpenAIProvider("https://x/v1", "k", nil, Tuning{})
	req, err := p.translateRequest(anthropic.BetaMessageNewParams{
		Model:    "m",
		Messages: []anthropic.BetaMessageParam{assistant, toolRes},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(req.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d: %+v", len(req.Messages), req.Messages)
	}
	if req.Messages[0].Role != "assistant" || len(req.Messages[0].ToolCalls) != 1 ||
		req.Messages[0].ToolCalls[0].Function.Name != "Read" {
		t.Errorf("assistant tool_calls wrong: %+v", req.Messages[0])
	}
	if req.Messages[1].Role != "tool" || req.Messages[1].ToolCallID != id {
		t.Fatalf("tool result message wrong: %+v", req.Messages[1])
	}
	content, ok := req.Messages[1].Content.(string)
	if !ok || !strings.Contains(content, "file contents") {
		t.Errorf("tool result content = %#v", req.Messages[1].Content)
	}
}

func TestTranslateToolResultImages(t *testing.T) {
	id := "toolu_img"
	assistant := anthropic.BetaMessageParam{
		Role:    anthropic.BetaMessageParamRoleAssistant,
		Content: []anthropic.BetaContentBlockParamUnion{anthropic.NewBetaToolUseBlock(id, map[string]any{"file_path": "/x.png"}, "Read")},
	}
	toolRes := anthropic.BetaMessageParam{
		Role: anthropic.BetaMessageParamRoleUser,
		Content: []anthropic.BetaContentBlockParamUnion{{
			OfToolResult: &anthropic.BetaToolResultBlockParam{
				ToolUseID: id,
				Content: []anthropic.BetaToolResultBlockParamContentUnion{
					{OfText: &anthropic.BetaTextBlockParam{Text: "[image: /x.png]"}},
					{OfImage: &anthropic.BetaImageBlockParam{Source: anthropic.BetaImageBlockParamSourceUnion{
						OfBase64: &anthropic.BetaBase64ImageSourceParam{MediaType: anthropic.BetaBase64ImageSourceMediaType("image/png"), Data: "abc123"},
					}}},
				},
			},
		}},
	}

	p := NewOpenAIProvider("https://x/v1", "k", nil, Tuning{})
	req, err := p.translateRequest(anthropic.BetaMessageNewParams{
		Model:    "m",
		Messages: []anthropic.BetaMessageParam{assistant, toolRes},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Text only in the tool message; the image in a user message after it.
	if tool := req.Messages[1]; tool.Role != "tool" || tool.Content != "[image: /x.png]" {
		t.Errorf("tool message = %+v", tool)
	}
	if len(req.Messages) != 3 || req.Messages[2].Role != "user" {
		t.Fatalf("messages = %+v, want a user message carrying the image", req.Messages)
	}
	parts, ok := req.Messages[2].Content.([]oaContentPart)
	if !ok || len(parts) != 2 || !strings.Contains(parts[0].Text, id) || parts[1].Type != "image_url" {
		t.Fatalf("parts = %+v, want a label naming the call, then the image", req.Messages[2].Content)
	}
	if parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,abc123" {
		t.Errorf("image_url = %+v", parts[1].ImageURL)
	}
}

// Two tools' images and what the user typed: both tool messages still come
// first, directly after the calls they answer.
func TestTranslateImagesKeepsToolMessagesTogether(t *testing.T) {
	img := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"x"}}`
	var m aMsg
	if err := json.Unmarshal([]byte(`{"role":"user","content":[
		{"type":"tool_result","tool_use_id":"c1","content":[`+img+`]},
		{"type":"tool_result","tool_use_id":"c2","is_error":true,"content":"denied"},
		`+img+`,{"type":"text","text":"look"}]}`), &m); err != nil {
		t.Fatal(err)
	}
	got := translateMessage(m)
	if len(got) != 3 || got[0].Role != "tool" || got[1].Role != "tool" || got[2].Role != "user" {
		t.Fatalf("messages = %+v", got)
	}
	if got[0].Content == "" || got[1].Content != "[tool error] denied" {
		t.Errorf("tool contents = %q, %q", got[0].Content, got[1].Content)
	}
	var kinds string
	for _, p := range got[2].Content.([]oaContentPart) {
		kinds += p.Type + " "
	}
	if kinds != "text image_url image_url text " {
		t.Errorf("user parts = %s", kinds)
	}
}

func TestConsumeStreamAssembles(t *testing.T) {
	// A canned OpenAI SSE stream: two text deltas, a tool call, then DONE.
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"Hello "}}]}`,
		`data: {"choices":[{"delta":{"content":"world"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"Read","arguments":"{\"file_path\""}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\"/tmp/x\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":8}}`,
		`data: [DONE]`,
	}, "\n")

	p := NewOpenAIProvider("https://x/v1", "k", nil, Tuning{})
	var streamed strings.Builder
	var rawTypes []string
	sink := StreamSink{
		OnText:     func(s string) { streamed.WriteString(s) },
		OnRawEvent: func(ev anthropic.BetaRawMessageStreamEventUnion) { rawTypes = append(rawTypes, ev.Type) },
	}
	msg, _, err := p.consumeStream(strings.NewReader(sse), "openai/gpt-5.5", sink, nil)
	if err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "Hello world" {
		t.Errorf("streamed text = %q", streamed.String())
	}
	// Synthesized partial sequence: opens with message_start + content_block_start,
	// a content_block_delta per text chunk, and closes with stop events.
	want := []string{
		"message_start", "content_block_start",
		"content_block_delta", "content_block_delta",
		"content_block_stop", "message_delta", "message_stop",
	}
	if !slices.Equal(rawTypes, want) {
		t.Errorf("raw event types = %v, want %v", rawTypes, want)
	}
	if string(msg.StopReason) != "tool_use" {
		t.Errorf("stop_reason = %q, want tool_use", msg.StopReason)
	}
	if msg.Usage.InputTokens != 12 || msg.Usage.OutputTokens != 8 {
		t.Errorf("usage = %+v", msg.Usage)
	}

	var text, toolName, filePath string
	for _, b := range msg.Content {
		switch b.Type {
		case "text":
			text = b.AsText().Text
		case "tool_use":
			tu := b.AsToolUse()
			toolName = tu.Name
			if in, ok := tu.Input.(map[string]any); ok {
				filePath, _ = in["file_path"].(string)
			}
		}
	}
	if text != "Hello world" || toolName != "Read" || filePath != "/tmp/x" {
		t.Errorf("assembled blocks wrong: text=%q tool=%q path=%q", text, toolName, filePath)
	}
}

// Found by the TUI e2e harness: an interrupted prompt and the next one share a
// user message, and the shim joined their text blocks bare.
func TestUserTextBlocksAreSeparated(t *testing.T) {
	msgs := translateMessage(aMsg{Role: "user", Content: []aBlock{
		{Type: "text", Text: "go slow"},
		{Type: "text", Text: "hello again"},
	}})
	if len(msgs) != 1 || msgs[0].Content != "go slow\n\nhello again" {
		t.Errorf("got %+v, want the two inputs separated", msgs)
	}
}

// A steering message arrives in the same user message as the tool results it
// followed. The tool messages must come first: they answer the assistant's
// tool_calls, and Chat Completions rejects anything in between.
func TestToolResultsPrecedeUserTextInTheSameMessage(t *testing.T) {
	msgs := translateMessage(aMsg{Role: "user", Content: []aBlock{
		{Type: "tool_result", ToolUseID: "call_1", Content: json.RawMessage(`"ok"`)},
		{Type: "text", Text: "also update the README"},
	}})
	if len(msgs) != 2 || msgs[0].Role != "tool" || msgs[1].Role != "user" {
		t.Fatalf("order = %+v, want tool then user", msgs)
	}
}
