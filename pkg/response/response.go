// Package response provides standardized JSON response helpers for SchemaBio HTTP APIs.
package response

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// PaginatedResponse matches the frontend PaginatedResponse<T> envelope.
type PaginatedResponse struct {
	Items      interface{} `json:"items"`
	Total      int64       `json:"total"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	TotalPages int         `json:"total_pages"`
}

// Success sends a 200 response wrapped in { "data": T }.
func Success(c *gin.Context, data interface{}) {
	c.JSON(http.StatusOK, gin.H{"data": data})
}

// SuccessCreated sends a 201 response wrapped in { "data": T }.
func SuccessCreated(c *gin.Context, data interface{}) {
	c.JSON(http.StatusCreated, gin.H{"data": data})
}

// SuccessList sends a 200 paginated list response.
func SuccessList(c *gin.Context, items interface{}, total int64, page, pageSize int) {
	totalPages := 0
	if pageSize > 0 {
		totalPages = int((total + int64(pageSize) - 1) / int64(pageSize))
	}
	c.JSON(http.StatusOK, gin.H{
		"data": PaginatedResponse{
			Items:      items,
			Total:      total,
			Page:       page,
			PageSize:   pageSize,
			TotalPages: totalPages,
		},
	})
}

// Error sends an error response with { "error": message }.
func Error(c *gin.Context, status int, message string) {
	c.JSON(status, gin.H{"error": message})
}

// ErrorBadRequest sends a 400 error.
func ErrorBadRequest(c *gin.Context, message string) {
	Error(c, http.StatusBadRequest, message)
}

// ErrorUnauthorized sends a 401 error.
func ErrorUnauthorized(c *gin.Context, message string) {
	Error(c, http.StatusUnauthorized, message)
}

// ErrorForbidden sends a 403 error.
func ErrorForbidden(c *gin.Context, message string) {
	Error(c, http.StatusForbidden, message)
}

// ErrorNotFound sends a 404 error.
func ErrorNotFound(c *gin.Context, message string) {
	Error(c, http.StatusNotFound, message)
}

// ErrorConflict sends a 409 error.
func ErrorConflict(c *gin.Context, message string) {
	Error(c, http.StatusConflict, message)
}

// ErrorGone sends a 410 error.
func ErrorGone(c *gin.Context, message string) {
	Error(c, http.StatusGone, message)
}

// ErrorInternal sends a 500 error.
func ErrorInternal(c *gin.Context, message string) {
	Error(c, http.StatusInternalServerError, message)
}

// SanitizeAuthError returns a generic error message for authentication failures
// to avoid leaking account existence or internal details.
func SanitizeAuthError(err error) string {
	if err == nil {
		return "authentication failed"
	}
	errMsg := err.Error()
	switch {
	case errMsg == "email already exists":
		return errMsg
	case errMsg == "invalid email or password" || errMsg == "invalid credentials" || errMsg == "wrong password":
		return "invalid email or password"
	case errMsg == "user not found":
		return "invalid email or password"
	case errMsg == "account is disabled" || errMsg == "account is not active" || errMsg == "user account is disabled":
		return "invalid email or password"
	default:
		return "authentication failed"
	}
}
