package storage

import (
	"testing"
	"time"
)

func TestCapRetentionTTLAndLayout(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	ttl, err := CapRetentionTTL(now, 15*time.Minute, now.Add(45*time.Second+500*time.Millisecond))
	if err != nil {
		t.Fatalf("CapRetentionTTL failed: %v", err)
	}
	if ttl != 45*time.Second {
		t.Fatalf("expected 45s, got %v", ttl)
	}
	if _, err := CapRetentionTTL(now, time.Minute, now.Add(500*time.Millisecond)); err == nil {
		t.Fatal("expected expired error")
	}

	orgID, taskUUID, ok := ParseWorkflowObjectKey("organizations/11111111-1111-1111-1111-111111111111/workflows/task-99/out.parquet")
	if !ok || orgID != "11111111-1111-1111-1111-111111111111" || taskUUID != "task-99" {
		t.Fatalf("unexpected parse result: %v %q %q", ok, orgID, taskUUID)
	}
}
