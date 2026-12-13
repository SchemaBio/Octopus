package resultengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"
)

type genericRow struct {
	Chromosome string  `parquet:"Chromosome"`
	Position   int64   `parquet:"Position"`
	Gene       string  `parquet:"Gene"`
	VAF        float64 `parquet:"VAF"`
	Note       string  `parquet:"Note"`
}

func writeTestParquet(t *testing.T, path string, rows []genericRow) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := parquet.NewGenericWriter[genericRow](f)
	if _, err := w.Write(rows); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func TestTwoPassColumnProjectedQueryAndExport(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "somatic.parquet")
	rows := make([]genericRow, 250)
	for i := range rows {
		rows[i] = genericRow{
			Chromosome: fmt.Sprintf("chr%d", (i%22)+1),
			Position:   int64(9007199254740000 + (249 - i)),
			Gene:       fmt.Sprintf("GENE_%03d", i),
			VAF:        float64(i) / 1000.0,
			Note:       strings.Repeat("payload-", 500),
		}
	}
	hash := writeTestParquet(t, path, rows)
	temp := t.TempDir()

	profile := DefaultProfile{
		AllowedTables: map[string]bool{"somatic-snv": true},
	}
	e := New(root, temp, temp, WithProfile(profile), WithMaxConcurrentQueries(4))

	dsID := strings.Repeat("a", 64)
	resp, err := e.Query(context.Background(), Request{
		Table:      "somatic-snv",
		FilePath:   path,
		DatasetID:  dsID,
		ObjectHash: hash,
		Sort:       "Position",
		Direction:  "asc",
		Offset:     10,
		Limit:      5,
		Filters: []Filter{
			{Column: "VAF", Operator: "gte", Value: 0.1},
		},
	})
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	if resp.Total != 150 {
		t.Fatalf("expected total 150, got %d", resp.Total)
	}
	if len(resp.Items) != 5 {
		t.Fatalf("expected 5 items, got %d", len(resp.Items))
	}
	if resp.Items[0]["Position"] != int64(9007199254740010) {
		t.Fatalf("unexpected first item Position: %#v", resp.Items[0]["Position"])
	}
	if resp.Items[0]["Note"] == "" || resp.Items[0]["__row_id"] == "" {
		t.Fatalf("expected materialized full row with Note and __row_id")
	}

	// Verify unsupported table rejection
	if _, err := e.Query(context.Background(), Request{
		Table:      "unknown-table",
		FilePath:   path,
		DatasetID:  dsID,
		ObjectHash: hash,
		Limit:      5,
	}); err == nil {
		t.Fatal("expected unsupported table error")
	}

	// Verify CSV Export
	csvPath, err := e.Export(context.Background(), Request{
		Table:      "somatic-snv",
		FilePath:   path,
		DatasetID:  dsID,
		ObjectHash: hash,
		Sort:       "Position",
		Direction:  "desc",
		Filters:    []Filter{{Column: "Gene", Operator: "equals", Value: "GENE_001"}},
	})
	if err != nil {
		t.Fatalf("Export failed: %v", err)
	}
	defer os.Remove(csvPath)
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawCSV), "GENE_001") {
		t.Fatalf("exported CSV missing GENE_001: %s", string(rawCSV))
	}
}

func TestCorruptParquetRejected(t *testing.T) {
	root := t.TempDir()
	goodPath := filepath.Join(root, "good.parquet")
	writeTestParquet(t, goodPath, []genericRow{
		{Chromosome: "chr1", Position: 100, Gene: "TP53", VAF: 0.42, Note: "ok"},
	})
	raw, err := os.ReadFile(goodPath)
	if err != nil {
		t.Fatal(err)
	}

	e := New(root, root, root)
	for name, mutated := range map[string][]byte{
		"truncated":   raw[:len(raw)-8],
		"broken-page": append([]byte{}, raw...),
	} {
		if name == "broken-page" {
			for i := 4; i < 60 && i < len(mutated)-8; i++ {
				mutated[i] = 0xff
			}
		}
		p := filepath.Join(root, name+".parquet")
		if err := os.WriteFile(p, mutated, 0o600); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(mutated)
		_, err := e.Query(context.Background(), Request{
			Table:      "any",
			FilePath:   p,
			DatasetID:  strings.Repeat("a", 64),
			ObjectHash: hex.EncodeToString(h[:]),
			Limit:      10,
		})
		if err == nil {
			t.Fatalf("expected %s parquet to be rejected", name)
		}
	}
}

func TestBoundedExternalMergeAndDiskBudget(t *testing.T) {
	root := t.TempDir()
	s, err := newSorter(context.Background(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	path := s.dir
	for i := 199; i >= 0; i-- {
		n := float64(i % 4)
		if err = s.add(sortEntry{Ordinal: int64(i), Key: sortKey{Number: &n}, Row: map[string]interface{}{"Position": int64(9007199254740993)}}); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			if err = s.flush(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(s.runs) <= 32 {
		t.Fatal("fixture did not exercise multi-pass merge")
	}
	previous := sortEntry{Ordinal: -1}
	count := 0
	err = s.each(func(v sortEntry) error {
		if count > 0 && !s.less(previous, v) {
			t.Fatal("unstable merge")
		}
		n := v.Row["Position"]
		if n != int64(9007199254740993) && n != json.Number("9007199254740993") {
			t.Fatal("spill lost integer precision")
		}
		previous = v
		count++
		return nil
	})
	if err != nil || count != 200 {
		t.Fatalf("each failed: count=%d err=%v", count, err)
	}
	s.close()
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("spill retained")
	}

	var b bytes.Buffer
	w := budgetWriter{writer: &b, budget: &diskBudget{limit: 3}}
	if _, err = w.Write([]byte("four")); err == nil || b.Len() != 0 {
		t.Fatal("budget allowed oversized write")
	}

	ctx, cancel := context.WithCancel(context.Background())
	s, _ = newSorter(ctx, root, false)
	_ = s.add(sortEntry{Ordinal: 1})
	_ = s.flush()
	cancel()
	if err = s.each(func(sortEntry) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	s.close()

	// Ensure Prepare cancellation respects PrepareSlot
	e := New(root, root, root, WithProfile(DefaultProfile{}))
	e.PrepareSlot() <- struct{}{}
	pctx, pcancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := e.Prepare(pctx, Request{Table: "any"})
		done <- err
	}()
	pcancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Prepare ignored cancellation")
	}
	<-e.PrepareSlot()
}
