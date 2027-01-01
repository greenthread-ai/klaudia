package agent

import (
	"context"
	"sync"
)

// SubagentSpend is what the sub-agents a turn started cost: how many ran and
// the tokens they used, their own sub-agents included. InputTokens is the
// whole prompt side (uncached, cache reads and cache writes); CacheReadTokens
// is the part of it served from the cache.
//
// It is counted in the loop, not in a frontend, so every frontend reports the
// same figure for a round (docs/swarm.md, "What a round cost").
type SubagentSpend struct {
	Count           int
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
}

// Add returns s plus o.
func (s SubagentSpend) Add(o SubagentSpend) SubagentSpend {
	return SubagentSpend{
		Count:           s.Count + o.Count,
		InputTokens:     s.InputTokens + o.InputTokens,
		CacheReadTokens: s.CacheReadTokens + o.CacheReadTokens,
		OutputTokens:    s.OutputTokens + o.OutputTokens,
	}
}

// spendOf is one finished sub-agent's share: its own usage plus its
// sub-agents'.
func spendOf(res Result) SubagentSpend {
	own := SubagentSpend{
		Count:           1,
		InputTokens:     res.InputTokens + res.CacheReadInputTokens + res.CacheCreationInputTokens,
		CacheReadTokens: res.CacheReadInputTokens,
		OutputTokens:    res.OutputTokens,
	}
	return own.Add(res.Subagents)
}

// spendLedger collects a turn's sub-agent spend. Background sub-agents add to
// it from their own goroutines, hence the lock.
type spendLedger struct {
	mu sync.Mutex
	s  SubagentSpend
}

func (l *spendLedger) add(s SubagentSpend) {
	l.mu.Lock()
	l.s = l.s.Add(s)
	l.mu.Unlock()
}

func (l *spendLedger) total() SubagentSpend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.s
}

type spendKey struct{}

func withSpendLedger(ctx context.Context, l *spendLedger) context.Context {
	return context.WithValue(ctx, spendKey{}, l)
}

// recordSubagentSpend adds a finished sub-agent's result to the ledger of the
// turn that started it, if there is one.
func recordSubagentSpend(ctx context.Context, res Result) {
	if l, _ := ctx.Value(spendKey{}).(*spendLedger); l != nil {
		l.add(spendOf(res))
	}
}

// turnBackground is the background runner a turn hands its tools: the
// caller's runner (or the turn's claim on it), with each run's context
// carrying the turn's ledger, because background runs take their context from
// the runner and not from the turn.
type turnBackground struct {
	inner interface {
		Start(label string, work func(ctx context.Context, progress func(string)) (string, error)) string
	}
	ledger *spendLedger
}

func (t turnBackground) Start(label string, work func(ctx context.Context, progress func(string)) (string, error)) string {
	return t.inner.Start(label, func(ctx context.Context, progress func(string)) (string, error) {
		return work(withSpendLedger(ctx, t.ledger), progress)
	})
}

// Stop passes through to the runner underneath, when it can stop a run, so
// wrapping it for the ledger does not take tool.BackgroundStopper away.
func (t turnBackground) Stop(id string) bool {
	if s, ok := t.inner.(interface{ Stop(id string) bool }); ok {
		return s.Stop(id)
	}
	return false
}
