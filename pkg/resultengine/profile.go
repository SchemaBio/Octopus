// Package resultengine provides a domain-agnostic, high-throughput Parquet
// query, filtering, sorting, CSV export, and automatic-assessment preparation
// engine powered by github.com/parquet-go/parquet-go.
//
// Product-specific semantics (allowed table names, overlay columns, automatic
// variant scoring, sample role remapping) are supplied via DomainProfile.
package resultengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const DefaultFieldProfile = "parquet-fields-v2"

var defaultNumericName = regexp.MustCompile(`(?i)(^|_)(af|vaf|depth|score|count|size|start|end|position|ratio|length|fraction|percent|heteroplasmy)(_|$)`)

// ProjectionContext carries the row state available when resolving computed or
// overlay fields during filtering, sorting, searching, and export.
type ProjectionContext struct {
	Raw       map[string]interface{}
	Overlay   map[string]interface{}
	Automatic map[string]interface{}
	Fields    map[string]bool
	Table     string
}

// DomainProfile plugs product-specific table rules, computed overlay columns,
// row decorators, and automatic-assessment logic into the generic Engine.
type DomainProfile interface {
	ValidateTable(table string) error
	FieldProfileVersion() string
	OverlayFields() []string
	FieldType(name string) string
	IsNumeric(name string) bool
	ValidateRowRemap(roles map[string]string) error
	RemapRow(row map[string]interface{}, roles map[string]string)
	RemapRequiredColumns(roles map[string]string, needed map[string]bool)
	NeedsAutomatic(table, sortCol, search string, filters []Filter, export bool) bool
	AutomaticRequiredColumns(table string) []string
	ComputeAutomatic(table string, row map[string]interface{}) map[string]interface{}
	ProjectField(name string, ctx ProjectionContext) (val interface{}, handled bool)
	ExtraSearchValues(ctx ProjectionContext) []interface{}
	ExportOverlayValue(col string, ctx ProjectionContext, rawOverlay map[string]json.RawMessage) (val interface{}, handled bool, err error)
	DecorateRow(row map[string]interface{}, table, id string, ordinal int64, overlay Overlay, hasOverlay bool, automatic map[string]interface{})
	PrepareProfile(table string) (string, error)
	BuildPreparedRecord(table, rowID string, row map[string]interface{}) map[string]interface{}
}

// DefaultProfile provides sensible domain-agnostic defaults for any tabular
// Parquet dataset (no hardcoded germline/somatic rules).
type DefaultProfile struct {
	AllowedTables      map[string]bool
	ExtraOverlayFields []string
	ExtraNumericFields map[string]bool
}

func (p DefaultProfile) ValidateTable(table string) error {
	if strings.TrimSpace(table) == "" {
		return fmt.Errorf("unsupported table")
	}
	if len(p.AllowedTables) > 0 && !p.AllowedTables[table] {
		return fmt.Errorf("unsupported table")
	}
	return nil
}

func (p DefaultProfile) FieldProfileVersion() string { return DefaultFieldProfile }

func (p DefaultProfile) OverlayFields() []string {
	if len(p.ExtraOverlayFields) > 0 {
		return append([]string{}, p.ExtraOverlayFields...)
	}
	return []string{"reviewed", "focused", "interpretation"}
}

func (p DefaultProfile) IsNumeric(name string) bool {
	if p.ExtraNumericFields != nil && p.ExtraNumericFields[name] {
		return true
	}
	return DefaultIsNumeric(name)
}

func (p DefaultProfile) FieldType(name string) string {
	if name == "reviewed" || name == "focused" {
		return "boolean"
	}
	if p.IsNumeric(name) {
		return "number"
	}
	return "text"
}

func (p DefaultProfile) ValidateRowRemap(roles map[string]string) error {
	if len(roles) > 0 {
		return fmt.Errorf("row role remapping is not configured for this profile")
	}
	return nil
}

func (p DefaultProfile) RemapRow(map[string]interface{}, map[string]string)            {}
func (p DefaultProfile) RemapRequiredColumns(map[string]string, map[string]bool)      {}
func (p DefaultProfile) NeedsAutomatic(string, string, string, []Filter, bool) bool   { return false }
func (p DefaultProfile) AutomaticRequiredColumns(string) []string                     { return nil }
func (p DefaultProfile) ComputeAutomatic(string, map[string]interface{}) map[string]interface{} {
	return nil
}

func (p DefaultProfile) ProjectField(name string, ctx ProjectionContext) (interface{}, bool) {
	if name == "reviewed" || name == "focused" {
		if ctx.Overlay[name] == nil {
			return "false", true
		}
		return JSONText(ctx.Overlay[name]), true
	}
	for _, field := range p.OverlayFields() {
		if name == field {
			return JSONText(ctx.Overlay[name]), true
		}
	}
	return nil, false
}

func (p DefaultProfile) ExtraSearchValues(ProjectionContext) []interface{} { return nil }

func (p DefaultProfile) ExportOverlayValue(col string, ctx ProjectionContext, rawOverlay map[string]json.RawMessage) (interface{}, bool, error) {
	if raw, ok := rawOverlay[col]; ok && len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') {
		encoded, err := PythonJSON(raw)
		return encoded, true, err
	}
	return nil, false, nil
}

func (p DefaultProfile) DecorateRow(row map[string]interface{}, _ string, id string, ordinal int64, o Overlay, exists bool, _ map[string]interface{}) {
	row["file_row_number"], row["__ordinal"], row["__row_id"] = ordinal, ordinal, id
	row["__adjustments"], row["__adjustment_version"] = nil, nil
	if exists {
		row["__adjustments"], row["__adjustment_version"] = o.Payload, o.Version
	}
}

func (p DefaultProfile) PrepareProfile(string) (string, error) {
	return "", fmt.Errorf("automatic preparation is not supported for this profile")
}

func (p DefaultProfile) BuildPreparedRecord(_ string, rowID string, _ map[string]interface{}) map[string]interface{} {
	return map[string]interface{}{"rowId": rowID}
}

// DefaultIsNumeric checks whether a column name follows standard bioinformatics numeric patterns.
func DefaultIsNumeric(name string) bool {
	return defaultNumericName.MatchString(name)
}

// RowID computes the stable SHA-256 row identifier bound to dataset, source hash, and ordinal.
func RowID(dataset, hash string, ordinal int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", dataset, hash, ordinal)))
	return hex.EncodeToString(h[:])
}

// Text formats arbitrary scalar values consistently with DuckDB/Python string coercion.
func Text(v interface{}) string {
	if v == nil {
		return "None"
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32)
	default:
		return fmt.Sprint(v)
	}
}

// JSONText serializes nested map/slice overlay payloads in compact DuckDB-compatible JSON.
func JSONText(v interface{}) interface{} {
	if v == nil {
		return nil
	}
	switch v.(type) {
	case map[string]interface{}, []interface{}, []map[string]interface{}:
		b, _ := json.Marshal(v)
		encoded, err := PythonJSON(b)
		if err == nil {
			return encoded
		}
		return string(b)
	}
	return Text(v)
}

// Numeric parses numeric strings including NaN and (+/-)Infinity.
func Numeric(v interface{}) (float64, bool) {
	if v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	}
	s := strings.TrimSpace(Text(v))
	switch strings.ToLower(s) {
	case "nan", "+nan", "-nan":
		return math.NaN(), true
	case "infinity", "+infinity":
		return math.Inf(1), true
	case "-infinity":
		return math.Inf(-1), true
	}
	n, e := strconv.ParseFloat(s, 64)
	return n, e == nil
}

// CompareNumber orders NaN above every finite/infinite value and equal to itself,
// matching DuckDB semantics.
func CompareNumber(a, b float64) int {
	if math.IsNaN(a) {
		if math.IsNaN(b) {
			return 0
		}
		return 1
	}
	if math.IsNaN(b) {
		return -1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// Nested looks up a nested key path inside a JSON-decoded map.
func Nested(m map[string]interface{}, keys ...string) interface{} {
	var v interface{} = m
	for _, k := range keys {
		next, ok := v.(map[string]interface{})
		if !ok {
			return nil
		}
		v = next[k]
	}
	return v
}
