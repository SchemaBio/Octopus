package workflow

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/ai/store"
)

func TestQueuePartialFailureCheckpointAndExpire(t *testing.T) {
	ctx := context.Background()
	key, _ := secure.GenerateKey()
	c, _ := secure.New(key)
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "q.db"), c)
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	if err := st.InitializeEncryption(ctx); err != nil {
		t.Fatalf("InitializeEncryption failed: %v", err)
	}

	var q *Queue
	q = &Queue{
		Store:        st,
		Workers:      1,
		PollInterval: 20 * time.Millisecond,
		Handle: func(ctx context.Context, task Task) (any, *evidence.EvidenceSnapshot, error) {
			snp := evidence.EvidenceSnapshot{
				SnapshotID:   store.RandomID("snp-"),
				EvaluationID: task.JobID,
				TenantID:     task.TenantID,
				Sources:      []evidence.Source{{ID: "s1", Type: evidence.SourceTypePubMed, PMID: "123"}},
				Items:        []evidence.EvidenceItem{{ID: "i1", RuleCode: "R1", Status: evidence.StatusProposedMet}},
				Provenance:   evidence.ProvenanceMetadata{RetrievalMode: "off", RetrievalTimestamp: time.Now().UTC().Format(time.RFC3339)},
			}
			snp.Hash, _ = evidence.SnapshotHash(snp)
			if err := q.Checkpoint(ctx, task, map[string]any{"baseline": "preserved"}, snp); err != nil {
				return nil, nil, err
			}
			if err := task.External(); err != nil {
				return nil, nil, err
			}
			snp2 := snp
			snp2.SnapshotID = store.RandomID("snp-")
			return map[string]any{"baseline": "preserved", "delivery_status": "failed", "settlement_eligible": false}, &snp2, &PartialFailure{Code: "AI_PROVIDER_TIMEOUT"}
		},
	}
	q.Start(ctx)
	defer q.Close()

	job, replay, err := q.Submit(ctx, "t1", "eng1", "evidence_only", "k1", "h1", []byte(`{"v":1}`))
	if err != nil || replay {
		t.Fatalf("Submit failed: err=%v replay=%v", err, replay)
	}

	deadline := time.Now().Add(5 * time.Second)
	var done store.Job
	for time.Now().Before(deadline) {
		j, err := st.GetJob(ctx, "t1", job.JobID)
		if err == nil && j.Status == store.StatusFailed {
			done = j
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if done.Status != store.StatusFailed {
		t.Fatalf("expected failed status for partial failure, got %+v", done)
	}
	var errPayload map[string]any
	if err := json.Unmarshal([]byte(done.ErrorJSON), &errPayload); err != nil || errPayload["code"] != "AI_PROVIDER_TIMEOUT" {
		t.Fatalf("expected allowlisted partial failure code, got %q", done.ErrorJSON)
	}
	if done.ResultJSON == "" {
		t.Fatal("expected preserved baseline result on PartialFailure")
	}

	if err := q.Purge(ctx, "t1", job.JobID); err != nil {
		t.Fatalf("Purge failed: %v", err)
	}
	if _, err := st.GetJob(ctx, "t1", job.JobID); err != store.ErrJobNotFound {
		t.Fatalf("expected ErrJobNotFound after Purge, got %v", err)
	}
}
