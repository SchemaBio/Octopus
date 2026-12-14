package resultengine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/SchemaBio/Octopus/pkg/pathsafe"
	"github.com/parquet-go/parquet-go"
)

// Column describes one leaf column in a Parquet source.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// OpenOption customizes Reader behavior such as column projection or row remapping.
type OpenOption func(*openConfig)

type openConfig struct {
	projected []string
	remapper  func(map[string]interface{})
}

// WithProjectedColumns restricts page reads to the specified column names.
// Passing an empty slice (not nil) projects zero raw columns (ordinal-only scan).
func WithProjectedColumns(cols []string) OpenOption {
	return func(c *openConfig) {
		if cols == nil {
			c.projected = nil
			return
		}
		cp := make([]string, len(cols))
		copy(cp, cols)
		c.projected = cp
	}
}

// WithRowRemapper applies an in-place domain row remap (such as sample column
// role remapping) to every materialized row.
func WithRowRemapper(fn func(map[string]interface{})) OpenOption {
	return func(c *openConfig) {
		c.remapper = fn
	}
}

type leafSpec struct {
	name      string
	colIndex  int
	kind      parquet.Kind
	repeated  bool
	valueType string
}

type colCursor struct {
	spec   leafSpec
	pages  parquet.Pages
	page   parquet.Page
	values parquet.ValueReader
	buf    []parquet.Value
}

func (c *colCursor) close() {
	if c.pages != nil {
		_ = c.pages.Close()
		c.pages = nil
	}
	c.page = nil
	c.values = nil
}

// Reader streams rows from a validated local Parquet file using
// github.com/parquet-go/parquet-go with zero reflection and optional column pruning.
type Reader struct {
	ctx        context.Context
	file       *os.File
	pf         *parquet.File
	rowGroups  []parquet.RowGroup
	allCols    []Column
	allSpecs   []leafSpec
	projSpecs  []leafSpec
	remapper   func(map[string]interface{})
	numRows    int64
	ordinal    int64
	rgIdx      int
	rgLocalRow int64
	cursors    []*colCursor
	fallback   parquet.Rows
	useRowsAPI bool
	closed     bool
	scratch    map[string]interface{}
}

// Open validates footer bounds and opens a Parquet file inside root.
func Open(ctx context.Context, root, path string, opts ...OpenOption) (r *Reader, err error) {
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path, err = pathsafe.ResolveExistingWithin(root, path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("parquet source is not a regular file")
	}
	if err = validateFooterMagic(path, info.Size()); err != nil {
		return nil, err
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if panicValue := recover(); panicValue != nil {
			_ = f.Close()
			r = nil
			err = fmt.Errorf("invalid parquet metadata: %v", panicValue)
		}
	}()

	pf, err := parquet.OpenFile(f, info.Size())
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("invalid parquet metadata: %w", err)
	}
	if err = validateMetadataBounds(ctx, pf, info.Size()); err != nil {
		_ = f.Close()
		return nil, err
	}

	var cfg openConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	schema := pf.Schema()
	paths := schema.Columns()
	allCols := make([]Column, 0, len(paths))
	allSpecs := make([]leafSpec, 0, len(paths))
	specByName := make(map[string]leafSpec, len(paths))
	for _, colPath := range paths {
		leaf, ok := schema.Lookup(colPath...)
		if !ok {
			continue
		}
		name := colPath[len(colPath)-1]
		if len(colPath) > 1 {
			name = colPath[0]
		}
		kind := leaf.Node.Type().Kind()
		valueType := columnTypeString(kind)
		spec := leafSpec{
			name:      name,
			colIndex:  leaf.ColumnIndex,
			kind:      kind,
			repeated:  leaf.MaxRepetitionLevel > 0,
			valueType: valueType,
		}
		allCols = append(allCols, Column{Name: name, Type: valueType})
		allSpecs = append(allSpecs, spec)
		specByName[name] = spec
	}

	var projSpecs []leafSpec
	if cfg.projected == nil {
		projSpecs = allSpecs
	} else {
		seen := make(map[string]bool, len(cfg.projected))
		projSpecs = make([]leafSpec, 0, len(cfg.projected))
		for _, colName := range cfg.projected {
			if seen[colName] {
				continue
			}
			if spec, ok := specByName[colName]; ok {
				seen[colName] = true
				projSpecs = append(projSpecs, spec)
			}
		}
	}

	useRowsAPI := false
	for _, sp := range projSpecs {
		if sp.repeated {
			useRowsAPI = true
			break
		}
	}

	return &Reader{
		ctx:        ctx,
		file:       f,
		pf:         pf,
		rowGroups:  pf.RowGroups(),
		allCols:    allCols,
		allSpecs:   allSpecs,
		projSpecs:  projSpecs,
		remapper:   cfg.remapper,
		numRows:    pf.NumRows(),
		useRowsAPI: useRowsAPI,
	}, nil
}

func columnTypeString(kind parquet.Kind) string {
	switch kind {
	case parquet.Boolean:
		return "boolean"
	case parquet.Int32, parquet.Int64:
		return "integer"
	case parquet.Float, parquet.Double:
		return "number"
	default:
		return "string"
	}
}

func validateFooterMagic(path string, size int64) error {
	if size < 12 {
		return fmt.Errorf("invalid parquet footer")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var magic [4]byte
	var tail [8]byte
	if _, err = f.ReadAt(magic[:], 0); err != nil {
		return err
	}
	if _, err = f.ReadAt(tail[:], size-8); err != nil {
		return err
	}
	length := int64(binary.LittleEndian.Uint32(tail[:4]))
	if string(magic[:]) != "PAR1" || string(tail[4:]) != "PAR1" || length < 1 || length > 16<<20 || length > size-12 {
		return fmt.Errorf("invalid parquet footer")
	}
	return nil
}

func validateMetadataBounds(ctx context.Context, pf *parquet.File, size int64) error {
	meta := pf.Metadata()
	if meta == nil || len(meta.Schema) > 2048 || meta.NumRows < 0 {
		return fmt.Errorf("invalid parquet schema or row count")
	}
	// Read footer length again to enforce strict column chunk bounds.
	var tail [8]byte
	if _, err := pf.ReadAt(tail[:], size-8); err != nil {
		return err
	}
	footerLen := int64(binary.LittleEndian.Uint32(tail[:4]))
	dataEnd := size - 8 - footerLen

	rows := int64(0)
	for _, group := range meta.RowGroups {
		if err := ctx.Err(); err != nil {
			return err
		}
		if group.NumRows < 0 {
			return fmt.Errorf("invalid parquet row group")
		}
		rows += group.NumRows
		for _, column := range group.Columns {
			if column.FilePath != "" {
				return fmt.Errorf("external parquet column files are not allowed")
			}
			m := column.MetaData
			if m.NumValues < 0 || m.TotalCompressedSize < 0 {
				return fmt.Errorf("invalid parquet column metadata")
			}
			offset := m.DataPageOffset
			if m.DictionaryPageOffset > 0 {
				offset = m.DictionaryPageOffset
			}
			if offset < 4 || offset > dataEnd || m.TotalCompressedSize > dataEnd-offset {
				return fmt.Errorf("parquet column exceeds source bounds")
			}
		}
	}
	if rows != meta.NumRows {
		return fmt.Errorf("parquet row count mismatch")
	}
	return nil
}

func (r *Reader) Columns() []Column { return append([]Column{}, r.allCols...) }
func (r *Reader) NumRows() int64    { return r.numRows }
func (r *Reader) Ordinal() int64    { return r.ordinal }

func (r *Reader) closeRowGroup() {
	for _, c := range r.cursors {
		c.close()
	}
	r.cursors = nil
	if r.fallback != nil {
		_ = r.fallback.Close()
		r.fallback = nil
	}
}

func (r *Reader) openRowGroup(idx int) error {
	r.closeRowGroup()
	if idx >= len(r.rowGroups) {
		return io.EOF
	}
	rg := r.rowGroups[idx]
	if r.useRowsAPI {
		r.fallback = rg.Rows()
		return nil
	}
	chunks := rg.ColumnChunks()
	cursors := make([]*colCursor, len(r.projSpecs))
	for i, spec := range r.projSpecs {
		if spec.colIndex < 0 || spec.colIndex >= len(chunks) {
			for j := 0; j < i; j++ {
				cursors[j].close()
			}
			return fmt.Errorf("parquet column index out of range")
		}
		cursors[i] = &colCursor{
			spec:  spec,
			pages: chunks[spec.colIndex].Pages(),
			buf:   make([]parquet.Value, 1000),
		}
	}
	r.cursors = cursors
	return nil
}

// SkipRows advances the reader by count rows, skipping whole RowGroups in O(1)
// and seeking within the target RowGroup without decoding skipped values.
func (r *Reader) SkipRows(count int64) error {
	if r.closed {
		return errors.New("reader closed")
	}
	for count > 0 {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if r.rgIdx >= len(r.rowGroups) {
			return io.EOF
		}
		rgRows := r.rowGroups[r.rgIdx].NumRows()
		rem := rgRows - r.rgLocalRow
		if rem <= 0 {
			r.closeRowGroup()
			r.rgIdx++
			r.rgLocalRow = 0
			continue
		}
		if count >= rem {
			r.closeRowGroup()
			r.rgIdx++
			r.rgLocalRow = 0
			r.ordinal += rem
			count -= rem
			continue
		}
		targetLocal := r.rgLocalRow + count
		if r.cursors == nil && r.fallback == nil {
			if err := r.openRowGroup(r.rgIdx); err != nil {
				return err
			}
		}
		if r.useRowsAPI {
			if err := r.fallback.SeekToRow(targetLocal); err != nil {
				return fmt.Errorf("invalid parquet seek: %w", err)
			}
		} else {
			for _, cur := range r.cursors {
				cur.page = nil
				cur.values = nil
				if err := cur.pages.SeekToRow(targetLocal); err != nil {
					return fmt.Errorf("invalid parquet seek: %w", err)
				}
			}
		}
		r.rgLocalRow = targetLocal
		r.ordinal += count
		count = 0
	}
	return nil
}

func (r *Reader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	r.closeRowGroup()
	return r.file.Close()
}

// ReadBatch reads up to limit rows (1..1000) into maps containing only the
// projected columns. Returns io.EOF when all rows have been consumed.
func (r *Reader) ReadBatch(limit int) (rows []map[string]interface{}, err error) {
	if err = r.ctx.Err(); err != nil {
		return nil, err
	}
	if r.closed {
		return nil, errors.New("reader closed")
	}
	if r.ordinal >= r.numRows {
		return nil, io.EOF
	}
	if limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("invalid batch size")
	}
	if left := r.numRows - r.ordinal; int64(limit) > left {
		limit = int(left)
	}
	defer func() {
		if panicValue := recover(); panicValue != nil {
			rows = nil
			err = fmt.Errorf("invalid parquet page: %v", panicValue)
		}
	}()

	rows = make([]map[string]interface{}, 0, limit)
	for len(rows) < limit {
		if err = r.ctx.Err(); err != nil {
			return nil, err
		}
		for r.rgIdx < len(r.rowGroups) && r.rgLocalRow >= r.rowGroups[r.rgIdx].NumRows() {
			r.closeRowGroup()
			r.rgIdx++
			r.rgLocalRow = 0
		}
		if r.rgIdx >= len(r.rowGroups) {
			if len(rows) == 0 {
				return nil, fmt.Errorf("parquet row count mismatch")
			}
			break
		}
		rgRem := int(r.rowGroups[r.rgIdx].NumRows() - r.rgLocalRow)
		need := limit - len(rows)
		if need > rgRem {
			need = rgRem
		}
		if len(r.projSpecs) == 0 {
			for i := 0; i < need; i++ {
				rows = append(rows, map[string]interface{}{})
			}
			r.rgLocalRow += int64(need)
			r.ordinal += int64(need)
			continue
		}
		if r.cursors == nil && r.fallback == nil {
			if err = r.openRowGroup(r.rgIdx); err != nil {
				return nil, err
			}
		}

		chunkRows, err := r.readFromCurrentRowGroup(need)
		if err != nil {
			return nil, err
		}
		rows = append(rows, chunkRows...)
		r.rgLocalRow += int64(len(chunkRows))
		r.ordinal += int64(len(chunkRows))
	}
	if len(rows) != limit {
		return nil, fmt.Errorf("parquet row count mismatch")
	}
	return rows, nil
}

// ScanBatch streams up to limit rows into visit reusing a single scratch map per
// Reader so filtered scans, 2-pass queries, and CSV exports incur zero per-row
// map allocations. Callers must NOT retain the row map beyond visit without cloning.
func (r *Reader) ScanBatch(limit int, visit func(ordinal int64, row map[string]interface{}) error) (scanned int, err error) {
	if limit <= 0 {
		limit = 1000
	}
	if r.ordinal >= r.numRows {
		return 0, io.EOF
	}
	if left := r.numRows - r.ordinal; int64(limit) > left {
		limit = int(left)
	}
	defer func() {
		if panicValue := recover(); panicValue != nil {
			err = fmt.Errorf("invalid parquet page: %v", panicValue)
		}
	}()

	if r.scratch == nil {
		capHint := len(r.projSpecs)
		if capHint < 4 {
			capHint = 4
		}
		r.scratch = make(map[string]interface{}, capHint)
	}

	for scanned < limit {
		if err = r.ctx.Err(); err != nil {
			return scanned, err
		}
		for r.rgIdx < len(r.rowGroups) && r.rgLocalRow >= r.rowGroups[r.rgIdx].NumRows() {
			r.closeRowGroup()
			r.rgIdx++
			r.rgLocalRow = 0
		}
		if r.rgIdx >= len(r.rowGroups) {
			if scanned == 0 {
				return 0, fmt.Errorf("parquet row count mismatch")
			}
			break
		}
		rgRem := int(r.rowGroups[r.rgIdx].NumRows() - r.rgLocalRow)
		need := limit - scanned
		if need > rgRem {
			need = rgRem
		}
		if len(r.projSpecs) == 0 {
			for i := 0; i < need; i++ {
				clear(r.scratch)
				ord := r.ordinal
				r.rgLocalRow++
				r.ordinal++
				scanned++
				if err = visit(ord, r.scratch); err != nil {
					return scanned, err
				}
			}
			continue
		}
		if r.cursors == nil && r.fallback == nil {
			if err = r.openRowGroup(r.rgIdx); err != nil {
				return scanned, err
			}
		}
		if r.useRowsAPI {
			chunkRows, readErr := r.readRowsFallback(need)
			if readErr != nil {
				return scanned, readErr
			}
			for _, row := range chunkRows {
				ord := r.ordinal
				r.rgLocalRow++
				r.ordinal++
				scanned++
				if err = visit(ord, row); err != nil {
					return scanned, err
				}
			}
			continue
		}

		// Columnar batch read: fill each projected column's Value buffer once, then
		// populate r.scratch per row without allocating any map[string]interface{}.
		for _, cur := range r.cursors {
			if err = r.readColumnValues(cur, need); err != nil {
				return scanned, err
			}
		}
		hasRemap := r.remapper != nil
		for i := 0; i < need; i++ {
			if hasRemap {
				clear(r.scratch)
			}
			for _, cur := range r.cursors {
				r.scratch[cur.spec.name] = decodeParquetValue(cur.buf[i])
			}
			if hasRemap {
				r.remapper(r.scratch)
			}
			ord := r.ordinal
			r.rgLocalRow++
			r.ordinal++
			scanned++
			if err = visit(ord, r.scratch); err != nil {
				return scanned, err
			}
		}
	}
	if scanned != limit {
		return scanned, fmt.Errorf("parquet row count mismatch")
	}
	return scanned, nil
}

func (r *Reader) readFromCurrentRowGroup(count int) ([]map[string]interface{}, error) {
	if r.useRowsAPI {
		return r.readRowsFallback(count)
	}
	rows := make([]map[string]interface{}, count)
	for i := range rows {
		rows[i] = make(map[string]interface{}, len(r.cursors))
	}
	for _, cur := range r.cursors {
		if err := r.readColumnValues(cur, count); err != nil {
			return nil, err
		}
		name := cur.spec.name
		for i := 0; i < count; i++ {
			rows[i][name] = decodeParquetValue(cur.buf[i])
		}
	}
	if r.remapper != nil {
		for _, row := range rows {
			r.remapper(row)
		}
	}
	return rows, nil
}

func (r *Reader) readColumnValues(cur *colCursor, count int) error {
	if len(cur.buf) < count {
		cur.buf = make([]parquet.Value, count)
	}
	filled := 0
	for filled < count {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		if cur.values == nil {
			page, err := cur.pages.ReadPage()
			if err != nil {
				if errors.Is(err, io.EOF) {
					return fmt.Errorf("invalid parquet page: unexpected EOF")
				}
				return fmt.Errorf("invalid parquet page: %w", err)
			}
			cur.page = page
			cur.values = page.Values()
		}
		n, err := cur.values.ReadValues(cur.buf[filled:count])
		filled += n
		if err != nil {
			if errors.Is(err, io.EOF) {
				cur.values = nil
				cur.page = nil
				continue
			}
			return fmt.Errorf("invalid parquet page: %w", err)
		}
		if n == 0 {
			cur.values = nil
			cur.page = nil
		}
	}
	return nil
}

func (r *Reader) readRowsFallback(count int) ([]map[string]interface{}, error) {
	buf := make([]parquet.Row, count)
	filled := 0
	for filled < count {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		n, err := r.fallback.ReadRows(buf[filled:count])
		filled += n
		if err != nil {
			if errors.Is(err, io.EOF) && filled == count {
				break
			}
			return nil, fmt.Errorf("invalid parquet page: %w", err)
		}
		if n == 0 {
			return nil, fmt.Errorf("parquet row count mismatch")
		}
	}
	byColIdx := make(map[int]string, len(r.projSpecs))
	for _, sp := range r.projSpecs {
		byColIdx[sp.colIndex] = sp.name
	}
	rows := make([]map[string]interface{}, count)
	for i := 0; i < count; i++ {
		m := make(map[string]interface{}, len(r.projSpecs))
		for _, v := range buf[i] {
			name, ok := byColIdx[v.Column()]
			if !ok {
				continue
			}
			decoded := decodeParquetValue(v)
			if existing, exists := m[name]; exists {
				if slice, ok := existing.([]interface{}); ok {
					m[name] = append(slice, decoded)
				} else {
					m[name] = []interface{}{existing, decoded}
				}
			} else {
				m[name] = decoded
			}
		}
		if r.remapper != nil {
			r.remapper(m)
		}
		rows[i] = m
	}
	return rows, nil
}

// ReadRowsByOrdinals materializes full rows for the requested 0-based file ordinals,
// skipping RowGroups that contain no requested rows.
func (r *Reader) ReadRowsByOrdinals(ordinals []int64) (map[int64]map[string]interface{}, error) {
	if len(ordinals) == 0 {
		return map[int64]map[string]interface{}{}, nil
	}
	sorted := make([]int64, len(ordinals))
	copy(sorted, ordinals)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

	// Deduplicate sorted ordinals.
	unique := sorted[:0]
	for _, ord := range sorted {
		if len(unique) == 0 || unique[len(unique)-1] != ord {
			unique = append(unique, ord)
		}
	}

	result := make(map[int64]map[string]interface{}, len(unique))
	idx := 0
	rgStart := int64(0)
	for rgIdx, rg := range r.rowGroups {
		if idx >= len(unique) {
			break
		}
		rgCount := rg.NumRows()
		rgEnd := rgStart + rgCount
		// Find slice of unique ordinals in [rgStart, rgEnd).
		startIdx := idx
		for idx < len(unique) && unique[idx] < rgEnd {
			idx++
		}
		if startIdx == idx {
			rgStart = rgEnd
			continue
		}

		// Position reader at this RowGroup.
		r.rgIdx = rgIdx
		r.rgLocalRow = 0
		r.ordinal = rgStart
		if err := r.openRowGroup(rgIdx); err != nil {
			return nil, err
		}
		for _, ord := range unique[startIdx:idx] {
			if err := r.ctx.Err(); err != nil {
				r.closeRowGroup()
				return nil, err
			}
			targetLocal := ord - rgStart
			if gap := targetLocal - r.rgLocalRow; gap > 0 {
				if err := r.SkipRows(gap); err != nil {
					r.closeRowGroup()
					return nil, err
				}
			}
			batch, err := r.ReadBatch(1)
			if err != nil {
				r.closeRowGroup()
				return nil, err
			}
			result[ord] = batch[0]
		}
		r.closeRowGroup()
		rgStart = rgEnd
	}
	return result, nil
}

func decodeParquetValue(v parquet.Value) interface{} {
	if v.IsNull() {
		return nil
	}
	switch v.Kind() {
	case parquet.Boolean:
		return v.Boolean()
	case parquet.Int32:
		return v.Int32()
	case parquet.Int64:
		return v.Int64()
	case parquet.Float:
		return v.Float()
	case parquet.Double:
		return v.Double()
	case parquet.ByteArray, parquet.FixedLenByteArray:
		return string(v.ByteArray())
	case parquet.Int96:
		return v.Int96().String()
	default:
		return v.String()
	}
}
