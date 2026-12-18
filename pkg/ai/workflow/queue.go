// Package workflow implements a bounded, encrypted, lease-backed asynchronous
// AI execution queue with idempotency, crash recovery, baseline checkpointing,
// and retention cleanup over any store.Store (PostgreSQL or SQLite).
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/store"
)

// PartialFailure allows an audited local baseline to survive an external AI failure.
// Codes are application-owned constants; provider response bodies must never reach here.
type PartialFailure struct {
	Code string
}

func (p *PartialFailure) Error() string { return p.Code }

// Task carries the decrypted work payload and external-call lease hook to a Handler.
type Task struct {
	JobID      string
	TenantID   string
	EngineID   string
	ResultKind string
	Payload    []byte
	External   func() error
}

// Handler executes one evaluation task and returns the serializable result and
// optional integrity-hashed EvidenceSnapshot.
type Handler func(context.Context, Task) (any, *evidence.EvidenceSnapshot, error)

// Queue orchestrates concurrent encrypted AI job execution and retention cleanup.
type Queue struct {
	Store         store.Store
	Handle        Handler
	Workers       int
	TaskTimeout   time.Duration
	LeaseDuration time.Duration
	PollInterval  time.Duration

	wg     sync.WaitGroup
	cancel context.CancelFunc
}

func (q *Queue) leaseDuration() time.Duration {
	if q.LeaseDuration > 0 {
		return q.LeaseDuration
	}
	return 30 * time.Second
}

func (q *Queue) taskTimeout() time.Duration {
	if q.TaskTimeout > 0 {
		return q.TaskTimeout
	}
	return 300 * time.Second
}

func (q *Queue) pollInterval() time.Duration {
	if q.PollInterval > 0 {
		return q.PollInterval
	}
	return 250 * time.Millisecond
}

// Submit enqueues an asynchronous task with optional tenant-scoped idempotency.
func (q *Queue) Submit(ctx context.Context, tenant, engineID, resultKind, idempotencyKey, requestHash string, payload []byte) (store.Job, bool, error) {
	if q.Store == nil {
		return store.Job{}, false, errors.New("workflow store is required")
	}
	return q.Store.SubmitWork(ctx, tenant, engineID, resultKind, idempotencyKey, requestHash, payload, "", q.leaseDuration())
}

// RunInline atomically reserves a running job and executes it synchronously so
// background workers cannot race a local deterministic evaluation.
func (q *Queue) RunInline(ctx context.Context, tenant, engineID, resultKind, idempotencyKey, requestHash string, payload []byte) (store.Job, bool, error) {
	if q.Store == nil {
		return store.Job{}, false, errors.New("workflow store is required")
	}
	owner := store.RandomID("inline-")
	j, replay, err := q.Store.SubmitWork(ctx, tenant, engineID, resultKind, idempotencyKey, requestHash, payload, owner, q.leaseDuration())
	if err != nil || replay {
		return j, replay, err
	}
	task := Task{
		JobID:      j.JobID,
		TenantID:   tenant,
		EngineID:   engineID,
		ResultKind: resultKind,
		Payload:    payload,
		External:   func() error { return errors.New("external calls forbidden in local mode") },
	}
	var result any
	var snapshot *evidence.EvidenceSnapshot
	func() {
		defer func() {
			if recover() != nil {
				err = errors.New("local evaluation panicked")
			}
		}()
		if q.Handle == nil {
			err = errors.New("task handler unavailable")
			return
		}
		result, snapshot, err = q.Handle(ctx, task)
	}()
	commitCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if commitErr := q.complete(commitCtx, task, owner, result, snapshot, err); commitErr != nil {
		return j, false, commitErr
	}
	updated, getErr := q.Store.GetJob(commitCtx, tenant, j.JobID)
	if getErr == nil {
		return updated, false, err
	}
	return j, false, err
}

// Checkpoint commits an immutable local baseline before any external call.
func (q *Queue) Checkpoint(ctx context.Context, t Task, result any, snapshot evidence.EvidenceSnapshot) error {
	if q.Store == nil {
		return errors.New("workflow store is required")
	}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return q.Store.CheckpointBaseline(ctx, t.TenantID, t.JobID, string(b), snapshot)
}

// Start launches the configured pool of background worker goroutines.
func (q *Queue) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	q.cancel = cancel
	n := q.Workers
	if n <= 0 {
		n = 2
	}
	for i := 0; i < n; i++ {
		q.wg.Add(1)
		go func() {
			defer q.wg.Done()
			tick := time.NewTicker(q.pollInterval())
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					q.runOne(ctx)
				}
			}
		}()
	}
}

// Close cancels all workers and waits until active jobs exit cleanly.
func (q *Queue) Close() {
	if q.cancel != nil {
		q.cancel()
	}
	q.wg.Wait()
}

func (q *Queue) runOne(parent context.Context) {
	if q.Store == nil {
		return
	}
	work, ok, err := q.Store.ClaimNextWork(parent, q.leaseDuration())
	if err != nil || !ok {
		return
	}
	ctx, cancel := context.WithTimeout(parent, q.taskTimeout())
	defer cancel()

	stopRenew := make(chan struct{})
	defer close(stopRenew)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				alive, renewErr := q.Store.RenewLease(ctx, work.JobID, work.Owner, q.leaseDuration())
				if renewErr != nil || !alive {
					cancel()
					return
				}
			}
		}
	}()

	task := Task{
		JobID:      work.JobID,
		TenantID:   work.TenantID,
		EngineID:   work.EngineID,
		ResultKind: work.ResultKind,
		Payload:    work.Payload,
		External: func() error {
			return q.Store.MarkExternalStarted(ctx, work.JobID, work.Owner)
		},
	}

	var result any
	var snapshot *evidence.EvidenceSnapshot
	var execErr error
	func() {
		defer func() {
			if recover() != nil {
				execErr = errors.New("task execution panicked")
			}
		}()
		if q.Handle == nil {
			execErr = errors.New("task handler unavailable")
			return
		}
		result, snapshot, execErr = q.Handle(ctx, task)
	}()
	if parent.Err() != nil {
		return
	}
	commitCtx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	if err := q.complete(commitCtx, task, work.Owner, result, snapshot, execErr); err != nil {
		_ = q.Store.FailWork(commitCtx, task.TenantID, task.JobID, work.Owner, `{"code":"EXECUTION_FAILED","regeneration_required":true}`)
	}
}

func (q *Queue) complete(ctx context.Context, t Task, owner string, result any, snapshot *evidence.EvidenceSnapshot, problem error) error {
	var partial *PartialFailure
	if problem != nil && (!errors.As(problem, &partial) || result == nil) {
		return q.Store.FailWork(ctx, t.TenantID, t.JobID, owner, `{"code":"EXECUTION_FAILED","regeneration_required":true}`)
	}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	status, stage := store.StatusSucceeded, "completed"
	var errJSON *string
	if partial != nil {
		status, stage = store.StatusFailed, "failed"
		code := partial.Code
		switch code {
		case "AI_OUTPUT_INVALID", "AI_PROVIDER_UNAVAILABLE", "AI_PROVIDER_TIMEOUT", "AI_TOOL_BUDGET_EXCEEDED":
		default:
			code = "EXECUTION_FAILED"
		}
		raw, _ := json.Marshal(map[string]any{"code": code, "regeneration_required": true})
		s := string(raw)
		errJSON = &s
	}
	return q.Store.CompleteWork(ctx, t.TenantID, t.JobID, owner, status, stage, string(b), errJSON, snapshot)
}

// Purge deletes a terminal job and all associated encrypted inputs, events, snapshots, and reviews.
func (q *Queue) Purge(ctx context.Context, tenantID, jobID string) error {
	if q.Store == nil {
		return errors.New("workflow store is required")
	}
	return q.Store.PurgeJob(ctx, tenantID, jobID)
}

// PurgeTenant deletes all jobs, profiles, snapshots, reviews, and audit records for tenantID.
func (q *Queue) PurgeTenant(ctx context.Context, tenantID string) error {
	if q.Store == nil {
		return errors.New("workflow store is required")
	}
	return q.Store.PurgeTenant(ctx, tenantID)
}

// Expire deletes terminal jobs older than retentionDays (default 90).
func (q *Queue) Expire(ctx context.Context, retentionDays int) error {
	if q.Store == nil {
		return errors.New("workflow store is required")
	}
	if retentionDays <= 0 {
		retentionDays = 90
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays)
	ids, err := q.Store.ListExpiredJobs(ctx, cutoff)
	if err != nil {
		return err
	}
	for _, pair := range ids {
		if err := q.Store.PurgeJob(ctx, pair[0], pair[1]); err != nil {
			return err
		}
	}
	return nil
}
