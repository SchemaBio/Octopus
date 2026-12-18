// Package retrieval implements bounded, SSRF-hardened evidence retrieval
// coordination with rate limiting, deduplication, and snippet sanitization.
package retrieval

import (
	"context"
	"errors"
	"sync"
	"time"
)

var (
	// ErrTimeoutExceeded indicates the retrieval coordinator timed out.
	ErrTimeoutExceeded = errors.New("retrieval budget timeout exceeded")
	// ErrBudgetExceeded indicates the per-evaluation external request budget was exhausted.
	ErrBudgetExceeded = errors.New("retrieval request count budget exceeded")
)

type budgetKey struct{}

// Budget bounds outbound retrieval request count and enforces a minimum spacing interval.
type Budget struct {
	mu       sync.Mutex
	Max      int
	Used     int
	Interval time.Duration
	Last     time.Time
}

// WithBudget attaches a shared Budget to ctx so multiple retrievers share one cap.
func WithBudget(ctx context.Context, b *Budget) context.Context {
	return context.WithValue(ctx, budgetKey{}, b)
}

// BudgetFromContext retrieves a Budget previously attached via WithBudget.
func BudgetFromContext(ctx context.Context) (*Budget, bool) {
	b, ok := ctx.Value(budgetKey{}).(*Budget)
	return b, ok && b != nil
}

// Count returns how many external requests have been consumed so far.
func (b *Budget) Count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Used
}

// Take consumes one unit from Budget, waiting for the configured rate-limit spacing.
func (b *Budget) Take(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.Max > 0 && b.Used >= b.Max {
		return ErrBudgetExceeded
	}
	interval := b.Interval
	if interval == 0 {
		interval = 350 * time.Millisecond
	}
	if interval > 0 && !b.Last.IsZero() {
		wait := time.Until(b.Last.Add(interval))
		if wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	b.Used++
	b.Last = time.Now()
	return nil
}
