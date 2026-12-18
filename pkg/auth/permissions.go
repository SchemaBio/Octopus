package auth

import "fmt"

// PermissionSet defines the valid business permissions for a product deployment.
type PermissionSet struct {
	allowed []string
}

// NewPermissionSet creates an ordered permission vocabulary for a product.
func NewPermissionSet(permissions []string) *PermissionSet {
	cp := make([]string, len(permissions))
	copy(cp, permissions)
	return &PermissionSet{allowed: cp}
}

// All returns a copy of all registered permissions in canonical order.
func (ps *PermissionSet) All() []string {
	if ps == nil {
		return nil
	}
	cp := make([]string, len(ps.allowed))
	copy(cp, ps.allowed)
	return cp
}

// Normalize validates and returns permissions in canonical order.
func (ps *PermissionSet) Normalize(values []string) ([]string, error) {
	if ps == nil {
		return []string{}, nil
	}
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		valid := false
		for _, allowed := range ps.allowed {
			if value == allowed {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("invalid permission: %s", value)
		}
		seen[value] = true
	}
	out := make([]string, 0, len(seen))
	for _, value := range ps.allowed {
		if seen[value] {
			out = append(out, value)
		}
	}
	return out, nil
}

// HasPermission reports whether permission is present in values.
func HasPermission(values []string, permission string) bool {
	for _, value := range values {
		if value == permission {
			return true
		}
	}
	return false
}
