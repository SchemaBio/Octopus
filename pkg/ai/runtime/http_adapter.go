package runtime

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/SchemaBio/Octopus/pkg/ai/engine"
	"github.com/SchemaBio/Octopus/pkg/ai/evidence"
	"github.com/SchemaBio/Octopus/pkg/ai/store"
	"github.com/SchemaBio/Octopus/pkg/ai/strictjson"
	"github.com/SchemaBio/Octopus/pkg/llm"
)

// Principal describes an authenticated caller invoking the optional HTTP sidecar adapter.
type Principal struct {
	Tenant         string `json:"tenant"`
	Actor          string `json:"actor"`
	Role           string `json:"role"` // "admin" | "reviewer" | "service"
	SubmitEvidence bool   `json:"submit_evidence,omitempty"`
}

// Authenticator extracts and verifies a Principal from an inbound HTTP request.
type Authenticator func(r *http.Request) (Principal, bool)

// BearerTokenAuthenticator implements constant-time Bearer token lookup compatible
// with SepiLens SEPILENS_PRINCIPALS maps.
func BearerTokenAuthenticator(principals map[string]Principal) Authenticator {
	return func(r *http.Request) (Principal, bool) {
		raw := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(raw, "Bearer ") {
			return Principal{}, false
		}
		token := strings.TrimSpace(strings.TrimPrefix(raw, "Bearer "))
		if token == "" {
			return Principal{}, false
		}
		for candidate, p := range principals {
			if subtle.ConstantTimeCompare([]byte(token), []byte(candidate)) == 1 {
				return p, true
			}
		}
		return Principal{}, false
	}
}

// NewHTTPHandler constructs an optional, stdlib-only net/http adapter exposing the
// SepiLens v2 HTTP contract (/healthz, /readyz, /v2/*). Embedded products call
// Runtime methods directly in-process; standalone sidecar deployments mount this handler.
func NewHTTPHandler(rt *Runtime, auth Authenticator) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := rt.Ready(r.Context()); err != nil {
			writeErr(w, http.StatusServiceUnavailable, "internal_error", "database not ready")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
	})

	wrap := func(roles []string, fn func(http.ResponseWriter, *http.Request, Principal)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if auth == nil {
				writeErr(w, http.StatusUnauthorized, "auth_failed", "authentication required")
				return
			}
			p, ok := auth(r)
			if !ok {
				writeErr(w, http.StatusUnauthorized, "auth_failed", "invalid credentials")
				return
			}
			if len(roles) > 0 && !roleAllowed(p.Role, roles) {
				writeErr(w, http.StatusForbidden, "auth_failed", "insufficient permissions")
				return
			}
			fn(w, r, p)
		}
	}

	mux.HandleFunc("GET /v2/capabilities", wrap(nil, func(w http.ResponseWriter, r *http.Request, _ Principal) {
		writeJSON(w, http.StatusOK, rt.Capabilities())
	}))
	mux.HandleFunc("GET /v2/rulesets", wrap(nil, func(w http.ResponseWriter, r *http.Request, _ Principal) {
		writeJSON(w, http.StatusOK, map[string]any{"engines": rt.Registry().All()})
	}))

	mux.HandleFunc("PUT /v2/providers/{profile_id}", wrap([]string{"admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		var req struct {
			Protocol string `json:"protocol"`
			BaseURL  string `json:"base_url"`
			Model    string `json:"model"`
			APIKey   string `json:"api_key"`
		}
		if !decodeStrictBody(w, r, 1<<20, &req) {
			return
		}
		prof, err := rt.SaveProfile(r.Context(), p.Tenant, r.PathValue("profile_id"), llm.ProviderConfig{
			Protocol: llm.Protocol(strings.TrimSpace(req.Protocol)),
			BaseURL:  strings.TrimSpace(req.BaseURL),
			Model:    strings.TrimSpace(req.Model),
			APIKey:   req.APIKey,
		})
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "bad_request", "invalid provider configuration")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"id":       prof.ID,
			"version":  prof.Version,
			"protocol": prof.Config.Protocol,
			"model":    prof.Config.Model,
			"base_url": prof.Config.BaseURL,
		})
	}))
	mux.HandleFunc("GET /v2/providers/{profile_id}", wrap([]string{"admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		prof, err := rt.GetProfile(r.Context(), p.Tenant, r.PathValue("profile_id"), 0)
		if err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "profile not found")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":       prof.ID,
			"version":  prof.Version,
			"protocol": prof.Config.Protocol,
			"model":    prof.Config.Model,
			"base_url": prof.Config.BaseURL,
		})
	}))
	mux.HandleFunc("DELETE /v2/providers/{profile_id}", wrap([]string{"admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		if err := rt.DeleteProfile(r.Context(), p.Tenant, r.PathValue("profile_id")); err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "profile not found")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /v2/providers/test", wrap([]string{"admin"}, func(w http.ResponseWriter, r *http.Request, _ Principal) {
		var req struct {
			Protocol string `json:"protocol"`
			BaseURL  string `json:"base_url"`
			Model    string `json:"model"`
			APIKey   string `json:"api_key"`
		}
		if !decodeStrictBody(w, r, 1<<20, &req) {
			return
		}
		proto := llm.Protocol(strings.TrimSpace(req.Protocol))
		states, err := rt.TestProvider(r.Context(), llm.ProviderConfig{
			Protocol: proto,
			BaseURL:  strings.TrimSpace(req.BaseURL),
			Model:    strings.TrimSpace(req.Model),
			APIKey:   req.APIKey,
		})
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "provider_capability_mismatch", "provider endpoint or protocol invalid")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"protocol": proto, "capabilities": states})
	}))

	mux.HandleFunc("POST /v2/evaluations", wrap(nil, func(w http.ResponseWriter, r *http.Request, p Principal) {
		if !p.SubmitEvidence && p.Role != "admin" {
			writeErr(w, http.StatusForbidden, "auth_failed", "evidence submission permission required")
			return
		}
		limit := rt.cfg.MaxEvidenceBytes
		if limit <= 0 {
			limit = 8 << 20
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeErr(w, http.StatusRequestEntityTooLarge, "bad_request", "evidence package too large")
			} else {
				writeErr(w, http.StatusBadRequest, "bad_request", "request body unavailable")
			}
			return
		}
		var envelope struct {
			EngineID          string          `json:"engine_id"`
			Mode              string          `json:"mode"`
			Locale            string          `json:"output_locale"`
			ProviderProfileID string          `json:"provider_profile_id"`
			Payload           json.RawMessage `json:"payload"`
		}
		if err := strictjson.Decode(raw, &envelope); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid or ambiguous JSON")
			return
		}
		payload := envelope.Payload
		if len(payload) == 0 {
			payload = raw
		}
		sub := EvaluationSubmission{
			TenantID:       p.Tenant,
			Actor:          p.Actor,
			EngineID:       engine.EngineID(strings.TrimSpace(envelope.EngineID)),
			Mode:           strings.TrimSpace(envelope.Mode),
			Locale:         strings.TrimSpace(envelope.Locale),
			ProfileID:      strings.TrimSpace(envelope.ProviderProfileID),
			IdempotencyKey: strings.TrimSpace(r.Header.Get("Idempotency-Key")),
			Payload:        payload,
		}
		if sub.Mode == "local" {
			j, replay, err := rt.RunInlineEvaluation(r.Context(), sub)
			if errors.Is(err, store.ErrConflict) {
				writeErr(w, http.StatusConflict, "idempotency_conflict", "idempotency key reused with different input")
				return
			}
			if err != nil {
				writeErr(w, http.StatusUnprocessableEntity, "bad_request", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"job_id":        j.JobID,
				"assessment_id": j.JobID,
				"status":        j.Status,
				"is_replayed":   replay,
				"result":        json.RawMessage(j.ResultJSON),
			})
			return
		}
		j, replay, err := rt.SubmitEvaluation(r.Context(), sub)
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "idempotency_conflict", "idempotency key reused with different input")
			return
		}
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "bad_request", err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"job_id":        j.JobID,
			"assessment_id": j.JobID,
			"status":        j.Status,
			"is_replayed":   replay,
		})
	}))

	mux.HandleFunc("GET /v2/jobs/{job_id}", wrap(nil, func(w http.ResponseWriter, r *http.Request, p Principal) {
		j, err := rt.GetJob(r.Context(), p.Tenant, r.PathValue("job_id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		writeJSON(w, http.StatusOK, j)
	}))
	mux.HandleFunc("GET /v2/jobs/{job_id}/result", wrap(nil, func(w http.ResponseWriter, r *http.Request, p Principal) {
		j, err := rt.GetJob(r.Context(), p.Tenant, r.PathValue("job_id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		if j.ResultJSON == "" {
			writeErr(w, http.StatusConflict, "result_not_ready", "job result unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(j.ResultJSON))
	}))
	mux.HandleFunc("GET /v2/jobs/{job_id}/events", wrap(nil, func(w http.ResponseWriter, r *http.Request, p Principal) {
		jobID := r.PathValue("job_id")
		if _, err := rt.GetJob(r.Context(), p.Tenant, jobID); err != nil {
			writeErr(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		afterSeq, _ := strconv.Atoi(r.URL.Query().Get("after_seq"))
		events, err := rt.GetJobEvents(r.Context(), jobID, afterSeq)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", "events unavailable")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": events})
	}))
	mux.HandleFunc("GET /v2/jobs/{job_id}/audit", wrap([]string{"reviewer", "admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		export, err := rt.ExportAudit(r.Context(), p.Tenant, r.PathValue("job_id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		writeJSON(w, http.StatusOK, export)
	}))
	mux.HandleFunc("POST /v2/jobs/{job_id}/cancel", wrap(nil, func(w http.ResponseWriter, r *http.Request, p Principal) {
		err := rt.CancelJob(r.Context(), p.Tenant, r.PathValue("job_id"))
		if errors.Is(err, store.ErrJobNotFound) {
			writeErr(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		if err != nil {
			writeErr(w, http.StatusConflict, "bad_request", "job cannot be cancelled")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /v2/jobs/{job_id}", wrap([]string{"admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		err := rt.PurgeJob(r.Context(), p.Tenant, r.PathValue("job_id"))
		if errors.Is(err, store.ErrJobNotFound) {
			writeErr(w, http.StatusNotFound, "job_not_found", "job not found")
			return
		}
		if err != nil {
			writeErr(w, http.StatusConflict, "bad_request", "job cannot be deleted")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /v2/evaluations/{id}/evidence", wrap(nil, func(w http.ResponseWriter, r *http.Request, p Principal) {
		snp, err := rt.GetSnapshot(r.Context(), p.Tenant, r.PathValue("id"))
		if errors.Is(err, evidence.ErrSnapshotNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "evidence snapshot not found")
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", "evidence unavailable")
			return
		}
		writeJSON(w, http.StatusOK, snp)
	}))
	mux.HandleFunc("POST /v2/evaluations/{id}/reviews", wrap([]string{"reviewer", "admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		var req struct {
			Decision               string `json:"decision"`
			Reason                 string `json:"reason"`
			HumanOverride          bool   `json:"human_override"`
			ReviewedClassification string `json:"reviewed_classification"`
			ResultVersion          int    `json:"result_version"`
		}
		if !decodeStrictBody(w, r, 1<<20, &req) {
			return
		}
		if strings.TrimSpace(req.Decision) == "" || strings.TrimSpace(req.Reason) == "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "decision and reason are required")
			return
		}
		err := rt.AddReview(r.Context(), store.ReviewRecord{
			EvaluationID:           r.PathValue("id"),
			TenantID:               p.Tenant,
			ReviewerID:             p.Actor,
			Decision:               strings.TrimSpace(req.Decision),
			Reason:                 strings.TrimSpace(req.Reason),
			HumanOverride:          req.HumanOverride,
			ReviewedClassification: strings.TrimSpace(req.ReviewedClassification),
			ResultVersion:          req.ResultVersion,
		})
		if err != nil {
			writeErr(w, http.StatusConflict, "bad_request", "review could not be recorded")
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	mux.HandleFunc("DELETE /v2/tenant/data", wrap([]string{"admin"}, func(w http.ResponseWriter, r *http.Request, p Principal) {
		if err := rt.PurgeTenant(r.Context(), p.Tenant); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal_error", "tenant deletion failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	return mux
}

func roleAllowed(role string, allowed []string) bool {
	for _, r := range allowed {
		if role == r {
			return true
		}
	}
	return false
}

func decodeStrictBody(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "request body unavailable")
		return false
	}
	if err := strictjson.Decode(b, dst); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid or ambiguous JSON")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": msg}})
}
