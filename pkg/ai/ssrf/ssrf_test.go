package ssrf

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

type staticResolver struct {
	ips []net.IPAddr
}

func (r staticResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return r.ips, nil
}

func TestValidateEndpointBlocksPrivateAndUnsafeURLs(t *testing.T) {
	blocked := []string{
		"",
		"http://api.openai.com/v1",
		"https://localhost/v1",
		"https://service.local/v1",
		"https://meta.internal/v1",
		"https://metadata.google.internal/computeMetadata/v1",
		"https://127.0.0.1/v1",
		"https://10.0.0.5/v1",
		"https://172.16.0.1/v1",
		"https://192.168.1.1/v1",
		"https://169.254.169.254/latest/meta-data/",
		"https://100.64.0.1/v1",
		"https://[::1]/v1",
		"https://user:pass@api.openai.com/v1",
		"https://api.openai.com/v1#frag",
	}
	for _, raw := range blocked {
		if _, err := ValidateEndpoint(raw, false); err == nil {
			t.Fatalf("expected %q to be blocked when allowPrivate=false", raw)
		}
	}

	if _, err := ValidateEndpoint("https://api.openai.com/v1", false); err != nil {
		t.Fatalf("expected public HTTPS endpoint to pass: %v", err)
	}
	if _, err := ValidateEndpoint("http://127.0.0.1:11434/v1", true); err != nil {
		t.Fatalf("expected private HTTP endpoint to pass when allowPrivate=true: %v", err)
	}
	if _, err := ValidateEndpoint("ftp://127.0.0.1/file", true); err == nil {
		t.Fatal("expected ftp scheme to be rejected even when allowPrivate=true")
	}
}

func TestHTTPClientPinsDNSAndBlocksRedirects(t *testing.T) {
	client := NewHTTPClient(false, staticResolver{ips: []net.IPAddr{{IP: net.ParseIP("10.1.2.3")}}})
	if _, err := client.Get("https://api.example.com/v1"); err == nil {
		t.Fatal("expected DNS resolution to RFC1918 IP to be blocked")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer srv.Close()

	privClient := NewHTTPClient(true, nil)
	if _, err := privClient.Get(srv.URL); err == nil {
		t.Fatal("expected redirect to be rejected")
	}
}

func TestNCBIFakeIPGuardScope(t *testing.T) {
	if !permitsFakeIP("eutils.ncbi.nlm.nih.gov", "443", "eutils.ncbi.nlm.nih.gov", net.ParseIP("198.18.0.5")) {
		t.Fatal("expected RFC2544 Fake-IP on NCBI 443 to be permitted")
	}
	if permitsFakeIP("eutils.ncbi.nlm.nih.gov", "443", "eutils.ncbi.nlm.nih.gov", net.ParseIP("127.0.0.1")) {
		t.Fatal("loopback must never be permitted by Fake-IP allowlist")
	}
	if permitsFakeIP("evil.example.com", "443", "eutils.ncbi.nlm.nih.gov", net.ParseIP("198.18.0.5")) {
		t.Fatal("non-NCBI host must never be permitted by Fake-IP allowlist")
	}
	c := NewNCBIRetrievalClient(true)
	if _, err := c.Get("https://example.com/entrez/eutils/esearch.fcgi"); err == nil {
		t.Fatal("expected non-NCBI URL to be blocked by guardTransport")
	}
}
