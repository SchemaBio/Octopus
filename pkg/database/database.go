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
// Duplicate models targeting the same SQL table are deduplicated with the last
// registration taking precedence so domain plugins extending a core table (for
// example adding a product column to tasks) migrate that table once with a
// single authoritative GORM model.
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
	models, err := DeduplicateModels(db, m.Models)
	if err != nil {
		return fmt.Errorf("failed to resolve migration models: %w", err)
	}
	if len(models) > 0 {
		if err := db.AutoMigrate(models...); err != nil {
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

// DeduplicateModels resolves GORM table names for models and keeps only the
// last registration for each table while preserving first-seen table order.
func DeduplicateModels(db *gorm.DB, models []interface{}) ([]interface{}, error) {
	if len(models) == 0 {
		return nil, nil
	}
	order := make([]string, 0, len(models))
	byTable := make(map[string]interface{}, len(models))
	for _, item := range models {
		if item == nil {
			continue
		}
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(item); err != nil {
			return nil, err
		}
		table := stmt.Schema.Table
		if _, exists := byTable[table]; !exists {
			order = append(order, table)
		}
		byTable[table] = item
	}
	out := make([]interface{}, 0, len(order))
	for _, table := range order {
		out = append(out, byTable[table])
	}
	return out, nil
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
