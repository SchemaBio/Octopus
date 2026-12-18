// Package store provides encrypted persistence for AI jobs, events, work leases,
// evidence snapshots, human reviews, versioned provider profiles, and audit
// revisions over both PostgreSQL (default embedded mode using ai_* tables) and
// SQLite (SepiLens v2 SEP2 compatibility & standalone mode).
package store

import (
	"context"
	"errors"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/llm"
)

// JobStatus represents the execution lifecycle state of an AI job.
type JobStatus string

const (
	StatusQueued    JobStatus = "queued"
	StatusRunning   JobStatus = "running"
	StatusSucceeded JobStatus = "succeeded"
	StatusFailed    JobStatus = "failed"
	StatusCancelled JobStatus = "cancelled"
)

var (
	ErrJobNotFound        = errors.New("job not found")
	ErrJobAlreadyFinished = errors.New("job is already in a terminal state")
	ErrConflict           = errors.New("idempotency conflict")
	ErrProfileNotFound    = errors.New("provider profile not found")
	ErrProfileDeleted     = errors.New("deleted profile identity cannot be reused")
	ErrLeaseLost          = errors.New("task lease lost")
)

// Job holds metadata and encrypted result/error payloads for one evaluation task.
type Job struct {
	JobID          string    `json:"job_id"`
	TenantID       string    `json:"tenant_id"`
	EngineID       string    `json:"engine_id"`
	Status         JobStatus `json:"status"`
	ResultKind     string    `json:"result_kind"`
	RequestHash    string    `json:"request_hash"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	Stage          string    `json:"stage"`
	Progress       int       `json:"progress"`
	ResultJSON     string    `json:"result_json,omitempty"`
	ErrorJSON      string    `json:"error_json,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// JobEvent records one monotonic progress transition of a Job.
type JobEvent struct {
	ID          int64     `json:"id"`
	JobID       string    `json:"job_id"`
	Seq         int       `json:"seq"`
	Stage       string    `json:"stage"`
	PayloadJSON string    `json:"payload_json"`
	CreatedAt   time.Time `json:"created_at"`
}

// ReviewRecord captures one human expert review attached to an evaluation revision.
type ReviewRecord struct {
	ExpectedUpdatedAt      time.Time `json:"-"`
	ResultVersion          int       `json:"result_version"`
	ID                     int64     `json:"id"`
	EvaluationID           string    `json:"evaluation_id"`
	TenantID               string    `json:"tenant_id"`
	ReviewerID             string    `json:"reviewer_id"`
	Decision               string    `json:"decision"`
	Reason                 string    `json:"reason"`
	HumanOverride          bool      `json:"human_override"`
	ReviewedClassification string    `json:"reviewed_classification"`
	CreatedAt              time.Time `json:"created_at"`
}

// Profile stores a versioned, encrypted LLM provider profile.
type Profile struct {
	ID      string             `json:"id"`
	Version int                `json:"version"`
	Config  llm.ProviderConfig `json:"-"`
}

// AuditVersion captures one immutable historical revision of an evaluation result.
type AuditVersion struct {
	TenantID     string    `json:"tenant_id"`
	EvaluationID string    `json:"evaluation_id"`
	Version      int       `json:"version"`
	Payload      string    `json:"payload"`
	CreatedAt    time.Time `json:"created_at"`
}

// WorkTask represents a claimed unit of work dequeued by a workflow worker.
type WorkTask struct {
	JobID      string
	TenantID   string
	EngineID   string
	ResultKind string
	Payload    []byte
	Owner      string
}

// Dialect specifies SQL placeholder and table naming conventions.
type Dialect string

const (
	DialectPostgres Dialect = "postgres"
	DialectSQLite   Dialect = "sqlite"
)

// Store defines the complete encrypted persistence contract for the Octopus AI Runtime.
type Store interface {
	Ping(ctx context.Context) error
	Migrate(ctx context.Context) error
	InitializeEncryption(ctx context.Context) error
	RotateKey(ctx context.Context, oldCipher, newCipher *secure.Cipher) error
	Close() error

	// Jobs, events & reviews
	CreateJob(ctx context.Context, job Job) error
	GetJob(ctx context.Context, tenantID, jobID string) (Job, error)
	FindByIdempotency(ctx context.Context, tenantID, idempotencyKey string) (*Job, error)
	UpdateJobStatus(ctx context.Context, jobID string, status JobStatus, stage string, progress int, resultJSON, errorJSON *string) error
	AppendEvent(ctx context.Context, jobID, stage, payloadJSON string) (JobEvent, error)
	GetEvents(ctx context.Context, jobID string, afterSeq int) ([]JobEvent, error)
	CancelJob(ctx context.Context, tenantID, jobID string) error
	AddReview(ctx context.Context, review ReviewRecord) error
	GetReviews(ctx context.Context, tenantID, evaluationID string) ([]ReviewRecord, error)
	SaveAuditVersion(ctx context.Context, v AuditVersion) error
	GetAuditVersions(ctx context.Context, tenantID, evaluationID string) ([]AuditVersion, error)

	// Evidence snapshots
	SaveSnapshot(ctx context.Context, snapshot evidence.EvidenceSnapshot) error
	GetSnapshot(ctx context.Context, tenantID, evaluationID string) (*evidence.EvidenceSnapshot, error)
	SnapshotHistory(ctx context.Context, tenantID, evaluationID string) ([]evidence.EvidenceSnapshot, error)

	// Provider profiles
	SaveProfile(ctx context.Context, tenantID, profileID string, cfg llm.ProviderConfig, allowPrivate bool) (Profile, error)
	GetProfile(ctx context.Context, tenantID, profileID string, version int, allowPrivate bool) (Profile, error)
	DeleteProfile(ctx context.Context, tenantID, profileID string) error

	// Queue & lease coordination
	SubmitWork(ctx context.Context, tenantID, engineID, resultKind, idempotencyKey, requestHash string, payload []byte, inlineOwner string, lease time.Duration) (Job, bool, error)
	ReadWorkInput(ctx context.Context, tenantID, jobID string) ([]byte, error)
	ClaimNextWork(ctx context.Context, lease time.Duration) (WorkTask, bool, error)
	RenewLease(ctx context.Context, jobID, owner string, lease time.Duration) (bool, error)
	MarkExternalStarted(ctx context.Context, jobID, owner string) error
	CheckpointBaseline(ctx context.Context, tenantID, jobID string, resultJSON string, snapshot evidence.EvidenceSnapshot) error
	CompleteWork(ctx context.Context, tenantID, jobID, owner string, status JobStatus, stage string, resultJSON string, errorJSON *string, snapshot *evidence.EvidenceSnapshot) error
	FailWork(ctx context.Context, tenantID, jobID, owner, errorJSON string) error
	PurgeJob(ctx context.Context, tenantID, jobID string) error
	PurgeTenant(ctx context.Context, tenantID string) error
	ListExpiredJobs(ctx context.Context, before time.Time) ([][2]string, error)
}
