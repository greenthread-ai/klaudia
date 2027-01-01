package goal

import (
	"testing"

	"github.com/greenthread-ai/klaudia/pkg/agent"
)

func TestCostOf(t *testing.T) {
	res := agent.Result{
		InputTokens: 60_000, CacheCreationInputTokens: 10_000, CacheReadInputTokens: 150_000, OutputTokens: 9_000,
		Subagents: agent.SubagentSpend{Count: 4, InputTokens: 1_200_000, CacheReadTokens: 980_000, OutputTokens: 41_000},
	}
	want := Cost{
		Subagents: 4, InputTokens: 220_000, CacheReadTokens: 980_000, OutputTokens: 41_000,
		MainInput: 70_000, MainCacheRead: 150_000, MainOutput: 9_000,
	}
	if got := CostOf(res); got != want {
		t.Fatalf("CostOf = %+v, want %+v", got, want)
	}
	if got := RoundCost(3, CostOf(res)); got != "round 3 · 4 sub-agents · 1.2M in (980k cached) · 41k out · main 220k in (150k cached) · 9k out" {
		t.Errorf("RoundCost = %q", got)
	}
}
