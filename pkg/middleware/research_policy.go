package middleware

import (
	"net/http"
	"strings"

	"github.com/SchemaBio/Octopus/pkg/config"
	"github.com/SchemaBio/Octopus/pkg/retention"
	"github.com/gin-gonic/gin"
)

var defaultSaaSBlockedSegments = map[string]bool{
	"history":            true,
	"report-templates":   true,
	"reports":            true,
	"report-preview":     true,
	"report-generations": true,
}

// ResearchPolicy enforces SaaS edition feature restrictions and tracks active
// task-scoped requests so retention cleanup can cancel and drain them safely.
func ResearchPolicy(cfg *config.Config, tracker *retention.Tracker, blockedSegments ...string) gin.HandlerFunc {
	blocked := defaultSaaSBlockedSegments
	if len(blockedSegments) > 0 {
		blocked = make(map[string]bool, len(blockedSegments))
		for _, seg := range blockedSegments {
			blocked[seg] = true
		}
	}
	return func(c *gin.Context) {
		if cfg != nil && cfg.IsSaaS() {
			segments := strings.Split(strings.Trim(c.Request.URL.Path, "/"), "/")
			for index, part := range segments {
				if part == "history" && (index == 0 || segments[index-1] != "v1") {
					continue
				}
				if blocked[part] {
					c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "Feature unavailable in SaaS edition"})
					return
				}
			}
		}
		if cfg != nil && cfg.IsSaaS() && strings.Contains(c.FullPath(), "/tasks/:id/") && c.Param("id") != "" {
			var ctx = c.Request.Context()
			var done func()
			if tracker != nil {
				ctx, done = tracker.Track(ctx, c.Param("id"))
			} else {
				ctx, done = retention.Track(ctx, c.Param("id"))
			}
			defer done()
			c.Request = c.Request.WithContext(ctx)
			if ctx.Err() != nil {
				c.AbortWithStatus(http.StatusGone)
				return
			}
		}
		c.Next()
	}
}
