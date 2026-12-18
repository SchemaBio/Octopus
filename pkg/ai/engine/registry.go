package engine

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// EngineID uniquely identifies a registered domain evaluation engine.
type EngineID string

// Status indicates the lifecycle and clinical readiness state of an engine.
type Status string

const (
	StatusRegisteredNotImplemented Status = "registered_not_implemented"
	StatusDisabled                 Status = "disabled"
	StatusEnabled                  Status = "enabled"
	StatusExperimental             Status = "experimental"
)

// Descriptor exposes public capabilities and gate status for one registered engine.
type Descriptor struct {
	ID                    EngineID `json:"id"`
	Domain                string   `json:"domain,omitempty"`
	Name                  string   `json:"name"`
	GuidelineVersion      string   `json:"guideline_version"`
	TargetType            string   `json:"target_type"`
	Status                Status   `json:"status"`
	Enabled               bool     `json:"enabled"`
	AIAvailable           bool     `json:"ai_available"`
	ExperimentalAvailable bool     `json:"experimental_available"`
	BillingAvailable      bool     `json:"billing_available"`
	RulesetHash           string   `json:"ruleset_hash"`
	PackageDigest         string   `json:"package_digest,omitempty"`
	// ForbidClinicalApproval permanently blocks clinical enablement (e.g. draft guidelines).
	ForbidClinicalApproval bool `json:"-"`
}

var (
	ErrUnknownEngine   = errors.New("unknown engine id")
	ErrEngineDisabled  = errors.New("engine is disabled by gate policy")
	ErrRulesetNotReady = errors.New("ruleset is not ready for clinical evaluation")
	ErrDuplicateEngine = errors.New("engine already registered")
)

type registeredEntry struct {
	engine     Engine
	descriptor Descriptor
	approval   *Approval
}

// Registry is an explicit, domain-agnostic engine registry owned by a Runtime.
// No domain engines are hardcoded in Octopus; products register their own engines.
type Registry struct {
	mu      sync.RWMutex
	order   []EngineID
	entries map[EngineID]*registeredEntry
}

// NewRegistry creates an empty, thread-safe engine Registry.
func NewRegistry() *Registry {
	return &Registry{
		entries: make(map[EngineID]*registeredEntry),
	}
}

// Register adds a domain Engine to the registry in fail-closed clinical state.
// Enabled is always forced false on registration; clinical enablement requires
// verified Ed25519 approval via ApplyApproval.
func (r *Registry) Register(eng Engine) error {
	if r == nil || eng == nil {
		return errors.New("registry and engine are required")
	}
	desc := eng.Descriptor()
	if strings.TrimSpace(string(desc.ID)) == "" {
		return errors.New("engine id is required")
	}
	// Fail-closed invariant: callers cannot bypass approval gates by pre-setting Enabled=true.
	desc.Enabled = false
	if desc.Status == "" {
		desc.Status = StatusDisabled
	}
	if desc.Status == StatusEnabled {
		desc.Status = StatusDisabled
	}
	if desc.ForbidClinicalApproval {
		desc.Status = StatusExperimental
	}
	if desc.RulesetHash == "" {
		if content, _, err := eng.RulesContent(); err == nil && len(content) > 0 {
			desc.RulesetHash = Hash(content)
		}
	}
	if desc.PackageDigest == "" {
		desc.PackageDigest = eng.PackageDigest()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.entries[desc.ID]; exists {
		return fmt.Errorf("%w: %s", ErrDuplicateEngine, desc.ID)
	}
	r.order = append(r.order, desc.ID)
	r.entries[desc.ID] = &registeredEntry{
		engine:     eng,
		descriptor: desc,
	}
	return nil
}

// Lookup returns the current Descriptor for id.
func (r *Registry) Lookup(id EngineID) (Descriptor, error) {
	if r == nil {
		return Descriptor{}, fmt.Errorf("%w: %s", ErrUnknownEngine, id)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.entries[id]
	if !ok {
		return Descriptor{}, fmt.Errorf("%w: %s", ErrUnknownEngine, id)
	}
	return entry.descriptor, nil
}

// GetEngine returns the registered Engine implementation and its current Descriptor.
func (r *Registry) GetEngine(id EngineID) (Engine, Descriptor, error) {
	if r == nil {
		return nil, Descriptor{}, fmt.Errorf("%w: %s", ErrUnknownEngine, id)
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.entries[id]
	if !ok {
		return nil, Descriptor{}, fmt.Errorf("%w: %s", ErrUnknownEngine, id)
	}
	return entry.engine, entry.descriptor, nil
}

// ApprovalFor returns the verified Approval attached to id, if any.
func (r *Registry) ApprovalFor(id EngineID) (Approval, bool) {
	if r == nil {
		return Approval{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry, ok := r.entries[id]
	if !ok || entry.approval == nil {
		return Approval{}, false
	}
	return *entry.approval, true
}

// ApplyApproval attaches a verified Ed25519 approval and transitions the engine to enabled.
func (r *Registry) ApplyApproval(a Approval) error {
	if r == nil {
		return ErrUnknownEngine
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[a.EngineID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownEngine, a.EngineID)
	}
	if entry.descriptor.ForbidClinicalApproval || entry.descriptor.Status == StatusExperimental {
		return ErrEngineDisabled
	}
	cp := a
	entry.approval = &cp
	entry.descriptor.Enabled = true
	entry.descriptor.Status = StatusEnabled
	return nil
}

// SetAIAvailable toggles AI candidate/assisted availability independently from clinical approval.
func (r *Registry) SetAIAvailable(id EngineID, available bool) error {
	if r == nil {
		return ErrUnknownEngine
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownEngine, id)
	}
	entry.descriptor.AIAvailable = available
	return nil
}

// SetBillingAvailable toggles billing eligibility metadata (authoritative policy comes from Cuttlefish).
func (r *Registry) SetBillingAvailable(id EngineID, available bool) error {
	if r == nil {
		return ErrUnknownEngine
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[id]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownEngine, id)
	}
	entry.descriptor.BillingAvailable = available
	return nil
}

// All returns descriptors for all registered engines in registration order.
func (r *Registry) All() []Descriptor {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Descriptor, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.entries[id].descriptor)
	}
	return out
}
