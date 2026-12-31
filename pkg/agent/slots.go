package agent

import (
	"context"
	"sync"
)

// How many sub-agents work at once. Every sub-agent goes through the Spawner,
// foreground or background, so the limit is held there: capping only the
// calls a turn dispatches together left background runs with no cap at all.

const (
	// DefaultParallelAgents is how many sub-agents run at once unless the host
	// says otherwise. Each is a conversation of its own, so this multiplies
	// the rate tokens are spent at and requests are sent at.
	DefaultParallelAgents = 5
	// MaxParallelAgents bounds the setting. A guess at where a provider's rate
	// limit makes more agents slower rather than faster, not a measurement.
	MaxParallelAgents = 16
)

// agentSlots is a semaphore whose size can change while it is held. Waiters
// are served in the order they arrived.
type agentSlots struct {
	mu      sync.Mutex
	limit   int
	inUse   int
	waiters []chan struct{}
}

func newAgentSlots(limit int) *agentSlots {
	s := &agentSlots{}
	s.setLimit(limit)
	return s
}

// setLimit resizes; n is clamped to 1..MaxParallelAgents. Lowering it stops
// nothing that is running: the next one starts once enough have finished.
func (s *agentSlots) setLimit(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit = min(max(n, 1), MaxParallelAgents)
	s.wake()
}

func (s *agentSlots) current() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

// wake hands free slots to waiters. s.mu is held.
func (s *agentSlots) wake() {
	for s.inUse < s.limit && len(s.waiters) > 0 {
		s.inUse++
		close(s.waiters[0])
		s.waiters = s.waiters[1:]
	}
}

// acquire takes a slot, calling waiting first if there is none free. It
// returns ctx's error if that ends before a slot does.
func (s *agentSlots) acquire(ctx context.Context, waiting func(limit int)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.inUse < s.limit && len(s.waiters) == 0 {
		s.inUse++
		s.mu.Unlock()
		return nil
	}
	ready, limit := make(chan struct{}), s.limit
	s.waiters = append(s.waiters, ready)
	s.mu.Unlock()
	if waiting != nil {
		waiting(limit)
	}
	select {
	case <-ready:
		return nil
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, w := range s.waiters {
		if w == ready {
			s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
			return ctx.Err()
		}
	}
	// Handed a slot as the context ended: pass it on.
	s.inUse--
	s.wake()
	return ctx.Err()
}

func (s *agentSlots) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inUse--
	s.wake()
}

// SetParallel changes how many sub-agents run at once, from now on.
func (s *Spawner) SetParallel(n int) { s.slots.setLimit(n) }

// Parallel is how many sub-agents may run at once.
func (s *Spawner) Parallel() int { return s.slots.current() }
