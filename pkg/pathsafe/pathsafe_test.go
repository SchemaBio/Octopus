package pathsafe

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveExistingWithin(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "sub", "data.txt")
	if err := os.MkdirAll(filepath.Dir(nested), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveExistingWithin(root, filepath.Join("sub", "data.txt"))
	if err != nil {
		t.Fatalf("expected valid path: %v", err)
	}
	want, _ := RealPath(nested)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	outside := filepath.Join(t.TempDir(), "escape.txt")
	if err := os.WriteFile(outside, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveExistingWithin(root, outside); err == nil {
		t.Fatal("expected outside path to be rejected")
	}
}
