package retrieval

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
)

// Mode controls whether online retrievers execute and how deeply they traverse.
type Mode string

const (
	ModeOff      Mode = "off"
	ModeTargeted Mode = "targeted"
	ModeDeep     Mode = "deep"
)

// Query describes a domain-extensible evidence retrieval request.
type Query struct {
	Purpose         string            `json:"purpose,omitempty"`
	Terms           string            `json:"terms,omitempty"`
	Databases       []string          `json:"databases,omitempty"`
	PreserveRecords bool              `json:"-"`
	IDs             []string          `json:"-"`
	Assembly        string            `json:"assembly,omitempty"`
	Chrom           string            `json:"chrom,omitempty"`
	Pos             int64             `json:"pos,omitempty"`
	Start           int64             `json:"start,omitempty"`
	End             int64             `json:"end,omitempty"`
	Ref             string            `json:"ref,omitempty"`
	Alt             string            `json:"alt,omitempty"`
	Gene            string            `json:"gene,omitempty"`
	DiseaseID       string            `json:"disease_id,omitempty"`
	ProteinHGVS     string            `json:"protein_hgvs,omitempty"`
	HGVS            string            `json:"hgvs,omitempty"`
	VariantType     string            `json:"variant_type,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	Mode            Mode              `json:"mode"`
}

// Retriever fetches evidence sources from one local snapshot or remote official source.
type Retriever interface {
	Name() string
	IsOnline() bool
	Retrieve(ctx context.Context, q Query) ([]evidence.Source, error)
}

// CoordinatorConfig sets default timeouts and request caps for SearchCoordinator.
type CoordinatorConfig struct {
	MaxTargetedRequests int
	MaxDeepRequests     int
	Timeout             time.Duration
	DeepTimeout         time.Duration
	MaxSnippetRunes     int
}

// SearchCoordinator fans out queries across registered retrievers while enforcing
// mode gating, request budgets, snippet sanitization, and source verification.
type SearchCoordinator struct {
	cfg        CoordinatorConfig
	mu         sync.RWMutex
	retrievers []Retriever
	sanitizer  *evidence.Sanitizer
	verifier   *evidence.SourceVerifier
}

// NewSearchCoordinator constructs a SearchCoordinator with safe default caps.
func NewSearchCoordinator(cfg CoordinatorConfig, retrievers ...Retriever) *SearchCoordinator {
	if cfg.MaxTargetedRequests <= 0 {
		cfg.MaxTargetedRequests = 3
	}
	if cfg.MaxDeepRequests <= 0 {
		cfg.MaxDeepRequests = 10
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	if cfg.DeepTimeout <= 0 {
		cfg.DeepTimeout = 30 * time.Second
	}
	return &SearchCoordinator{
		cfg:        cfg,
		retrievers: append([]Retriever(nil), retrievers...),
		sanitizer:  evidence.NewSanitizer(cfg.MaxSnippetRunes),
		verifier:   evidence.NewSourceVerifier(),
	}
}

// Register adds a retriever to the coordinator dynamically (safe for plugin init).
func (sc *SearchCoordinator) Register(r Retriever) {
	if sc == nil || r == nil {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.retrievers = append(sc.retrievers, r)
}

// Coordinate executes applicable retrievers under a bounded budget and returns
// provenance metadata along with deduplicated, sanitized, verified sources.
func (sc *SearchCoordinator) Coordinate(ctx context.Context, q Query) (evidence.ProvenanceMetadata, []evidence.Source, error) {
	start := time.Now()
	timeout := sc.cfg.Timeout
	if q.Mode == ModeDeep {
		timeout = sc.cfg.DeepTimeout
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxReqs := sc.cfg.MaxTargetedRequests
	switch q.Mode {
	case ModeOff:
		maxReqs = 0
	case ModeDeep:
		maxReqs = sc.cfg.MaxDeepRequests
	}

	budget := &Budget{Max: maxReqs}
	if shared, ok := BudgetFromContext(ctx); ok {
		budget = shared
	}
	initialCount := budget.Count()
	timeoutCtx = WithBudget(timeoutCtx, budget)

	sc.mu.RLock()
	active := append([]Retriever(nil), sc.retrievers...)
	sc.mu.RUnlock()

	var allSources []evidence.Source
	var retrievalErrors []error
	onlineDispatched := 0

	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, r := range active {
		if len(q.Databases) > 0 && !databaseSelected(q.Databases, r.Name()) {
			continue
		}
		if q.Mode == ModeOff && r.IsOnline() {
			continue
		}
		if r.IsOnline() && maxReqs > 0 && onlineDispatched >= maxReqs {
			break
		}
		if r.IsOnline() {
			onlineDispatched++
		}

		wg.Add(1)
		go func(ret Retriever) {
			defer wg.Done()
			sources, err := ret.Retrieve(timeoutCtx, q)
			if err != nil {
				mu.Lock()
				retrievalErrors = append(retrievalErrors, err)
				mu.Unlock()
			}
			if len(sources) > 0 {
				mu.Lock()
				allSources = append(allSources, sources...)
				mu.Unlock()
			}
		}(r)
	}

	wg.Wait()
	requestCount := budget.Count() - initialCount

	sort.SliceStable(allSources, func(i, j int) bool {
		if allSources[i].ID != allSources[j].ID {
			return allSources[i].ID < allSources[j].ID
		}
		return evidence.SourceRecordFingerprint(allSources[i]) < evidence.SourceRecordFingerprint(allSources[j])
	})

	dedupMap := make(map[string]bool)
	var finalSources []evidence.Source
	for _, src := range allSources {
		if src.Snippet != "" {
			src.Snippet = sc.sanitizer.SanitizeText(src.Snippet)
		}
		sc.verifier.VerifySource(&src)
		if q.PreserveRecords {
			finalSources = evidence.MergeSourceRecords(finalSources, []evidence.Source{src})
			continue
		}
		key := src.PMID
		if key == "" {
			key = src.ClinVarID
		}
		if key == "" {
			key = src.ExternalID
		}
		if key == "" {
			key = src.URL
		}
		if key == "" {
			key = src.ID
		}
		if key != "" && dedupMap[key] {
			continue
		}
		if key != "" {
			dedupMap[key] = true
		}
		finalSources = append(finalSources, src)
	}

	prov := evidence.ProvenanceMetadata{
		RetrievalMode:      string(q.Mode),
		RetrievalTimestamp: time.Now().UTC().Format(time.RFC3339),
		DatasetVersions:    map[string]string{},
		RequestsCount:      requestCount,
		DurationMS:         time.Since(start).Milliseconds(),
	}
	for _, src := range finalSources {
		if src.DatasetVersion != "" {
			prov.DatasetVersions[string(src.Type)] = src.DatasetVersion
		}
	}
	if len(retrievalErrors) > 0 {
		return prov, finalSources, retrievalErrors[0]
	}
	if timeoutCtx.Err() != nil {
		return prov, finalSources, ErrTimeoutExceeded
	}
	return prov, finalSources, nil
}

func databaseSelected(selected []string, name string) bool {
	for _, item := range selected {
		if item == name {
			return true
		}
	}
	return false
}
