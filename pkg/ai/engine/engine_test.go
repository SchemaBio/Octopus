package engine

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type stubEngine struct {
	desc    Descriptor
	rules   []byte
	codes   []string
	pkgHash string
}

func (e stubEngine) Descriptor() Descriptor              { return e.desc }
func (e stubEngine) RulesContent() ([]byte, []string, error) { return e.rules, e.codes, nil }
func (e stubEngine) PackageDigest() string               { return e.pkgHash }
func (e stubEngine) Execute(context.Context, ExecutionInput) (EvaluationResult, any, error) {
	return EvaluationResult{EngineID: e.desc.ID}, nil, nil
}

func TestRegistryFailClosedAndEd25519Approval(t *testing.T) {
	reg := NewRegistry()
	rules := []byte(`{"version":"1.0","codes":["C1"]}`)
	eng := stubEngine{
		desc: Descriptor{
			ID:               "demo_engine_v1",
			Domain:           "somatic",
			Name:             "Demo Rule Engine",
			GuidelineVersion: "2026",
			TargetType:       "snv",
			Enabled:          true, // must be forced false on registration
		},
		rules:   rules,
		codes:   []string{"C1"},
		pkgHash: Hash([]byte("demo-engine-impl-v1")),
	}
	if err := reg.Register(eng); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	desc, err := reg.Lookup("demo_engine_v1")
	if err != nil || desc.Enabled || desc.Status != StatusDisabled {
		t.Fatalf("expected fail-closed disabled descriptor, got %+v err=%v", desc, err)
	}

	// Register experimental engine that forbids clinical approval.
	exp := stubEngine{
		desc: Descriptor{
			ID:                     "draft_engine",
			Name:                   "Draft Engine",
			ForbidClinicalApproval: true,
			ExperimentalAvailable:  true,
		},
		rules:   []byte(`{}`),
		pkgHash: Hash([]byte("draft")),
	}
	if err := reg.Register(exp); err != nil {
		t.Fatalf("Register experimental failed: %v", err)
	}
	if err := reg.ApplyApproval(Approval{EngineID: "draft_engine"}); err != ErrEngineDisabled {
		t.Fatalf("expected ErrEngineDisabled for experimental approval, got %v", err)
	}

	// Create valid 6-category validation report and Ed25519-signed approval.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	policyHash := Hash([]byte(`{}`))
	report := ValidationReport{
		EngineID:      "demo_engine_v1",
		RulesetHash:   Hash(rules),
		SchemaVersion: SchemaVersion,
		PolicyHash:    policyHash,
		Coverage:      map[string][]string{"C1": {}},
	}
	for i, kind := range RequiredKinds {
		id := "case-" + kind
		_ = i
		report.Cases = append(report.Cases, CaseResult{
			ID: id, Source: "independent-panel", Reviewer: "dr-smith", Kind: kind, Passed: true,
		})
		report.Coverage["C1"] = append(report.Coverage["C1"], id)
	}
	reportBytes, _ := json.Marshal(report)

	approval := Approval{
		SchemaVersion:      SchemaVersion,
		PolicyHash:         policyHash,
		EngineID:           "demo_engine_v1",
		Version:            "1.0.0",
		ContentHash:        Hash(rules),
		ValidationHash:     Hash(reportBytes),
		ImplementationHash: eng.pkgHash,
		ImplementationMode: ApprovalModePackageDigest,
		Scope:              "clinical",
		Reviewer:           "board-chair",
		ApprovedAt:         time.Now().UTC().Add(-time.Minute),
	}
	msg, _ := approval.CanonicalPayload()
	approval.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
	approvalBytes, _ := json.Marshal(approval)

	dir := t.TempDir()
	valPath := filepath.Join(dir, "validation.json")
	appPath := filepath.Join(dir, "approval.json")
	_ = os.WriteFile(valPath, reportBytes, 0600)
	_ = os.WriteFile(appPath, approvalBytes, 0600)

	pubB64 := base64.StdEncoding.EncodeToString(pub)
	if _, err := LoadApproval(reg, appPath, valPath, pubB64, policyHash, ApprovalModePackageDigest); err != nil {
		t.Fatalf("LoadApproval valid failed: %v", err)
	}
	desc, _ = reg.Lookup("demo_engine_v1")
	if !desc.Enabled || desc.Status != StatusEnabled {
		t.Fatalf("expected enabled after valid Ed25519 approval, got %+v", desc)
	}

	// Tampering with package digest must invalidate approval.
	approval.ImplementationHash = Hash([]byte("different-impl"))
	msg2, _ := approval.CanonicalPayload()
	approval.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg2))
	badBytes, _ := json.Marshal(approval)
	_ = os.WriteFile(appPath, badBytes, 0600)
	if _, err := LoadApproval(reg, appPath, valPath, pubB64, policyHash, ApprovalModePackageDigest); err == nil {
		t.Fatal("expected mismatched package digest to reject approval")
	}
}
