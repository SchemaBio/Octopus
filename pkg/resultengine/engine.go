package resultengine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Overlay carries user/manual row adjustments layered over immutable Parquet rows.
type Overlay struct {
	RowID   string                 `json:"rowId"`
	Payload map[string]interface{} `json:"payload"`
	Version uint64                 `json:"version"`
	raw     map[string]json.RawMessage
}

func (o *Overlay) UnmarshalJSON(data []byte) error {
	type alias Overlay
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*o = Overlay(a)
	var wire struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	o.raw = wire.Payload
	return nil
}

// Request describes a query, export, or automatic-preparation operation.
type Request struct {
	SampleColumnRoles map[string]string `json:"sampleColumnRoles,omitempty"`
	Table             string            `json:"table"`
	FilePath          string            `json:"filePath"`
	DatasetID         string            `json:"datasetId"`
	ObjectHash        string            `json:"objectSha256"`
	RowID             string            `json:"rowId,omitempty"`
	RowCount          int64             `json:"rowCount"`
	Offset            int64             `json:"offset"`
	Limit             int64             `json:"limit"`
	Search            string            `json:"search"`
	Sort              string            `json:"sort"`
	Direction         string            `json:"direction"`
	Filters           []Filter          `json:"filters"`
	Overlays          []Overlay         `json:"overlays"`
}

// Response is returned by Query.
type Response struct {
	Items               []map[string]interface{} `json:"items"`
	Total               int64                    `json:"total"`
	RowCount            int64                    `json:"rowCount"`
	Offset              int64                    `json:"offset"`
	Limit               int64                    `json:"limit"`
	Columns             []string                 `json:"columns"`
	ColumnTypes         map[string]string        `json:"columnTypes"`
	FieldProfileVersion string                   `json:"fieldProfileVersion"`
}

// Prepared describes a materialized automatic-assessment JSONL artifact.
type Prepared struct {
	AssessmentFile string `json:"assessmentFile"`
	Profile        string `json:"profile"`
	Rows           int64  `json:"rows"`
}

// Option configures an Engine instance.
type Option func(*Engine)

// WithProfile installs a product-specific DomainProfile (e.g. germline ACMG or somatic AMP).
func WithProfile(profile DomainProfile) Option {
	return func(e *Engine) {
		if profile != nil {
			e.profile = profile
		}
	}
}

// WithMaxConcurrentQueries overrides the concurrent query slot budget.
func WithMaxConcurrentQueries(slots int) Option {
	return func(e *Engine) {
		if slots > 0 {
			e.maxSlots = slots
		}
	}
}

// Engine executes bounded, column-projected Parquet queries, CSV exports, and
// automatic assessment preparation.
type Engine struct {
	Root, AssessmentRoot, TempRoot string
	profile                        DomainProfile
	maxSlots                       int
	slots                          chan struct{}
	prepare                        chan struct{}
	identities                     sync.Map
}

func defaultQuerySlots() int {
	n := runtime.NumCPU()
	if n < 4 {
		return 4
	}
	if n > 8 {
		return 8
	}
	return n
}

// New creates an Engine rooted at the given cache, assessment, and temp directories.
func New(root, assessments, temp string, opts ...Option) *Engine {
	e := &Engine{
		Root:           root,
		AssessmentRoot: assessments,
		TempRoot:       temp,
		profile:        DefaultProfile{},
		maxSlots:       defaultQuerySlots(),
		prepare:        make(chan struct{}, 1),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	e.slots = make(chan struct{}, e.maxSlots)
	return e
}

// Profile returns the installed DomainProfile.
func (e *Engine) Profile() DomainProfile { return e.profile }

// PrepareSlot exposes the single-flight prepare gate for testing cancellation behavior.
func (e *Engine) PrepareSlot() chan struct{} { return e.prepare }

var fingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (e *Engine) acquire(ctx context.Context) (func(), error) {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case e.slots <- struct{}{}:
		return func() { <-e.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("query_capacity")
	}
}

func (e *Engine) Query(ctx context.Context, q Request) (*Response, error) {
	r, _, err := e.run(ctx, q, false)
	return r, err
}

// Export returns a completed CSV file, never a partially written stream.
// The caller owns deletion after transmission; Export removes it on failure.
func (e *Engine) Export(ctx context.Context, q Request) (string, error) {
	_, path, err := e.run(ctx, q, true)
	return path, err
}

func (e *Engine) projectField(name string, pctx ProjectionContext) interface{} {
	if val, handled := e.profile.ProjectField(name, pctx); handled {
		return val
	}
	return pctx.Raw[name]
}

func (e *Engine) computeScanColumns(q Request, fields map[string]bool, needsAuto bool) []string {
	needed := map[string]bool{}
	for _, f := range q.Filters {
		if fields[f.Column] {
			needed[f.Column] = true
		}
	}
	if q.Sort != "" && fields[q.Sort] {
		needed[q.Sort] = true
	}
	if needsAuto {
		for _, c := range e.profile.AutomaticRequiredColumns(q.Table) {
			if fields[c] {
				needed[c] = true
			}
		}
	}
	if len(q.SampleColumnRoles) > 0 {
		e.profile.RemapRequiredColumns(q.SampleColumnRoles, needed)
	}
	cols := make([]string, 0, len(needed))
	for c := range needed {
		if fields[c] {
			cols = append(cols, c)
		}
	}
	sort.Strings(cols)
	return cols
}

func (e *Engine) run(ctx context.Context, q Request, export bool) (response *Response, output string, err error) {
	release, err := e.acquire(ctx)
	if err != nil {
		return nil, "", err
	}
	defer release()

	duration := 30 * time.Second
	if export {
		duration = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()

	if err = e.profile.ValidateTable(q.Table); err != nil {
		return nil, "", err
	}
	if !fingerprint.MatchString(q.ObjectHash) {
		return nil, "", fmt.Errorf("invalid parquet fingerprint")
	}
	if q.RowID != "" && !fingerprint.MatchString(q.RowID) {
		return nil, "", fmt.Errorf("invalid row identity")
	}
	if len(q.Overlays) > 100000 {
		return nil, "", fmt.Errorf("too many row adjustments")
	}
	if len(q.Filters) > 40 {
		return nil, "", fmt.Errorf("too many filters")
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	if q.Limit < 1 {
		q.Limit = 1
	}
	if q.Limit > 200 {
		q.Limit = 200
	}

	verifiedPath, err := e.verifySource(ctx, q)
	if err != nil {
		return nil, "", err
	}

	// Open metadata / full reader first to inspect schema & authoritative footer row count.
	metaReader, err := e.openVerifiedPath(ctx, verifiedPath, q.SampleColumnRoles)
	if err != nil {
		return nil, "", err
	}

	overlayFields := e.profile.OverlayFields()
	fields := map[string]bool{}
	original := make([]string, 0, len(metaReader.Columns()))
	for _, c := range metaReader.Columns() {
		fields[c.Name] = true
		original = append(original, c.Name)
	}
	for _, f := range q.Filters {
		if err = validateFilter(f, fields, overlayFields); err != nil {
			metaReader.Close()
			return nil, "", err
		}
	}
	if q.Sort != "" {
		if err = validateField(q.Sort, fields, overlayFields); err != nil {
			metaReader.Close()
			return nil, "", err
		}
	}
	overlays := make(map[string]Overlay, len(q.Overlays))
	for _, o := range q.Overlays {
		if _, ok := overlays[o.RowID]; ok {
			metaReader.Close()
			return nil, "", fmt.Errorf("duplicate row adjustment")
		}
		overlays[o.RowID] = o
	}

	columns := append([]string{}, original...)
	for _, f := range overlayFields {
		if !fields[f] {
			columns = append(columns, f)
		}
	}
	sort.Strings(columns)
	types := make(map[string]string, len(columns))
	for _, c := range columns {
		types[c] = e.profile.FieldType(c)
	}

	numRows := metaReader.NumRows()
	response = &Response{
		Items:               []map[string]interface{}{},
		RowCount:            numRows,
		Offset:              q.Offset,
		Limit:               q.Limit,
		Columns:             columns,
		ColumnTypes:         types,
		FieldProfileVersion: e.profile.FieldProfileVersion(),
	}
	if q.RowCount > 0 && q.RowCount != numRows {
		metaReader.Close()
		return nil, "", fmt.Errorf("PARQUET_SOURCE_ROW_COUNT_MISMATCH")
	}

	// Fast path 1: unfiltered, unsorted page query — skip whole RowGroups directly!
	if !export && q.Sort == "" && len(q.Filters) == 0 && strings.TrimSpace(q.Search) == "" && q.RowID == "" {
		defer metaReader.Close()
		response.Total = numRows
		if q.Offset >= response.Total {
			return response, "", nil
		}
		if err = metaReader.SkipRows(q.Offset); err != nil {
			return nil, "", err
		}
		rows, readErr := metaReader.ReadBatch(int(q.Limit))
		if readErr != nil && readErr != io.EOF {
			return nil, "", readErr
		}
		for i, row := range rows {
			idx := q.Offset + int64(i)
			id := RowID(q.DatasetID, q.ObjectHash, idx)
			o, exists := overlays[id]
			auto := e.profile.ComputeAutomatic(q.Table, row)
			e.profile.DecorateRow(row, q.Table, id, idx, o, exists, auto)
			response.Items = append(response.Items, row)
		}
		return response, "", nil
	}

	search := strings.ToLower(strings.TrimSpace(q.Search))
	needsAuto := e.profile.NeedsAutomatic(q.Table, q.Sort, search, q.Filters, export)

	// Fast path 2: 2-pass column-projected Query when !export && search == "" and
	// fewer than all columns are needed to evaluate predicates and sort keys.
	// Pass 1 reads only the minimal projected columns and tracks ordinal+key (zero
	// row JSON serialization even on external spill). Pass 2 materializes full rows
	// ONLY for the final winning <= Limit page ordinals!
	useTwoPass := !export && search == ""
	var scanReader *Reader
	if useTwoPass {
		scanCols := e.computeScanColumns(q, fields, needsAuto)
		if len(scanCols) < len(original) {
			metaReader.Close()
			scanReader, err = e.openVerifiedPath(ctx, verifiedPath, q.SampleColumnRoles, scanCols...)
			if err != nil {
				return nil, "", err
			}
			defer scanReader.Close()
		} else {
			useTwoPass = false
			scanReader = metaReader
			defer scanReader.Close()
		}
	} else {
		scanReader = metaReader
		defer scanReader.Close()
	}

	sorter, err := newSorter(ctx, e.TempRoot, q.Direction == "desc", q.DatasetID)
	if err != nil {
		return nil, "", err
	}
	defer sorter.close()

	var top *topRows
	if !export && q.Sort != "" && q.Offset+q.Limit <= 1200 {
		top = &topRows{s: sorter, limit: int(q.Offset + q.Limit)}
	}

	var writer *csvWriter
	var file *os.File
	extra := append([]string{}, overlayFields...)
	sort.Strings(extra)
	if export {
		file, err = os.CreateTemp(e.TempRoot, "octopus-effective-"+q.DatasetID+"-*.csv")
		if err != nil {
			return nil, "", err
		}
		output = file.Name()
		defer func() {
			file.Close()
			if err != nil {
				os.Remove(file.Name())
			}
		}()
		writer = newCSVWriter(budgetWriter{writer: file, budget: &diskBudget{limit: maxExportBytes}})
		if err = writer.WriteHeader(append(append(append([]string{}, original...), "row_id"), extra...)); err != nil {
			return nil, "", err
		}
	}

	var winningOrdinals []int64
	for {
		_, readErr := scanReader.ScanBatch(1024, func(index int64, row map[string]interface{}) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			id := ""
			if len(overlays) > 0 || q.RowID != "" || export {
				id = RowID(q.DatasetID, q.ObjectHash, index)
			}
			if q.RowID != "" && id != q.RowID {
				return nil
			}
			o, hasOverlay := overlays[id]
			var automatic map[string]interface{}
			if needsAuto {
				automatic = e.profile.ComputeAutomatic(q.Table, row)
			}
			pctx := ProjectionContext{Raw: row, Overlay: o.Payload, Automatic: automatic, Fields: fields, Table: q.Table}
			for _, f := range q.Filters {
				if !matches(e.projectField(f.Column, pctx), f) {
					return nil
				}
			}
			if search != "" {
				found := false
				for _, c := range original {
					if row[c] != nil && strings.Contains(strings.ToLower(Text(row[c])), search) {
						found = true
						break
					}
				}
				if !found {
					for _, extraVal := range e.profile.ExtraSearchValues(pctx) {
						if extraVal != nil && strings.Contains(strings.ToLower(Text(extraVal)), search) {
							found = true
							break
						}
					}
				}
				if !found {
					return nil
				}
			}
			response.Total++
			if !export && q.Sort == "" {
				if response.Total <= q.Offset {
					return nil
				}
				if useTwoPass {
					if int64(len(winningOrdinals)) < q.Limit {
						winningOrdinals = append(winningOrdinals, index)
					}
					return nil
				}
				if int64(len(response.Items)) >= q.Limit {
					return nil
				}
			}

			var entry sortEntry
			var ownedRow map[string]interface{}
			if useTwoPass || export {
				entry = sortEntry{Ordinal: index}
			} else {
				// Only surviving rows on the single-pass full-row path need a retained map copy.
				ownedRow = cloneRowMap(row)
				entry = sortEntry{Ordinal: index, Row: ownedRow}
			}
			if q.Sort != "" {
				entry.Key = makeKey(q.Sort, e.projectField(q.Sort, pctx), e.profile.IsNumeric)
			}

			if export {
				values := make([]csvCell, 0, len(original)+len(extra)+1)
				for _, c := range original {
					values = append(values, csvValue(row[c]))
				}
				values = append(values, csvCell{Text: id})
				for _, c := range extra {
					v, handled, expErr := e.profile.ExportOverlayValue(c, pctx, o.raw)
					if expErr != nil {
						return expErr
					}
					if !handled {
						v = e.projectField(c, pctx)
					}
					values = append(values, csvValue(v))
				}
				entry.CSV = csvLine(values)
				entry.Row = nil
			} else if !useTwoPass && top == nil {
				if id == "" {
					id = RowID(q.DatasetID, q.ObjectHash, index)
				}
				auto := automatic
				if auto == nil {
					auto = e.profile.ComputeAutomatic(q.Table, ownedRow)
				}
				e.profile.DecorateRow(ownedRow, q.Table, id, index, o, hasOverlay, auto)
			}

			if q.Sort != "" {
				if top != nil {
					top.add(entry)
					if top.bytes > 4<<20 {
						for _, kept := range top.rows {
							if addErr := sorter.add(kept); addErr != nil {
								return addErr
							}
						}
						top = nil
					}
				} else if addErr := sorter.add(entry); addErr != nil {
					return addErr
				}
			} else if export {
				if writeErr := writer.WriteRaw(entry.CSV); writeErr != nil {
					return writeErr
				}
			} else if response.Total > q.Offset && int64(len(response.Items)) < q.Limit {
				response.Items = append(response.Items, ownedRow)
			}
			return nil
		})
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, "", readErr
		}
	}

	if q.Sort != "" {
		seen := int64(0)
		emit := func(entry sortEntry) error {
			if export {
				return writer.WriteRaw(entry.CSV)
			}
			if seen >= q.Offset && int64(len(winningOrdinals))+int64(len(response.Items)) < q.Limit {
				if useTwoPass {
					winningOrdinals = append(winningOrdinals, entry.Ordinal)
				} else {
					if _, decorated := entry.Row["__row_id"]; !decorated {
						id := RowID(q.DatasetID, q.ObjectHash, entry.Ordinal)
						o, exists := overlays[id]
						auto := e.profile.ComputeAutomatic(q.Table, entry.Row)
						e.profile.DecorateRow(entry.Row, q.Table, id, entry.Ordinal, o, exists, auto)
					}
					response.Items = append(response.Items, entry.Row)
				}
			}
			seen++
			return nil
		}
		if top != nil {
			err = top.each(emit)
		} else {
			err = sorter.each(emit)
		}
		if err != nil {
			return nil, "", err
		}
	}

	if useTwoPass && len(winningOrdinals) > 0 {
		fullReader, openErr := e.openVerifiedPath(ctx, verifiedPath, q.SampleColumnRoles)
		if openErr != nil {
			return nil, "", openErr
		}
		rowMap, matErr := fullReader.ReadRowsByOrdinals(winningOrdinals)
		fullReader.Close()
		if matErr != nil {
			return nil, "", matErr
		}
		for _, ord := range winningOrdinals {
			row, ok := rowMap[ord]
			if !ok {
				return nil, "", fmt.Errorf("parquet row materialization missing ordinal %d", ord)
			}
			id := RowID(q.DatasetID, q.ObjectHash, ord)
			o, exists := overlays[id]
			auto := e.profile.ComputeAutomatic(q.Table, row)
			e.profile.DecorateRow(row, q.Table, id, ord, o, exists, auto)
			response.Items = append(response.Items, row)
		}
	}

	if export {
		writer.Flush()
		err = writer.Error()
		if err == nil {
			err = file.Sync()
		}
		if err != nil {
			return nil, "", err
		}
	}
	return response, output, nil
}

// Prepare materializes automatic per-row assessments into a cached JSONL file,
// projecting only the columns required by the DomainProfile.
func (e *Engine) Prepare(ctx context.Context, q Request) (*Prepared, error) {
	release, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	select {
	case e.prepare <- struct{}{}:
		defer func() { <-e.prepare }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	profileName, err := e.profile.PrepareProfile(q.Table)
	if err != nil {
		return nil, err
	}
	if !fingerprint.MatchString(q.DatasetID) || !fingerprint.MatchString(q.ObjectHash) {
		return nil, fmt.Errorf("invalid dataset identity")
	}

	reqCols := e.profile.AutomaticRequiredColumns(q.Table)
	var reader *Reader
	if len(reqCols) > 0 && len(q.SampleColumnRoles) == 0 {
		reader, err = e.openSource(ctx, q, reqCols...)
	} else {
		reader, err = e.openSource(ctx, q)
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()

	if q.RowCount > 0 && q.RowCount != reader.NumRows() {
		return nil, fmt.Errorf("PARQUET_SOURCE_ROW_COUNT_MISMATCH")
	}
	if err = os.MkdirAll(e.AssessmentRoot, 0o750); err != nil {
		return nil, err
	}

	output := filepath.Join(e.AssessmentRoot, q.DatasetID+"-"+q.ObjectHash+"-"+profileName+".jsonl")
	if f, openErr := os.Open(output); openErr == nil {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 65536), 1<<20)
		rows := int64(0)
		for scanner.Scan() {
			if err = ctx.Err(); err != nil {
				break
			}
			rows++
		}
		if err == nil {
			err = scanner.Err()
		}
		f.Close()
		if err != nil {
			return nil, err
		}
		if rows != reader.NumRows() {
			return nil, fmt.Errorf("automatic assessment row count mismatch")
		}
		return &Prepared{AssessmentFile: output, Profile: profileName, Rows: rows}, nil
	}

	file, err := os.CreateTemp(e.AssessmentRoot, q.DatasetID+"-prep-*.tmp")
	if err != nil {
		return nil, err
	}
	defer func() { file.Close(); os.Remove(file.Name()) }()
	if err = file.Chmod(0o640); err != nil {
		return nil, err
	}
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	ordinal := int64(0)
	for {
		rows, readErr := reader.ReadBatch(1000)
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
		for _, row := range rows {
			if err = ctx.Err(); err != nil {
				return nil, err
			}
			record := e.profile.BuildPreparedRecord(q.Table, RowID(q.DatasetID, q.ObjectHash, ordinal), row)
			if err = encoder.Encode(record); err != nil {
				return nil, err
			}
			ordinal++
		}
	}
	if err = file.Sync(); err != nil {
		return nil, err
	}
	if err = file.Close(); err != nil {
		return nil, err
	}
	if err = os.Rename(file.Name(), output); err != nil {
		return nil, err
	}
	return &Prepared{AssessmentFile: output, Profile: profileName, Rows: ordinal}, nil
}
