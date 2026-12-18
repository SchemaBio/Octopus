package overlay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientStampsProductAndHMACSignature(t *testing.T) {
	secret := "test-overlay-secret-value-1234567890"
	var gotHeaderProduct, gotSig, gotTS string
	var gotReq TaskAdmissionRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaderProduct = r.Header.Get("X-Product")
		gotSig = r.Header.Get("X-Overlay-Signature")
		gotTS = r.Header.Get("X-Overlay-Timestamp")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(TaskAdmissionResponse{Allowed: true})
	}))
	defer srv.Close()

	client := NewClient(ClientConfig{
		Enabled:      true,
		BaseURL:      srv.URL,
		SharedSecret: secret,
		Product:      "germline",
	})

	err := client.AdmitTask(context.Background(), TaskAdmissionRequest{
		Action: AdmissionActionCreate,
		Actor:  Actor{UserID: 7, OrgID: "org-1"},
		Task:   TaskSnapshot{UUID: "u-1", Name: "t-1"},
	})
	if err != nil {
		t.Fatalf("AdmitTask failed: %v", err)
	}
	if gotHeaderProduct != "germline" {
		t.Fatalf("expected X-Product=germline, got %q", gotHeaderProduct)
	}
	if gotReq.Product != "germline" || gotReq.Task.Product != "germline" {
		t.Fatalf("expected req.Product and req.Task.Product to be germline, got %q / %q", gotReq.Product, gotReq.Task.Product)
	}
	if gotSig == "" || gotTS == "" {
		t.Fatal("expected HMAC signature and timestamp headers")
	}
}
