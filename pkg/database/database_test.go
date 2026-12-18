package database

import "testing"

func TestTenantIDForIdentity(t *testing.T) {
	if got := TenantIDForIdentity("org-1", 5); got != "org:org-1" {
		t.Fatalf("got %q, want org:org-1", got)
	}
	if got := TenantIDForIdentity("", 5); got != "user:5" {
		t.Fatalf("got %q, want user:5", got)
	}
	if got := TenantIDForIdentity("", 0); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}
