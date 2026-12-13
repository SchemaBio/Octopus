// Package upload provides domain-agnostic upload filename validation,
// reference-genome normalization, tenant S3/COS object key layout, and
// explicit-DB upload session storage helpers.
package upload

import (
	"fmt"
	"path"
	"strings"

	"github.com/SchemaBio/Octopus/pkg/coremodel"
	"github.com/SchemaBio/Octopus/pkg/storage"
	"github.com/google/uuid"
)

// NormalizeReferenceGenome normalizes common reference aliases to GRCh37/GRCh38.
func NormalizeReferenceGenome(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "hg19", "grch37", "b37":
		return "GRCh37", nil
	case "hg38", "grch38":
		return "GRCh38", nil
	default:
		return "", fmt.Errorf("unsupported reference_genome %q", value)
	}
}

// ValidateFilename rejects path traversal, directory separators, and control characters.
func ValidateFilename(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return fmt.Errorf("invalid file name")
	}
	if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return fmt.Errorf("file name must not contain path separators")
	}
	for _, r := range trimmed {
		if r < 32 || r == 127 {
			return fmt.Errorf("file name contains control characters")
		}
	}
	return nil
}

// TenantUploadCategory maps UploadFileType and reference genome to the canonical COS/S3 prefix.
func TenantUploadCategory(fileType coremodel.UploadFileType, referenceGenome string) (string, error) {
	switch fileType {
	case coremodel.UploadFileTypeVCF:
		return "vcf", nil
	case coremodel.UploadFileTypeFastqPaired:
		return "fastq/paired", nil
	case coremodel.UploadFileTypeFastqSingle:
		return "fastq/single", nil
	case coremodel.UploadFileTypeBed:
		genome, err := NormalizeReferenceGenome(referenceGenome)
		if err != nil {
			return "", err
		}
		return path.Join("bed", genome), nil
	case coremodel.UploadFileTypeOther:
		return "other", nil
	default:
		return "", fmt.Errorf("unsupported file_type %q", fileType)
	}
}

// TenantUploadObjectKey builds organizations/<orgID>/uploads/<category>/<jobUUID>/<fileName>.
func TenantUploadObjectKey(orgID, jobUUID string, fileType coremodel.UploadFileType, referenceGenome, fileName string) (string, error) {
	prefix, err := storage.TenantPrefix(orgID)
	if err != nil {
		return "", err
	}
	category, err := TenantUploadCategory(fileType, referenceGenome)
	if err != nil {
		return "", err
	}
	if _, err := uuid.Parse(jobUUID); err != nil {
		return "", fmt.Errorf("job UUID is invalid")
	}
	if err := ValidateFilename(fileName); err != nil {
		return "", err
	}
	return path.Join(prefix, "uploads", category, jobUUID, fileName), nil
}
