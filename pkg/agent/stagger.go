package agent

import (
	"context"
	"sync"
	"time"
)

// stagger spaces out the starts of sub-agents that change files. Several set
// going at once all begin the same build together, and on a machine with no
// room to spare that is slower for every one of them (docs/swarm.md has the
// measurement). Research sub-agents build nothing and are not held.
type stagger struct {
	gap  func() time.Duration // asked at each start; nil or 0: no wait
	mu   sync.Mutex
	last time.Time // the latest start given out, which may be still to come
}

// wait holds the caller until its turn, calling waiting first if that is not
// now. Turns are given out in the order they are asked for.
func (g *stagger) wait(ctx context.Context, waiting func(time.Duration)) error {
	if g.gap == nil {
		return ctx.Err()
	}
	gap := g.gap()
	g.mu.Lock()
	now := time.Now()
	at := now
	if next := g.last.Add(gap); gap > 0 && !g.last.IsZero() && next.After(now) {
		at = next
	}
	g.last = at
	g.mu.Unlock()
	d := at.Sub(now)
	if d <= 0 {
		return ctx.Err()
	}
	waiting(d)
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WithStagger sets how far apart sub-agents that change files start, asked as
// each one does: the host knows whether the machine is busy. 0 is no wait.
func (s *Spawner) WithStagger(gap func() time.Duration) *Spawner {
	s.starts.gap = gap
	return s
}
