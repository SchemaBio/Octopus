// Package users provides an explicit-DB user repository and authentication
// helper usable by self-hosted SchemaBio products without global DB state.
package users

import (
	"errors"
	"fmt"
	"strings"

	"github.com/SchemaBio/Octopus/pkg/auth"
	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository performs explicit-DB queries against the users table.
type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) DB() *gorm.DB { return r.db }

func (r *Repository) FindByID(id uint) (*coremodel.User, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	var user coremodel.User
	if err := r.db.First(&user, id).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

func (r *Repository) FindByEmail(email string) (*coremodel.User, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	var user coremodel.User
	if err := r.db.Where("LOWER(email) = LOWER(?)", strings.TrimSpace(email)).First(&user).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

func (r *Repository) Create(user *coremodel.User) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("database not initialized")
	}
	return r.db.Create(user).Error
}

func (r *Repository) Update(user *coremodel.User) error {
	if r == nil || r.db == nil {
		return fmt.Errorf("database not initialized")
	}
	return r.db.Save(user).Error
}

// Service implements core account lookup, bootstrap admin creation, and
// satisfies middleware.UserPrincipalLookup.
type Service struct {
	repo  *Repository
	cfg   *config.Config
	perms *auth.PermissionSet
	jwt   *auth.JWTService
}

func NewService(db *gorm.DB, cfg *config.Config, perms *auth.PermissionSet) *Service {
	var jwtCfg config.JWTConfig
	if cfg != nil {
		jwtCfg = cfg.JWT
	}
	return &Service{
		repo:  NewRepository(db),
		cfg:   cfg,
		perms: perms,
		jwt:   auth.NewJWTService(jwtCfg),
	}
}

// LookupPrincipal satisfies middleware.UserPrincipalLookup.
func (s *Service) LookupPrincipal(userID uint) (*auth.Principal, error) {
	u, err := s.repo.FindByID(userID)
	if err != nil {
		return nil, err
	}
	return &auth.Principal{
		ID:           u.ID,
		Email:        u.Email,
		Role:         string(u.SystemRole),
		IsActive:     u.IsActive,
		TokenVersion: u.TokenVersion,
	}, nil
}

// EffectivePermissions resolves the canonical permission slice for a user.
func (s *Service) EffectivePermissions(u *coremodel.User) []string {
	if u == nil {
		return []string{}
	}
	if u.SystemRole == coremodel.SystemRoleSuperAdmin {
		return s.perms.All()
	}
	if s.perms == nil {
		return []string{}
	}
	norm, err := s.perms.Normalize(u.Permissions)
	if err != nil {
		return []string{}
	}
	return norm
}

// CreateDefaultAdmin idempotently creates the bootstrap super-admin account.
func (s *Service) CreateDefaultAdmin(email, password, name string) (*coremodel.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if existing, err := s.repo.FindByEmail(email); err == nil && existing != nil {
		return existing, nil
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	clientHash := s.cfg != nil && s.cfg.JWT.ClientPasswordHashEnabled
	prepared := auth.PreparePassword(password, email, clientHash)
	hashed, err := auth.HashPassword(prepared)
	if err != nil {
		return nil, err
	}
	username := email
	if len(username) > 50 {
		username = username[:50]
	}
	admin := &coremodel.User{
		Username:       username,
		Email:          email,
		Name:           name,
		Password:       hashed,
		SystemRole:     coremodel.SystemRoleSuperAdmin,
		StorageFolder:  uuid.NewString(),
		IsActive:       true,
		ApprovalStatus: coremodel.ApprovalStatusApproved,
		TokenVersion:   1,
	}
	if err := s.repo.Create(admin); err != nil {
		return nil, err
	}
	return admin, nil
}
