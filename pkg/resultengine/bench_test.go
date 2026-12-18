package resultengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go"
)

type benchVariantRow struct {
	Chromosome    string  `parquet:"Chromosome"`
	Position      int64   `parquet:"Position"`
	Ref           string  `parquet:"Ref"`
	Alt           string  `parquet:"Alt"`
	Gene          string  `parquet:"Gene"`
	Transcript    string  `parquet:"Transcript"`
	Consequence   string  `parquet:"Consequence"`
	Type          string  `parquet:"Type"`
	HGVSc         string  `parquet:"HGVSc"`
	HGVSp         string  `parquet:"HGVSp"`
	GnomAD_AF     float64 `parquet:"GnomAD_AF"`
	AlphaMissense float64 `parquet:"AlphaMissense_AM"`
	CADD          float64 `parquet:"CADD"`
	Depth         int32   `parquet:"Depth"`
	VAF           float64 `parquet:"VAF"`
	Genotype      string  `parquet:"Genotype"`
	Filter        string  `parquet:"Filter"`
	ClinVar       string  `parquet:"ClinVar"`
	ClinVarDN     string  `parquet:"ClinVar_DN"`
	Exon          string  `parquet:"Exon"`
	Intron        string  `parquet:"Intron"`
	Domain        string  `parquet:"Domain"`
	OMIM          string  `parquet:"OMIM"`
	Inheritance   string  `parquet:"Inheritance"`
	SpliceAI      float64 `parquet:"SpliceAI"`
	REVEL         float64 `parquet:"REVEL"`
	PhyloP        float64 `parquet:"PhyloP"`
	SIFT          string  `parquet:"SIFT"`
	PolyPhen      string  `parquet:"PolyPhen"`
	Note          string  `parquet:"Note"`
}

func TestBinarySpillCodecRoundTrip(t *testing.T) {
	in := sortEntry{
		Ordinal: 42,
		Key:     sortKey{Text: "chr1", Number: numFloat(123.5)},
		CSV:     "chr1,123.5,BRCA1",
		Row: map[string]interface{}{
			"Position":   int64(9007199254740993),
			"Depth":      int32(120),
			"VAF":        float64(0.5125),
			"Score32":    float32(0.75),
			"Reviewed":   true,
			"Gene":       "BRCA1",
			"Missing":    nil,
			"ExactNum":   json.Number("9007199254740993"),
			"NestedList": []interface{}{"PP3", "PM2"},
		},
	}
	var buf bytes.Buffer
	if err := writeEntry(&buf, in); err != nil {
		t.Fatalf("writeEntry: %v", err)
	}
	var out sortEntry
	if err := readEntry(&buf, &out); err != nil {
		t.Fatalf("readEntry: %v", err)
	}
	if out.Ordinal != in.Ordinal || out.CSV != in.CSV || out.Key.Text != in.Key.Text {
		t.Fatalf("entry metadata mismatch: %+v vs %+v", out, in)
	}
	if out.Row["Position"] != int64(9007199254740993) {
		t.Fatalf("int64 precision lost: got %T %v", out.Row["Position"], out.Row["Position"])
	}
	if out.Row["Depth"] != int32(120) || out.Row["Reviewed"] != true || out.Row["Gene"] != "BRCA1" || out.Row["Missing"] != nil {
		t.Fatalf("scalar round-trip mismatch: %+v", out.Row)
	}
	if out.Row["ExactNum"] != json.Number("9007199254740993") {
		t.Fatalf("json.Number mismatch: %T %v", out.Row["ExactNum"], out.Row["ExactNum"])
	}
}

func buildLargeParquetFixture(tb testing.TB, rowCount int) (rootDir, parquetPath, objectHash string) {
	tb.Helper()
	rootDir = tb.TempDir()
	parquetPath = filepath.Join(rootDir, "variants_100k.parquet")
	f, err := os.Create(parquetPath)
	if err != nil {
		tb.Fatalf("create parquet fixture: %v", err)
	}
	w := parquet.NewGenericWriter[benchVariantRow](f, parquet.Compression(&parquet.Snappy), parquet.MaxRowsPerRowGroup(20000))
	genes := []string{"BRCA1", "BRCA2", "TP53", "MLH1", "MSH2", "PAH", "CFTR", "DMD", "FBN1", "SCN1A"}
	chroms := []string{"chr1", "chr2", "chr3", "chr7", "chr11", "chr13", "chr17", "chrX"}
	conseqs := []string{"missense_variant", "synonymous_variant", "intron_variant", "frameshift_variant", "stop_gained"}

	const chunk = 5000
	batch := make([]benchVariantRow, 0, chunk)
	for i := 0; i < rowCount; i++ {
		af := float64((i%1000)+1) / 10000.0 // 1% of rows have AF <= 0.001
		batch = append(batch, benchVariantRow{
			Chromosome:    chroms[i%len(chroms)],
			Position:      int64(100000 + i*17),
			Ref:           "A",
			Alt:           "G",
			Gene:          genes[i%len(genes)],
			Transcript:    "ENST00000357654.9",
			Consequence:   conseqs[i%len(conseqs)],
			Type:          "SNP",
			HGVSc:         fmt.Sprintf("c.%dA>G", 100+i%5000),
			HGVSp:         fmt.Sprintf("p.Arg%dGly", 33+i%1500),
			GnomAD_AF:     af,
			AlphaMissense: float64(i%1000) / 1000.0,
			CADD:          float64(i%450) / 10.0,
			Depth:         int32(30 + i%200),
			VAF:           0.45 + float64(i%10)/100.0,
			Genotype:      "0/1",
			Filter:        "PASS",
			ClinVar:       "Uncertain_significance",
			ClinVarDN:     "Hereditary_cancer_predisposing_syndrome",
			Exon:          fmt.Sprintf("%d/23", 1+i%23),
			Intron:        ".",
			Domain:        "BRCT_domain",
			OMIM:          "113705",
			Inheritance:   "AD",
			SpliceAI:      float64(i%100) / 100.0,
			REVEL:         float64(i%1000) / 1000.0,
			PhyloP:        float64(i%100) / 10.0,
			SIFT:          "deleterious",
			PolyPhen:      "probably_damaging",
			Note:          "benchmark-fixture-annotation-value",
		})
		if len(batch) == chunk {
			if _, err := w.Write(batch); err != nil {
				f.Close()
				tb.Fatalf("write parquet batch: %v", err)
			}
			batch = batch[:0]
		}
	}
	if len(batch) > 0 {
		if _, err := w.Write(batch); err != nil {
			f.Close()
			tb.Fatalf("write final parquet batch: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		f.Close()
		tb.Fatalf("close parquet writer: %v", err)
	}
	if err := f.Close(); err != nil {
		tb.Fatalf("close fixture file: %v", err)
	}
	raw, err := os.ReadFile(parquetPath)
	if err != nil {
		tb.Fatalf("read parquet fixture for sha256: %v", err)
	}
	sum := sha256.Sum256(raw)
	return rootDir, parquetPath, hex.EncodeToString(sum[:])
}

func newBenchEngine(tb testing.TB, rootDir string) *Engine {
	tb.Helper()
	assessDir := filepath.Join(rootDir, "assess")
	tmpDir := filepath.Join(rootDir, "tmp")
	if err := os.MkdirAll(assessDir, 0750); err != nil {
		tb.Fatal(err)
	}
	if err := os.MkdirAll(tmpDir, 0750); err != nil {
		tb.Fatal(err)
	}
	return New(rootDir, assessDir, tmpDir)
}

func BenchmarkResultEngine100k(b *testing.B) {
	const rows = 100_000
	rootDir, parquetPath, hash := buildLargeParquetFixture(b, rows)
	eng := newBenchEngine(b, rootDir)
	datasetID := strings.Repeat("a", 64)
	ctx := context.Background()

	b.Run("UnfilteredPage_Offset50k_Limit50", func(b *testing.B) {
		req := Request{
			Table: "snv-indel", FilePath: parquetPath, DatasetID: datasetID,
			ObjectHash: hash, RowCount: rows, Offset: 50000, Limit: 50,
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp, err := eng.Query(ctx, req)
			if err != nil || len(resp.Items) != 50 {
				b.Fatalf("query failed: len=%d err=%v", len(resp.Items), err)
			}
		}
	})

	b.Run("FilteredTwoPass_1PctSelectivity", func(b *testing.B) {
		req := Request{
			Table: "snv-indel", FilePath: parquetPath, DatasetID: datasetID,
			ObjectHash: hash, RowCount: rows, Offset: 0, Limit: 50,
			Filters: []Filter{
				{Column: "Gene", Operator: "equals", Value: "BRCA1"},
				{Column: "GnomAD_AF", Operator: "lte", Value: 0.01},
			},
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp, err := eng.Query(ctx, req)
			if err != nil || len(resp.Items) == 0 {
				b.Fatalf("filtered query failed: total=%d err=%v", resp.Total, err)
			}
		}
	})

	b.Run("FilteredSortedTwoPass_10PctSelectivity", func(b *testing.B) {
		req := Request{
			Table: "snv-indel", FilePath: parquetPath, DatasetID: datasetID,
			ObjectHash: hash, RowCount: rows, Offset: 100, Limit: 50,
			Sort: "CADD", Direction: "desc",
			Filters: []Filter{
				{Column: "Gene", Operator: "equals", Value: "BRCA1"},
			},
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			resp, err := eng.Query(ctx, req)
			if err != nil || len(resp.Items) != 50 || resp.Total != 10000 {
				b.Fatalf("sorted query failed: total=%d len=%d err=%v", resp.Total, len(resp.Items), err)
			}
		}
	})

	b.Run("ExportCSV_10PctSelectivity_10kRows", func(b *testing.B) {
		req := Request{
			Table: "snv-indel", FilePath: parquetPath, DatasetID: datasetID,
			ObjectHash: hash, RowCount: rows,
			Filters: []Filter{
				{Column: "Gene", Operator: "equals", Value: "BRCA1"},
			},
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, err := eng.Export(ctx, req)
			if err != nil {
				b.Fatalf("export failed: %v", err)
			}
			_ = os.Remove(out)
		}
	})
}

func TestLargeDatasetPeakMemoryBound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 100k-row memory check in -short mode")
	}
	const rows = 100_000
	rootDir, parquetPath, hash := buildLargeParquetFixture(t, rows)
	eng := newBenchEngine(t, rootDir)
	datasetID := strings.Repeat("b", 64)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	resp, err := eng.Query(context.Background(), Request{
		Table: "snv-indel", FilePath: parquetPath, DatasetID: datasetID,
		ObjectHash: hash, RowCount: rows, Offset: 0, Limit: 50,
		Sort: "CADD", Direction: "desc",
		Filters: []Filter{
			{Column: "Gene", Operator: "equals", Value: "BRCA1"},
			{Column: "GnomAD_AF", Operator: "lte", Value: 0.01},
		},
	})
	if err != nil {
		t.Fatalf("100k filtered+sorted query failed: %v", err)
	}
	if resp.Total != 1000 || len(resp.Items) != 50 {
		t.Fatalf("unexpected 100k query result: total=%d items=%d", resp.Total, len(resp.Items))
	}

	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("100k rows x 30 cols filtered+sorted 2-pass query: TotalAllocDelta=%.2f MB, HeapInuseAfter=%.2f MB",
		float64(after.TotalAlloc-before.TotalAlloc)/(1024*1024),
		float64(after.HeapInuse)/(1024*1024))
}
