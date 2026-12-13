package upload

import (
	"testing"

	"github.com/SchemaBio/Octopus/pkg/coremodel"
)

func TestTenantUploadObjectKeyAndValidation(t *testing.T) {
	org := "11111111-1111-1111-1111-111111111111"
	job := "22222222-2222-2222-2222-222222222222"

	key, err := TenantUploadObjectKey(org, job, coremodel.UploadFileTypeBed, "hg38", "panel.bed")
	if err != nil {
		t.Fatalf("TenantUploadObjectKey: %v", err)
	}
	want := "organizations/" + org + "/uploads/bed/GRCh38/" + job + "/panel.bed"
	if key != want {
		t.Fatalf("got %q, want %q", key, want)
	}

	if err := ValidateFilename("../evil.fastq.gz"); err == nil {
		t.Fatal("expected traversal filename rejection")
	}
	if _, err := NormalizeReferenceGenome("mm10"); err == nil {
		t.Fatal("expected unsupported genome rejection")
	}
}
