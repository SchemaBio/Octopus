package middleware

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path

		c.Next()

		latency := time.Since(start)
		status := c.Writer.Status()

		gin.DefaultWriter.Write([]byte(
			"[" + time.Now().Format("2006-01-02 15:04:05") + "] " +
				c.Request.Method + " " + path + " " +
				strconv.Itoa(status) + " " +
				latency.String() + "\n",
		))
	}
}

func Recovery() gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, _ any) {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
	})
}

// TimeoutExceptLongRunning applies a whole-request timeout to JSON API routes
// while leaving upload and download paths unbounded at the handler layer.
func TimeoutExceptLongRunning(next http.Handler, d time.Duration) http.Handler {
	if next == nil || d <= 0 {
		return next
	}
	timed := http.TimeoutHandler(next, d, `{"error":"request timeout"}`)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r != nil && SkipRequestTimeout(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		timed.ServeHTTP(w, r)
	})
}

func SkipRequestTimeout(path string) bool {
	p := strings.ToLower(path)
	for _, marker := range []string{
		"/upload",
		"/export",
		"/result-package",
		"/archive",
		"/data",
		"/reports/",
	} {
		if strings.Contains(p, marker) {
			return true
		}
	}
	return false
}

type rateEntry struct {
	count       int
	windowStart time.Time
}

// RateLimiter is an in-process fixed-window limiter for public endpoints.
type RateLimiter struct {
	mu      sync.Mutex
	entries map[string]*rateEntry
	maxReqs int
	window  time.Duration
}

func NewRateLimiter(maxReqs int, window time.Duration) *RateLimiter {
	rl := &RateLimiter{
		entries: make(map[string]*rateEntry),
		maxReqs: maxReqs,
		window:  window,
	}
	cleanupInterval := window / 4
	if cleanupInterval < time.Second {
		cleanupInterval = time.Second
	}
	go func() {
		ticker := time.NewTicker(cleanupInterval)
		defer ticker.Stop()
		for range ticker.C {
			rl.cleanup()
		}
	}()
	return rl
}

func (rl *RateLimiter) cleanup() {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	for k, v := range rl.entries {
		if now.Sub(v.windowStart) > rl.window {
			delete(rl.entries, k)
		}
	}
}

func (rl *RateLimiter) allow(key string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	now := time.Now()
	entry, exists := rl.entries[key]
	if !exists || now.Sub(entry.windowStart) > rl.window {
		rl.entries[key] = &rateEntry{count: 1, windowStart: now}
		return true
	}
	if entry.count >= rl.maxReqs {
		return false
	}
	entry.count++
	return true
}

func IPRateLimit(maxReqs int, window time.Duration) gin.HandlerFunc {
	limiter := NewRateLimiter(maxReqs, window)
	return func(c *gin.Context) {
		if !limiter.allow(c.ClientIP()) {
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "Rate limit exceeded, please try again later"})
			c.Abort()
			return
		}
		c.Next()
	}
}
