package coremodel

import "time"

// RetentionJob tracks scheduled physical destruction for expired SaaS resources.
type RetentionJob struct {
	ID          string     `gorm:"primaryKey;size:80"`
	Kind        string     `gorm:"size:16;not null"`
	ResourceID  string     `gorm:"size:36;not null"`
	OrgID       string     `gorm:"size:100"`
	DueAt       time.Time  `gorm:"index;not null"`
	LeaseID     string     `gorm:"size:36"`
	LeaseUntil  *time.Time `gorm:"index"`
	NextRetryAt *time.Time `gorm:"index"`
	Attempts    int
	LastError   string `gorm:"size:64"`
}

func (RetentionJob) TableName() string { return "retention_jobs" }

func TaskRetentionDeadline(created time.Time) time.Time { return created.UTC().Add(720 * time.Hour) }

// BAMRetentionJob tracks 7-day alignment/BAM physical purge snapshots.
type BAMRetentionJob struct {
	PurgeVersions  bool       `gorm:"not null;default:false" json:"-"`
	ID             string     `gorm:"primaryKey;size:36" json:"id"`
	TaskUUID       string     `gorm:"uniqueIndex:bam_attempt;size:36" json:"task_uuid"`
	OrgID          string     `gorm:"uniqueIndex:bam_attempt;size:36" json:"org_id"`
	AttemptID      string     `gorm:"uniqueIndex:bam_attempt;size:36" json:"attempt_id"`
	Bucket         string     `json:"bucket"`
	CompletedAt    time.Time  `json:"completed_at"`
	ExpiresAt      time.Time  `gorm:"index" json:"expires_at"`
	Status         string     `gorm:"index;size:32" json:"status"`
	ManifestKey    string     `json:"manifest_key"`
	ManifestSHA256 string     `json:"manifest_sha256"`
	PlanJSON       string     `gorm:"type:jsonb;not null;default:'[]'" json:"-"`
	LeaseID        string     `json:"-"`
	LeaseUntil     *time.Time `json:"-"`
	NextRetryAt    *time.Time `json:"next_retry_at,omitempty"`
	Attempts       int        `json:"attempts"`
	ErrorCode      string     `json:"error_code,omitempty"`
	DeletedAt      *time.Time `json:"deleted_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func (BAMRetentionJob) TableName() string { return "bam_retention_jobs" }

type BAMRetentionEvent struct {
	ID        uint64 `gorm:"primaryKey"`
	JobID     string `gorm:"index;size:36"`
	Action    string `gorm:"size:32"`
	ObjectKey string
	ErrorCode string `gorm:"size:80"`
	CreatedAt time.Time
}

func (BAMRetentionEvent) TableName() string { return "bam_retention_events" }

// CoreModels returns all domain-agnostic GORM models managed by the Octopus core framework.
func CoreModels() []interface{} {
	return []interface{}{
		&OrganizationReset{},
		&CVMSubmission{},
		&CVMCancellation{},
		&ExecutionOutbox{},
		&RetentionJob{},
		&BAMRetentionJob{},
		&BAMRetentionEvent{},
		&User{},
		&Project{},
		&Task{},
		&UploadJob{},
		&UploadFile{},
		&UploadMultipartSession{},
		&UploadMultipartPart{},
		&DataAsset{},
		&TaskDataAsset{},
	}
}
