// Package auth provides JWT session token signing, external signed identity
// token validation, password strength policies, and pluggable business permission
// registries for SchemaBio products.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"time"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	TokenTypeAccess  = "access"
	TokenTypeRefresh = "refresh"
)

// Principal captures the minimal user attributes required to issue or verify tokens.
type Principal struct {
	ID           uint
	Email        string
	Role         string
	IsActive     bool
	TokenVersion int
}

// Claims represents JWT access and refresh token claims.
type Claims struct {
	Remember     bool   `json:"remember,omitempty"`
	UserID       uint   `json:"user_id"`
	Email        string `json:"email"`
	Role         string `json:"role"`
	Type         string `json:"typ"`
	TokenVersion int    `json:"token_version"`
	jwt.RegisteredClaims
}

// JWTService handles HS256 JWT token signing, validation, and refresh.
type JWTService struct {
	cfg config.JWTConfig
}

// NewJWTService creates a new JWT service bound to explicit JWT configuration.
func NewJWTService(cfg config.JWTConfig) *JWTService {
	return &JWTService{cfg: cfg}
}

// EffectiveTokenVersion normalizes legacy zero values to the first valid version.
func EffectiveTokenVersion(version int) int {
	if version <= 0 {
		return 1
	}
	return version
}

// GenerateToken generates access and refresh tokens for a user principal.
func (j *JWTService) GenerateToken(p Principal) (string, string, string, error) {
	return j.GenerateSessionTokens(p, false)
}

// GenerateSessionTokens generates access and refresh tokens with an optional remember flag.
func (j *JWTService) GenerateSessionTokens(p Principal, remember bool) (string, string, string, error) {
	now := time.Now()
	expiresAt := now.Add(j.cfg.ExpireDuration)

	claims := Claims{
		Remember:     remember,
		UserID:       p.ID,
		Email:        p.Email,
		Role:         p.Role,
		Type:         TokenTypeAccess,
		TokenVersion: EffectiveTokenVersion(p.TokenVersion),
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			Issuer:    j.cfg.Issuer,
		},
	}

	tokenString, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(j.cfg.Secret))
	if err != nil {
		return "", "", "", err
	}

	refreshExpiresAt := now.Add(j.cfg.RefreshDuration)
	refreshClaims := Claims{
		Remember:     remember,
		UserID:       p.ID,
		Email:        p.Email,
		Role:         p.Role,
		Type:         TokenTypeRefresh,
		TokenVersion: EffectiveTokenVersion(p.TokenVersion),
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(refreshExpiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			Issuer:    j.cfg.Issuer,
		},
	}

	refreshTokenString, err := jwt.NewWithClaims(jwt.SigningMethodHS256, refreshClaims).SignedString([]byte(j.cfg.Secret))
	if err != nil {
		return "", "", "", err
	}

	return tokenString, refreshTokenString, expiresAt.Format(time.RFC3339), nil
}

// ValidateToken validates an HS256 JWT token and returns its claims.
func (j *JWTService) ValidateToken(tokenString string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (interface{}, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(j.cfg.Secret), nil
	})
	if err != nil {
		return nil, err
	}
	if claims, ok := token.Claims.(*Claims); ok && token.Valid {
		return claims, nil
	}
	return nil, errors.New("invalid token")
}

// ValidateAccessToken validates an access token.
func (j *JWTService) ValidateAccessToken(tokenString string) (*Claims, error) {
	claims, err := j.ValidateToken(tokenString)
	if err != nil {
		return nil, err
	}
	if claims.Type != TokenTypeAccess {
		return nil, errors.New("invalid token type")
	}
	return claims, nil
}

// ValidateRefreshToken validates a refresh token.
func (j *JWTService) ValidateRefreshToken(tokenString string) (*Claims, error) {
	claims, err := j.ValidateToken(tokenString)
	if err != nil {
		return nil, err
	}
	if claims.Type != TokenTypeRefresh {
		return nil, errors.New("invalid token type")
	}
	return claims, nil
}

// RefreshToken rotates access and refresh tokens from a valid refresh token.
func (j *JWTService) RefreshToken(refreshTokenString string) (string, string, string, error) {
	claims, err := j.ValidateRefreshToken(refreshTokenString)
	if err != nil {
		return "", "", "", err
	}
	return j.GenerateSessionTokens(Principal{
		ID:           claims.UserID,
		Email:        claims.Email,
		Role:         claims.Role,
		IsActive:     true,
		TokenVersion: claims.TokenVersion,
	}, claims.Remember)
}

// ClaimsMatchPrincipal verifies that JWT claims match persisted account state.
func ClaimsMatchPrincipal(claims *Claims, p *Principal) bool {
	if claims == nil || p == nil || claims.TokenVersion <= 0 {
		return false
	}
	return p.Email == claims.Email &&
		p.Role == claims.Role &&
		p.IsActive &&
		claims.TokenVersion == EffectiveTokenVersion(p.TokenVersion)
}

// HashPassword hashes a password using bcrypt.
func HashPassword(password string) (string, error) {
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hashed), err
}

// CheckPassword verifies a password against its bcrypt hash.
func CheckPassword(password, hash string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// SHA256Hash computes a hex-encoded SHA-256 digest.
func SHA256Hash(input string) string {
	h := sha256.Sum256([]byte(input))
	return hex.EncodeToString(h[:])
}

// PreparePassword applies optional client-side hash compatibility before bcrypt.
func PreparePassword(rawPassword, email string, enabled bool) string {
	if enabled {
		return SHA256Hash(rawPassword + email)
	}
	return rawPassword
}

// SetTokenCookies writes httpOnly access/refresh cookies and a readable CSRF cookie.
func SetTokenCookies(c *gin.Context, cfg *config.JWTConfig, accessToken, refreshToken string, remember bool) {
	accessMaxAge := 0
	refreshMaxAge := 0
	if remember {
		accessMaxAge = int(cfg.ExpireDuration.Seconds())
		refreshMaxAge = int(cfg.RefreshDuration.Seconds())
	}
	csrfToken := randomToken()

	http.SetCookie(c.Writer, &http.Cookie{
		Name:     "access_token",
		Value:    accessToken,
		Path:     "/",
		Domain:   cfg.CookieDomain,
		MaxAge:   accessMaxAge,
		HttpOnly: true,
		Secure:   cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     "refresh_token",
		Value:    refreshToken,
		Path:     "/",
		Domain:   cfg.CookieDomain,
		MaxAge:   refreshMaxAge,
		HttpOnly: true,
		Secure:   cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     "csrf_token",
		Value:    csrfToken,
		Path:     "/",
		Domain:   cfg.CookieDomain,
		MaxAge:   refreshMaxAge,
		HttpOnly: false,
		Secure:   cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearTokenCookies clears authentication and CSRF cookies on logout.
func ClearTokenCookies(c *gin.Context, cfg *config.JWTConfig) {
	for _, spec := range []struct {
		name     string
		httpOnly bool
	}{
		{"access_token", true},
		{"refresh_token", true},
		{"csrf_token", false},
	} {
		http.SetCookie(c.Writer, &http.Cookie{
			Name:     spec.name,
			Value:    "",
			Path:     "/",
			Domain:   cfg.CookieDomain,
			MaxAge:   -1,
			HttpOnly: spec.httpOnly,
			Secure:   cfg.CookieSecure,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func randomToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return SHA256Hash(time.Now().String())
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}
