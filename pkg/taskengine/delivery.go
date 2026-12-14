package taskengine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/SchemaBio/Octopus/pkg/overlay"
	"gorm.io/gorm"
)

// SubmissionCallbacks bridges product-specific task lookup and CVM payload
// construction into the shared durable CVMSubmission delivery engine.
type SubmissionCallbacks struct {
	// LoadTask fetches the current task row (and reports whether it is still
	// dispatchable for attemptID). Returning found=false marks the stale
	// submission delivered without dispatching.
	LoadTask func(ctx context.Context, taskUUID string) (attemptID string, dispatchable bool, found bool, err error)
	// BuildRequest builds the initial CVMDispatchRequest when RequestJSON is empty.
	BuildRequest func(ctx context.Context, taskUUID string) (overlay.CVMDispatchRequest, error)
	// OnRejected handles a known non-retryable rejection from the overlay control plane.
	OnRejected func(ctx context.Context, taskUUID, attemptID string, dispatchErr error) (markDelivered bool)
}

// DeliveryOptions configures StartDeliveryWorkers.
type DeliveryOptions struct {
	Interval    time.Duration
	Limit       int
	AdoptLegacy func(ctx context.Context)
	Submissions SubmissionCallbacks
}

// StartDeliveryWorkers launches the three durable control-plane delivery loops
// (ExecutionOutbox events, CVMSubmission dispatches, and CVMCancellation
// requests) owned by Engine and returns a wait callback for graceful shutdown.
func (e *Engine) StartDeliveryWorkers(ctx context.Context, opts DeliveryOptions) func() {
	if e == nil || e.overlay == nil {
		return func() {}
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	if opts.AdoptLegacy != nil {
		opts.AdoptLegacy(ctx)
	}

	var wg sync.WaitGroup
	launch := func(fn func(context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				fn(ctx)
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}

	launch(func(c context.Context) { _, _ = e.DeliverExecutionEvents(c, limit) })
	launch(func(c context.Context) { _, _ = e.DeliverCVMSubmissions(c, limit, opts.Submissions) })
	launch(func(c context.Context) { _, _ = e.DeliverCVMCancellations(c, limit) })

	return func() { wg.Wait() }
}

// DeliverExecutionEvents delivers pending ExecutionOutbox rows to the overlay
// control plane with Product stamping and 24h quarantine for corrupt JSON rows.
func (e *Engine) DeliverExecutionEvents(ctx context.Context, limit int) (int, error) {
	if e == nil || e.db == nil || e.overlay == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 100
	}
	db := e.db.WithContext(ctx)
	var events []coremodel.ExecutionOutbox
	if err := db.Where("delivered = FALSE AND next_retry_at <= ?", time.Now().UTC()).
		Order("created_at").Limit(limit).Find(&events).Error; err != nil {
		return 0, err
	}
	delivered := 0
	for _, event := range events {
		if ctx.Err() != nil {
			return delivered, ctx.Err()
		}
		var req overlay.TaskEventRequest
		if err := json.Unmarshal([]byte(event.Payload), &req); err != nil {
			_ = db.Model(&coremodel.ExecutionOutbox{}).Where("id = ?", event.ID).Updates(map[string]interface{}{
				"last_error":    fmt.Sprintf("invalid execution event payload: %v", err),
				"next_retry_at": time.Now().UTC().Add(24 * time.Hour),
			}).Error
			continue
		}
		if err := e.EmitTaskEvent(ctx, req); err != nil {
			_ = db.Model(&event).Updates(map[string]interface{}{
				"last_error":    err.Error(),
				"next_retry_at": time.Now().UTC().Add(15 * time.Second),
			}).Error
			continue
		}
		if err := db.Model(&event).Update("delivered", true).Error; err == nil {
			delivered++
		}
	}
	return delivered, nil
}

// DeliverCVMCancellations claims and delivers pending CVMCancellation rows.
func (e *Engine) DeliverCVMCancellations(ctx context.Context, limit int) (int, error) {
	if e == nil || e.db == nil || e.overlay == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 100
	}
	db := e.db.WithContext(ctx)
	var jobs []coremodel.CVMCancellation
	if err := db.Where("delivered = FALSE AND next_retry_at <= ?", time.Now().UTC()).
		Order("created_at").Limit(limit).Find(&jobs).Error; err != nil {
		return 0, err
	}
	delivered := 0
	for _, job := range jobs {
		if ctx.Err() != nil {
			return delivered, ctx.Err()
		}
		now := time.Now().UTC()
		claim := db.Model(&coremodel.CVMCancellation{}).
			Where("attempt_id = ? AND delivered = FALSE AND next_retry_at <= ?", job.AttemptID, now).
			Update("next_retry_at", now.Add(2*time.Minute))
		if claim.Error != nil || claim.RowsAffected != 1 {
			continue
		}
		var req overlay.CVMCancelRequest
		if err := json.Unmarshal([]byte(job.Payload), &req); err != nil {
			_ = db.Model(&coremodel.CVMCancellation{}).Where("attempt_id = ?", job.AttemptID).Updates(map[string]interface{}{
				"last_error":    fmt.Sprintf("invalid CVM cancellation payload: %v", err),
				"next_retry_at": time.Now().UTC().Add(24 * time.Hour),
			}).Error
			continue
		}
		if req.Product == "" && e.Product() != "" {
			req.Product = e.Product()
		}
		if err := e.overlay.CancelCVMTask(ctx, req); err != nil {
			_ = db.Model(&coremodel.CVMCancellation{}).Where("attempt_id = ?", job.AttemptID).Updates(map[string]interface{}{
				"last_error":    err.Error(),
				"next_retry_at": time.Now().UTC().Add(15 * time.Second),
			}).Error
			continue
		}
		if err := db.Model(&coremodel.CVMCancellation{}).Where("attempt_id = ?", job.AttemptID).Updates(map[string]interface{}{
			"delivered":  true,
			"last_error": "",
		}).Error; err == nil {
			delivered++
		}
	}
	return delivered, nil
}

// LoadOrPersistCVMSubmissionRequest freezes the first generated dispatch
// payload for an attempt using a compare-and-swap SQL update so concurrent
// workers always submit the exact same request snapshot.
func (e *Engine) LoadOrPersistCVMSubmissionRequest(
	ctx context.Context,
	db *gorm.DB,
	job *coremodel.CVMSubmission,
	build func(ctx context.Context) (overlay.CVMDispatchRequest, error),
) (overlay.CVMDispatchRequest, error) {
	var request overlay.CVMDispatchRequest
	if strings.TrimSpace(job.RequestJSON) != "" {
		if err := json.Unmarshal([]byte(job.RequestJSON), &request); err != nil {
			return request, fmt.Errorf("invalid persisted CVM dispatch request: %w", err)
		}
		if request.Product == "" && e.Product() != "" {
			request.Product = e.Product()
		}
		return request, nil
	}
	if build == nil {
		return request, fmt.Errorf("CVM dispatch request builder not configured")
	}
	built, err := build(ctx)
	if err != nil {
		return request, err
	}
	if built.Product == "" && e.Product() != "" {
		built.Product = e.Product()
	}
	payload, err := json.Marshal(built)
	if err != nil {
		return request, err
	}
	result := db.Model(&coremodel.CVMSubmission{}).
		Where("attempt_id = ? AND COALESCE(request_json, '') = ?", job.AttemptID, "").
		Update("request_json", string(payload))
	if result.Error != nil {
		return request, result.Error
	}
	if result.RowsAffected == 1 {
		job.RequestJSON = string(payload)
		return built, nil
	}
	var stored coremodel.CVMSubmission
	if err := db.Where("attempt_id = ?", job.AttemptID).First(&stored).Error; err != nil {
		return request, err
	}
	if strings.TrimSpace(stored.RequestJSON) == "" {
		return request, fmt.Errorf("CVM dispatch request snapshot was not persisted")
	}
	if err := json.Unmarshal([]byte(stored.RequestJSON), &request); err != nil {
		return request, fmt.Errorf("invalid persisted CVM dispatch request: %w", err)
	}
	if request.Product == "" && e.Product() != "" {
		request.Product = e.Product()
	}
	job.RequestJSON = stored.RequestJSON
	return request, nil
}

// DeliverCVMSubmissions claims and dispatches due CVMSubmission rows.
func (e *Engine) DeliverCVMSubmissions(ctx context.Context, limit int, cb SubmissionCallbacks) (int, error) {
	if e == nil || e.db == nil || e.overlay == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 100
	}
	db := e.db.WithContext(ctx)
	var jobs []coremodel.CVMSubmission
	if err := db.Where("delivered = FALSE AND next_retry_at <= ?", time.Now().UTC()).
		Order("created_at").Limit(limit).Find(&jobs).Error; err != nil {
		return 0, err
	}
	delivered := 0
	for _, job := range jobs {
		if ctx.Err() != nil {
			return delivered, ctx.Err()
		}
		now := time.Now().UTC()
		claim := db.Model(&coremodel.CVMSubmission{}).
			Where("attempt_id = ? AND delivered = FALSE AND next_retry_at <= ?", job.AttemptID, now).
			Update("next_retry_at", now.Add(2*time.Minute))
		if claim.Error != nil || claim.RowsAffected != 1 {
			continue
		}
		if cb.LoadTask != nil {
			attemptID, dispatchable, found, err := cb.LoadTask(ctx, job.TaskUUID)
			if err != nil || !found || attemptID != job.AttemptID {
				_ = db.Model(&job).Update("delivered", true).Error
				continue
			}
			if !dispatchable {
				_ = db.Model(&job).Updates(map[string]interface{}{
					"delivered":  true,
					"last_error": "dispatch skipped because the attempt is terminating or terminal",
				}).Error
				continue
			}
		}
		var buildFn func(context.Context) (overlay.CVMDispatchRequest, error)
		if cb.BuildRequest != nil {
			taskUUID := job.TaskUUID
			buildFn = func(c context.Context) (overlay.CVMDispatchRequest, error) {
				return cb.BuildRequest(c, taskUUID)
			}
		}
		request, err := e.LoadOrPersistCVMSubmissionRequest(ctx, db, &job, buildFn)
		var response *overlay.CVMDispatchResponse
		if err == nil {
			response, err = e.overlay.DispatchCVMTask(ctx, request)
		}
		if err != nil {
			_ = db.Model(&job).Updates(map[string]interface{}{
				"last_error":    err.Error(),
				"next_retry_at": time.Now().UTC().Add(15 * time.Second),
			}).Error
			if CVMDispatchQueuePaused(err) {
				_ = db.Model(&coremodel.Task{}).
					Where("uuid = ? AND execution_attempt_id = ? AND status = ? AND execution_phase = ? AND COALESCE(execution_reason_code, '') = ''",
						job.TaskUUID, job.AttemptID, coremodel.TaskStatusQueued, "dispatching").
					Update("execution_reason_code", CVMQueuePausedReason).Error
				continue
			}
			if !overlay.DispatchOutcomeUnknown(err) && cb.OnRejected != nil {
				if cb.OnRejected(ctx, job.TaskUUID, job.AttemptID, err) {
					_ = db.Model(&job).Update("delivered", true).Error
				}
			}
			continue
		}
		if response != nil && response.Accepted {
			_ = db.Model(&coremodel.Task{}).
				Where("uuid = ? AND execution_attempt_id = ? AND status = ? AND execution_phase = ? AND execution_reason_code = ?",
					job.TaskUUID, job.AttemptID, coremodel.TaskStatusQueued, "dispatching", CVMQueuePausedReason).
				Update("execution_reason_code", "").Error
			if err := db.Model(&job).Update("delivered", true).Error; err == nil {
				delivered++
			}
		}
	}
	return delivered, nil
}
