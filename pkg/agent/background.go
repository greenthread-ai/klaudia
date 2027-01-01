package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Background runs sub-agents past the turn that started them — the Agent
// tool's run_in_background — and tells its owner when each one finishes.
//
// It implements tools.BackgroundRunner and is frontend-neutral: the owner
// supplies ctx (a session's lifetime, so interrupting a turn does not kill a
// research task the user asked for) and onDone (how a result reaches the
// model — the TUI queues it as a steering message, or starts a turn when
// idle). Everything it knows is in List, for whatever shows running work.
type Background struct {
	ctx    context.Context
	onDone func(BackgroundTask)

	mu    sync.Mutex
	seq   int
	tasks []*bgTask
}

// BackgroundTask is a snapshot of one background run.
type BackgroundTask struct {
	ID      string
	Label   string // "Explore: survey the MCP code"
	Started time.Time
	Ended   time.Time // zero while running
	Running bool
	Last    string // the most recent progress line
	// LastAt is when progress was last reported (Started until the first).
	// A sub-agent waiting on one long call or command says nothing for a
	// while; how long is for whoever is watching to judge.
	LastAt time.Time
	// Tokens is the sub-agent's total so far (subagentusage.go).
	Tokens int64
	Result string
	Err    error
	// Delivered says the turn that started the task has already put its
	// Notice in front of the model (BackgroundClaim): the owner's onDone is
	// told so it can show the task finished, and must not deliver it again.
	Delivered bool
	// Changed are the files the sub-agent changed in the caller's working
	// tree, as DataSubagentChanged carries them for a foreground one; empty
	// when it changed nothing.
	Changed []string
}

type bgTask struct {
	BackgroundTask
	cancel context.CancelFunc
	claim  *BackgroundClaim // nil unless a turn is waiting for it
}

// NewBackground returns a runner whose work lives as long as ctx. onDone is
// called once per task, from the task's goroutine, after it has finished.
func NewBackground(ctx context.Context, onDone func(BackgroundTask)) *Background {
	return &Background{ctx: ctx, onDone: onDone}
}

// Start runs work and returns its id ("agent_1", …) at once.
func (b *Background) Start(label string, work func(ctx context.Context, progress func(string)) (string, error)) string {
	return b.start(label, work, nil)
}

func (b *Background) start(label string, work func(ctx context.Context, progress func(string)) (string, error), claim *BackgroundClaim) string {
	ctx, cancel := context.WithCancel(b.ctx)
	b.mu.Lock()
	b.seq++
	t := &bgTask{BackgroundTask: BackgroundTask{
		ID: fmt.Sprintf("agent_%d", b.seq), Label: label, Started: time.Now(), Running: true,
	}, cancel: cancel}
	t.LastAt = t.Started
	b.tasks = append(b.tasks, t)
	if claim != nil && !claim.released {
		t.claim = claim
		claim.running++
	}
	b.mu.Unlock()

	go func() {
		// What its sub-agent changes in the caller's tree rides on the task
		// (Changed), the background counterpart of DataSubagentChanged.
		changes := &changeSink{}
		defer cancel()
		ctx := withUsageSink(withChangeSink(ctx, changes), func(total int64) {
			b.mu.Lock()
			t.Tokens = total
			b.mu.Unlock()
		})
		result, err := work(ctx, func(line string) {
			b.mu.Lock()
			t.Last, t.LastAt = line, time.Now()
			b.mu.Unlock()
		})
		b.mu.Lock()
		t.Running, t.Ended, t.Result, t.Err = false, time.Now(), result, err
		t.Changed = changes.list()
		if err == nil && ctx.Err() != nil {
			t.Err = ctx.Err() // stopped, though the work returned cleanly
		}
		snap := t.BackgroundTask
		// Who hears about it is decided here, under the lock, so a turn that
		// is releasing its claim and a task that is finishing cannot both
		// deliver it, or neither.
		claimed := t.claim != nil
		if claimed {
			c := t.claim
			t.claim = nil
			c.running--
			c.done = append(c.done, snap)
			c.signal()
		}
		b.mu.Unlock()
		if !claimed && b.onDone != nil {
			b.onDone(snap)
		}
	}()
	return t.ID
}

// BackgroundClaim is a turn's hold on the background runs it starts. While
// the claim is held, a run that finishes is kept for the turn (Take) instead
// of going to the owner's onDone, so its result reaches the model inside the
// turn that asked for it; waitFor blocks until none are left running. Release
// gives everything still outstanding back to the owner's route, as if there
// had been no claim — which is what a turn that is stopped must do, since
// nothing of it is left to hear the result.
//
// It is what lets a goal round wait for the sub-agents it split its steps
// between (docs/swarm.md): without it a round ended while they were still
// changing files, and the next round started on a tree half-way through.
type BackgroundClaim struct {
	b        *Background
	running  int              // claimed tasks still going; guarded by b.mu
	done     []BackgroundTask // finished, not yet taken; guarded by b.mu
	released bool             // guarded by b.mu
	wake     chan struct{}
	// announced is the last waiting notice awaitClaimed emitted, so going
	// back to the wait with the same runs going does not repeat it. Only
	// the turn's own goroutine touches it.
	announced string
}

// Claim starts a hold on the runs started through it.
func (b *Background) Claim() *BackgroundClaim {
	return &BackgroundClaim{b: b, wake: make(chan struct{}, 1)}
}

// signal wakes a waitFor; called with b.mu held.
func (c *BackgroundClaim) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Start runs work on the claim's runner, held by the claim. It implements
// tools.BackgroundRunner.
func (c *BackgroundClaim) Start(label string, work func(ctx context.Context, progress func(string)) (string, error)) string {
	return c.b.start(label, work, c)
}

// Running returns the ids of the claimed runs still going, oldest first.
func (c *BackgroundClaim) Running() []string {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	var ids []string
	for _, t := range c.b.tasks {
		if t.claim == c {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// Take returns the claimed runs that have finished since the last Take,
// marked Delivered. The owner's onDone is called for each (Delivered set), so
// whatever shows running work can show them finished; delivering them to the
// model is the caller's job.
func (c *BackgroundClaim) Take() []BackgroundTask {
	c.b.mu.Lock()
	out := c.done
	c.done = nil
	c.b.mu.Unlock()
	for i := range out {
		out[i].Delivered = true
		if c.b.onDone != nil {
			c.b.onDone(out[i])
		}
	}
	return out
}

// waitFor blocks until no claimed run is still going (idle), d has passed, or
// ctx ends (its error). The one wait on a claim: the loop calls it in slices
// of awaitPoll so that it can look for something the user sent in between.
func (c *BackgroundClaim) waitFor(ctx context.Context, d time.Duration) (idle bool, err error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		c.b.mu.Lock()
		n := c.running
		c.b.mu.Unlock()
		if n == 0 {
			return true, nil
		}
		select {
		case <-c.wake:
		case <-timer.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// waitReady blocks until a claimed run has finished and not been taken, no
// claimed run is still going (ready, either way), d has passed, or ctx ends
// (its error). It is the round's wait: each result is handed over as it
// lands, rather than after the last of its siblings.
func (c *BackgroundClaim) waitReady(ctx context.Context, d time.Duration) (ready bool, err error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		c.b.mu.Lock()
		ready := c.running == 0 || len(c.done) > 0
		c.b.mu.Unlock()
		if ready {
			return true, nil
		}
		select {
		case <-c.wake:
		case <-timer.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// Stop cancels a running task of the claim's runner by id, as Background.Stop
// does: a claimed one still reports to the claim, status "stopped" with what
// it had, so the round that is waiting for it hears it ended. It implements
// tool.BackgroundStopper, which is how the lead stops a stuck sub-agent.
func (c *BackgroundClaim) Stop(id string) bool { return c.b.Stop(id) }

// Release ends the hold: runs still going report to the owner's onDone when
// they finish, and any finished but not taken are handed to it now. Runs
// started through the claim after Release are not held. Safe to call twice.
func (c *BackgroundClaim) Release() {
	c.b.mu.Lock()
	if c.released {
		c.b.mu.Unlock()
		return
	}
	c.released = true
	for _, t := range c.b.tasks {
		if t.claim == c {
			t.claim = nil
		}
	}
	c.running = 0
	left := c.done
	c.done = nil
	c.b.mu.Unlock()
	if c.b.onDone != nil {
		for _, t := range left {
			c.b.onDone(t)
		}
	}
}

// List returns every task this runner has started, oldest first.
func (b *Background) List() []BackgroundTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BackgroundTask, len(b.tasks))
	for i, t := range b.tasks {
		out[i] = t.BackgroundTask
	}
	return out
}

// Running counts the tasks still going.
func (b *Background) Running() int {
	n := 0
	for _, t := range b.List() {
		if t.Running {
			n++
		}
	}
	return n
}

// Stop cancels a running task by id; onDone (or the claim holding it) still
// hears it, with the error. It implements tool.BackgroundStopper.
func (b *Background) Stop(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.tasks {
		if t.ID == id && t.Running {
			t.cancel()
			return true
		}
	}
	return false
}

// Notice is how a finished task is reported to the model: what ran, how it
// ended, and its result in full.
func (t BackgroundTask) Notice() string {
	status := "completed"
	body := t.Result
	if t.Err != nil {
		status = "failed"
		if errors.Is(t.Err, context.Canceled) {
			status = "stopped"
		}
		body = t.Err.Error()
		if t.Result != "" {
			body += "\n\n" + t.Result
		}
	}
	return fmt.Sprintf("<background-agent id=%q status=%q>\nBackground sub-agent %s (%s) %s after %s.\n\n%s\n</background-agent>",
		t.ID, status, t.ID, t.Label, status, t.Ended.Sub(t.Started).Round(time.Second), body)
}
