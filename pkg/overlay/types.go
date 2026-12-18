// Package overlay implements the wire protocol and HMAC-signed client used by
// SchemaBio product backends to communicate with the Cuttlefish SaaS control plane.
package overlay

import (
	"encoding/json"
	"time"
)

const (
	AdmissionActionCreate = "create"
	AdmissionActionStart  = "start"
	AdmissionActionRetry  = "retry"
)

const (
	TaskEventCreated          = "task.created"
	TaskEventRunning          = "task.running"
	TaskEventQueued           = "task.queued"
	TaskEventCompleted        = "task.completed"
	TaskEventArchiveCompleted = "task.archive_completed"
	TaskEventFailed           = "task.failed"
	TaskEventCancelled        = "task.cancelled"
	TaskEventStartFailed      = "task.start_failed"
)

const (
	BillingCodeCNVBaselineInput = "cnv_baseline_input_gib"
	BillingCodeResultZIP        = "result_zip_download"
	BillingCodeResultBAM        = "result_bam_download_gb"
)

const (
	RoleSuperAdmin = "SUPER_ADMIN"
	RoleUser       = "USER"
)

// Actor carries the authenticated principal forwarded by an overlay control plane.
// Self-hosted deployments populate this from the local JWT.
type Actor struct {
	SharedInstance bool   `json:"-"`
	OrgRole        string `json:"org_role,omitempty"`
	UserID         uint   `json:"user_id,omitempty"`
	Email          string `json:"email,omitempty"`
	Role           string `json:"role,omitempty"`
	OrgID          string `json:"org_id,omitempty"`
}

// ResourceMaintenance is restricted to the creator or a verified administrator
// in the selected organization.
func (a Actor) ResourceMaintenance(owner uint) bool {
	return a.UserID != 0 && (a.SharedInstance || a.UserID == owner || a.Role == RoleSuperAdmin || (a.OrgID != "" && (a.OrgRole == "ORG_ADMIN" || a.OrgRole == "PLATFORM_ADMIN")))
}

// TaskSnapshot is the stable task summary sent to the overlay control plane.
type TaskSnapshot struct {
	Product          string     `json:"product,omitempty"`
	ReasonCode       string     `json:"reason_code,omitempty"`
	Version          uint64     `json:"version,omitempty"`
	ID               string     `json:"id"`
	UUID             string     `json:"uuid"`
	Name             string     `json:"name"`
	SampleID         string     `json:"sample_id,omitempty"`
	InternalID       string     `json:"internal_id,omitempty"`
	Pipeline         string     `json:"pipeline,omitempty"`
	PipelineVersion  string     `json:"pipeline_version,omitempty"`
	Template         string     `json:"template,omitempty"`
	Executor         string     `json:"executor,omitempty"`
	Status           string     `json:"status"`
	Progress         int        `json:"progress"`
	EstimatedMinutes int        `json:"estimated_minutes,omitempty"`
	OrgID            string     `json:"org_id,omitempty"`
	CreatedBy        uint       `json:"created_by,omitempty"`
	Error            string     `json:"error,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	AttemptID        string     `json:"attempt_id,omitempty"`
}

// TaskAdmissionRequest asks the control plane whether a task operation may proceed.
type TaskAdmissionRequest struct {
	Product     string       `json:"product,omitempty"`
	Action      string       `json:"action"`
	Actor       Actor        `json:"actor"`
	Task        TaskSnapshot `json:"task"`
	RequestedAt time.Time    `json:"requested_at"`
}

// TaskAdmissionResponse is returned by the control plane admission endpoint.
type TaskAdmissionResponse struct {
	Allowed  bool                   `json:"allowed"`
	Reason   string                 `json:"reason,omitempty"`
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// TaskEventRequest notifies the control plane about task lifecycle transitions.
type TaskEventRequest struct {
	Product        string       `json:"product,omitempty"`
	EventID        string       `json:"event_id,omitempty"`
	Version        uint64       `json:"version,omitempty"`
	Event          string       `json:"event"`
	Actor          Actor        `json:"actor"`
	Task           TaskSnapshot `json:"task"`
	PreviousStatus string       `json:"previous_status,omitempty"`
	OccurredAt     time.Time    `json:"occurred_at"`
	Message        string       `json:"message,omitempty"`
}

type CVMInputDownload struct {
	ObjectKey         string `json:"object_key"`
	URL               string `json:"url"`
	Target            string `json:"target"`
	ExpectedSizeBytes int64  `json:"expected_size_bytes,omitempty"`
	ValidationRole    string `json:"validation_role,omitempty"`
	PairKey           string `json:"pair_key,omitempty"`
}

type CVMInlineFile struct {
	Target  string `json:"target"`
	Content string `json:"content"`
}

type CVMExecutionSpec struct {
	ProfileID               string             `json:"profile_id,omitempty"`
	Template                string             `json:"template"`
	ReferenceGenome         string             `json:"reference_genome"`
	WorkflowContractVersion string             `json:"workflow_contract_version"`
	Inputs                  json.RawMessage    `json:"inputs"`
	Downloads               []CVMInputDownload `json:"downloads,omitempty"`
	InlineFiles             []CVMInlineFile    `json:"inline_files,omitempty"`
}

type CVMDispatchRequest struct {
	Product     string           `json:"product,omitempty"`
	Actor       Actor            `json:"actor"`
	Task        TaskSnapshot     `json:"task"`
	AttemptID   string           `json:"attempt_id"`
	Execution   CVMExecutionSpec `json:"execution"`
	RequestedAt time.Time        `json:"requested_at"`
}

type CVMInputRefreshRequest struct {
	TaskUUID                string `json:"task_uuid"`
	AttemptID               string `json:"attempt_id"`
	WorkflowContractVersion string `json:"workflow_contract_version,omitempty"`
}

type CVMInputRefreshResponse struct {
	TaskUUID  string           `json:"task_uuid"`
	AttemptID string           `json:"attempt_id"`
	Execution CVMExecutionSpec `json:"execution"`
}

type CVMDispatchResponse struct {
	Accepted        bool       `json:"accepted"`
	AttemptID       string     `json:"attempt_id"`
	InstanceID      string     `json:"instance_id,omitempty"`
	InstanceState   string     `json:"instance_state,omitempty"`
	Reason          string     `json:"reason,omitempty"`
	RetryAt         *time.Time `json:"retry_at,omitempty"`
	RetryDeadlineAt *time.Time `json:"retry_deadline_at,omitempty"`
	RetryCount      int        `json:"retry_count,omitempty"`
}

type CVMCancelRequest struct {
	Product   string `json:"product,omitempty"`
	Actor     Actor  `json:"actor"`
	TaskUUID  string `json:"task_uuid"`
	AttemptID string `json:"attempt_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type CVMStateEvent struct {
	Product             string     `json:"product,omitempty"`
	EventID             string     `json:"event_id,omitempty"`
	Version             uint64     `json:"version,omitempty"`
	ExecutionPhase      string     `json:"execution_phase,omitempty"`
	ReasonCode          string     `json:"reason_code,omitempty"`
	BootstrapPhase      string     `json:"bootstrap_phase,omitempty"`
	DiagnosticSummary   string     `json:"diagnostic_summary,omitempty"`
	TaskUUID            string     `json:"task_uuid"`
	AttemptID           string     `json:"attempt_id"`
	InstanceID          string     `json:"instance_id,omitempty"`
	InstanceState       string     `json:"instance_state"`
	TaskStatus          string     `json:"task_status,omitempty"`
	Message             string     `json:"message,omitempty"`
	StartedAt           *time.Time `json:"started_at,omitempty"`
	FinishedAt          *time.Time `json:"finished_at,omitempty"`
	LastHeartbeatAt     *time.Time `json:"last_heartbeat_at,omitempty"`
	DiagnosticFailureAt *time.Time `json:"diagnostic_failure_at,omitempty"`
	DiagnosticHoldUntil *time.Time `json:"diagnostic_hold_until,omitempty"`
	RetryAt             *time.Time `json:"retry_at,omitempty"`
	RetryDeadlineAt     *time.Time `json:"retry_deadline_at,omitempty"`
	RetryCount          int        `json:"retry_count,omitempty"`
	OccurredAt          time.Time  `json:"occurred_at"`
}

type CreditChargeRequest struct {
	Product     string `json:"product,omitempty"`
	Actor       Actor  `json:"actor"`
	OrgID       string `json:"org_id,omitempty"`
	ReferenceID string `json:"reference_id"`
	Credits     int    `json:"credits,omitempty"`
	BillingCode string `json:"billing_code,omitempty"`
	Quantity    int    `json:"quantity,omitempty"`
	Description string `json:"description,omitempty"`
}

type CreditRefundRequest struct {
	Product     string `json:"product,omitempty"`
	Actor       Actor  `json:"actor"`
	OrgID       string `json:"org_id,omitempty"`
	ReferenceID string `json:"reference_id"`
}

type CreditResponse struct {
	Allowed        bool   `json:"allowed"`
	Reason         string `json:"reason,omitempty"`
	Balance        int    `json:"balance,omitempty"`
	CreditsCharged int    `json:"credits_charged,omitempty"`
}

// ManagedStorageSettings contains shared COS/S3 settings fetched from Cuttlefish.
type ManagedStorageSettings struct {
	Region          string `json:"region"`
	Bucket          string `json:"bucket"`
	SecretID        string `json:"secret_id"`
	SecretKey       string `json:"secret_key"`
	ReferenceBucket string `json:"reference_bucket"`
}
