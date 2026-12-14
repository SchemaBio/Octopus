// Package taskengine implements the domain-agnostic workflow task execution
// framework: bounded execution queue, local MiniWDL/Slurm/LSF process manager,
// durable CVM/Overlay outbox delivery with product tagging, and Sepiida
// status reconciliation via pluggable DomainHooks.
package taskengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/SchemaBio/Octopus/pkg/overlay"
	"github.com/SchemaBio/Octopus/pkg/sepiida"
	"gorm.io/gorm"
)

// DomainHooks allows a SchemaBio product (e.g. YiJian germline, ZhiJi somatic)
// to plug domain-specific templates, input preparation, CVM execution specs,
// and post-completion import hooks into the shared Octopus task lifecycle engine.
type DomainHooks interface {
	Product() string
	ValidateTemplate(template string) error
	ResultCapabilities(template string) []string
	BuildCVMExecutionSpec(ctx context.Context, task *coremodel.Task, attemptID string) (*overlay.CVMExecutionSpec, error)
	OnTaskCompleted(ctx context.Context, task *coremodel.Task) error
	OnTaskFailed(ctx context.Context, task *coremodel.Task, reason string) error
}

// BaseHooks provides safe no-op defaults for products that embed it.
type BaseHooks struct {
	ProductName string
}

func (h BaseHooks) Product() string                                        { return h.ProductName }
func (h BaseHooks) ValidateTemplate(string) error                          { return nil }
func (h BaseHooks) ResultCapabilities(string) []string                     { return []string{} }
func (h BaseHooks) OnTaskCompleted(context.Context, *coremodel.Task) error { return nil }
func (h BaseHooks) OnTaskFailed(context.Context, *coremodel.Task, string) error {
	return nil
}
func (h BaseHooks) BuildCVMExecutionSpec(context.Context, *coremodel.Task, string) (*overlay.CVMExecutionSpec, error) {
	return nil, fmt.Errorf("CVM execution spec builder not configured for product %q", h.ProductName)
}

// ExecutionQueue bounds concurrent local/remote task launches with graceful cancellation.
type ExecutionQueue struct {
	sem chan struct{}
}

// NewExecutionQueue creates a bounded concurrency queue.
func NewExecutionQueue(maxConcurrent int) *ExecutionQueue {
	if maxConcurrent <= 0 {
		maxConcurrent = 10
	}
	return &ExecutionQueue{sem: make(chan struct{}, maxConcurrent)}
}

// Acquire waits for a concurrency slot or returns ctx.Err().
func (q *ExecutionQueue) Acquire(ctx context.Context) (func(), error) {
	select {
	case q.sem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-q.sem }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ProcessRegistry tracks active local OS processes by task UUID for cancellation.
type ProcessRegistry struct {
	mu      sync.RWMutex
	running map[string]*exec.Cmd
}

func NewProcessRegistry() *ProcessRegistry {
	return &ProcessRegistry{running: make(map[string]*exec.Cmd)}
}

func (r *ProcessRegistry) Register(taskUUID string, cmd *exec.Cmd) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running[taskUUID] = cmd
}

func (r *ProcessRegistry) Unregister(taskUUID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, taskUUID)
}

func (r *ProcessRegistry) Get(taskUUID string) (*exec.Cmd, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cmd, ok := r.running[taskUUID]
	return cmd, ok
}

// Engine coordinates generic task admission, durable outbox delivery,
// Sepiida status polling, and local execution using explicit *gorm.DB injection.
type Engine struct {
	db        *gorm.DB
	cfg       *config.Config
	overlay   *overlay.Client
	sepiida   *sepiida.Client
	hooks     DomainHooks
	queue     *ExecutionQueue
	processes *ProcessRegistry
}

// NewEngine creates a generic task engine bound to an explicit DB and product hooks.
func NewEngine(db *gorm.DB, cfg *config.Config, ov *overlay.Client, sep *sepiida.Client, hooks DomainHooks) *Engine {
	maxConc := 10
	if cfg != nil && cfg.Task.MaxConcurrent > 0 {
		maxConc = cfg.Task.MaxConcurrent
	}
	if hooks == nil {
		prod := ""
		if cfg != nil {
			prod = cfg.Product
		}
		hooks = BaseHooks{ProductName: prod}
	}
	return &Engine{
		db:        db,
		cfg:       cfg,
		overlay:   ov,
		sepiida:   sep,
		hooks:     hooks,
		queue:     NewExecutionQueue(maxConc),
		processes: NewProcessRegistry(),
	}
}

func (e *Engine) DB() *gorm.DB                 { return e.db }
func (e *Engine) Queue() *ExecutionQueue       { return e.queue }
func (e *Engine) Processes() *ProcessRegistry  { return e.processes }
func (e *Engine) Hooks() DomainHooks           { return e.hooks }
func (e *Engine) Overlay() *overlay.Client     { return e.overlay }
func (e *Engine) Sepiida() *sepiida.Client     { return e.sepiida }
func (e *Engine) Product() string              { return e.hooks.Product() }

// WithDB returns a shallow clone of Engine bound to db while sharing its queue,
// process registry, overlay/sepiida clients, and domain hooks.
func (e *Engine) WithDB(db *gorm.DB) *Engine {
	if e == nil {
		return nil
	}
	clone := *e
	clone.db = db
	return &clone
}

// AdmitTask checks Cuttlefish/Squid overlay admission with product stamping.
func (e *Engine) AdmitTask(ctx context.Context, action string, actor overlay.Actor, task *coremodel.Task) error {
	if e.overlay == nil {
		return nil
	}
	prod := e.Product()
	return e.overlay.AdmitTask(ctx, overlay.TaskAdmissionRequest{
		Product:     prod,
		Action:      action,
		Actor:       actor,
		Task:        coremodel.NewOverlayTaskSnapshot(task, prod),
		RequestedAt: time.Now().UTC(),
	})
}

// FlushOutboxOnce delivers due ExecutionOutbox rows to the overlay control plane,
// stamping Product when missing so Cuttlefish attributes events to the right product.
func (e *Engine) FlushOutboxOnce(ctx context.Context, limit int) (int, error) {
	if e.db == nil || e.overlay == nil {
		return 0, nil
	}
	if limit <= 0 {
		limit = 50
	}
	now := time.Now().UTC()
	var items []coremodel.ExecutionOutbox
	if err := e.db.WithContext(ctx).
		Where("delivered = ? AND next_retry_at <= ?", false, now).
		Order("created_at ASC").
		Limit(limit).
		Find(&items).Error; err != nil {
		return 0, err
	}
	delivered := 0
	for _, item := range items {
		if ctx.Err() != nil {
			return delivered, ctx.Err()
		}
		var req overlay.TaskEventRequest
		if err := json.Unmarshal([]byte(item.Payload), &req); err != nil {
			_ = e.db.WithContext(ctx).Model(&coremodel.ExecutionOutbox{}).
				Where("id = ?", item.ID).
				Updates(map[string]interface{}{"last_error": err.Error(), "next_retry_at": now.Add(time.Minute)}).Error
			continue
		}
		if req.Product == "" && e.Product() != "" {
			req.Product = e.Product()
			req.Task.Product = e.Product()
		}
		if err := e.overlay.EmitTaskEvent(ctx, req); err != nil {
			_ = e.db.WithContext(ctx).Model(&coremodel.ExecutionOutbox{}).
				Where("id = ?", item.ID).
				Updates(map[string]interface{}{"last_error": err.Error(), "next_retry_at": time.Now().UTC().Add(15 * time.Second)}).Error
			continue
		}
		if err := e.db.WithContext(ctx).Model(&coremodel.ExecutionOutbox{}).
			Where("id = ?", item.ID).
			Updates(map[string]interface{}{"delivered": true, "last_error": ""}).Error; err == nil {
			delivered++
		}
	}
	return delivered, nil
}

// StartOutboxLoop periodically flushes ExecutionOutbox until ctx is cancelled.
func (e *Engine) StartOutboxLoop(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = e.FlushOutboxOnce(ctx, 50)
			}
		}
	}()
	return func() { <-done }
}

// MapSepiidaStatus converts Sepiida workflow status into Octopus TaskStatus.
func MapSepiidaStatus(status sepiida.Status) (coremodel.TaskStatus, bool) {
	switch status {
	case sepiida.StatusRunning:
		return coremodel.TaskStatusRunning, true
	case sepiida.StatusSuccess:
		return coremodel.TaskStatusCompleted, true
	case sepiida.StatusFailed:
		return coremodel.TaskStatusFailed, true
	case sepiida.StatusCancelled:
		return coremodel.TaskStatusCancelled, true
	default:
		return "", false
	}
}

// ReconcileTaskWithSepiida refreshes one task's status from Sepiida and triggers
// DomainHooks on terminal transitions.
func (e *Engine) ReconcileTaskWithSepiida(ctx context.Context, task *coremodel.Task) error {
	if e.sepiida == nil || task == nil {
		return nil
	}
	wf, err := e.sepiida.GetWorkflowByAttempt(task.UUID, task.ExecutionAttemptID)
	if err != nil {
		if errors.Is(err, sepiida.ErrNotFound) {
			return nil
		}
		return err
	}
	nextStatus, ok := MapSepiidaStatus(wf.Status)
	if !ok || nextStatus == task.Status {
		return nil
	}
	task.Status = nextStatus
	task.Product = e.Product()
	now := time.Now().UTC()
	if nextStatus == coremodel.TaskStatusCompleted || nextStatus == coremodel.TaskStatusFailed || nextStatus == coremodel.TaskStatusCancelled {
		task.FinishedAt = &now
	}
	if e.db != nil {
		if err := e.db.WithContext(ctx).Save(task).Error; err != nil {
			return err
		}
	}
	switch nextStatus {
	case coremodel.TaskStatusCompleted:
		return e.hooks.OnTaskCompleted(ctx, task)
	case coremodel.TaskStatusFailed:
		reason := strings.TrimSpace(task.Error)
		if reason == "" {
			reason = "workflow failed in Sepiida"
		}
		return e.hooks.OnTaskFailed(ctx, task, reason)
	}
	return nil
}
