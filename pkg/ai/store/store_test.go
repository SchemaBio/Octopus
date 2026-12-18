package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/llm"
)

func TestMigratedSepiLensProfile(t *testing.T) {
	ctx := context.Background()
	key, err := secure.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c, err := secure.New(key)
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenSQLite(filepath.Join(t.TempDir(), "legacy.db"), c)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.InitializeEncryption(ctx); err != nil {
		t.Fatal(err)
	}
	const legacy = `{"BaseURL":"https://api.deepseek.com/v1","APIKey":"test-only","Model":"deepseek-flash","Protocol":"openai_responses","AllowPrivate":true}`
	enc, err := st.seal(legacy, "tenant:id:profile")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec("INSERT INTO "+st.tbl("provider_profiles")+" (tenant_id,profile_id,version,config,created_at) VALUES (?,?,?,?,?)", "tenant", "id", 1, enc, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	for _, version := range []int{0, 1} {
		p, err := st.GetProfile(ctx, "tenant", "id", version, false)
		if err != nil {
			t.Fatal(err)
		}
		if p.Config.BaseURL != "https://api.deepseek.com/v1" || p.Config.APIKey != "test-only" || p.Config.Model != "deepseek-flash" || p.Config.Protocol != llm.ProtocolOpenAIResponses || p.Config.AllowPrivate {
			t.Fatalf("version %d: endpoint present=%t, key present=%t, private=%t", version, p.Config.BaseURL != "", p.Config.APIKey != "", p.Config.AllowPrivate)
		}
	}
}

func TestSQLStoreEncryptionRotationProfilesAndMigration(t *testing.T) {
	ctx := context.Background()
	key1, _ := secure.GenerateKey()
	key2, _ := secure.GenerateKey()
	c1, _ := secure.New(key1)
	c2, _ := secure.New(key2)

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sepilens-v2.db")
	st, err := OpenSQLite(dbPath, c1)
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

	// Verify dialect placeholder rebinding for PostgreSQL mode.
	pgHelper := NewSQLStore(nil, DialectPostgres, "ai_", c1, false)
	if got := pgHelper.rebind("SELECT * FROM ai_jobs WHERE tenant_id = ? AND job_id = ?"); got != "SELECT * FROM ai_jobs WHERE tenant_id = $1 AND job_id = $2" {
		t.Fatalf("unexpected postgres rebind: %s", got)
	}

	// Profile save, version increment, and tombstone enforcement.
	p1, err := st.SaveProfile(ctx, "t1", "default", llm.ProviderConfig{
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "sk-secret-1",
		Model:    "gpt-4.1",
		Protocol: llm.ProtocolOpenAIResponses,
	}, false)
	if err != nil || p1.Version != 1 {
		t.Fatalf("SaveProfile v1 failed: err=%v p=%+v", err, p1)
	}
	p2, err := st.SaveProfile(ctx, "t1", "default", llm.ProviderConfig{
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "sk-secret-2",
		Model:    "gpt-4.1",
		Protocol: llm.ProtocolOpenAIResponses,
	}, false)
	if err != nil || p2.Version != 2 {
		t.Fatalf("SaveProfile v2 failed: err=%v p=%+v", err, p2)
	}
	gotProf, err := st.GetProfile(ctx, "t1", "default", 0, false)
	if err != nil || gotProf.Config.APIKey != "sk-secret-2" {
		t.Fatalf("GetProfile latest failed: err=%v p=%+v", err, gotProf)
	}
	if err := st.DeleteProfile(ctx, "t1", "default"); err != nil {
		t.Fatalf("DeleteProfile failed: %v", err)
	}
	if _, err := st.SaveProfile(ctx, "t1", "default", llm.ProviderConfig{
		BaseURL: "https://api.openai.com/v1", APIKey: "sk-reuse", Model: "gpt-4.1", Protocol: llm.ProtocolOpenAIResponses,
	}, false); err != ErrProfileDeleted {
		t.Fatalf("expected ErrProfileDeleted on reuse, got %v", err)
	}

	// Save an active profile for migration & rotation tests.
	if _, err := st.SaveProfile(ctx, "t1", "active", llm.ProviderConfig{
		BaseURL: "https://api.openai.com/v1", APIKey: "sk-active", Model: "gpt-4.1", Protocol: llm.ProtocolOpenAIResponses,
	}, false); err != nil {
		t.Fatalf("SaveProfile active failed: %v", err)
	}

	// Submit work + idempotency replay & conflict + complete with hash-verified snapshot + review.
	job, replay, err := st.SubmitWork(ctx, "t1", "eng1", "evidence_only", "idem-1", "hash-a", []byte(`{"x":1}`), "", 30*time.Second)
	if err != nil || replay {
		t.Fatalf("SubmitWork failed: err=%v replay=%v", err, replay)
	}
	if _, _, err := st.SubmitWork(ctx, "t1", "eng1", "evidence_only", "idem-1", "hash-different", []byte(`{"x":2}`), "", 30*time.Second); err != ErrConflict {
		t.Fatalf("expected ErrConflict for mismatched idempotency hash, got %v", err)
	}
	work, ok, err := st.ClaimNextWork(ctx, 30*time.Second)
	if err != nil || !ok || work.JobID != job.JobID {
		t.Fatalf("ClaimNextWork failed: ok=%v err=%v", ok, err)
	}
	snp := evidence.EvidenceSnapshot{
		SnapshotID:   "snp-1",
		EvaluationID: job.JobID,
		TenantID:     "t1",
		Sources:      []evidence.Source{{ID: "s1", Type: evidence.SourceTypePubMed, PMID: "12345"}},
		Items:        []evidence.EvidenceItem{{ID: "i1", RuleCode: "C1", Status: evidence.StatusProposedMet}},
		Provenance:   evidence.ProvenanceMetadata{RetrievalMode: "off", RetrievalTimestamp: "2026-12-15T00:00:00Z"},
	}
	snp.Hash, _ = evidence.SnapshotHash(snp)
	if err := st.CompleteWork(ctx, "t1", job.JobID, work.Owner, StatusSucceeded, "completed", `{"ok":true}`, nil, &snp); err != nil {
		t.Fatalf("CompleteWork failed: %v", err)
	}
	if err := st.AddReview(ctx, ReviewRecord{EvaluationID: job.JobID, TenantID: "t1", ReviewerID: "rev1", Decision: "accept", Reason: "verified manually"}); err != nil {
		t.Fatalf("AddReview failed: %v", err)
	}

	// Ensure plaintext is never stored raw in SQLite file.
	rawDBBytes, _ := os.ReadFile(dbPath)
	if strings.Contains(string(rawDBBytes), "sk-active") || strings.Contains(string(rawDBBytes), "verified manually") {
		t.Fatal("sensitive secret or review reason found in plaintext on disk")
	}

	// Rotate encryption key and verify decryption under new key.
	if err := st.RotateKey(ctx, c1, c2); err != nil {
		t.Fatalf("RotateKey failed: %v", err)
	}
	reloaded, err := st.GetJob(ctx, "t1", job.JobID)
	if err != nil || reloaded.ResultJSON != `{"ok":true}` {
		t.Fatalf("GetJob after RotateKey failed: err=%v job=%+v", err, reloaded)
	}
	if revs, err := st.GetReviews(ctx, "t1", job.JobID); err != nil || len(revs) != 1 || revs[0].Reason != "verified manually" {
		t.Fatalf("GetReviews after RotateKey failed: err=%v revs=%+v", err, revs)
	}

	// Migrate legacy SQLite store to a separate prefixed store (simulating PG ai_* migration).
	dstDB, err := OpenSQLiteDB(filepath.Join(dir, "target.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteDB target failed: %v", err)
	}
	dst := NewSQLStore(dstDB, DialectSQLite, "ai_", c1, true)
	defer dst.Close()

	sum, err := MigrateSQLiteToStore(ctx, st, dst, time.Time{})
	if err != nil {
		t.Fatalf("MigrateSQLiteToStore failed: %v", err)
	}
	if sum.Jobs != 1 || sum.Snapshots != 1 || sum.Reviews != 1 || sum.Profiles != 1 || sum.ProfileTombstone != 1 {
		t.Fatalf("unexpected migration summary: %+v", sum)
	}
	// Idempotent second run copies 0 duplicates.
	sum2, err := MigrateSQLiteToStore(ctx, st, dst, time.Time{})
	if err != nil || sum2.Jobs != 0 || sum2.Profiles != 0 {
		t.Fatalf("expected idempotent rerun, got sum=%+v err=%v", sum2, err)
	}
	if migratedProf, err := dst.GetProfile(ctx, "t1", "active", 0, false); err != nil || migratedProf.Config.APIKey != "sk-active" {
		t.Fatalf("migrated profile decryption failed: err=%v p=%+v", err, migratedProf)
	}
}

func TestOpenSQLiteRejectsLegacyNonSEP2File(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "legacy.db")
	_ = os.WriteFile(bad, []byte("not a valid SEP2 database"), 0600)
	key, _ := secure.GenerateKey()
	c, _ := secure.New(key)
	if _, err := OpenSQLite(bad, c); err == nil {
		t.Fatal("expected non-SEP2 file to be rejected")
	}
}
