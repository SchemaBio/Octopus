package sepiida

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientWorkflowAndArchiveMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(WorkflowResponse{
			Workflow: Workflow{
				ID:           "wf-1",
				UUID:         "task-1",
				AgentID:      "attempt-1",
				Status:       StatusSuccess,
				Archived:     true,
				BasePath:     "/archive",
				ObjectPrefix: "org/1/wf/task-1",
			},
		})
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "secret-key")
	wf, err := c.GetWorkflowByAttempt("task-1", "attempt-1")
	if err != nil {
		t.Fatalf("GetWorkflowByAttempt: %v", err)
	}
	meta := wf.NormalizedArchiveMetadata()
	if !meta.Archived || meta.ArchiveBase != "/archive" || meta.ArchivePrefix != "org/1/wf/task-1" {
		t.Fatalf("unexpected archive metadata: %+v", meta)
	}
}
