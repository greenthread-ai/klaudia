package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

// A tool with no arguments must still send an input_schema. MCP servers
// describe one as {"type":"object"} or {}; with no properties the param was
// the SDK's zero value, input_schema was dropped from the tool, and the API
// refused every request in the session.
func TestInputSchemaNoArguments(t *testing.T) {
	for _, raw := range []string{`{"type":"object"}`, `{}`, `{"type":"object","properties":{}}`} {
		tp := anthropic.BetaToolParam{Name: "memory_stats", InputSchema: inputSchemaParam(json.RawMessage(raw))}
		b, _ := json.Marshal(anthropic.BetaToolUnionParam{OfTool: &tp})
		if want := `"input_schema":{"properties":{},"type":"object"}`; !strings.Contains(string(b), want) {
			t.Errorf("%s: input_schema missing or wrong:\n got %s\nwant it to contain %s", raw, b, want)
		}
	}
}

// A Pydantic/zod-style schema keeps its $defs, so "$ref" resolves; a built-in
// tool's schema (additionalProperties, no $defs) is sent exactly as before.
func TestInputSchemaKeepsDefinitions(t *testing.T) {
	mcp := json.RawMessage(`{"type":"object","properties":{"item":{"$ref":"#/$defs/Item"}},"required":["item"],
		"$defs":{"Item":{"type":"object","properties":{"id":{"type":"string"}}}},"title":"Args"}`)
	b, _ := json.Marshal(inputSchemaParam(mcp))
	if !strings.Contains(string(b), `"$defs"`) || !strings.Contains(string(b), `"#/$defs/Item"`) {
		t.Errorf("definitions dropped: %s", b)
	}
	if strings.Contains(string(b), `"title"`) {
		t.Errorf("non-structural keys should not be forwarded: %s", b)
	}

	builtin := json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}`)
	b, _ = json.Marshal(inputSchemaParam(builtin))
	if got, want := string(b), `{"properties":{"path":{"type":"string"}},"required":["path"],"type":"object"}`; got != want {
		t.Errorf("built-in schema changed:\n got %s\nwant %s", got, want)
	}
}
