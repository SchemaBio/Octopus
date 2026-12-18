// Package evidence provides domain-agnostic structured evidence models,
// snapshot integrity hashing, source policy verification, prompt-injection
// sanitization, publication identity grouping, and identifier de-identification.
package evidence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrSnapshotNotFound indicates no evidence snapshot exists for the requested evaluation.
var ErrSnapshotNotFound = errors.New("evidence snapshot not found")

// SourceType identifies the provenance category of an evidence source.
type SourceType string

const (
	SourceTypePubMed            SourceType = "pubmed"
	SourceTypeClinVar           SourceType = "clinvar"
	SourceTypeClinGenDosage     SourceType = "clingen_dosage"
	SourceTypeClinicalGuideline SourceType = "clinical_guideline"
	SourceTypeDatabaseRecord    SourceType = "database_record"
	SourceTypeWebSearch         SourceType = "web_search"
	SourceTypeCuratedSnapshot   SourceType = "curated_snapshot"
	SourceTypeExternalEvidence  SourceType = "external_evidence"
)

// SourceValidation classifies verification confidence of a Source.
type SourceValidation string

const (
	ValidationVerified   SourceValidation = "verified"
	ValidationUnverified SourceValidation = "unverified"
	ValidationConflict   SourceValidation = "conflicting"
	ValidationRejected   SourceValidation = "rejected"
)

// Source represents one auditable literature, database, or upstream-submitted evidence record.
type Source struct {
	VerifiedBy         string           `json:"verified_by,omitempty"`
	VerifiedAt         string           `json:"verified_at,omitempty"`
	VerificationReason string           `json:"verification_reason,omitempty"`
	IdentifierValid    bool             `json:"identifier_valid"`
	RecordExists       bool             `json:"record_exists"`
	ObjectMatched      bool             `json:"object_matched"`
	MaterialVerified   bool             `json:"material_verified"`
	DatasetVersion     string           `json:"dataset_version,omitempty"`
	License            string           `json:"license,omitempty"`
	CaseIDs            []string         `json:"case_ids,omitempty"`
	ID                 string           `json:"id"`
	Type               SourceType       `json:"type"`
	Title              string           `json:"title"`
	URL                string           `json:"url,omitempty"`
	PMID               string           `json:"pmid,omitempty"`
	DOI                string           `json:"doi,omitempty"`
	ClinVarID          string           `json:"clinvar_id,omitempty"`
	ExternalID         string           `json:"external_id,omitempty"`
	RetrievedAt        string           `json:"retrieved_at"`
	FullTextAvailable  bool             `json:"full_text_available"`
	ValidationStatus   SourceValidation `json:"validation_status"`
	CaseCount          int              `json:"case_count"`
	Snippet            string           `json:"snippet,omitempty"`
}

// EvidenceStatus classifies the evaluation state of a rule or criterion item.
type EvidenceStatus string

const (
	StatusProposedMet      EvidenceStatus = "proposed_met"
	StatusMet              EvidenceStatus = "met"
	StatusNotMet           EvidenceStatus = "not_met"
	StatusNotApplicable    EvidenceStatus = "not_applicable"
	StatusInsufficientData EvidenceStatus = "insufficient_data"
	StatusConflicting      EvidenceStatus = "conflicting"
	StatusPendingReview    EvidenceStatus = "pending_review"
)

// EvidenceItem represents one evaluated criterion or evidence claim tied to SourceIDs.
type EvidenceItem struct {
	Facts              map[string]bool `json:"facts,omitempty"`
	CaseIDs            []string        `json:"case_ids,omitempty"`
	ID                 string          `json:"id"`
	EngineID           string          `json:"engine_id"`
	GuidelineVersion   string          `json:"guideline_version"`
	RuleCode           string          `json:"rule_code"`
	Status             EvidenceStatus  `json:"status"`
	SuggestedScore     string          `json:"suggested_score,omitempty"`
	ScoreApplied       *string         `json:"score_applied,omitempty"`
	Reason             string          `json:"reason"`
	SourceIDs          []string        `json:"source_ids,omitempty"`
	SourceValidation   string          `json:"source_validation"` // "verified", "unverified"
	ReviewRequired     bool            `json:"review_required"`
	RuleConflicts      []string        `json:"rule_conflicts,omitempty"`
	MissingInformation []string        `json:"missing_information,omitempty"`
}

// ProvenanceMetadata captures retrieval mode, dataset versions, and resource cost.
type ProvenanceMetadata struct {
	RetrievalMode      string            `json:"retrieval_mode"` // "off", "targeted", "deep"
	RetrievalTimestamp string            `json:"retrieval_timestamp"`
	DatasetVersions    map[string]string `json:"dataset_versions,omitempty"`
	TokensUsed         int               `json:"tokens_used"`
	RequestsCount      int               `json:"requests_count"`
	DurationMS         int64             `json:"duration_ms"`
}

// SnapshotExtensions carries optional domain-specific encrypted extension envelopes.
// V1 hashes remain unchanged; extensions require HashVersion == "v2".
type SnapshotExtensions struct {
	HashVersion string          `json:"hash_version,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	Phenotype   json.RawMessage `json:"phenotype,omitempty"`
	Agent       json.RawMessage `json:"agent,omitempty"`
	Overrides   json.RawMessage `json:"overrides,omitempty"`
	Extra       json.RawMessage `json:"extra,omitempty"`
}

// EvidenceSnapshot is an immutable, hash-verified audit record for one evaluation.
type EvidenceSnapshot struct {
	SnapshotExtensions
	LegacyUnverified bool               `json:"legacy_unverified"`
	SnapshotID       string             `json:"snapshot_id"`
	EvaluationID     string             `json:"evaluation_id"`
	TenantID         string             `json:"tenant_id"`
	Hash             string             `json:"hash"`
	Sources          []Source           `json:"sources"`
	Items            []EvidenceItem     `json:"items"`
	Provenance       ProvenanceMetadata `json:"provenance"`
	CreatedAt        time.Time          `json:"created_at"`
}

type canonicalPayload struct {
	Sources    []Source           `json:"sources"`
	Items      []EvidenceItem     `json:"items"`
	Provenance ProvenanceMetadata `json:"provenance"`
}

// SnapshotHash computes the deterministic integrity hash of s (supporting v1 and v2).
func SnapshotHash(s EvidenceSnapshot) (string, error) {
	x := s.SnapshotExtensions
	switch x.HashVersion {
	case "", "v1":
		if len(x.Annotations)+len(x.Phenotype)+len(x.Agent)+len(x.Overrides)+len(x.Extra) != 0 {
			return "", fmt.Errorf("v1 snapshot cannot contain extensions")
		}
		return ComputeSnapshotHash(s.Sources, s.Items, s.Provenance)
	case "v2":
		payload := struct {
			canonicalPayload
			SnapshotExtensions
		}{canonicalPayload{s.Sources, s.Items, s.Provenance}, x}
		b, err := json.Marshal(payload)
		if err != nil {
			return "", err
		}
		var normalized any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if err = d.Decode(&normalized); err != nil {
			return "", err
		}
		b, err = json.Marshal(normalized)
		if err != nil {
			return "", err
		}
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:]), nil
	default:
		return "", fmt.Errorf("unsupported snapshot hash version")
	}
}

// ComputeSnapshotHash computes the v1 SHA-256 integrity digest over sources, items, and provenance.
func ComputeSnapshotHash(sources []Source, items []EvidenceItem, prov ProvenanceMetadata) (string, error) {
	payload := canonicalPayload{
		Sources:    sources,
		Items:      items,
		Provenance: prov,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical payload: %w", err)
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:]), nil
}
