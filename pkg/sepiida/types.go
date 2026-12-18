package sepiida

import "time"

// Status represents a Sepiida workflow or task execution status.
type Status string

const (
	StatusUnknown   Status = "unknown"
	StatusReady     Status = "ready"
	StatusRunning   Status = "running"
	StatusSuccess   Status = "success"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Workflow represents workflow status reported by Sepiida.
type Workflow struct {
	ID          string     `json:"id"`
	UUID        string     `json:"uuid"`
	Name        string     `json:"name"`
	Status      Status     `json:"status"`
	StartTime   *time.Time `json:"start_time,omitempty"`
	EndTime     *time.Time `json:"end_time,omitempty"`
	OutputDir   string     `json:"output_dir"`
	OutputsJSON string     `json:"outputs_json,omitempty"`
	AgentID     string     `json:"agent_id,omitempty"`
	// Archive metadata fields
	Archived           bool       `json:"archived,omitempty"`
	ArchivedAt         *time.Time `json:"archived_at,omitempty"`
	ArchiveBase        string     `json:"archive_base,omitempty"`
	BasePath           string     `json:"base_path,omitempty"`
	ArchivePrefix      string     `json:"archive_prefix,omitempty"`
	ObjectPrefix       string     `json:"object_prefix,omitempty"`
	KeyPrefix          string     `json:"key_prefix,omitempty"`
	OutputsResolvedKey string     `json:"outputs_resolved_key,omitempty"`
	ArchivedCount      int        `json:"archived_count,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// Task represents an individual WDL task status reported by Sepiida.
type Task struct {
	ID         string     `json:"id"`
	WorkflowID string     `json:"workflow_id"`
	UUID       string     `json:"uuid"`
	Name       string     `json:"name"`
	JobName    string     `json:"job_name"`
	Status     Status     `json:"status"`
	StartTime  *time.Time `json:"start_time,omitempty"`
	EndTime    *time.Time `json:"end_time,omitempty"`
	Retries    int        `json:"retries"`
	Runtime    int        `json:"runtime"` // seconds
	CPU        int        `json:"cpu"`
	Memory     int        `json:"memory"` // MB
	Stdout     string     `json:"stdout,omitempty"`
	Stderr     string     `json:"stderr,omitempty"`
	OutputDir  string     `json:"output_dir"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// AgentSession represents liveness and collection telemetry for a Sepiida agent.
type AgentSession struct {
	UUID                      string     `json:"uuid"`
	AgentID                   string     `json:"agent_id"`
	AgentVersion              string     `json:"agent_version,omitempty"`
	CollectionIntervalSeconds int        `json:"collection_interval_seconds,omitempty"`
	LastCollectedAt           *time.Time `json:"last_collected_at,omitempty"`
	LastProgressPushAt        *time.Time `json:"last_progress_push_at,omitempty"`
	LastCollectionStatus      string     `json:"last_collection_status,omitempty"`
	LastErrorCode             string     `json:"last_error_code,omitempty"`
	State                     string     `json:"state,omitempty"`
}

// WorkflowResponse is the response envelope from Sepiida workflow queries.
type WorkflowResponse struct {
	Workflow Workflow `json:"workflow,omitempty"`
	Tasks    []Task   `json:"tasks,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// WorkflowsResponse is the response envelope for listing workflows.
type WorkflowsResponse struct {
	Workflows []Workflow `json:"workflows"`
	Total     int        `json:"total"`
}

// TasksResponse is the response envelope for listing tasks.
type TasksResponse struct {
	Tasks []Task `json:"tasks"`
	Total int    `json:"total"`
}

// ArchiveMetadata extracts normalized archive-related fields from a workflow.
type ArchiveMetadata struct {
	Archived           bool
	ArchivedAt         *time.Time
	ArchiveBase        string
	ArchivePrefix      string
	OutputsResolvedKey string
	ArchivedCount      int
}

// NormalizedArchiveMetadata extracts and normalizes archive metadata from the
// workflow, providing backward compatibility across Sepiida releases.
func (w *Workflow) NormalizedArchiveMetadata() ArchiveMetadata {
	return ArchiveMetadata{
		Archived:           w.Archived,
		ArchivedAt:         w.ArchivedAt,
		ArchiveBase:        firstNonEmptyString(w.ArchiveBase, w.BasePath),
		ArchivePrefix:      firstNonEmptyString(w.ArchivePrefix, w.ObjectPrefix, w.KeyPrefix),
		OutputsResolvedKey: w.OutputsResolvedKey,
		ArchivedCount:      w.ArchivedCount,
	}
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
