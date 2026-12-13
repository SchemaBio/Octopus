package llm

import (
	"net"
	"testing"
)

func TestValidateEndpointBlocksPrivateByDefault(t *testing.T) {
	if err := ValidateEndpoint("http://127.0.0.1:8080/v1/chat/completions", false); err == nil {
		t.Fatal("expected http private URL to be rejected when allowPrivate=false")
	}
	if err := ValidateEndpoint("http://127.0.0.1:8080/v1/chat/completions", true); err != nil {
		t.Fatalf("expected private URL to pass when allowPrivate=true: %v", err)
	}
	err := ValidatePublicHTTPSEndpointWithResolver("https://api.example.com/v1", func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.0.1")}, nil
	})
	if err == nil {
		t.Fatal("expected RFC1918 IP to be rejected")
	}
	err = ValidatePublicHTTPSEndpointWithResolver("https://api.example.com/v1", func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	})
	if err != nil {
		t.Fatalf("expected public IP to pass: %v", err)
	}
}
