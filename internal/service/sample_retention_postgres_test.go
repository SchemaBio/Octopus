package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/internal/config"
	"github.com/SchemaBio/Octopus/internal/database"
	"github.com/SchemaBio/Octopus/internal/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestSampleInternalIDConflictClassification(t *testing.T) {
	for _, tc := range []struct {
		code, constraint string
		conflict         bool
	}{
		{"23505", "idx_samples_org_internal_id", true},
		{"23505", "idx_samples_user_internal_id", true},
		{"23505", "idx_samples_uuid", false},
		{"23514", "idx_samples_org_internal_id", false},
	} {
		err := &pgconn.PgError{Code: tc.code, ConstraintName: tc.constraint}
		if isSampleInternalIDConflict(err) != tc.conflict {
			t.Errorf("unexpected classification for %s on %s", tc.code, tc.constraint)
		}
	}
}

func TestSampleInternalIDReuseAfterExpiry(t *testing.T) {
	db := saasDBBeforeRetention(t)
	ctx := context.Background()
	actor := model.OverlayActor{OrgID: uuid.NewString(), UserID: 1}
	other := model.OverlayActor{OrgID: uuid.NewString(), UserID: 2}
	personal := model.OverlayActor{UserID: 3}
	// Existing installations can contain expired rows awaiting physical cleanup.
	seed := func(owner model.OverlayActor, id string, age int) string {
		t.Helper()
		key := uuid.NewString()
		if err := db.Exec(`INSERT INTO samples (uuid, external_org_id, created_by, internal_id, created_at)
			VALUES (?, ?, ?, ?, clock_timestamp() - ? * interval '1 hour')`,
			key, owner.OrgID, owner.UserID, id, age).Error; err != nil {
			t.Fatal(err)
		}
		return key
	}
	old := seed(actor, "reuse", 720)
	seed(actor, "rename", 721)
	seed(actor, "race", 721)
	seed(other, "reuse", 719)
	seed(personal, "reuse", 721)
	if err := database.EnableSaaSRetention(); err != nil {
		t.Fatal(err)
	}
	svc := NewSampleService(&config.Config{Edition: "saas"})
	request := func(owner model.OverlayActor, id string) (*model.Sample, error) {
		return svc.CreateSample(ctx, &model.SampleCreateRequest{
			InternalID: id, IdentityPolicyAcknowledged: true, IdentityPolicyVersion: "research-identity-v1",
		}, owner)
	}
	create := func(owner model.OverlayActor, id string) *model.Sample {
		t.Helper()
		sample, err := request(owner, id)
		if err != nil {
			t.Fatal(err)
		}
		return sample
	}
	fresh := create(actor, "reuse")
	if fresh == nil || fresh.UUID == old || fresh.ExpiresAt == nil || fresh.ExpiresAt.Sub(fresh.CreatedAt) != 720*time.Hour {
		t.Fatalf("expected a new sample with its own deadline, got %+v", fresh)
	}
	if create(actor, "reuse") != nil || create(other, "reuse") != nil {
		t.Fatal("duplicate active sample was accepted")
	}
	if create(personal, "reuse") == nil {
		t.Fatal("expired personal identifier was not released")
	}
	var expired model.Sample
	if err := db.Unscoped().First(&expired, "uuid = ?", old).Error; err != nil || expired.InternalID != "reuse" {
		t.Fatalf("old sample must remain intact for cleanup: %v", err)
	}
	found, err := svc.repo.FindScopedByIdentifier("reuse", actor)
	if err != nil || found.UUID != fresh.UUID {
		t.Fatalf("identifier did not resolve to the new sample: %v", err)
	}
	target := create(actor, "before-rename")
	if _, err := svc.UpdateSample(ctx, target.UUID, &model.SampleUpdateRequest{InternalID: "rename"}, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateSample(ctx, target.UUID, &model.SampleUpdateRequest{InternalID: "reuse"}, actor); !errors.Is(err, ErrSampleInternalIDExists) {
		t.Fatalf("unexpected rename conflict: %v", err)
	}

	type result struct {
		sample *model.Sample
		err    error
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			sample, err := request(actor, "race")
			results <- result{sample, err}
		}()
	}
	close(start)
	winners := 0
	for range 2 {
		r := <-results
		if r.err != nil {
			t.Errorf("unexpected error claiming expired ID: %v", r.err)
		}
		if r.sample != nil {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("expected one successful concurrent claim, got %d", winners)
	}
	// A subsequent startup must not restore the old all-rows unique indexes.
	if err := database.AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	if err := database.EnableSaaSRetention(); err != nil {
		t.Fatal(err)
	}
	if create(actor, "reuse") != nil {
		t.Fatal("active ID was released by a repeated migration")
	}

	// A delayed cleanup job must erase only the old UUID.
	overlay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer overlay.Close()
	cfg := &config.Config{Edition: "saas", RetentionCleanupEnabled: true,
		Overlay: config.OverlayConfig{Enabled: true, BaseURL: overlay.URL, SharedSecret: "test", Timeout: time.Second}}
	worker := NewRetentionService(cfg, NewTaskService(cfg))
	if err := worker.Scan(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := worker.Execute(ctx, "sample:"+old); err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err := db.Unscoped().Model(&model.Sample{}).Where("uuid = ?", old).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("expired sample not cleaned up: count=%d err=%v", remaining, err)
	}
	if _, err := svc.GetSampleScoped(ctx, fresh.UUID, actor); err != nil {
		t.Fatalf("cleanup affected the replacement sample: %v", err)
	}
}
