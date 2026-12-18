package coremodel

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/SchemaBio/Octopus/pkg/overlay"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type TaskStatus string

const (
	TaskStatusQueued                TaskStatus = "queued"
	TaskStatusWaitingData           TaskStatus = "waiting_for_data"
	TaskStatusRunning               TaskStatus = "running"
	TaskStatusCompleted             TaskStatus = "completed"
	TaskStatusFailed                TaskStatus = "failed"
	TaskStatusCancelled             TaskStatus = "cancelled"
	TaskStatusPendingInterpretation TaskStatus = "pending_interpretation"
)

type ResultImportStatus string

const (
	ResultImportStatusPending ResultImportStatus = "pending"
	ResultImportStatusRunning ResultImportStatus = "running"
	ResultImportStatusSuccess ResultImportStatus = "success"
	ResultImportStatusFailed  ResultImportStatus = "failed"
)

type ExecutorType string

const (
	ExecutorLocal   ExecutorType = "local"
	ExecutorExample ExecutorType = "example"
	ExecutorSlurm   ExecutorType = "slurm"
	ExecutorLSF     ExecutorType = "lsf"
	ExecutorCVM     ExecutorType = "cvm_spot"
)

// Task is the domain-agnostic workflow execution record persisted in the tasks table.
type Task struct {
	Origin                       string     `json:"origin,omitempty" gorm:"size:20"`
	RetryStartedAt               *time.Time `json:"retryStartedAt,omitempty" gorm:"type:timestamptz"`
	InterpretationCompletedAt    *time.Time `json:"interpretationCompletedAt,omitempty" gorm:"type:timestamptz;index"`
	InterpretationCompletedBy    string     `json:"interpretationCompletedBy,omitempty" gorm:"size:200"`
	PipelineSnapshotJSON         string     `json:"-" gorm:"type:jsonb;not null;default:'{}'"`
	Version                      uint64     `json:"-" gorm:"default:0"`
	LastCVMEventVersion          uint64     `json:"-" gorm:"column:last_cvm_event_version;default:0"`
	ExecutionPhase               string     `json:"execution_phase,omitempty" gorm:"size:32"`
	ExecutionReasonCode          string     `json:"execution_reason_code,omitempty" gorm:"size:120"`
	PhaseUpdatedAt               *time.Time `json:"phase_updated_at,omitempty"`
	SepiidaFirstReportedAt       *time.Time `json:"-" gorm:"type:timestamptz"`
	SepiidaFirstReportExpectedAt *time.Time `json:"-" gorm:"type:timestamptz"`
	SepiidaQueryDegradedAt       *time.Time `json:"-" gorm:"type:timestamptz"`
	BootstrapPhase               string     `json:"bootstrap_phase,omitempty" gorm:"size:32"`
	BootstrapLastHeartbeatAt     *time.Time `json:"bootstrap_last_heartbeat_at,omitempty" gorm:"type:timestamptz"`
	DiagnosticHoldUntil          *time.Time `json:"diagnostic_hold_until,omitempty" gorm:"type:timestamptz"`
	DiagnosticSummary            string     `json:"diagnostic_summary,omitempty" gorm:"size:1000"`
	DeleteRequestedAt            *time.Time `json:"-" gorm:"type:timestamptz"`

	ID               string         `json:"id" gorm:"primaryKey"`
	UUID             string         `json:"uuid" gorm:"uniqueIndex"`
	Name             string         `json:"name"`
	SampleID         string         `json:"sample_id" gorm:"size:36;index"`
	InternalID       string         `json:"internal_id" gorm:"size:100"`
	UploadJobID      string         `json:"upload_job_id" gorm:"size:36;index"`
	Pipeline         string         `json:"pipeline" gorm:"size:200"`
	PipelineVersion  string         `json:"pipeline_version" gorm:"size:50"`
	Template         string         `json:"template"`
	Executor         ExecutorType   `json:"executor"`
	InputJSON        string         `json:"-" gorm:"type:jsonb"`
	ConfigFile       string         `json:"-"`
	OutputDir        string         `json:"-"`
	Status           TaskStatus     `json:"status" gorm:"size:30;index"`
	Progress         int            `json:"progress" gorm:"type:smallint"`
	PID              int            `json:"-"`
	Remark           string         `json:"remark,omitempty" gorm:"type:text"`
	SampleIDRef      uint           `json:"-" gorm:"index"`
	ProjectID        uint           `json:"-" gorm:"index"`
	ExternalOrgID    string         `json:"-" gorm:"size:100;index"`
	TenantID         string         `json:"-" gorm:"size:160;index"`
	EstimatedMinutes int            `json:"-" gorm:"default:0"`
	CreatedBy        uint           `json:"created_by" gorm:"index"`
	StartedAt        *time.Time     `json:"started_at,omitempty" gorm:"type:timestamptz"`
	FinishedAt       *time.Time     `json:"finished_at,omitempty" gorm:"type:timestamptz"`
	ExpiresAt        *time.Time     `json:"expires_at,omitempty" gorm:"index;type:timestamptz"`
	CreatedAt        time.Time      `json:"created_at" gorm:"autoCreateTime;type:timestamptz"`
	UpdatedAt        time.Time      `json:"updated_at" gorm:"autoUpdateTime;type:timestamptz"`
	DeletedAt        gorm.DeletedAt `json:"-" gorm:"index"`
	Error            string         `json:"error,omitempty"`
	LogPath          string         `json:"-"`

	VMStatus                   string     `json:"vm_status,omitempty" gorm:"size:30;index"`
	CVMInstanceID              string     `json:"-" gorm:"size:64;index"`
	ExecutionAttemptID         string     `json:"execution_attempt_id,omitempty" gorm:"size:36;index"`
	CVMDispatchNextRetryAt     *time.Time `json:"dispatch_next_retry_at,omitempty" gorm:"type:timestamptz;index"`
	CVMDispatchRetryDeadlineAt *time.Time `json:"dispatch_retry_deadline_at,omitempty" gorm:"type:timestamptz;index"`
	CVMDispatchRetryCount      int        `json:"dispatch_retry_count,omitempty" gorm:"default:0"`

	ResultImportStatus      ResultImportStatus `json:"-" gorm:"size:30;default:'pending'"`
	ResultImportError       string             `json:"-" gorm:"type:text"`
	ResultImportedAt        *time.Time         `json:"-" gorm:"type:timestamptz"`
	ResultImportStartedAt   *time.Time         `json:"-" gorm:"type:timestamptz"`
	ResultImportFingerprint string             `json:"-" gorm:"size:64;index"`
	ResultImportAttempts    int                `json:"-" gorm:"default:0"`

	CVMArchiveStagedAt              *time.Time `json:"-" gorm:"type:timestamptz"`
	CVMArchiveTerminationNotifiedAt *time.Time `json:"-" gorm:"type:timestamptz"`

	// Product is transient (not a column) and optionally stamps outbox events.
	Product string `json:"-" gorm:"-"`
}

func (Task) TableName() string { return "tasks" }

// NewOverlayTaskSnapshot builds the overlay wire snapshot for a task.
func NewOverlayTaskSnapshot(task *Task, product string) overlay.TaskSnapshot {
	if task == nil {
		return overlay.TaskSnapshot{}
	}
	if product == "" {
		product = task.Product
	}
	return overlay.TaskSnapshot{
		Product:          product,
		Version:          task.Version,
		ReasonCode:       task.ExecutionReasonCode,
		ID:               task.ID,
		UUID:             task.UUID,
		Name:             task.Name,
		SampleID:         task.SampleID,
		InternalID:       task.InternalID,
		Pipeline:         task.Pipeline,
		PipelineVersion:  task.PipelineVersion,
		Template:         task.Template,
		Executor:         string(task.Executor),
		Status:           string(task.Status),
		Progress:         task.Progress,
		EstimatedMinutes: task.EstimatedMinutes,
		OrgID:            task.ExternalOrgID,
		CreatedBy:        task.CreatedBy,
		Error:            task.Error,
		CreatedAt:        task.CreatedAt,
		StartedAt:        task.StartedAt,
		FinishedAt:       task.FinishedAt,
		AttemptID:        task.ExecutionAttemptID,
	}
}

// CVMSubmission is the durable intent to dispatch one task execution attempt.
type CVMSubmission struct {
	RequestJSON string    `gorm:"type:text;default:''"`
	AttemptID   string    `gorm:"primaryKey;size:36"`
	TaskUUID    string    `gorm:"index;size:36"`
	Delivered   bool      `gorm:"default:false;index"`
	NextRetryAt time.Time `gorm:"index"`
	CreatedAt   time.Time
	LastError   string
}

func (CVMSubmission) TableName() string { return "c_vm_submissions" }

// CVMCancellation is the durable intent to cancel one execution attempt.
type CVMCancellation struct {
	AttemptID   string    `gorm:"primaryKey;size:36"`
	TaskUUID    string    `gorm:"index;size:36"`
	Payload     string    `gorm:"type:text"`
	Delivered   bool      `gorm:"default:false;index"`
	NextRetryAt time.Time `gorm:"index"`
	CreatedAt   time.Time
	LastError   string
}

func (CVMCancellation) TableName() string { return "c_vm_cancellations" }

// ExecutionOutbox durably stores lifecycle events committed alongside Task saves.
type ExecutionOutbox struct {
	ID          string    `gorm:"primaryKey;size:160"`
	Payload     string    `gorm:"type:text"`
	NextRetryAt time.Time `gorm:"index"`
	Delivered   bool      `gorm:"default:false;index"`
	CreatedAt   time.Time
	LastError   string
}

func (ExecutionOutbox) TableName() string { return "execution_outboxes" }

func ExecutionEventID(attemptID string, version uint64, kind string) string {
	if kind == overlay.TaskEventArchiveCompleted {
		return fmt.Sprintf("%s:archive_completed", attemptID)
	}
	return fmt.Sprintf("%s:%d:%s", attemptID, version, kind)
}

func ExecutionOutboxEvents(t *Task) []string {
	if t == nil || t.Executor != ExecutorCVM || t.ExternalOrgID == "" || t.ExecutionAttemptID == "" {
		return nil
	}
	event := ""
	switch t.Status {
	case TaskStatusRunning:
		event = overlay.TaskEventRunning
	case TaskStatusCompleted, TaskStatusPendingInterpretation:
		event = overlay.TaskEventCompleted
	case TaskStatusFailed:
		event = overlay.TaskEventFailed
	case TaskStatusCancelled:
		event = overlay.TaskEventCancelled
	case TaskStatusQueued:
		event = overlay.TaskEventQueued
	}
	if t.ExecutionPhase == "terminating" {
		switch t.Status {
		case TaskStatusCompleted, TaskStatusPendingInterpretation:
			event = overlay.TaskEventCompleted
		case TaskStatusFailed:
			event = overlay.TaskEventFailed
		case TaskStatusCancelled:
			event = overlay.TaskEventCancelled
		default:
			event = ""
		}
	}
	events := make([]string, 0, 2)
	if event != "" {
		events = append(events, event)
	}
	if t.CVMArchiveStagedAt != nil && (t.Status == TaskStatusCompleted || t.Status == TaskStatusPendingInterpretation) {
		events = append(events, overlay.TaskEventArchiveCompleted)
	}
	return events
}

func NewExecutionOutbox(t *Task, kind, product string) (*ExecutionOutbox, error) {
	if t == nil || kind == "" {
		return nil, fmt.Errorf("task and event kind are required")
	}
	if product == "" {
		product = t.Product
	}
	id := ExecutionEventID(t.ExecutionAttemptID, t.Version, kind)
	now := time.Now().UTC()
	body, err := json.Marshal(overlay.TaskEventRequest{
		Product:    product,
		EventID:    id,
		Version:    t.Version,
		Event:      kind,
		Task:       NewOverlayTaskSnapshot(t, product),
		OccurredAt: now,
	})
	if err != nil {
		return nil, err
	}
	return &ExecutionOutbox{ID: id, Payload: string(body), NextRetryAt: now}, nil
}

func (t *Task) AfterSave(tx *gorm.DB) error {
	if t == nil {
		return nil
	}
	for _, kind := range ExecutionOutboxEvents(t) {
		outbox, err := NewExecutionOutbox(t, kind, t.Product)
		if err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(outbox).Error; err != nil {
			return err
		}
	}
	return nil
}

type Template struct {
	Name          string                 `json:"name"`
	ShortName     string                 `json:"shortName,omitempty"`
	Domain        string                 `json:"domain,omitempty"`
	Workflow      string                 `json:"workflow,omitempty"`
	Path          string                 `json:"path,omitempty"`
	Description   string                 `json:"description"`
	InputFields   []string               `json:"input_fields,omitempty"`
	DefaultInputs map[string]interface{} `json:"default_inputs,omitempty"`
}

type AnalysisStage struct {
	Code    string `json:"code"`
	Label   string `json:"label"`
	Weight  int    `json:"weight"`
	Percent int    `json:"percent"`
	Status  string `json:"status"`
}

type AnalysisProgress struct {
	Percent        int             `json:"percent"`
	ProfileVersion string          `json:"profile_version"`
	ActiveStages   []string        `json:"active_stages"`
	Stages         []AnalysisStage `json:"stages"`
}

type Liveness struct {
	State      string     `json:"state"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
}

type AgentLiveness struct {
	State              string     `json:"state"`
	LastCollectedAt    *time.Time `json:"last_collected_at,omitempty"`
	LastProgressPushAt *time.Time `json:"last_progress_push_at,omitempty"`
	CollectionStatus   string     `json:"collection_status,omitempty"`
	ErrorCode          string     `json:"error_code,omitempty"`
}
