package retention

import (
	"context"
	"testing"
	"time"
)

func TestTrackerCancelAndDrain(t *testing.T) {
	tr := NewTracker()
	ctx, done := tr.Track(context.Background(), "task-1")

	stopped := make(chan error, 1)
	go func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		stopped <- tr.Stop(stopCtx, "task-1")
	}()

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("tracked context was not cancelled by Stop")
	}

	done()
	if err := <-stopped; err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	blockedCtx, blockedDone := tr.Track(context.Background(), "task-1")
	defer blockedDone()
	if blockedCtx.Err() == nil {
		t.Fatal("expected blocked task to return cancelled context immediately")
	}
}
