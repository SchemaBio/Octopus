package storage

import (
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"
)

// TenantStorageLayoutVersion identifies the canonical object key hierarchy.
const TenantStorageLayoutVersion = 1

// NormalizeTenantID validates and canonicalizes an organization UUID.
func NormalizeTenantID(value string) (string, error) {
	parsed, err := uuid.Parse(strings.TrimSpace(value))
	if err != nil {
		return "", fmt.Errorf("org_id must be a valid UUID")
	}
	return parsed.String(), nil
}

// TenantPrefix returns the root object prefix for an organization.
func TenantPrefix(orgID string) (string, error) {
	id, err := NormalizeTenantID(orgID)
	if err != nil {
		return "", err
	}
	return path.Join("organizations", id), nil
}

// ParseWorkflowObjectKey extracts (orgID, taskUUID, ok) when key resides under
// organizations/<orgID>/workflows/<taskUUID>/...
func ParseWorkflowObjectKey(key string) (orgID, taskUUID string, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) < 5 || parts[0] != "organizations" || parts[2] != "workflows" {
		return "", "", false
	}
	return parts[1], parts[3], true
}

// DefaultTenantDirectoryMarkers returns standard placeholder keys initialized for a tenant.
func DefaultTenantDirectoryMarkers(orgID string) ([]string, error) {
	prefix, err := TenantPrefix(orgID)
	if err != nil {
		return nil, err
	}
	directories := []string{
		"uploads/fastq/paired",
		"uploads/fastq/single",
		"uploads/bed/GRCh37",
		"uploads/bed/GRCh38",
		"uploads/other",
		"workflows",
		"reports",
	}
	markers := make([]string, 0, len(directories))
	for _, directory := range directories {
		markers = append(markers, path.Join(prefix, directory, ".keep"))
	}
	return markers, nil
}
