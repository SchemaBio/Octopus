package coremodel

import "time"

type UploadFileType string

const (
	UploadFileTypeVCF         UploadFileType = "vcf"
	UploadFileTypeFastqPaired UploadFileType = "fastq_paired"
	UploadFileTypeFastqSingle UploadFileType = "fastq_single"
	UploadFileTypeBed         UploadFileType = "bed"
	UploadFileTypeOther       UploadFileType = "other"
)

type UploadProvider string

const (
	UploadProviderLocal UploadProvider = "local"
	UploadProviderS3    UploadProvider = "s3"
)

type UploadJobStatus string

const (
	UploadJobStatusPending   UploadJobStatus = "pending"
	UploadJobStatusUploading UploadJobStatus = "uploading"
	UploadJobStatusCompleted UploadJobStatus = "completed"
	UploadJobStatusFailed    UploadJobStatus = "failed"
	UploadJobStatusDeleting  UploadJobStatus = "deleting"
	UploadJobStatusDeleted   UploadJobStatus = "deleted"
)

const (
	DataUploadPolicyVersion = "saas-data-retention-v2"
	BEDUploadPolicyVersion  = "saas-bed-storage-v1"
	SaaSMaxUploadFileBytes  = int64(20) * 1024 * 1024 * 1024
	MultipartThresholdBytes = int64(64) * 1024 * 1024
	MultipartPartSizeBytes  = int64(32) * 1024 * 1024
)

type ReadType string

const (
	ReadTypeVCF    ReadType = "vcf"
	ReadTypeRead1  ReadType = "read1"
	ReadTypeRead2  ReadType = "read2"
	ReadTypeSingle ReadType = "single"
	ReadTypeBed    ReadType = "bed"
)

type FileStatus string

const (
	FileStatusPending   FileStatus = "pending"
	FileStatusUploading FileStatus = "uploading"
	FileStatusCompleted FileStatus = "completed"
	FileStatusFailed    FileStatus = "failed"
	FileStatusMissing   FileStatus = "missing"
	FileStatusDeleting  FileStatus = "deleting"
	FileStatusDeleted   FileStatus = "deleted"
)

type UploadJob struct {
	ID                         uint            `json:"-" gorm:"primaryKey"`
	UUID                       string          `json:"id" gorm:"uniqueIndex;size:36;not null"`
	UserID                     uint            `json:"user_id" gorm:"index;not null"`
	ExternalOrgID              string          `json:"-" gorm:"size:100;index"`
	SampleID                   string          `json:"sample_id" gorm:"size:36;index"`
	InternalID                 string          `json:"internal_id,omitempty" gorm:"size:100;index"`
	Name                       string          `json:"name" gorm:"size:255;not null"`
	FileType                   UploadFileType  `json:"file_type" gorm:"size:50;not null"`
	ReferenceGenome            string          `json:"reference_genome,omitempty" gorm:"size:20;index"`
	Provider                   UploadProvider  `json:"provider" gorm:"size:20;not null;default:local"`
	Status                     UploadJobStatus `json:"status" gorm:"size:20;not null;default:pending"`
	UploadPolicyVersion        string          `json:"upload_policy_version,omitempty" gorm:"size:64"`
	UploadPolicyAcknowledgedAt *time.Time      `json:"upload_policy_acknowledged_at,omitempty" gorm:"type:timestamptz"`
	CreatedAt                  time.Time       `json:"created_at" gorm:"type:timestamptz"`
	UpdatedAt                  time.Time       `json:"updated_at" gorm:"type:timestamptz"`
}

func (UploadJob) TableName() string { return "upload_jobs" }

type UploadFile struct {
	ID         uint       `json:"-" gorm:"primaryKey"`
	UUID       string     `json:"id" gorm:"uniqueIndex;size:36;not null"`
	JobID      uint       `json:"-" gorm:"index;not null"`
	JobUUID    string     `json:"job_id" gorm:"size:36;index"`
	FileName   string     `json:"file_name" gorm:"size:500;not null"`
	StorageKey string     `json:"storage_key" gorm:"size:1000;not null"`
	FileSize   int64      `json:"file_size" gorm:"default:0"`
	ReadType   ReadType   `json:"read_type" gorm:"size:20;not null"`
	Status     FileStatus `json:"status" gorm:"size:20;not null;default:pending"`
	CreatedAt  time.Time  `json:"created_at" gorm:"type:timestamptz"`
	UpdatedAt  time.Time  `json:"updated_at" gorm:"type:timestamptz"`
}

func (UploadFile) TableName() string { return "upload_files" }

type UploadMultipartSession struct {
	ID          uint       `json:"-" gorm:"primaryKey"`
	UUID        string     `json:"id" gorm:"uniqueIndex;size:36;not null"`
	FileUUID    string     `json:"file_id" gorm:"size:36;index;not null"`
	JobUUID     string     `json:"job_id" gorm:"size:36;index;not null"`
	StorageKey  string     `json:"-" gorm:"size:1000;not null"`
	UploadID    string     `json:"-" gorm:"size:500;not null"`
	PartSize    int64      `json:"part_size" gorm:"not null"`
	FileSize    int64      `json:"file_size" gorm:"not null"`
	Status      string     `json:"status" gorm:"size:20;not null;default:active;index"`
	CreatedAt   time.Time  `json:"created_at" gorm:"type:timestamptz"`
	UpdatedAt   time.Time  `json:"updated_at" gorm:"type:timestamptz"`
	CompletedAt *time.Time `json:"completed_at,omitempty" gorm:"type:timestamptz"`
}

func (UploadMultipartSession) TableName() string { return "upload_multipart_sessions" }

type UploadMultipartPart struct {
	ID          uint      `json:"-" gorm:"primaryKey"`
	SessionUUID string    `json:"session_id" gorm:"size:36;uniqueIndex:upload_multipart_part;not null"`
	PartNumber  int       `json:"part_number" gorm:"uniqueIndex:upload_multipart_part;not null"`
	ETag        string    `json:"etag" gorm:"size:500;not null"`
	Size        int64     `json:"size" gorm:"not null"`
	CreatedAt   time.Time `json:"created_at" gorm:"type:timestamptz"`
	UpdatedAt   time.Time `json:"updated_at" gorm:"type:timestamptz"`
}

func (UploadMultipartPart) TableName() string { return "upload_multipart_parts" }

type DataAssetSource string

const (
	DataAssetSourceUpload      DataAssetSource = "upload"
	DataAssetSourceScanner     DataAssetSource = "scanner"
	DataAssetSourceLocalImport DataAssetSource = "local_import"
)

type DataAsset struct {
	LocalImportPairID         *string         `json:"-" gorm:"size:36;index"`
	ValidationStatus          string          `json:"validation_status" gorm:"size:32;not null;default:'pending'"`
	ValidationCode            string          `json:"validation_code" gorm:"size:80;not null;default:''"`
	ValidationSHA256          string          `json:"-" gorm:"size:64;not null;default:''"`
	ValidationReferenceSHA256 string          `json:"-" gorm:"size:64;not null;default:''"`
	ValidatedAt               *time.Time      `json:"validated_at,omitempty"`
	ID                        uint            `json:"-" gorm:"primaryKey"`
	UUID                      string          `json:"id" gorm:"uniqueIndex;size:36;not null"`
	ExternalOrgID             string          `json:"-" gorm:"size:100;index"`
	CreatedBy                 uint            `json:"-" gorm:"index;not null"`
	UploadFileID              *uint           `json:"-" gorm:"uniqueIndex"`
	Provider                  UploadProvider  `json:"provider" gorm:"size:20;index;uniqueIndex:idx_data_assets_provider_key;not null"`
	StorageKey                string          `json:"-" gorm:"size:1000;uniqueIndex:idx_data_assets_provider_key;not null"`
	FileName                  string          `json:"file_name" gorm:"size:500;not null"`
	InternalID                string          `json:"internal_id,omitempty" gorm:"size:100;index"`
	FileSize                  int64           `json:"file_size" gorm:"default:0"`
	ReadType                  ReadType        `json:"read_type" gorm:"size:20;index;not null"`
	ReferenceGenome           string          `json:"reference_genome,omitempty" gorm:"size:20;index"`
	Status                    FileStatus      `json:"status" gorm:"size:20;index;not null;default:pending"`
	Source                    DataAssetSource `json:"source" gorm:"size:20;index;not null;default:upload"`
	ExpiresAt                 *time.Time      `json:"expires_at,omitempty" gorm:"index;type:timestamptz"`
	CreatedAt                 time.Time       `json:"created_at" gorm:"type:timestamptz"`
	UpdatedAt                 time.Time       `json:"updated_at" gorm:"type:timestamptz"`
}

func (DataAsset) TableName() string { return "data_assets" }

type TaskDataAsset struct {
	ID         uint   `json:"-" gorm:"primaryKey"`
	TaskUUID   string `json:"-" gorm:"size:36;index;uniqueIndex:idx_task_asset_role;not null"`
	AssetID    uint   `json:"-" gorm:"index;not null"`
	InputRole  string `json:"-" gorm:"size:40;uniqueIndex:idx_task_asset_role;not null"`
	InputIndex int    `json:"-" gorm:"uniqueIndex:idx_task_asset_role;not null"`
}

func (TaskDataAsset) TableName() string { return "task_data_assets" }
