package outputlocale

import (
	"strings"
	"testing"
)

func TestValidAndInstruction(t *testing.T) {
	for _, loc := range []string{"", "zh-CN", "zh-Hant", "en", "es-419"} {
		if !Valid(loc) {
			t.Fatalf("expected locale %q to be valid", loc)
		}
	}
	if Valid("fr-FR") {
		t.Fatal("expected unsupported locale to be rejected")
	}
	if !strings.Contains(Instruction("en"), "English") {
		t.Fatal("expected English instruction")
	}
	if !strings.Contains(Instruction(""), "Simplified Chinese") {
		t.Fatal("expected default Simplified Chinese instruction")
	}
}
