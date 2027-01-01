package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/greenthread-ai/klaudia/pkg/permission"
	tools "github.com/greenthread-ai/klaudia/pkg/tool"
)

// usageTurn is a finished text turn reporting the given usage.
func usageTurn(t *testing.T, text string, in, cacheRead, cacheWrite, out int) anthropic.BetaMessage {
	t.Helper()
	body, _ := json.Marshal(text)
	raw := fmt.Sprintf(`{"role":"assistant","stop_reason":"end_turn",
		"content":[{"type":"text","text":%s}],
		"usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"output_tokens":%d}}`,
		body, in, cacheRead, cacheWrite, out)
	var m anthropic.BetaMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A finished sub-agent is counted in the ledger of the turn that started it:
// its whole prompt side, the cached part of it, and its output.
func TestSpawnRecordsSubagentSpend(t *testing.T) {
	dir, _ := fixtureFile(t)
	provider := &recordingProvider{turns: []anthropic.BetaMessage{usageTurn(t, "found it", 100, 50, 10, 20)}}
	ledger := &spendLedger{}
	if _, err := readOnlySpawner(t, provider, dir, 0).Spawn(withSpendLedger(context.Background(), ledger), "Explore", "look", nil); err != nil {
		t.Fatal(err)
	}
	want := SubagentSpend{Count: 1, InputTokens: 160, CacheReadTokens: 50, OutputTokens: 20}
	if got := ledger.total(); got != want {
		t.Errorf("spend = %+v, want %+v", got, want)
	}
}

// A sub-agent's own sub-agents are in its share.
func TestSpendOfIncludesNestedSubagents(t *testing.T) {
	res := Result{InputTokens: 10, CacheReadInputTokens: 5, OutputTokens: 2,
		Subagents: SubagentSpend{Count: 2, InputTokens: 100, CacheReadTokens: 40, OutputTokens: 8}}
	want := SubagentSpend{Count: 3, InputTokens: 115, CacheReadTokens: 45, OutputTokens: 10}
	if got := spendOf(res); got != want {
		t.Errorf("spendOf = %+v, want %+v", got, want)
	}
}

// spendTool stands in for the Agent tool: a foreground "sub-agent" reports
// from the dispatch context, a background one from the run's context, which
// comes from the runner and not from the turn.
type spendTool struct{ background bool }

func (*spendTool) Name() string                                { return "Spend" }
func (*spendTool) Description(context.Context) (string, error) { return "spends", nil }
func (*spendTool) InputSchema() json.RawMessage                { return json.RawMessage(`{"type":"object"}`) }
func (*spendTool) ValidateInput(json.RawMessage) error         { return nil }
func (*spendTool) PermissionRequest(json.RawMessage) permission.PermissionRequest {
	return permission.PermissionRequest{}
}
func (*spendTool) CheckPermissions(permission.Context, permission.PermissionRequest) permission.Decision {
	return permission.Decision{Behavior: permission.Allow}
}
func (s *spendTool) Execute(ctx context.Context, tctx tools.Context, _ json.RawMessage) ([]tools.Result, error) {
	child := Result{InputTokens: 1000, OutputTokens: 100}
	if s.background {
		tctx.Background.Start("bg", func(ctx context.Context, _ func(string)) (string, error) {
			recordSubagentSpend(ctx, child)
			return "ok", nil
		})
	} else {
		recordSubagentSpend(ctx, child)
	}
	return []tools.Result{{Content: "ok"}}, nil
}

// Result.Subagents adds up foreground and (awaited) background sub-agents.
func TestResultCarriesTheTurnsSubagentSpend(t *testing.T) {
	for _, background := range []bool{false, true} {
		provider := &syncProvider{turns: []anthropic.BetaMessage{
			toolUseTurn(t, "t1", "Spend", map[string]any{}),
			toolUseTurn(t, "t2", "Spend", map[string]any{}),
			textTurn(t, "done"),
		}}
		opts := Options{Prompt: "go", Permission: bypassPerm()}
		if background {
			opts.Background = NewBackground(context.Background(), nil)
			opts.AwaitBackground = always
		}
		res, err := New(provider, tools.NewRegistry(&spendTool{background: background})).Run(context.Background(), opts, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := SubagentSpend{Count: 2, InputTokens: 2000, OutputTokens: 200}
		if res.Subagents != want {
			t.Errorf("background=%v: Subagents = %+v, want %+v", background, res.Subagents, want)
		}
	}
}
