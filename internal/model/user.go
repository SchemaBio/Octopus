package model

import (
	"strconv"
	"time"
)

// SystemRole represents the system-level role of a user
type SystemRole string

const (
	SystemRoleSuperAdmin SystemRole = "SUPER_ADMIN"
	SystemRoleUser       SystemRole = "USER"
)

// ApprovalStatus tracks the optional administrator review state used by the
// shared permissions UI. Standalone registrations remain approved by default.
type ApprovalStatus string

const (
	ApprovalStatusApproved ApprovalStatus = "approved"
	ApprovalStatusPending  ApprovalStatus = "pending"
	ApprovalStatusRejected ApprovalStatus = "rejected"
)

// User represents a user account
type User struct {
	Permissions      []string       `json:"-" gorm:"serializer:json;type:jsonb;not null;default:'[]'"`
	ID               uint           `json:"id" gorm:"primaryKey"`
	Username         string         `json:"-" gorm:"uniqueIndex;size:50;not null"` // internal use only, not exposed in API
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

// LoginRequest represents login request body (frontend uses email)
type LoginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required"`
	Remember bool   `json:"remember"`
}

type ChangePasswordRequest struct {
	OldPassword string `json:"old_password" binding:"required"`
	NewPassword string `json:"new_password" binding:"required,min=8"`
}

// UserResponse is the user object returned in API responses
type UserResponse struct {
	Permissions    []string       `json:"permissions"`
	ID             string         `json:"id"`
	Email          string         `json:"email"`
	Name           string         `json:"name"`
	SystemRole     SystemRole     `json:"system_role"`
	IsActive       bool           `json:"is_active"`
	ApprovalStatus ApprovalStatus `json:"approval_status"`
	CreatedAt      string         `json:"created_at"`
	UpdatedAt      string         `json:"updated_at"`
}

// OrganizationInfo is kept only for frontend response compatibility.
type OrganizationInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description,omitempty"`
	OrgRole     string `json:"org_role"`
	JoinedAt    string `json:"joined_at"`
}

// LoginResponse represents login response (matches frontend LoginResponse)
type LoginResponse struct {
	User          UserResponse       `json:"user"`
	Organizations []OrganizationInfo `json:"organizations"`
	CurrentOrg    *OrganizationInfo  `json:"current_org,omitempty"`
	AccessToken   string             `json:"access_token"`
	RefreshToken  string             `json:"-"`
	ExpiresAt     string             `json:"expires_at"`
}

// RegisterRequest represents register request body
type RegisterRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required,min=6"`
	Name     string `json:"name"`
}

// RefreshRequest represents refresh token request
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
}

// RefreshResponse represents refresh token response
type RefreshResponse struct {
	Remember     bool   `json:"-"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"-"`
	ExpiresAt    string `json:"expires_at"`
}

// ForgotPasswordRequest is the request body for password reset request
type ForgotPasswordRequest struct {
	Email string `json:"email" binding:"required,email"`
}

// ResetPasswordRequest is the request body for password reset
type ResetPasswordRequest struct {
	Token       string `json:"token" binding:"required"`
	NewPassword string `json:"new_password" binding:"required,min=6"`
}

// ProfileUpdateRequest is the self-service profile update payload.
type ProfileUpdateRequest struct {
	Name string `json:"name" binding:"required"`
}

// AccountDeleteRequest is the self-service account deletion confirmation payload.
type AccountDeleteRequest struct {
	Email string `json:"email" binding:"required,email"`
}

// UserCreateRequest is the request body for creating a user (admin)
type UserCreateRequest struct {
	Permissions *[]string  `json:"permissions"`
	Email       string     `json:"email" binding:"required,email"`
	Name        string     `json:"name" binding:"required"`
	Password    string     `json:"password" binding:"required,min=6"`
	SystemRole  SystemRole `json:"system_role"`
}

// UserUpdateRequest is the request body for updating a user
type UserUpdateRequest struct {
	Permissions *[]string  `json:"permissions"`
	Name        string     `json:"name"`
	SystemRole  SystemRole `json:"system_role"`
	IsActive    *bool      `json:"is_active"`
}

// UserListQuery is the query parameters for listing users
type UserListQuery struct {
	Page     int    `form:"page" binding:"omitempty,min=1"`
	PageSize int    `form:"page_size" binding:"omitempty,min=1,max=100"`
	Search   string `form:"search"`
}

// UserListResponse is the response for listing users
type UserListResponse struct {
	Total int64          `json:"total"`
	Items []UserResponse `json:"items"`
}

// UserToResponse converts a User model to UserResponse
func UserToResponse(u *User) UserResponse {
	return UserResponse{
		Permissions:    u.EffectivePermissions(),
		ID:             formatID(u.ID),
		Email:          u.Email,
		Name:           u.Name,
		SystemRole:     u.SystemRole,
		IsActive:       u.IsActive,
		ApprovalStatus: u.ApprovalStatus,
		CreatedAt:      u.CreatedAt.Format(time.RFC3339),
		UpdatedAt:      u.UpdatedAt.Format(time.RFC3339),
	}
}

// formatID converts a uint ID to string
func formatID(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}
