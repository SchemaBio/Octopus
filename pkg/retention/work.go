// Package retention coordinates cancellation and draining of active in-process
// task work before physical retention erasure.
package retention

import (
	"context"
	"sync"
)

type work struct {
	blocked bool
	next    uint64
	active  map[uint64]context.CancelFunc
	drained chan struct{}
}

// Tracker manages per-task cancellation and draining scopes without requiring
// process-wide mutable state.
type Tracker struct {
	mu    sync.Mutex
	tasks map[string]*work
}

// NewTracker creates an isolated in-process retention work tracker.
func NewTracker() *Tracker {
	return &Tracker{tasks: map[string]*work{}}
}

var defaultTracker = NewTracker()

// DefaultTracker returns the process-wide default retention tracker.
func DefaultTracker() *Tracker {
	return defaultTracker
}

// Track registers in-process work against the default tracker.
func Track(ctx context.Context, task string) (context.Context, func()) {
	return defaultTracker.Track(ctx, task)
}

// Stop cancels and drains all work tracked for task on the default tracker.
func Stop(ctx context.Context, task string) error {
	return defaultTracker.Stop(ctx, task)
}

// Track permits cancellation and draining of in-process work before erasure.
func (t *Tracker) Track(ctx context.Context, task string) (context.Context, func()) {
	t.mu.Lock()
	w := t.tasks[task]
	if w == nil {
		w = &work{active: map[uint64]context.CancelFunc{}}
		t.tasks[task] = w
	}
	child, cancel := context.WithCancel(ctx)
	if w.blocked {
		t.mu.Unlock()
		cancel()
		return child, func() {}
	}
	if len(w.active) == 0 {
		w.drained = make(chan struct{})
	}
	w.next++
	id := w.next
	w.active[id] = cancel
	t.mu.Unlock()
	var once sync.Once
	return child, func() {
		once.Do(func() {
			cancel()
			t.mu.Lock()
			delete(w.active, id)
			if len(w.active) == 0 {
				close(w.drained)
				if !w.blocked {
					delete(t.tasks, task)
				}
			}
			t.mu.Unlock()
		})
	}
}

// Stop blocks new tracked operations for task, cancels active ones, and waits
// until they drain or ctx expires.
func (t *Tracker) Stop(ctx context.Context, task string) error {
	t.mu.Lock()
	w := t.tasks[task]
	if w == nil {
		w = &work{blocked: true, active: map[uint64]context.CancelFunc{}}
		t.tasks[task] = w
	}
	w.blocked = true
	for _, cancel := range w.active {
		cancel()
	}
	if len(w.active) == 0 {
		t.mu.Unlock()
		return nil
	}
	drained := w.drained
	t.mu.Unlock()
	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
