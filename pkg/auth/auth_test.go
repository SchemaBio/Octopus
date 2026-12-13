package auth

import (
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/pkg/config"
)

func TestJWTAndIdentityTokenRoundTrip(t *testing.T) {
	svc := NewJWTService(config.JWTConfig{
		Secret:          "unit-test-secret-0123456789abcdef",
		Issuer:          "yijian",
		ExpireDuration:  time.Hour,
		RefreshDuration: 24 * time.Hour,
	})
	p := Principal{ID: 42, Email: "doc@example.com", Role: "USER", IsActive: true, TokenVersion: 2}
	access, refresh, _, err := svc.GenerateSessionTokens(p, true)
	if err != nil {
		t.Fatalf("GenerateSessionTokens: %v", err)
	}
	claims, err := svc.ValidateAccessToken(access)
	if err != nil {
		t.Fatalf("ValidateAccessToken: %v", err)
	}
	if !ClaimsMatchPrincipal(claims, &p) {
		t.Fatal("expected claims to match principal")
	}
	if _, err := svc.ValidateRefreshToken(refresh); err != nil {
		t.Fatalf("ValidateRefreshToken: %v", err)
	}

	idToken, err := SignIdentityToken("ext-secret", IdentityClaims{
		UserID: 9, Email: "a@b.com", Role: "ORG_USER", OrgID: "org-9",
	}, time.Now())
	if err != nil {
		t.Fatalf("SignIdentityToken: %v", err)
	}
	if !IdentityTokenLooksLike(idToken) {
		t.Fatal("expected IdentityTokenLooksLike to be true")
	}
	parsed, err := ParseIdentityToken("ext-secret", idToken)
	if err != nil || parsed.UserID != 9 || parsed.OrgID != "org-9" {
		t.Fatalf("ParseIdentityToken failed: %v, %+v", err, parsed)
	}
}

func TestPermissionSetAndPasswordPolicy(t *testing.T) {
	ps := NewPermissionSet([]string{"samples.write", "tasks.manage"})
	norm, err := ps.Normalize([]string{"tasks.manage", "samples.write", "tasks.manage"})
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if len(norm) != 2 || norm[0] != "samples.write" || norm[1] != "tasks.manage" {
		t.Fatalf("unexpected canonical order: %v", norm)
	}
	if _, err := ps.Normalize([]string{"unknown.perm"}); err == nil {
		t.Fatal("expected invalid permission error")
	}
	if err := ValidateStrongAdminPassword("short"); err == nil {
		t.Fatal("expected weak password rejection")
	}
	if err := ValidateStrongAdminPassword("StrongPass!2026"); err != nil {
		t.Fatalf("expected strong password to pass: %v", err)
	}
}
