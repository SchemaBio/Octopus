package config

import "testing"

func TestLoadWithProductDefaultsAndValidation(t *testing.T) {
	t.Setenv("SCHEMABIO_PRODUCT", "")
	t.Setenv("OVERLAY_PRODUCT", "")
	cfg := Load(Defaults{
		Product:     "germline",
		TemplateDir: "/templates/germline",
		JWTIssuer:   "yijian",
	})
	if cfg.Product != "germline" || cfg.Overlay.Product != "germline" {
		t.Fatalf("expected product=germline, got %q / %q", cfg.Product, cfg.Overlay.Product)
	}
	if cfg.Task.TemplateDir != "/templates/germline" || cfg.JWT.Issuer != "yijian" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if err := ValidateDatabaseTLS("host=10.0.0.5 user=octopus dbname=octopus sslmode=disable"); err == nil {
		t.Fatal("expected remote non-TLS DSN rejection")
	}
	if err := ValidateDatabaseTLS("host=10.0.0.5 user=octopus dbname=octopus sslmode=require"); err != nil {
		t.Fatalf("expected remote TLS DSN to pass: %v", err)
	}
}
