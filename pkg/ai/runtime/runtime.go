// Package runtime wires the Octopus AI Native subsystems (engine registry,
// encrypted PG/SQLite store, async workflow queue, provider profiles, bounded
// evidence retrieval, approval verification, usage reporting, and optional
// HTTP sidecar adapter) into a single embeddable Runtime.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/engine"
	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/outputlocale"
	"github.com/SchemaBio/Octopus/pkg/ai/retrieval"
	"github.com/SchemaBio/Octopus/pkg/ai/secure"
	"github.com/SchemaBio/Octopus/pkg/ai/store"
	"github.com/SchemaBio/Octopus/pkg/ai/workflow"
	"github.com/SchemaBio/Octopus/pkg/llm"
	"gorm.io/gorm"
)

// Config controls Runtime behavior, storage driver, concurrency, and security gates.
type Config struct {
	Version               string
	Enabled               bool
	AIOnly                bool
	AllowPrivateEndpoints bool
	AllowUnapprovedAI     bool
	RequireRuleApproval   bool
	AllowFakeIPRetrieval  bool
	Simulation            bool
	RetentionDays         int
	Workers               int
	MaxEvidenceBytes      int64
	MasterKey             string
	StoreDriver           string // "postgres" (default) | "sqlite"
	SQLitePath            string
	ApprovalPublicKey     string
	ApprovalMode          engine.ApprovalMode
	SourcePolicies        map[string]evidence.SourcePolicy
}

// UsageEvent reports completed evaluation usage and billing eligibility to the
// product host (e.g. for Cuttlefish Overlay credit settlement).
type UsageEvent struct {
	TenantID           string
	Actor              string
	JobID              string
	EngineID           engine.EngineID
	Mode               string
	DeliveryStatus     string
	FailureCode        string
	SettlementEligible bool
	Usage              *engine.UsageMetrics
	CompletedAt        time.Time
}

// UsageReporter receives usage and settlement events from the AI Runtime.
type UsageReporter interface {
	ReportUsage(ctx context.Context, ev UsageEvent)
}

// UsageReporterFunc adapts a plain function to UsageReporter.
type UsageReporterFunc func(ctx context.Context, ev UsageEvent)

func (f UsageReporterFunc) ReportUsage(ctx context.Context, ev UsageEvent) {
	if f != nil {
		f(ctx, ev)
	}
}

// EvaluationSubmission encapsulates one submitted evaluation request.
type EvaluationSubmission struct {
	TenantID       string
	Actor          string
	EngineID       engine.EngineID
	Mode           string // "local" | "ai_assisted"
	Locale         string
	ProfileID      string
	IdempotencyKey string
	Payload        json.RawMessage
}

// CapabilitiesResponse summarizes the runtime's enabled modes, protocols, and engines.
type CapabilitiesResponse struct {
	Version              string              `json:"version"`
	AIMode               string              `json:"ai_mode"`
	RuleApprovalRequired bool                `json:"rule_approval_required"`
	EvaluationModes      []string            `json:"evaluation_modes"`
	RetrievalModes       []string            `json:"retrieval_modes"`
	SimulationEnabled    bool                `json:"simulation_enabled"`
	SupportedProtocols   []llm.Protocol      `json:"supported_protocols"`
	Engines              []engine.Descriptor `json:"engines"`
}

// AuditExport bundles the full encrypted audit trail for one evaluation.
type AuditExport struct {
	Job           store.Job                   `json:"job"`
	Input         json.RawMessage             `json:"input,omitempty"`
	Snapshot      *evidence.EvidenceSnapshot  `json:"snapshot,omitempty"`
	Snapshots     []evidence.EvidenceSnapshot `json:"snapshots,omitempty"`
	Reviews       []store.ReviewRecord        `json:"reviews,omitempty"`
	Events        []store.JobEvent            `json:"events,omitempty"`
	AuditVersions []store.AuditVersion        `json:"audit_versions,omitempty"`
}

// Option customizes a Runtime during construction.
type Option func(*Runtime)

// WithStore injects a pre-constructed store.Store (overriding StoreDriver auto-open).
func WithStore(s store.Store) Option {
	return func(rt *Runtime) { rt.store = s }
}

// WithGORMDB supplies the host application's PostgreSQL *gorm.DB for embedded storage.
func WithGORMDB(db *gorm.DB) Option {
	return func(rt *Runtime) { rt.gormDB = db }
}

// WithLogger injects a structured logger (never receives secrets or patient prose).
func WithLogger(logger *slog.Logger) Option {
	return func(rt *Runtime) {
		if logger != nil {
			rt.logger = logger
		}
	}
}

// WithUsageReporter installs a callback for commercial usage & settlement reporting.
func WithUsageReporter(rep UsageReporter) Option {
	return func(rt *Runtime) { rt.usage = rep }
}

// WithSearchCoordinator overrides the default retrieval coordinator.
func WithSearchCoordinator(sc *retrieval.SearchCoordinator) Option {
	return func(rt *Runtime) {
		if sc != nil {
			rt.coordinator = sc
		}
	}
}

// Runtime is the embeddable, domain-agnostic AI Native runtime provided by Octopus.
type Runtime struct {
	cfg         Config
	gormDB      *gorm.DB
	store       store.Store
	cipher      *secure.Cipher
	registry    *engine.Registry
	coordinator *retrieval.SearchCoordinator
	queue       *workflow.Queue
	usage       UsageReporter
	logger      *slog.Logger

	mu              sync.Mutex
	started         bool
	cancel          context.CancelFunc
	maintenanceDone chan struct{}
}

// New constructs a Runtime with validated configuration, AEAD cipher, pluggable
// engine registry, and default SSRF-hardened PubMed retrieval coordinator.
func New(cfg Config, opts ...Option) (*Runtime, error) {
	if cfg.Version == "" {
		cfg.Version = "0.6.0"
	}
	if cfg.RetentionDays <= 0 {
		cfg.RetentionDays = 90
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 2
	}
	if cfg.MaxEvidenceBytes <= 0 {
		cfg.MaxEvidenceBytes = 8 << 20
	}
	if cfg.StoreDriver == "" {
		cfg.StoreDriver = "postgres"
	}
	if cfg.SourcePolicies == nil {
		cfg.SourcePolicies = map[string]evidence.SourcePolicy{}
	}
	var c *secure.Cipher
	if strings.TrimSpace(cfg.MasterKey) != "" {
		var err error
		c, err = secure.New(cfg.MasterKey)
		if err != nil {
			return nil, err
		}
	}
	rt := &Runtime{
		cfg:         cfg,
		cipher:      c,
		registry:    engine.NewRegistry(),
		coordinator: retrieval.NewSearchCoordinator(retrieval.CoordinatorConfig{}, retrieval.NewPubMedRetriever(cfg.AllowFakeIPRetrieval)),
		logger:      slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(rt)
		}
	}
	if rt.store == nil {
		if rt.cipher == nil {
			return nil, errors.New("AI master key is required to initialize encrypted storage")
		}
		switch strings.ToLower(strings.TrimSpace(cfg.StoreDriver)) {
		case "postgres", "pg":
			if rt.gormDB == nil {
				return nil, errors.New("postgres store requires WithGORMDB or WithStore")
			}
			s, err := store.OpenFromGORM(rt.gormDB, rt.cipher)
			if err != nil {
				return nil, err
			}
			rt.store = s
		case "sqlite":
			dbPath := strings.TrimSpace(cfg.SQLitePath)
			if dbPath == "" {
				dbPath = "./data/sepilens-v2.db"
			}
			s, err := store.OpenSQLite(dbPath, rt.cipher)
			if err != nil {
				return nil, err
			}
			rt.store = s
		default:
			return nil, fmt.Errorf("unsupported AI store driver: %s", cfg.StoreDriver)
		}
	}
	return rt, nil
}

// Config returns a scrubbed copy of the runtime configuration (MasterKey cleared).
func (rt *Runtime) Config() Config {
	cp := rt.cfg
	cp.MasterKey = ""
	return cp
}

// Registry returns the pluggable domain engine registry.
func (rt *Runtime) Registry() *engine.Registry { return rt.registry }

// Store returns the underlying encrypted persistence store.
func (rt *Runtime) Store() store.Store { return rt.store }

// SearchCoordinator returns the retrieval coordinator for registering domain retrievers.
func (rt *Runtime) SearchCoordinator() *retrieval.SearchCoordinator { return rt.coordinator }

// RegisterEngine registers a domain engine implementation (fail-closed by default).
func (rt *Runtime) RegisterEngine(eng engine.Engine) error {
	return rt.registry.Register(eng)
}

// RegisterRetriever attaches an additional domain or official retriever to the coordinator.
func (rt *Runtime) RegisterRetriever(ret retrieval.Retriever) {
	rt.coordinator.Register(ret)
}

// PolicyHash returns the canonical SHA-256 hash of active server-side source policies.
func (rt *Runtime) PolicyHash() string {
	return evidence.PolicyHash(rt.cfg.SourcePolicies)
}

// LoadRuleApproval verifies and loads an expert-signed Ed25519 approval for a registered engine.
func (rt *Runtime) LoadRuleApproval(approvalPath, validationPath string) (engine.Approval, error) {
	if strings.TrimSpace(rt.cfg.ApprovalPublicKey) == "" {
		return engine.Approval{}, errors.New("approval public key is not configured")
	}
	return engine.LoadApproval(rt.registry, approvalPath, validationPath, rt.cfg.ApprovalPublicKey, rt.PolicyHash(), rt.cfg.ApprovalMode)
}

// Start runs schema migration, verifies the encryption sentinel, launches async
// workflow workers, and schedules hourly retention expiration cleanup.
func (rt *Runtime) Start(ctx context.Context) error {
	rt.mu.Lock()
	if rt.started {
		rt.mu.Unlock()
		return errors.New("AI runtime already started")
	}
	rt.mu.Unlock()

	if err := rt.store.Migrate(ctx); err != nil {
		return err
	}
	if err := rt.store.InitializeEncryption(ctx); err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	q := &workflow.Queue{
		Store:   rt.store,
		Handle:  rt.executeTask,
		Workers: rt.cfg.Workers,
	}
	q.Start(runCtx)

	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		_ = q.Expire(runCtx, rt.cfg.RetentionDays)
		for {
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
				if err := q.Expire(runCtx, rt.cfg.RetentionDays); err != nil {
					rt.logger.Error("AI retention cleanup failed")
				}
			}
		}
	}()

	rt.mu.Lock()
	rt.queue = q
	rt.cancel = cancel
	rt.maintenanceDone = done
	rt.started = true
	rt.mu.Unlock()
	return nil
}

// Close gracefully stops background workers, retention maintenance, and owned DB handles.
func (rt *Runtime) Close() {
	rt.mu.Lock()
	cancel := rt.cancel
	q := rt.queue
	done := rt.maintenanceDone
	rt.started = false
	rt.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if q != nil {
		q.Close()
	}
	if done != nil {
		<-done
	}
	if rt.store != nil {
		_ = rt.store.Close()
	}
}

// Ready checks store reachability for readiness probes.
func (rt *Runtime) Ready(ctx context.Context) error {
	if rt.store == nil {
		return errors.New("store unavailable")
	}
	return rt.store.Ping(ctx)
}

// Capabilities reports active runtime capabilities and registered engine descriptors.
func (rt *Runtime) Capabilities() CapabilitiesResponse {
	aiMode := "disabled"
	if rt.cfg.Enabled {
		aiMode = "enabled"
	}
	evalModes := []string{"ai_assisted"}
	if !rt.cfg.AIOnly {
		evalModes = append(evalModes, "local")
	}
	return CapabilitiesResponse{
		Version:              rt.cfg.Version,
		AIMode:               aiMode,
		RuleApprovalRequired: rt.cfg.RequireRuleApproval && !rt.cfg.AllowUnapprovedAI,
		EvaluationModes:      evalModes,
		RetrievalModes:       []string{string(retrieval.ModeOff), string(retrieval.ModeTargeted), string(retrieval.ModeDeep)},
		SimulationEnabled:    rt.cfg.Simulation,
		SupportedProtocols:   llm.SupportedProtocols(),
		Engines:              rt.registry.All(),
	}
}

// SaveProfile validates and stores a versioned, encrypted LLM provider profile.
func (rt *Runtime) SaveProfile(ctx context.Context, tenantID, profileID string, cfg llm.ProviderConfig) (store.Profile, error) {
	return rt.store.SaveProfile(ctx, tenantID, profileID, cfg, rt.cfg.AllowPrivateEndpoints)
}

// GetProfile retrieves a decrypted provider profile (callers must never expose APIKey externally).
func (rt *Runtime) GetProfile(ctx context.Context, tenantID, profileID string, version int) (store.Profile, error) {
	return rt.store.GetProfile(ctx, tenantID, profileID, version, rt.cfg.AllowPrivateEndpoints)
}

// DeleteProfile tombstones and deletes a provider profile so its ID cannot be silently reused.
func (rt *Runtime) DeleteProfile(ctx context.Context, tenantID, profileID string) error {
	return rt.store.DeleteProfile(ctx, tenantID, profileID)
}

// ProviderForProfile loads a tenant's encrypted profile and constructs an SSRF-hardened llm.ProviderClient.
func (rt *Runtime) ProviderForProfile(ctx context.Context, tenantID, profileID string, version int) (*llm.ProviderClient, store.Profile, error) {
	p, err := rt.GetProfile(ctx, tenantID, profileID, version)
	if err != nil {
		return nil, store.Profile{}, err
	}
	client, err := llm.NewProviderClient(p.Config)
	if err != nil {
		return nil, p, err
	}
	return client, p, nil
}

// TestProvider validates endpoint policy and probes live model capabilities.
func (rt *Runtime) TestProvider(ctx context.Context, cfg llm.ProviderConfig) (map[string]string, error) {
	cfg.AllowPrivate = rt.cfg.AllowPrivateEndpoints
	client, err := llm.NewProviderClient(cfg)
	if err != nil {
		return nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return llm.ProbeCapabilities(probeCtx, client), nil
}

type workEnvelope struct {
	Actor          string          `json:"actor"`
	EngineID       engine.EngineID `json:"engine_id"`
	Mode           string          `json:"mode"`
	Locale         string          `json:"locale,omitempty"`
	ProfileID      string          `json:"profile_id,omitempty"`
	ProfileVersion int             `json:"profile_version,omitempty"`
	Payload        json.RawMessage `json:"payload"`
	InputHash      string          `json:"input_hash"`
	PolicyHash     string          `json:"policy_hash"`
	RulesetHash    string          `json:"ruleset_hash"`
}

func (rt *Runtime) prepareSubmission(ctx context.Context, sub EvaluationSubmission) (workEnvelope, string, error) {
	if strings.TrimSpace(sub.TenantID) == "" {
		return workEnvelope{}, "", errors.New("tenant_id is required")
	}
	if !outputlocale.Valid(sub.Locale) {
		return workEnvelope{}, "", errors.New("unsupported output locale")
	}
	if sub.Mode != "local" && sub.Mode != "ai_assisted" {
		return workEnvelope{}, "", errors.New("mode must be local or ai_assisted")
	}
	if rt.cfg.AIOnly && sub.Mode != "ai_assisted" {
		return workEnvelope{}, "", errors.New("local evaluation mode is disabled (AI-only mode)")
	}
	if sub.Mode == "ai_assisted" && !rt.cfg.Enabled {
		return workEnvelope{}, "", errors.New("AI mode is disabled")
	}
	if int64(len(sub.Payload)) > rt.cfg.MaxEvidenceBytes {
		return workEnvelope{}, "", errors.New("evidence payload exceeds configured maximum size")
	}
	_, desc, err := rt.registry.GetEngine(sub.EngineID)
	if err != nil {
		return workEnvelope{}, "", err
	}

	resultKind := "evidence_only"
	if desc.ForbidClinicalApproval || desc.Status == engine.StatusExperimental {
		resultKind = "experimental"
	} else if desc.Enabled {
		resultKind = "production"
	} else if rt.cfg.Simulation {
		resultKind = "simulation"
	} else if sub.Mode == "local" && rt.cfg.RequireRuleApproval && !rt.cfg.AllowUnapprovedAI {
		return workEnvelope{}, "", engine.ErrRulesetNotReady
	} else if sub.Mode == "ai_assisted" && !desc.AIAvailable && rt.cfg.RequireRuleApproval && !rt.cfg.AllowUnapprovedAI {
		return workEnvelope{}, "", engine.ErrRulesetNotReady
	}

	profileVer := 0
	if sub.ProfileID != "" {
		prof, err := rt.GetProfile(ctx, sub.TenantID, sub.ProfileID, 0)
		if err != nil {
			return workEnvelope{}, "", err
		}
		profileVer = prof.Version
	}

	env := workEnvelope{
		Actor:          sub.Actor,
		EngineID:       sub.EngineID,
		Mode:           sub.Mode,
		Locale:         sub.Locale,
		ProfileID:      sub.ProfileID,
		ProfileVersion: profileVer,
		Payload:        sub.Payload,
		InputHash:      engine.Hash(sub.Payload),
		PolicyHash:     rt.PolicyHash(),
		RulesetHash:    desc.RulesetHash,
	}
	return env, resultKind, nil
}

// SubmitEvaluation persists and enqueues an asynchronous evaluation job.
func (rt *Runtime) SubmitEvaluation(ctx context.Context, sub EvaluationSubmission) (store.Job, bool, error) {
	rt.mu.Lock()
	q := rt.queue
	rt.mu.Unlock()
	if q == nil {
		return store.Job{}, false, errors.New("AI runtime is not started")
	}
	env, resultKind, err := rt.prepareSubmission(ctx, sub)
	if err != nil {
		return store.Job{}, false, err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return store.Job{}, false, err
	}
	return q.Submit(ctx, sub.TenantID, string(sub.EngineID), resultKind, sub.IdempotencyKey, env.InputHash, raw)
}

// RunInlineEvaluation persists and executes a synchronous local evaluation atomically.
func (rt *Runtime) RunInlineEvaluation(ctx context.Context, sub EvaluationSubmission) (store.Job, bool, error) {
	rt.mu.Lock()
	q := rt.queue
	rt.mu.Unlock()
	if q == nil {
		return store.Job{}, false, errors.New("AI runtime is not started")
	}
	env, resultKind, err := rt.prepareSubmission(ctx, sub)
	if err != nil {
		return store.Job{}, false, err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return store.Job{}, false, err
	}
	return q.RunInline(ctx, sub.TenantID, string(sub.EngineID), resultKind, sub.IdempotencyKey, env.InputHash, raw)
}

func (rt *Runtime) executeTask(ctx context.Context, task workflow.Task) (any, *evidence.EvidenceSnapshot, error) {
	var env workEnvelope
	if err := json.Unmarshal(task.Payload, &env); err != nil {
		return nil, nil, errors.New("malformed evaluation work envelope")
	}
	eng, desc, err := rt.registry.GetEngine(env.EngineID)
	if err != nil {
		return nil, nil, err
	}
	execInput := engine.ExecutionInput{
		JobID:            task.JobID,
		TenantID:         task.TenantID,
		Actor:            env.Actor,
		EngineID:         env.EngineID,
		Mode:             env.Mode,
		Locale:           env.Locale,
		ProfileID:        env.ProfileID,
		ProfileVersion:   env.ProfileVersion,
		Payload:          env.Payload,
		InputHash:        env.InputHash,
		SourcePolicyHash: env.PolicyHash,
		RulesetHash:      env.RulesetHash,
		Approved:         desc.Enabled,
		MarkExternal:     task.External,
	}
	res, snapAny, execErr := eng.Execute(ctx, execInput)
	// Enforce canonical envelope metadata & clinical safety invariants.
	if res.AssessmentID == "" {
		res.AssessmentID = task.JobID
	}
	if res.SchemaVersion == "" {
		res.SchemaVersion = engine.SchemaVersion
	}
	res.EngineID = env.EngineID
	if res.Domain == "" {
		res.Domain = desc.Domain
	}
	if res.InputHash == "" {
		res.InputHash = env.InputHash
	}
	if res.SourcePolicyHash == "" {
		res.SourcePolicyHash = env.PolicyHash
	}
	if res.RulesetHash == "" {
		res.RulesetHash = env.RulesetHash
	}
	if res.Revision == 0 {
		res.Revision = 1
	}
	if res.ReviewStatus == "" {
		res.ReviewStatus = "pending"
	}
	if desc.ForbidClinicalApproval || desc.Status == engine.StatusExperimental {
		res.RuleEngineResult = nil
		res.ClinicalUse = "forbidden"
		res.SettlementEligible = false
	} else if !desc.Enabled {
		res.ClinicalUse = "forbidden"
	} else if res.ClinicalUse == "" {
		res.ClinicalUse = "allowed"
	}
	if execErr != nil {
		res.SettlementEligible = false
	}

	var snap *evidence.EvidenceSnapshot
	switch v := snapAny.(type) {
	case *evidence.EvidenceSnapshot:
		snap = v
	case evidence.EvidenceSnapshot:
		cp := v
		snap = &cp
	}
	if snap != nil {
		if snap.SnapshotID == "" {
			snap.SnapshotID = store.RandomID("snp-")
		}
		if snap.EvaluationID == "" {
			snap.EvaluationID = task.JobID
		}
		if snap.TenantID == "" {
			snap.TenantID = task.TenantID
		}
		if snap.Hash == "" {
			if h, err := evidence.SnapshotHash(*snap); err == nil {
				snap.Hash = h
			}
		}
	}

	if rt.usage != nil {
		rt.usage.ReportUsage(ctx, UsageEvent{
			TenantID:           task.TenantID,
			Actor:              env.Actor,
			JobID:              task.JobID,
			EngineID:           env.EngineID,
			Mode:               env.Mode,
			DeliveryStatus:     res.DeliveryStatus,
			FailureCode:        res.FailureCode,
			SettlementEligible: res.SettlementEligible,
			Usage:              res.Usage,
			CompletedAt:        time.Now().UTC(),
		})
	}
	return res, snap, execErr
}

// GetJob fetches a decrypted job scoped to tenantID.
func (rt *Runtime) GetJob(ctx context.Context, tenantID, jobID string) (store.Job, error) {
	return rt.store.GetJob(ctx, tenantID, jobID)
}

// GetJobEvents returns ordered progress events for a job.
func (rt *Runtime) GetJobEvents(ctx context.Context, jobID string, afterSeq int) ([]store.JobEvent, error) {
	return rt.store.GetEvents(ctx, jobID, afterSeq)
}

// CancelJob marks an active job cancelled.
func (rt *Runtime) CancelJob(ctx context.Context, tenantID, jobID string) error {
	return rt.store.CancelJob(ctx, tenantID, jobID)
}

// PurgeJob deletes a terminal job and all associated encrypted records.
func (rt *Runtime) PurgeJob(ctx context.Context, tenantID, jobID string) error {
	return rt.store.PurgeJob(ctx, tenantID, jobID)
}

// PurgeTenant deletes all encrypted records and tombstones profiles for tenantID.
func (rt *Runtime) PurgeTenant(ctx context.Context, tenantID string) error {
	return rt.store.PurgeTenant(ctx, tenantID)
}

// AddReview appends an authenticated human review record to an evaluation.
func (rt *Runtime) AddReview(ctx context.Context, rec store.ReviewRecord) error {
	return rt.store.AddReview(ctx, rec)
}

// GetReviews lists all human review records for an evaluation.
func (rt *Runtime) GetReviews(ctx context.Context, tenantID, evaluationID string) ([]store.ReviewRecord, error) {
	return rt.store.GetReviews(ctx, tenantID, evaluationID)
}

// GetSnapshot loads and hash-verifies the latest evidence snapshot for an evaluation.
func (rt *Runtime) GetSnapshot(ctx context.Context, tenantID, evaluationID string) (*evidence.EvidenceSnapshot, error) {
	return rt.store.GetSnapshot(ctx, tenantID, evaluationID)
}

// ExportAudit collects the full job, decrypted input, evidence snapshots, reviews,
// events, and revision history for reviewer/admin audit export.
func (rt *Runtime) ExportAudit(ctx context.Context, tenantID, jobID string) (AuditExport, error) {
	j, err := rt.store.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return AuditExport{}, err
	}
	reviews, err := rt.store.GetReviews(ctx, tenantID, jobID)
	if err != nil {
		return AuditExport{}, err
	}
	events, err := rt.store.GetEvents(ctx, jobID, 0)
	if err != nil {
		return AuditExport{}, err
	}
	versions, err := rt.store.GetAuditVersions(ctx, tenantID, jobID)
	if err != nil {
		return AuditExport{}, err
	}
	snaps, err := rt.store.SnapshotHistory(ctx, tenantID, jobID)
	if err != nil {
		return AuditExport{}, err
	}
	var latest *evidence.EvidenceSnapshot
	if len(snaps) > 0 {
		cp := snaps[len(snaps)-1]
		latest = &cp
	}
	input, _ := rt.store.ReadWorkInput(ctx, tenantID, jobID)
	return AuditExport{
		Job:           j,
		Input:         input,
		Snapshot:      latest,
		Snapshots:     snaps,
		Reviews:       reviews,
		Events:        events,
		AuditVersions: versions,
	}, nil
}

// RotateMasterKey atomically re-encrypts the store from oldKey to newKey.
func (rt *Runtime) RotateMasterKey(ctx context.Context, oldKey, newKey string) error {
	oldCipher, err := secure.New(oldKey)
	if err != nil {
		return err
	}
	newCipher, err := secure.New(newKey)
	if err != nil {
		return err
	}
	if err := rt.store.RotateKey(ctx, oldCipher, newCipher); err != nil {
		return err
	}
	rt.cipher = newCipher
	return nil
}
