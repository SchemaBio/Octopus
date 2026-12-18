package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/engine"
	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/ai/store"
)

type demoEngine struct {
	id           engine.EngineID
	experimental bool
}

func (d demoEngine) Descriptor() engine.Descriptor {
	return engine.Descriptor{
		ID:                     d.id,
		Domain:                 "somatic",
		Name:                   "Demo Engine " + string(d.id),
		GuidelineVersion:       "2026",
		TargetType:             "snv",
		AIAvailable:            true,
		ExperimentalAvailable:  d.experimental,
		ForbidClinicalApproval: d.experimental,
	}
}

func (d demoEngine) RulesContent() ([]byte, []string, error) {
	return []byte(`{"id":"` + string(d.id) + `"}`), []string{"R1"}, nil
}

func (d demoEngine) PackageDigest() string { return engine.Hash([]byte("pkg:" + string(d.id))) }

func (d demoEngine) Execute(_ context.Context, in engine.ExecutionInput) (engine.EvaluationResult, any, error) {
	if in.Mode == "ai_assisted" && in.MarkExternal != nil {
		if err := in.MarkExternal(); err != nil {
			return engine.EvaluationResult{}, nil, err
		}
	}
	res := engine.EvaluationResult{
		AssessmentID:       in.JobID,
		EngineID:           in.EngineID,
		AgentProposal:      map[string]any{"summary": "candidate"},
		RuleEngineResult:   map[string]any{"classification": "Tier II"},
		DeliveryStatus:     "delivered",
		SettlementEligible: true,
		Usage: &engine.UsageMetrics{
			InputTokens:  120,
			OutputTokens: 45,
			DurationMS:   12,
		},
	}
	snap := &evidence.EvidenceSnapshot{
		EvaluationID: in.JobID,
		TenantID:     in.TenantID,
		Sources:      []evidence.Source{{ID: "s1", Type: evidence.SourceTypePubMed, PMID: "99999"}},
		Items:        []evidence.EvidenceItem{{ID: "i1", EngineID: string(in.EngineID), RuleCode: "R1", Status: evidence.StatusProposedMet}},
		Provenance:   evidence.ProvenanceMetadata{RetrievalMode: "off", RetrievalTimestamp: time.Now().UTC().Format(time.RFC3339)},
	}
	return res, snap, nil
}

func TestRuntimeLifecycleExperimentalGuardUsageAndHTTPAdapter(t *testing.T) {
	ctx := context.Background()
	key, _ := secure.GenerateKey()
	dbPath := filepath.Join(t.TempDir(), "rt.db")

	var usageMu sync.Mutex
	var usageEvents []UsageEvent

	rt, err := New(Config{
		Enabled:             true,
		RequireRuleApproval: false,
		AllowUnapprovedAI:   true,
		MasterKey:           key,
		StoreDriver:         "sqlite",
		SQLitePath:          dbPath,
		Workers:             1,
	}, WithUsageReporter(UsageReporterFunc(func(_ context.Context, ev UsageEvent) {
		usageMu.Lock()
		usageEvents = append(usageEvents, ev)
		usageMu.Unlock()
	})))
	if err != nil {
		t.Fatalf("New runtime failed: %v", err)
	}
	if err := rt.RegisterEngine(demoEngine{id: "somatic_tier_v1"}); err != nil {
		t.Fatalf("RegisterEngine failed: %v", err)
	}
	if err := rt.RegisterEngine(demoEngine{id: "experimental_draft", experimental: true}); err != nil {
		t.Fatalf("RegisterEngine experimental failed: %v", err)
	}
	if err := rt.Start(ctx); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer rt.Close()

	// 1. Experimental engine must enforce rule_engine_result=null, clinical_use=forbidden, settlement_eligible=false.
	expJob, _, err := rt.RunInlineEvaluation(ctx, EvaluationSubmission{
		TenantID: "tenant-1",
		Actor:    "clinician-1",
		EngineID: "experimental_draft",
		Mode:     "local",
		Payload:  json.RawMessage(`{"gene":"TP53"}`),
	})
	if err != nil {
		t.Fatalf("RunInlineEvaluation experimental failed: %v", err)
	}
	var expRes engine.EvaluationResult
	if err := json.Unmarshal([]byte(expJob.ResultJSON), &expRes); err != nil {
		t.Fatalf("unmarshal experimental result failed: %v", err)
	}
	if expRes.RuleEngineResult != nil || expRes.ClinicalUse != "forbidden" || expRes.SettlementEligible {
		t.Fatalf("experimental guard failed: %+v", expRes)
	}

	// 2. HTTP adapter end-to-end (auth, profile, async evaluation, polling, review, audit, strict JSON).
	handler := NewHTTPHandler(rt, BearerTokenAuthenticator(map[string]Principal{
		"admin-tok": {Tenant: "tenant-1", Actor: "admin-1", Role: "admin", SubmitEvidence: true},
		"user-tok":  {Tenant: "tenant-1", Actor: "user-1", Role: "service", SubmitEvidence: false},
	}))

	// Unauthenticated request returns 401.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v2/capabilities", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Duplicate JSON key rejected with 400.
	dupReq := httptest.NewRequest(http.MethodPost, "/v2/evaluations", bytes.NewBufferString(`{"engine_id":"a","engine_id":"b"}`))
	dupReq.Header.Set("Authorization", "Bearer admin-tok")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, dupReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate JSON key, got %d", rec.Code)
	}

	// Non-submitting user returns 403.
	forbReq := httptest.NewRequest(http.MethodPost, "/v2/evaluations", bytes.NewBufferString(`{"engine_id":"somatic_tier_v1","mode":"local","payload":{}}`))
	forbReq.Header.Set("Authorization", "Bearer user-tok")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, forbReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-submitter, got %d", rec.Code)
	}

	// Async AI evaluation via HTTP returns 202 and completes on worker.
	subReq := httptest.NewRequest(http.MethodPost, "/v2/evaluations", bytes.NewBufferString(`{"engine_id":"somatic_tier_v1","mode":"ai_assisted","payload":{"gene":"EGFR"}}`))
	subReq.Header.Set("Authorization", "Bearer admin-tok")
	subReq.Header.Set("Idempotency-Key", "req-egfr-1")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, subReq)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for async evaluation, got %d body=%s", rec.Code, rec.Body.String())
	}
	var subResp struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &subResp)

	deadline := time.Now().Add(5 * time.Second)
	var finalJob store.Job
	for time.Now().Before(deadline) {
		j, err := rt.GetJob(ctx, "tenant-1", subResp.JobID)
		if err == nil && j.Status == store.StatusSucceeded {
			finalJob = j
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if finalJob.Status != store.StatusSucceeded {
		t.Fatalf("async job did not complete in time: %+v", finalJob)
	}

	// Submit review & export audit via HTTP.
	revReq := httptest.NewRequest(http.MethodPost, "/v2/evaluations/"+subResp.JobID+"/reviews", bytes.NewBufferString(`{"decision":"accept","reason":"clinically reviewed"}`))
	revReq.Header.Set("Authorization", "Bearer admin-tok")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, revReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for review, got %d body=%s", rec.Code, rec.Body.String())
	}

	auditReq := httptest.NewRequest(http.MethodGet, "/v2/jobs/"+subResp.JobID+"/audit", nil)
	auditReq.Header.Set("Authorization", "Bearer admin-tok")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, auditReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for audit export, got %d", rec.Code)
	}
	var audit AuditExport
	if err := json.Unmarshal(rec.Body.Bytes(), &audit); err != nil || len(audit.Reviews) != 1 || audit.Snapshot == nil {
		t.Fatalf("unexpected audit export: err=%v audit=%+v", err, audit)
	}

	usageMu.Lock()
	defer usageMu.Unlock()
	if len(usageEvents) < 2 {
		t.Fatalf("expected usage events to be reported, got %d", len(usageEvents))
	}
}
