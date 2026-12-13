// Package database provides explicit GORM PostgreSQL connection initialization,
// composable migration execution, and tenant-scoping helpers without global DB state.
package database

import (
	"fmt"

	"github.com/SchemaBio/Octopus/pkg/config"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Open initializes and returns an explicit *gorm.DB handle.
func Open(cfg config.DatabaseConfig, serverMode string) (*gorm.DB, error) {
	gormLogger := logger.Default.LogMode(logger.Info)
	if serverMode == "release" {
		gormLogger = logger.Default.LogMode(logger.Warn)
	}
	db, err := gorm.Open(postgres.Open(cfg.DSN), &gorm.Config{
		Logger: gormLogger,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect database: %w", err)
	}
	return db, nil
}

// MigrationHook executes an idempotent schema or data migration step.
type MigrationHook func(db *gorm.DB) error

// Migrator runs pre-hooks, GORM AutoMigrate models, and post-hooks in order.
type Migrator struct {
	PreHooks  []MigrationHook
	Models    []interface{}
	PostHooks []MigrationHook
}

// Run executes all registered hooks and AutoMigrate steps against db.
func (m *Migrator) Run(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	for _, hook := range m.PreHooks {
		if hook == nil {
			continue
		}
		if err := hook(db); err != nil {
			return err
		}
	}
	if len(m.Models) > 0 {
		if err := db.AutoMigrate(m.Models...); err != nil {
			return fmt.Errorf("failed to auto migrate: %w", err)
		}
	}
	for _, hook := range m.PostHooks {
		if hook == nil {
			continue
		}
		if err := hook(db); err != nil {
			return err
		}
	}
	return nil
}

// TenantIDForIdentity returns the canonical server-derived tenant scope key.
func TenantIDForIdentity(externalOrgID string, userID uint) string {
	if externalOrgID != "" {
		return "org:" + externalOrgID
	}
	if userID != 0 {
		return fmt.Sprintf("user:%d", userID)
	}
	return ""
}
