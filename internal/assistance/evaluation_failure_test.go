package assistance

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEvaluationFailurePreservesKnownCauseWithoutDeliveringBaseline(t *testing.T) {
	for _, code := range []string{"AI_OUTPUT_INVALID", "AI_PROVIDER_UNAVAILABLE", "AI_PROVIDER_TIMEOUT", "AI_TOOL_BUDGET_EXCEEDED"} {
		raw := map[string]any{"delivery_status": "failed", "failure_code": code, "local_baseline": map[string]any{"classification": "Pathogenic"}}
		if evaluationFailureCode(raw) != code {
			t.Fatal(code)
		}
		if _, _, err := NormalizeResult("acmg", "synthetic", raw); err == nil {
			t.Fatal("failed AI delivered local baseline")
		}
	}
	if evaluationFailureCode(map[string]any{"delivery_status": "failed", "failure_code": "arbitrary private message"}) != "invalid_result" {
		t.Fatal("unknown upstream text leaked")
	}
	if evaluationFailureCode(map[string]any{"delivery_status": "delivered", "failure_code": "AI_OUTPUT_INVALID"}) != "" {
		t.Fatal("non-failed result misclassified")
	}
}

func TestUpstreamErrorCapturesRequestIDFromBodyOrHeader(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		headerID  string
		wantReqID string
	}{
		{"body", `{"error":{"code":"AI_OUTPUT_INVALID","request_id":"req-body-1"}}`, "req-header-1", "req-body-1"},
		{"header_fallback", `{"error":{"code":"AI_OUTPUT_INVALID"}}`, "req-header-2", "req-header-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-ID", tc.headerID)
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			c := &Client{BaseURL: ts.URL, Token: "tok", HTTP: ts.Client()}
			_, err := c.Call(context.Background(), "POST", "/v2/hpo/extract", "oct-req-1", map[string]any{"text": "synthetic"}, nil)
			var up *UpstreamError
			if !errors.As(err, &up) || up.Code != "AI_OUTPUT_INVALID" || up.RequestID != tc.wantReqID {
				t.Fatalf("expected UpstreamError with request_id=%q, got %+v (%v)", tc.wantReqID, up, err)
			}
		})
	}
}
