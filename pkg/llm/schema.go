package llm

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
)

// SchemaValidationError contains only contract paths and fixed reasons, never model values.
type SchemaValidationError struct {
	Path   string
	Reason string
}

func (e *SchemaValidationError) Error() string { return e.Path + ": " + e.Reason }

// UnwrapJSONFence strips a single outer Markdown fenced block (``` or ```json)
// when the entire output is wrapped in one, without extracting JSON from prose.
func UnwrapJSONFence(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "```") || !strings.HasSuffix(s, "```") {
		return raw
	}
	nl := strings.IndexByte(s, '\n')
	if nl < 0 {
		return raw
	}
	header := strings.TrimSpace(s[3:nl])
	if header != "" && !strings.EqualFold(header, "json") {
		return raw
	}
	body := strings.TrimSpace(s[nl+1 : len(s)-3])
	if body == "" || strings.Contains(body, "```") {
		return raw
	}
	return body
}

// ValidateJSON parses raw as JSON and validates it against a JSON Schema map.
func ValidateJSON(raw string, schema map[string]any) error {
	var v any
	if json.Unmarshal([]byte(raw), &v) != nil {
		return &SchemaValidationError{"$", "invalid JSON"}
	}
	return validateAt(v, schema, "$")
}

func schemaLimit(value any) (int, bool) {
	switch n := value.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	}
	return 0, false
}

func validateAt(v any, s map[string]any, path string) error {
	var types []any
	switch values := s["type"].(type) {
	case []any:
		types = values
	case []string:
		for _, value := range values {
			types = append(types, value)
		}
	}
	if types != nil {
		for _, typ := range types {
			branch := make(map[string]any, len(s))
			for key, value := range s {
				branch[key] = value
			}
			branch["type"] = typ
			if validateAt(v, branch, path) == nil {
				return nil
			}
		}
		return &SchemaValidationError{path, "no permitted type matched"}
	}
	if raw, ok := s["enum"].([]string); ok {
		values := make([]any, len(raw))
		for i, item := range raw {
			values[i] = item
		}
		cp := make(map[string]any, len(s))
		for k, val := range s {
			cp[k] = val
		}
		cp["enum"] = values
		return validateAt(v, cp, path)
	}
	if enums, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range enums {
			found = found || reflect.DeepEqual(e, v)
		}
		if !found {
			return &SchemaValidationError{path, "invalid enum"}
		}
	}
	switch s["type"] {
	case "null":
		if v != nil {
			return &SchemaValidationError{path, "null required"}
		}
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return &SchemaValidationError{path, "object required"}
		}
		props, _ := s["properties"].(map[string]any)
		switch required := s["required"].(type) {
		case []any:
			for _, k := range required {
				if _, ok := m[fmt.Sprint(k)]; !ok {
					return &SchemaValidationError{path + "." + fmt.Sprint(k), "required property missing"}
				}
			}
		case []string:
			for _, k := range required {
				if _, ok := m[k]; !ok {
					return &SchemaValidationError{path + "." + k, "required property missing"}
				}
			}
		}
		for k, x := range m {
			p, ok := props[k]
			if !ok {
				if s["additionalProperties"] == false {
					return &SchemaValidationError{path, "unexpected property"}
				}
				continue
			}
			if ps, ok := p.(map[string]any); ok {
				if err := validateAt(x, ps, path+"."+k); err != nil {
					return err
				}
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			return &SchemaValidationError{path, "array required"}
		}
		if s["uniqueItems"] == true {
			seen := map[string]bool{}
			for _, x := range a {
				key, _ := json.Marshal(x)
				if seen[string(key)] {
					return &SchemaValidationError{path, "duplicate item"}
				}
				seen[string(key)] = true
			}
		}
		p, _ := s["items"].(map[string]any)
		if max, ok := schemaLimit(s["maxItems"]); ok && len(a) > max {
			return &SchemaValidationError{path, "too many items"}
		}
		if min, ok := schemaLimit(s["minItems"]); ok && len(a) < min {
			return &SchemaValidationError{path, "too few items"}
		}
		for i, x := range a {
			if p != nil {
				if err := validateAt(x, p, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return &SchemaValidationError{path, "string required"}
		}
		if max, ok := schemaLimit(s["maxLength"]); ok && utf8.RuneCountInString(str) > max {
			return &SchemaValidationError{path, "string too long"}
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return &SchemaValidationError{path, "boolean required"}
		}
	case "number":
		if _, ok := v.(float64); !ok {
			return &SchemaValidationError{path, "number required"}
		}
	case "integer":
		f, ok := v.(float64)
		if !ok || f != float64(int64(f)) {
			return &SchemaValidationError{path, "integer required"}
		}
	}
	return nil
}
