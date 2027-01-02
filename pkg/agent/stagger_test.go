package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestStaggerSpacesStarts(t *testing.T) {
	const gap = 60 * time.Millisecond
	g := &stagger{gap: func() time.Duration { return gap }}
	begin := time.Now()
	var mu sync.Mutex
	var last time.Duration
	told := 0
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := g.wait(context.Background(), func(time.Duration) { mu.Lock(); told++; mu.Unlock() }); err != nil {
				t.Error(err)
			}
			mu.Lock()
			last = max(last, time.Since(begin))
			mu.Unlock()
		})
	}
	wg.Wait()
	if last < 3*gap || told != 3 {
		t.Errorf("the last of 4 started after %v with %d told to wait; want %v and 3", last, told, 3*gap)
	}

	// On a machine with room, nobody waits.
	g = &stagger{gap: func() time.Duration { return 0 }}
	for range 3 {
		if err := g.wait(context.Background(), func(time.Duration) { t.Error("held back with no gap") }); err != nil {
			t.Error(err)
		}
	}

	g = &stagger{gap: func() time.Duration { return time.Hour }}
	_ = g.wait(context.Background(), nil) // the first goes at once
	ctx, cancel := context.WithCancel(context.Background())
	if err := g.wait(ctx, func(time.Duration) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped sub-agent kept its place: %v", err)
	}
}
