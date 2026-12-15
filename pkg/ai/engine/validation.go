package engine

import "encoding/json"

// RequiredKinds enumerates the six mandatory independent golden-case validation categories
// every supported criterion code must cover before clinical approval.
var RequiredKinds = []string{
	"positive",
	"negative",
	"missing",
	"boundary",
	"mutual_exclusion",
	"cap",
}

// CaseResult records one independently reviewed golden case execution outcome.
type CaseResult struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Reviewer string `json:"reviewer"`
	Kind     string `json:"kind"`
	Passed   bool   `json:"passed"`
}

// ValidationReport captures the full independent verification matrix for one engine.
type ValidationReport struct {
	EngineID      EngineID            `json:"engine_id"`
	RulesetHash   string              `json:"ruleset_hash"`
	SchemaVersion string              `json:"schema_version"`
	PolicyHash    string              `json:"source_policy_hash"`
	Coverage      map[string][]string `json:"coverage"`
	Cases         []CaseResult        `json:"cases"`
}

// ValidateReport enforces that every supported code is covered by passing,
// independently attributed cases spanning all six RequiredKinds.
func ValidateReport(reportBytes []byte, header Approval, expectedEngine EngineID, rulesContent []byte, codes []string, policyHash string) error {
	var report ValidationReport
	if json.Unmarshal(reportBytes, &report) != nil {
		return ErrRulesetNotReady
	}
	if report.EngineID != expectedEngine ||
		report.RulesetHash != Hash(rulesContent) ||
		len(report.Cases) == 0 ||
		report.PolicyHash != policyHash ||
		header.PolicyHash != policyHash ||
		(header.SchemaVersion != "" && report.SchemaVersion != header.SchemaVersion) {
		return ErrRulesetNotReady
	}
	known := make(map[string]CaseResult, len(report.Cases))
	for _, c := range report.Cases {
		if !c.Passed || c.ID == "" || c.Source == "" || c.Reviewer == "" {
			return ErrRulesetNotReady
		}
		if _, exists := known[c.ID]; exists {
			return ErrRulesetNotReady
		}
		known[c.ID] = c
	}
	for _, code := range codes {
		kinds := map[string]bool{}
		seen := map[string]bool{}
		for _, id := range report.Coverage[code] {
			c, ok := known[id]
			if !ok || seen[id] {
				return ErrRulesetNotReady
			}
			seen[id] = true
			kinds[c.Kind] = true
		}
		for _, reqKind := range RequiredKinds {
			if !kinds[reqKind] {
				return ErrRulesetNotReady
			}
		}
	}
	return nil
}
