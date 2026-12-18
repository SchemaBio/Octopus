package secure

import (
	"strings"
	"testing"
)

func TestCipherSealOpenAndBindingIsolation(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	c, err := New(key)
	if err != nil {
		t.Fatalf("New cipher failed: %v", err)
	}
	enc, err := c.Seal("sensitive patient text", "tenant-a:job-1:input")
	if err != nil {
		t.Fatalf("Seal failed: %v", err)
	}
	if !strings.HasPrefix(enc, Prefix) || strings.Contains(enc, "sensitive") {
		t.Fatalf("ciphertext format invalid or leaked plaintext: %s", enc)
	}
	plain, err := c.Open(enc, "tenant-a:job-1:input")
	if err != nil || plain != "sensitive patient text" {
		t.Fatalf("Open failed: err=%v plain=%q", err, plain)
	}
	if _, err := c.Open(enc, "tenant-b:job-1:input"); err == nil {
		t.Fatal("expected mismatched tenant binding to fail authentication")
	}
	if _, err := New("short-key"); err == nil {
		t.Fatal("expected invalid key length to be rejected")
	}
}
