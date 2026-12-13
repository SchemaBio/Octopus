// Package middleware provides reusable Gin HTTP middleware (CORS, CSRF,
// rate limiting, JWT/External Auth, research policy, timeout, and recovery)
// with explicit dependency injection and zero global database state.
package middleware

import (
	"strings"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/gin-gonic/gin"
)

func CORS(cfg *config.ServerConfig) gin.HandlerFunc {
	allowedOrigins := strings.Split(cfg.AllowedOrigins, ",")

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")

		allowOrigin := ""
		for _, o := range allowedOrigins {
			if strings.TrimSpace(o) == origin {
				allowOrigin = origin
				break
			}
		}

		if allowOrigin == "" && cfg.Mode == "debug" && origin == "" {
			allowOrigin = "*"
		}

		if allowOrigin != "" {
			c.Writer.Header().Set("Access-Control-Allow-Origin", allowOrigin)
			c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
			c.Writer.Header().Set("Access-Control-Expose-Headers", "Set-Cookie, Content-Range, Accept-Ranges")
		}

		c.Writer.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Cookie, X-CSRF-Token, Range, Idempotency-Key")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	}
}
