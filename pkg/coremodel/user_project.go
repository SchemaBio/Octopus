// Package coremodel defines the domain-agnostic GORM models shared across all
// SchemaBio product backends (YiJian germline, ZhiJi somatic, etc.).
//
// Table names, column names, and indexes preserve 100% compatibility with
// existing PostgreSQL octopus databases for zero-ETL in-place upgrades.
package coremodel

import "time"

type SystemRole string

const (
	SystemRoleSuperAdmin SystemRole = "SUPER_ADMIN"
	SystemRoleUser       SystemRole = "USER"
)

type ApprovalStatus string

const (
	ApprovalStatusApproved ApprovalStatus = "approved"
	ApprovalStatusPending  ApprovalStatus = "pending"
	ApprovalStatusRejected ApprovalStatus = "rejected"
)

// User represents a self-hosted local user account.
type User struct {
	Permissions      []string       `json:"-" gorm:"serializer:json;type:jsonb;not null;default:'[]'"`
	ID               uint           `json:"id" gorm:"primaryKey"`
	Username         string         `json:"-" gorm:"uniqueIndex;size:50;not null"`
	Password         string         `json:"-" gorm:"size:255;not null"`
	Email            string         `json:"email" gorm:"uniqueIndex;size:100;not null"`
	Name             string         `json:"name" gorm:"size:100;not null"`
	SystemRole       SystemRole     `json:"system_role" gorm:"size:20;default:USER"`
	StorageFolder    string         `json:"-" gorm:"size:36;index"`
	IsActive         bool           `json:"is_active" gorm:"default:true"`
	ApprovalStatus   ApprovalStatus `json:"approval_status" gorm:"size:20;default:approved"`
	TokenVersion     int            `json:"-" gorm:"default:1;not null"`
	ResetToken       string         `json:"-" gorm:"size:100"`
	ResetTokenExpiry *time.Time     `json:"-" gorm:"type:timestamptz"`
	CreatedAt        time.Time      `json:"created_at" gorm:"type:timestamptz"`
	UpdatedAt        time.Time      `json:"updated_at" gorm:"type:timestamptz"`
}

func (User) TableName() string { return "users" }

// OrganizationReset is a durable fence and receipt for SaaS workspace resets.
type OrganizationReset struct {
	OrgID     string `gorm:"index;size:36;not null" json:"org_id"`
	ID        string `gorm:"primaryKey;size:36" json:"id"`
	State     string `gorm:"size:20;not null" json:"state"`
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (OrganizationReset) TableName() string { return "organization_resets" }

type ProjectStatus string

const (
	ProjectStatusActive    ProjectStatus = "active"
	ProjectStatusCompleted ProjectStatus = "completed"
	ProjectStatusArchived  ProjectStatus = "archived"
	ProjectStatusCancelled ProjectStatus = "cancelled"
)

type Project struct {
	ExternalOrgID string        `json:"-" gorm:"size:100;not null;default:'';index"`
	ID            uint          `json:"id" gorm:"primaryKey"`
	ProjectCode   string        `json:"project_code" gorm:"uniqueIndex;size:50;not null"`
	ProjectName   string        `json:"project_name" gorm:"size:100;not null"`
	Description   string        `json:"description" gorm:"type:text"`
	Panel         string        `json:"panel" gorm:"size:50"`
	Status        ProjectStatus `json:"status" gorm:"size:20;default:active"`
	CreatedBy     uint          `json:"created_by" gorm:"index"`
	CreatedAt     time.Time     `json:"created_at" gorm:"autoCreateTime;type:timestamptz"`
	UpdatedAt     time.Time     `json:"updated_at" gorm:"autoUpdateTime;type:timestamptz"`
}

func (Project) TableName() string { return "projects" }
