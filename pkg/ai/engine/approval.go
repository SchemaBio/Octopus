package engine

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"time"
)

// ApprovalMode defines what implementation artifact an Ed25519 approval signature binds to.
type ApprovalMode string

const (
	// ApprovalModePackageDigest binds approval to the locked rule engine package digest
	// (default for embedded in-process Octopus deployment so UI/CRUD updates do not break rule hashes).
	ApprovalModePackageDigest ApprovalMode = "package_digest"
	// ApprovalModeBinaryHash binds approval to the full os.Executable() SHA-256 digest
	// (optional strict standalone sidecar deployment mode for regulatory binary freezing).
	ApprovalModeBinaryHash ApprovalMode = "binary_hash"
)

// Approval represents an independent expert-signed Ed25519 rule enablement record.
type Approval struct {
	SchemaVersion      string       `json:"schema_version,omitempty"`
	PolicyHash         string       `json:"source_policy_hash,omitempty"`
	EngineID           EngineID     `json:"engine_id"`
	Version            string       `json:"version"`
	ContentHash        string       `json:"content_hash"`
	ValidationHash     string       `json:"validation_hash"`
	ImplementationHash string       `json:"implementation_hash"`
	ImplementationMode ApprovalMode `json:"implementation_mode,omitempty"`
	Scope              string       `json:"scope"`
	Reviewer           string       `json:"reviewer"`
	ApprovedAt         time.Time    `json:"approved_at"`
	Signature          string       `json:"signature"`
}

// Hash returns the lowercase hex SHA-256 digest of data.
func Hash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// CanonicalPayload returns the canonical JSON bytes signed by Ed25519 (Signature cleared).
func (a Approval) CanonicalPayload() ([]byte, error) {
	cp := a
	cp.Signature = ""
	return json.Marshal(cp)
}

// VerifyApproval verifies an Approval JSON record against an operator-trusted
// Ed25519 public key, expected implementation hash, rule content, and validation report.
func VerifyApproval(rawApproval []byte, publicKeyBase64 string, desc Descriptor, expectedImplementation string, content, validationReport []byte) (Approval, error) {
	var a Approval
	if err := json.Unmarshal(rawApproval, &a); err != nil {
		return a, err
	}
	if a.EngineID != desc.ID {
		return a, ErrRulesetNotReady
	}
	if desc.ForbidClinicalApproval || desc.Status == StatusExperimental {
		return a, ErrEngineDisabled
	}
	if a.Version == "" || a.Scope == "" || a.Reviewer == "" || a.ApprovedAt.IsZero() || a.ApprovedAt.After(time.Now().UTC()) {
		return a, ErrRulesetNotReady
	}
	if a.ContentHash != Hash(content) || a.ValidationHash != Hash(validationReport) || a.ImplementationHash == "" || a.ImplementationHash != expectedImplementation {
		return a, ErrRulesetNotReady
	}
	key, err := base64.StdEncoding.DecodeString(publicKeyBase64)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return a, errors.New("invalid approval public key")
	}
	sig, err := base64.StdEncoding.DecodeString(a.Signature)
	if err != nil {
		return a, ErrRulesetNotReady
	}
	msg, err := a.CanonicalPayload()
	if err != nil || !ed25519.Verify(key, msg, sig) {
		return a, ErrRulesetNotReady
	}
	return a, nil
}

// LoadApproval reads an approval file from disk and verifies it against reg,
// supporting either EnginePackageDigest (embedded default) or os.Executable()
// binary hash (standalone sidecar mode).
func LoadApproval(reg *Registry, approvalPath, validationPath, publicKeyBase64, policyHash string, mode ApprovalMode) (Approval, error) {
	if reg == nil {
		return Approval{}, ErrUnknownEngine
	}
	rawApproval, err := os.ReadFile(approvalPath)
	if err != nil {
		return Approval{}, err
	}
	var header Approval
	if err := json.Unmarshal(rawApproval, &header); err != nil {
		return Approval{}, errors.New("invalid approval")
	}
	eng, desc, err := reg.GetEngine(header.EngineID)
	if err != nil {
		return Approval{}, err
	}
	content, codes, err := eng.RulesContent()
	if err != nil {
		return Approval{}, err
	}
	reportBytes, err := os.ReadFile(validationPath)
	if err != nil {
		return Approval{}, err
	}
	if err := ValidateReport(reportBytes, header, desc.ID, content, codes, policyHash); err != nil {
		return Approval{}, err
	}

	effectiveMode := mode
	if effectiveMode == "" {
		if header.ImplementationMode != "" {
			effectiveMode = header.ImplementationMode
		} else {
			effectiveMode = ApprovalModePackageDigest
		}
	}
	var expectedImpl string
	switch effectiveMode {
	case ApprovalModePackageDigest:
		expectedImpl = eng.PackageDigest()
	case ApprovalModeBinaryHash:
		binaryPath, err := os.Executable()
		if err != nil {
			return Approval{}, err
		}
		binaryData, err := os.ReadFile(binaryPath)
		if err != nil {
			return Approval{}, err
		}
		expectedImpl = Hash(binaryData)
	default:
		return Approval{}, errors.New("unsupported approval implementation mode")
	}
	if expectedImpl == "" {
		return Approval{}, ErrRulesetNotReady
	}

	a, err := VerifyApproval(rawApproval, publicKeyBase64, desc, expectedImpl, content, reportBytes)
	if err != nil {
		return Approval{}, err
	}
	if err := reg.ApplyApproval(a); err != nil {
		return Approval{}, err
	}
	return a, nil
}
