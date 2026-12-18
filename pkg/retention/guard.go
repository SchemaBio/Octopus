package retention

import (
	"context"
	"fmt"
	"time"

	"github.com/SchemaBio/Octopus/pkg/storage"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GORMStorageGuard implements storage.RetentionGuard using an explicit *gorm.DB
// handle (zero global database state) to ensure presigned URLs and object writes
// never cross a task's retention deadline.
type GORMStorageGuard struct {
	db *gorm.DB
}

// NewGORMStorageGuard builds a DB-backed RetentionGuard for pkg/storage.S3Client.
func NewGORMStorageGuard(db *gorm.DB) *GORMStorageGuard {
	return &GORMStorageGuard{db: db}
}

func (g *GORMStorageGuard) CapPresignTTL(ctx context.Context, key string, ttl time.Duration) (time.Duration, error) {
	orgID, taskUUID, ok := storage.ParseWorkflowObjectKey(key)
	if !ok {
		return ttl, nil
	}
	if g == nil || g.db == nil {
		return 0, fmt.Errorf("retention identity unavailable")
	}
	var row struct {
		ExpiresAt *time.Time
	}
	if err := g.db.WithContext(ctx).Table("tasks").Select("expires_at").Where("uuid = ? AND external_org_id = ?", taskUUID, orgID).First(&row).Error; err != nil {
		return 0, fmt.Errorf("task unavailable")
	}
	if row.ExpiresAt == nil {
		return 0, fmt.Errorf("task deadline unavailable")
	}
	return storage.CapRetentionTTL(time.Now().UTC(), ttl, *row.ExpiresAt)
}

func (g *GORMStorageGuard) WithWriteLock(ctx context.Context, key string, write func() error) error {
	orgID, taskUUID, ok := storage.ParseWorkflowObjectKey(key)
	if !ok {
		return write()
	}
	if g == nil || g.db == nil {
		return fmt.Errorf("retention identity unavailable")
	}
	return g.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row struct{ ID string }
		if err := tx.Table("tasks").
			Select("id").
			Clauses(clause.Locking{Strength: "SHARE"}).
			Where("uuid = ? AND external_org_id = ? AND expires_at > ?", taskUUID, orgID, time.Now().UTC()).
			First(&row).Error; err != nil {
			return fmt.Errorf("task unavailable")
		}
		return write()
	})
}

// DomainEraser allows a product plugin (e.g. YiJian germline or ZhiJi somatic)
// to purge domain-specific database tables inside a retention sweep transaction.
type DomainEraser interface {
	EraseTaskDomainData(ctx context.Context, tx *gorm.DB, taskUUID, orgID string) error
	EraseSampleDomainData(ctx context.Context, tx *gorm.DB, sampleUUID, orgID string) error
}
