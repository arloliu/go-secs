package tracepack

import (
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

// benchExportPack returns an open Reader over a pack of 10,000 small data records in 4 KiB blocks.
func benchExportPack(b *testing.B) *Reader {
	b.Helper()

	recs := make([]Record, 10_000)
	for i := range recs {
		recs[i] = testDataRecord(uint64(i), blockTestHour+int64(i), 1)
	}
	p := writeReaderPack(b, readerPackConfig{codec: CodecZstd, threshold: 4096}, recs)
	r, err := openBytes(b, p.file, ReaderOptions{})
	require.NoError(b, err)

	return r
}

// BenchmarkExportJSONL exports a pack of 10,000 records.
func BenchmarkExportJSONL(b *testing.B) {
	r := benchExportPack(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ExportJSONL(b.Context(), r, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkExportJSONLFiltered exports the records of a pack of 10,000 that an S/F predicate selects, every block read.
func BenchmarkExportJSONLFiltered(b *testing.B) {
	r := benchExportPack(b)
	f := Filter{SF: []SF{{Stream: 1, Function: 3}}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ExportJSONLFiltered(b.Context(), r, f, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}
