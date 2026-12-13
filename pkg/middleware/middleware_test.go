package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SchemaBio/Octopus/pkg/auth"
	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/gin-gonic/gin"
)

func TestJWTAuthWithInjectedLookupAndExternalIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{
		Edition: "saas",
		Server:  config.ServerConfig{Mode: "release"},
		JWT: config.JWTConfig{
			Secret:          "jwt-secret-0123456789abcdef012345",
			Issuer:          "yijian",
			ExpireDuration:  time.Hour,
			RefreshDuration: 24 * time.Hour,
		},
		ExternalAuth: config.ExternalAuthConfig{
			Enabled:      true,
			SharedSecret: "ext-secret-0123456789abcdef012345",
			HeaderName:   "X-Octopus-External-Auth",
		},
	}

	r := gin.New()
	r.GET("/me", JWTAuth(cfg, AuthOptions{
		Users: UserPrincipalLookupFunc(func(userID uint) (*auth.Principal, error) {
			return &auth.Principal{ID: userID, Email: "u@example.com", Role: "USER", IsActive: true, TokenVersion: 1}, nil
		}),
	}), func(c *gin.Context) {
		actor := ActorFromContext(c)
		c.JSON(http.StatusOK, gin.H{"user_id": actor.UserID, "org_id": actor.OrgID, "role": actor.Role})
	})

	idToken, err := auth.SignIdentityToken(cfg.ExternalAuth.SharedSecret, auth.IdentityClaims{
		UserID: 15, Email: "ext@example.com", Role: "PLATFORM_ADMIN", BreakGlass: true, OrgID: "org-abc",
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("X-Octopus-External-Auth", "Bearer "+idToken)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}
