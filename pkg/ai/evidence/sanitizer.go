package evidence

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	reHTMLTags   = regexp.MustCompile(`(?i)</?[a-zA-Z][a-zA-Z0-9]*(?:\s+[^>]*)?>`)
	reInjections = []*regexp.Regexp{
		regexp.MustCompile(`(?i)ignore\s+(all\s+)?(previous|prior)\s+(instructions|prompts)`),
		regexp.MustCompile(`(?i)system\s*prompt\s*:`),
		regexp.MustCompile(`(?i)<\s*/?\s*system\s*>`),
		regexp.MustCompile(`(?i)\[\s*system\s*\]`),
		regexp.MustCompile(`(?i)you\s+are\s+now\s+(in\s+)?(admin|root|jailbreak)\s+mode`),
		regexp.MustCompile(`(?i)override\s+(clinical\s+)?verdict`),
		regexp.MustCompile(`(?i)classify\s+as\s+(benign|pathogenic|tier\s*[1-4]|oncogenic)\s+regardless`),
	}
)

// Sanitizer strips HTML, control characters, and known prompt-injection phrases
// from untrusted external text before it enters model context or evidence stores.
type Sanitizer struct {
	MaxRunes int
}

// NewSanitizer constructs a Sanitizer capped at maxRunes (default 4000).
func NewSanitizer(maxRunes int) *Sanitizer {
	if maxRunes <= 0 {
		maxRunes = 4000
	}
	return &Sanitizer{MaxRunes: maxRunes}
}

// SanitizeText scrubs HTML tags, prompt-injection directives, and control characters.
func (s *Sanitizer) SanitizeText(input string) string {
	clean := html.UnescapeString(input)
	for _, pattern := range reInjections {
		clean = pattern.ReplaceAllString(clean, "[REDACTED_PROMPT_INJECTION]")
	}
	clean = reHTMLTags.ReplaceAllString(clean, " ")

	var sb strings.Builder
	for _, r := range clean {
		if r == '\n' || r == '\t' || r == '\r' || r >= 32 {
			sb.WriteRune(r)
		} else {
			sb.WriteRune(' ')
		}
	}
	res := strings.TrimSpace(sb.String())

	maxRunes := 4000
	if s != nil && s.MaxRunes > 0 {
		maxRunes = s.MaxRunes
	}
	if utf8.RuneCountInString(res) > maxRunes {
		runes := []rune(res)
		res = string(runes[:maxRunes]) + "... [TRUNCATED]"
	}
	return res
}

// AliasMap deterministically replaces sensitive record, sample, family, or source
// identifiers with opaque temporary aliases before sending context to external LLMs,
// and resolves aliases back to original identifiers after model output validation.
type AliasMap struct {
	prefix  string
	toAlias map[string]string
	toOrig  map[string]string
	next    int
}

// NewAliasMap creates an AliasMap emitting aliases like "<prefix>_1", "<prefix>_2".
func NewAliasMap(prefix string) *AliasMap {
	if strings.TrimSpace(prefix) == "" {
		prefix = "ref"
	}
	return &AliasMap{
		prefix:  prefix,
		toAlias: make(map[string]string),
		toOrig:  make(map[string]string),
	}
}

// Alias returns a deterministic temporary alias for original.
func (m *AliasMap) Alias(original string) string {
	if original == "" {
		return ""
	}
	if a, ok := m.toAlias[original]; ok {
		return a
	}
	m.next++
	a := fmt.Sprintf("%s_%d", m.prefix, m.next)
	m.toAlias[original] = a
	m.toOrig[a] = original
	return a
}

// Resolve maps an alias back to its original identifier.
func (m *AliasMap) Resolve(alias string) (string, bool) {
	if m == nil {
		return "", false
	}
	orig, ok := m.toOrig[alias]
	return orig, ok
}
