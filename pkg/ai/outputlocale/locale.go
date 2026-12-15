// Package outputlocale validates supported output locales and generates
// structured-output language directives without altering schema keys or facts.
package outputlocale

// Valid reports whether locale is an allowed output locale identifier.
func Valid(locale string) bool {
	switch locale {
	case "", "zh-CN", "zh-Hant", "en", "es-419":
		return true
	}
	return false
}

// Instruction returns a system-prompt suffix instructing the model to emit
// prose fields in the requested language while preserving schema keys, codes,
// identifiers, numeric values, and verbatim source quotations.
func Instruction(locale string) string {
	language := "Simplified Chinese"
	switch locale {
	case "en":
		language = "English"
	case "zh-Hant":
		language = "Traditional Chinese"
	case "es-419":
		language = "Latin American Spanish"
	}
	return "\nOUTPUT LANGUAGE: Write all generated explanatory prose, summaries, rationales, reasons and warnings in " + language + ". This overrides earlier language instructions. Keep JSON keys, enums, criterion codes, identifiers, numeric values and verbatim source quotations unchanged. Source spans and verbatim extracted phrases must remain verbatim from the input. Never translate or reinterpret underlying facts to satisfy the language requirement."
}
