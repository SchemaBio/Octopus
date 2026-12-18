package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

var (
	reDigits  = regexp.MustCompile(`^\d{1,10}$`)
	reDOI     = regexp.MustCompile(`(?i)^10\.\d{4,9}/[-._;()/:A-Za-z0-9]+$`)
	reClinVar = regexp.MustCompile(`(?i)^(VCV\d+(\.\d+)?|RCV\d+(\.\d+)?|\d+)$`)
)

// SourceVerifier enforces source identifier validation and evidence integrity invariants.
type SourceVerifier struct{}

func NewSourceVerifier() *SourceVerifier { return &SourceVerifier{} }

// VerifySource normalizes identifiers and computes ValidationStatus strictly
// from verified flags (self-asserted labels cannot grant verified status).
func (sv *SourceVerifier) VerifySource(src *Source) {
	if src == nil {
		return
	}
	preservedStatus := src.ValidationStatus

	src.PMID = strings.TrimSpace(src.PMID)
	src.DOI = strings.TrimSpace(src.DOI)
	src.ClinVarID = strings.TrimSpace(src.ClinVarID)
	src.ExternalID = strings.TrimSpace(src.ExternalID)
	src.IdentifierValid = false

	switch src.Type {
	case SourceTypePubMed:
		if src.PMID != "" && reDigits.MatchString(src.PMID) {
			src.IdentifierValid = true
		} else if src.DOI != "" && reDOI.MatchString(src.DOI) {
			src.IdentifierValid = true
		}
	case SourceTypeClinVar:
		if src.ClinVarID != "" && reClinVar.MatchString(src.ClinVarID) {
			src.IdentifierValid = true
		}
	case SourceTypeClinGenDosage, SourceTypeCuratedSnapshot, SourceTypeClinicalGuideline, SourceTypeDatabaseRecord:
		src.IdentifierValid = src.DatasetVersion != "" || src.ExternalID != ""
	case SourceTypeExternalEvidence:
		src.IdentifierValid = src.DatasetVersion != "" && src.ID != ""
	default:
		// Web search or unknown source types remain unverified until corroborated.
	}

	src.ValidationStatus = ValidationUnverified
	if preservedStatus == ValidationConflict || preservedStatus == ValidationRejected {
		src.ValidationStatus = preservedStatus
		return
	}
	if src.IdentifierValid && src.RecordExists && src.ObjectMatched && src.MaterialVerified {
		src.ValidationStatus = ValidationVerified
	}
}

// EnforceEvidenceIntegrity guarantees that an EvidenceItem cannot remain StatusMet
// unless every cited source in SourceIDs is fully verified.
func (sv *SourceVerifier) EnforceEvidenceIntegrity(items []EvidenceItem, sources []Source) []EvidenceItem {
	verifiedSources := make(map[string]bool, len(sources))
	for _, s := range sources {
		if s.ValidationStatus == ValidationVerified && s.IdentifierValid && s.RecordExists && s.ObjectMatched && s.MaterialVerified {
			verifiedSources[s.ID] = true
		}
	}

	out := make([]EvidenceItem, len(items))
	for i, it := range items {
		hasAllVerified := len(it.SourceIDs) > 0
		for _, sID := range it.SourceIDs {
			if !verifiedSources[sID] {
				hasAllVerified = false
				break
			}
		}
		if hasAllVerified {
			it.SourceValidation = "verified"
		} else {
			it.SourceValidation = "unverified"
			it.ReviewRequired = true
			if it.Status == StatusMet {
				it.Status = StatusProposedMet
				it.MissingInformation = append(it.MissingInformation, "source verification pending")
			}
		}
		out[i] = it
	}
	return out
}

// DetectDuplicateCases returns the conservative unique case count across sources.
func (sv *SourceVerifier) DetectDuplicateCases(sources []Source) int {
	return UniqueSourceCaseCount(sources)
}

// SourcePolicy declares server-side trust rules for an upstream evidence dataset.
// An empty policy map trusts no external source by default (fail-closed).
type SourcePolicy struct {
	Versions   []string `json:"versions"`
	Assemblies []string `json:"assemblies,omitempty"`
	Actors     []string `json:"actors"`
	MaxAgeDays int      `json:"max_age_days"`
	Clinical   bool     `json:"clinical"`
}

// ExternalSourceClaim describes one upstream evidence source declaration submitted for policy evaluation.
type ExternalSourceClaim struct {
	ID               string    `json:"id"`
	Dataset          string    `json:"dataset"`
	Version          string    `json:"version"`
	Assembly         string    `json:"assembly,omitempty"`
	RetrievedAt      time.Time `json:"retrieved_at"`
	LicenseConfirmed bool      `json:"license_confirmed"`
	Clinical         bool      `json:"clinical"`
	ObjectMatched    bool      `json:"object_matched"`
}

// PolicyDecision summarizes server-side trust evaluation for one ExternalSourceClaim.
type PolicyDecision struct {
	Trusted bool
	Reason  string
}

// PolicyHash computes a canonical SHA-256 hash of a server-side policy table.
func PolicyHash(policies map[string]SourcePolicy) string {
	if policies == nil {
		policies = map[string]SourcePolicy{}
	}
	b, _ := json.Marshal(policies)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// EvaluateSourcePolicy verifies a claim against server-controlled policies.
func EvaluateSourcePolicy(policies map[string]SourcePolicy, actor string, claim ExternalSourceClaim, now time.Time) PolicyDecision {
	p, ok := policies[claim.Dataset]
	if !ok {
		return PolicyDecision{Trusted: false, Reason: "dataset not permitted by source policy"}
	}
	if !containsString(p.Actors, actor) {
		return PolicyDecision{Trusted: false, Reason: "actor not permitted for dataset"}
	}
	if !containsString(p.Versions, claim.Version) {
		return PolicyDecision{Trusted: false, Reason: "dataset version not permitted"}
	}
	if len(p.Assemblies) > 0 && !containsString(p.Assemblies, claim.Assembly) {
		return PolicyDecision{Trusted: false, Reason: "assembly not permitted"}
	}
	if !claim.LicenseConfirmed {
		return PolicyDecision{Trusted: false, Reason: "source license not confirmed"}
	}
	if claim.Clinical && !p.Clinical {
		return PolicyDecision{Trusted: false, Reason: "clinical submission not permitted for dataset"}
	}
	if !claim.ObjectMatched {
		return PolicyDecision{Trusted: false, Reason: "source object does not match evaluation target"}
	}
	maxAge := p.MaxAgeDays
	if maxAge <= 0 {
		maxAge = 90
	}
	if claim.RetrievedAt.IsZero() || now.Sub(claim.RetrievedAt) > time.Duration(maxAge)*24*time.Hour {
		return PolicyDecision{Trusted: false, Reason: "source snapshot expired"}
	}
	return PolicyDecision{Trusted: true, Reason: "policy_verified"}
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target || item == "*" {
			return true
		}
	}
	return false
}
