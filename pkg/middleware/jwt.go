package middleware

import (
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"

	"github.com/SchemaBio/Octopus/pkg/auth"
	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/overlay"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const squidBreakGlassHeader = "X-Squid-Break-Glass"

// UserPrincipalLookup verifies that a JWT subject still exists and is active.
type UserPrincipalLookup interface {
	LookupPrincipal(userID uint) (*auth.Principal, error)
}

// UserPrincipalLookupFunc adapts a plain function into UserPrincipalLookup.
type UserPrincipalLookupFunc func(userID uint) (*auth.Principal, error)

func (f UserPrincipalLookupFunc) LookupPrincipal(userID uint) (*auth.Principal, error) {
	return f(userID)
}

// BusinessPermissionEnforcer runs after authentication for self-hosted permission checks.
type BusinessPermissionEnforcer func(c *gin.Context, cfg *config.Config) bool

// OrgResetGuard blocks requests for an organization currently undergoing reset.
type OrgResetGuard func(c *gin.Context, cfg *config.Config)

// AuthOptions configures injected dependencies for JWTAuth and OptionalJWTAuth.
type AuthOptions struct {
	Users              UserPrincipalLookup
	PermissionEnforcer BusinessPermissionEnforcer
	OrgResetGuard      OrgResetGuard
}

func mapExternalRole(role, breakGlass string) string {
	normalized := strings.ToUpper(strings.TrimSpace(role))
	elevated := strings.EqualFold(strings.TrimSpace(breakGlass), "1") || strings.EqualFold(strings.TrimSpace(breakGlass), "true")
	switch normalized {
	case "PLATFORM_ADMIN", "PLATFORMADMIN", "SUPER_ADMIN", "SUPERADMIN":
		if elevated {
			return overlay.RoleSuperAdmin
		}
		return overlay.RoleUser
	case "ORG_USER", "ORGUSER", "USER":
		return overlay.RoleUser
	default:
		return overlay.RoleUser
	}
}

func applyExternalAuth(c *gin.Context, cfg *config.Config) bool {
	if cfg == nil || !cfg.ExternalAuth.Enabled || cfg.ExternalAuth.SharedSecret == "" {
		return false
	}

	token := bearerToken(c.GetHeader(cfg.ExternalAuth.HeaderName))
	if token == "" {
		return false
	}

	if auth.IdentityTokenLooksLike(token) {
		claims, err := auth.ParseIdentityToken(cfg.ExternalAuth.SharedSecret, token)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid external identity token"})
			c.Abort()
			return true
		}
		c.Set("download_client_ip", claims.ClientIP)
		c.Set("org_role", claims.OrgRole)
		applyExternalIdentity(c, claims.UserID, claims.Email, mapExternalRole(claims.Role, boolBreakGlass(claims.BreakGlass)), claims.OrgID, claims.StorageQuotaBytes, true)
		return true
	}

	if cfg.Server.Mode == "release" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Signed external identity is required"})
		c.Abort()
		return true
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(cfg.ExternalAuth.SharedSecret)) != 1 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid external auth credentials"})
		c.Abort()
		return true
	}

	userID, err := strconv.ParseUint(strings.TrimSpace(c.GetHeader(cfg.ExternalAuth.UserIDHeader)), 10, 64)
	if err != nil || userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid external user identity"})
		c.Abort()
		return true
	}

	email := strings.TrimSpace(c.GetHeader(cfg.ExternalAuth.EmailHeader))
	role := mapExternalRole(c.GetHeader(cfg.ExternalAuth.RoleHeader), c.GetHeader(squidBreakGlassHeader))
	orgID := strings.TrimSpace(c.GetHeader(cfg.ExternalAuth.OrgIDHeader))
	var quotaBytes int64
	hasQuota := false
	storageQuota := strings.TrimSpace(c.GetHeader("X-Octopus-Storage-Quota-Bytes"))
	if storageQuota != "" {
		parsed, err := strconv.ParseInt(storageQuota, 10, 64)
		if err != nil || parsed < 0 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid external storage quota"})
			c.Abort()
			return true
		}
		quotaBytes = parsed
		hasQuota = true
	}
	applyExternalIdentity(c, uint(userID), email, role, orgID, quotaBytes, hasQuota)
	return true
}

func boolBreakGlass(enabled bool) string {
	if enabled {
		return "1"
	}
	return ""
}

func applyExternalIdentity(c *gin.Context, userID uint, email, role, orgID string, quotaBytes int64, hasQuota bool) {
	c.Set("user_id", userID)
	c.Set("email", email)
	c.Set("role", role)
	if orgID != "" {
		c.Set("org_id", orgID)
	}
	if hasQuota {
		c.Set("storage_quota_bytes", quotaBytes)
	}
	c.Set("external_auth", true)
}

func bearerToken(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return strings.TrimSpace(parts[1])
	}
	return header
}

func extractAccessToken(c *gin.Context) string {
	authHeader := c.GetHeader("Authorization")
	if authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && parts[0] == "Bearer" {
			return parts[1]
		}
	}
	if cookie, err := c.Cookie("access_token"); err == nil && cookie != "" {
		return cookie
	}
	return ""
}

// JWTAuth validates external identity headers or local JWT tokens without relying on global DB state.
func JWTAuth(cfg *config.Config, opts AuthOptions) gin.HandlerFunc {
	jwtService := auth.NewJWTService(cfg.JWT)

	return func(c *gin.Context) {
		if applyExternalAuth(c, cfg) {
			if c.IsAborted() {
				return
			}
			if opts.PermissionEnforcer != nil && !opts.PermissionEnforcer(c, cfg) {
				return
			}
			if opts.OrgResetGuard != nil {
				opts.OrgResetGuard(c, cfg)
				return
			}
			c.Next()
			return
		}

		tokenString := extractAccessToken(c)
		if tokenString == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization token is required"})
			c.Abort()
			return
		}

		claims, err := jwtService.ValidateAccessToken(tokenString)
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid or expired token"})
			c.Abort()
			return
		}

		if opts.Users != nil {
			principal, err := opts.Users.LookupPrincipal(claims.UserID)
			if err != nil || !auth.ClaimsMatchPrincipal(claims, principal) {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "Account is not active"})
				c.Abort()
				return
			}
		}

		c.Set("remember_session", claims.Remember)
		c.Set("user_id", claims.UserID)
		c.Set("email", claims.Email)
		c.Set("role", claims.Role)

		if opts.PermissionEnforcer != nil && !opts.PermissionEnforcer(c, cfg) {
			return
		}
		c.Next()
	}
}

// OptionalJWTAuth populates user context when valid credentials are present, otherwise continues anonymously.
func OptionalJWTAuth(cfg *config.Config, opts AuthOptions) gin.HandlerFunc {
	jwtService := auth.NewJWTService(cfg.JWT)

	return func(c *gin.Context) {
		if applyExternalAuth(c, cfg) {
			if !c.IsAborted() {
				c.Next()
			}
			return
		}

		tokenString := extractAccessToken(c)
		if tokenString == "" {
			c.Next()
			return
		}

		claims, err := jwtService.ValidateAccessToken(tokenString)
		if err != nil {
			c.Next()
			return
		}

		if opts.Users != nil {
			principal, err := opts.Users.LookupPrincipal(claims.UserID)
			if err != nil || !auth.ClaimsMatchPrincipal(claims, principal) {
				c.Next()
				return
			}
		}

		c.Set("remember_session", claims.Remember)
		c.Set("user_id", claims.UserID)
		c.Set("email", claims.Email)
		c.Set("role", claims.Role)
		c.Next()
	}
}

// NewGORMOrgResetGuard creates an organization reset guard backed by an explicit *gorm.DB.
func NewGORMOrgResetGuard(db *gorm.DB) OrgResetGuard {
	return func(c *gin.Context, cfg *config.Config) {
		org := c.GetString("org_id")
		if cfg == nil || !cfg.IsSaaS() || org == "" || c.IsAborted() {
			c.Next()
			return
		}
		if db == nil {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "organization unavailable"})
			return
		}
		query := db.WithContext(c.Request.Context())
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			tx := query.Begin()
			if tx.Error != nil {
				c.AbortWithStatus(http.StatusServiceUnavailable)
				return
			}
			defer tx.Rollback()
			if tx.Exec("SELECT pg_advisory_xact_lock_shared(hashtextextended(?,0))", "organization-reset:"+org).Error != nil {
				c.AbortWithStatus(http.StatusServiceUnavailable)
				return
			}
			query = tx
		}
		var n int64
		if err := query.Table("organization_resets").Where("org_id=? AND state='clearing'", org).Count(&n).Error; err != nil || n > 0 {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "organization reset in progress"})
			return
		}
		c.Next()
	}
}

// RequireAdmin verifies SUPER_ADMIN role.
func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		role, exists := c.Get("role")
		roleString, ok := role.(string)
		if !exists || !ok || roleString != overlay.RoleSuperAdmin {
			c.JSON(http.StatusForbidden, gin.H{"error": "Admin access required"})
			c.Abort()
			return
		}
		c.Next()
	}
}

// RequireAdminInSaaS enforces RequireAdmin only outside opensource deployments.
func RequireAdminInSaaS(cfg *config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		if cfg == nil || cfg.Edition != "opensource" {
			RequireAdmin()(c)
		}
	}
}

func IsSharedInstance(c *gin.Context) bool { return c.GetBool("shared_instance") }

func GetCurrentUser(c *gin.Context) (uint, string, string, bool) {
	userID, exists := c.Get("user_id")
	if !exists {
		return 0, "", "", false
	}
	email, _ := c.Get("email")
	role, _ := c.Get("role")
	userIDValue, ok := userID.(uint)
	if !ok {
		return 0, "", "", false
	}
	emailValue, ok := email.(string)
	if !ok {
		return 0, "", "", false
	}
	roleValue, ok := role.(string)
	if !ok {
		return 0, "", "", false
	}
	return userIDValue, emailValue, roleValue, true
}

func GetCurrentOrg(c *gin.Context) (string, bool) {
	orgID, exists := c.Get("org_id")
	if !exists {
		return "", false
	}
	value, ok := orgID.(string)
	return value, ok && value != ""
}

func GetCurrentStorageQuotaBytes(c *gin.Context) (int64, bool) {
	value, exists := c.Get("storage_quota_bytes")
	if !exists {
		return 0, false
	}
	quota, ok := value.(int64)
	return quota, ok && quota >= 0
}

// ActorFromContext constructs an overlay.Actor from Gin request context values.
func ActorFromContext(c *gin.Context) overlay.Actor {
	userID, email, role, _ := GetCurrentUser(c)
	orgID, _ := GetCurrentOrg(c)
	return overlay.Actor{
		SharedInstance: IsSharedInstance(c),
		OrgRole:        c.GetString("org_role"),
		UserID:         userID,
		Email:          email,
		Role:           role,
		OrgID:          orgID,
	}
}
