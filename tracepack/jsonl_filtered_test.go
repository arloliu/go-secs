package tracepack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// filteredExport runs ExportJSONLFiltered over r with f and returns its output.
func filteredExport(t testing.TB, r *Reader, f Filter) (string, Result, error) {
	t.Helper()

	var b bytes.Buffer
	res, err := ExportJSONLFiltered(t.Context(), r, f, &b)

	return b.String(), res, err
}

// canonicalLines returns the record lines of the canonical export of r by seq, failing the test unless it succeeds.
func canonicalLines(t testing.TB, r *Reader) map[string]string {
	t.Helper()

	out, _, err := runExportJSONL(t, r)
	require.NoError(t, err)
	lines := jsonlLines(t, out)
	bySeq := make(map[string]string, len(lines))
	for _, line := range lines[1:] {
		bySeq[parseJSONLRecord(t, line).Seq] = line
	}

	return bySeq
}

// requireFilteredIsIterate requires the filtered export of r under f to be what Iterate(Query{Filter: f}) reads:
// no error, the canonical header line, then each yielded record's canonical line, in order, and Iterate's Result.
func requireFilteredIsIterate(t *testing.T, r *Reader, f Filter) {
	t.Helper()

	out, res, err := filteredExport(t, r, f)
	require.NoError(t, err)
	run := iterate(t, r, Query{Filter: f, Payloads: true})
	lines := jsonlLines(t, out)
	require.NotEmpty(t, lines)
	require.Equal(t, renderJSONLHeader(t, r), lines[0]+"\n")
	requireRecordLines(t, lines[1:], run.items)
	canonical := canonicalLines(t, r)
	for k, it := range run.items {
		require.Equal(t, canonical[strconv.FormatUint(it.rec.Seq, 10)], lines[1+k], "seq %d is its canonical line", it.rec.Seq)
	}
	requireSameResult(t, run.res, res)
}

// filteredTestFilters returns filters over every predicate of Filter, alone and combined,
// with IncludeUnavailable, an empty range and ranges that prune.
func filteredTestFilters() map[string]Filter {
	h1, h2 := blockTestHour+hourNs, blockTestHour+2*hourNs
	sb := [4]byte{1, 2, 3, 4}

	return map[string]Filter{
		"zero":                {},
		"time from":           {TimeFrom: new(h1)},
		"time to":             {TimeTo: new(h1)},
		"one hour":            {TimeFrom: new(h1), TimeTo: new(h2)},
		"inside one block":    {TimeFrom: new(blockTestHour + 1), TimeTo: new(blockTestHour + 2)},
		"empty range":         {TimeFrom: new(h1), TimeTo: new(h1)},
		"kinds":               {Kinds: []Kind{KindControl, KindTransportEvent}},
		"dirs":                {Dirs: []Dir{DirEquipmentToHost}},
		"epochs":              {Epochs: []uint32{2, 7}},
		"sf":                  {SF: []SF{{Stream: 1, Function: 3}, {Stream: 6, Function: 11}}},
		"session ids":         {SessionIDs: []uint16{0x1234, 0x000A}},
		"system bytes":        {SystemBytes: &sb},
		"unavailable":         {SF: []SF{{Stream: 6, Function: 11}}, IncludeUnavailable: true},
		"session unavailable": {SessionIDs: []uint16{0x1234}, IncludeUnavailable: true},
		"combined":            {TimeFrom: new(blockTestHour), TimeTo: new(h2), Kinds: []Kind{KindData}, Dirs: []Dir{DirHostToEquipment}},
	}
}

// filteredTestPacks returns packs of many shapes for the filtered export:
// indexed and walked, both codecs, widened headers, short captures and events, coverage, prunable blocks and crash gaps.
func filteredTestPacks(t *testing.T) map[string][]byte {
	t.Helper()

	s6f11 := testDataRecord(0, blockTestHour, 1)
	s6f11.Payload = s6f11Frame
	mixed := []Record{
		s6f11,
		shortCapture(1, blockTestHour+1, 7),
		testEventRecord(t, 2, blockTestHour+2, 1, &TransportEvent{Event: EventSocketClose}),
		testDataRecord(3, blockTestHour+hourNs, 2),
	}
	coverage, _ := coveragePack(t, false)
	unclean := uncleanPack(t, seg0, captureLow).file

	return map[string][]byte{
		"sweep none":   sweepPack(t, CodecNone, false),
		"sweep zstd":   sweepPack(t, CodecZstd, true),
		"exact":        jsonlExactPack(t),
		"mixed":        writeReaderPack(t, readerPackConfig{codec: CodecZstd}, mixed).file,
		"walked":       writeReaderPack(t, readerPackConfig{codec: CodecZstd, open: true}, pruneTestRecords()).file,
		"prunable":     writeReaderPack(t, readerPackConfig{codec: CodecZstd}, pruneTestRecords()).file,
		"coverage":     coverage,
		"no record":    writeReaderPack(t, readerPackConfig{codec: CodecZstd}, nil).file,
		"crash gap":    unclean,
		"crash walked": invalidFooterFile(t, unclean),
	}
}

// With the zero Filter, the filtered export of every conformance corpus pack is its canonical export:
// bytes, Result and error.
func TestExportJSONLFilteredZeroIsCanonical(t *testing.T) {
	t.Parallel()

	packs, err := filepath.Glob(filepath.Join("testdata", "corpus", "*", "*.tpk"))
	require.NoError(t, err)
	require.NotEmpty(t, packs)
	for _, p := range packs {
		file, err := os.ReadFile(p)
		require.NoError(t, err)
		r, err := openBytes(t, file, ReaderOptions{})
		if err != nil {
			continue
		}
		want, wantRes, wantErr := runExportJSONL(t, r)
		got, gotRes, gotErr := filteredExport(t, r, Filter{})
		require.Equal(t, want, got, p)
		if wantErr != nil {
			require.EqualError(t, gotErr, wantErr.Error(), p)
		} else {
			require.NoError(t, gotErr, p)
		}
		// The zstd decoder may describe one damaged stream differently from one read to the next.
		requireSameResultAs(t, wantRes, gotRes, false)
	}
}

// The filtered export of each pack under each filter is the header line,
// then the canonical lines of exactly what Iterate yields.
func TestExportJSONLFilteredSelectsAsIterate(t *testing.T) {
	t.Parallel()

	filters := filteredTestFilters()
	for name, file := range filteredTestPacks(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := mustOpen(t, file, ReaderOptions{})
			for fname, f := range filters {
				t.Run(fname, func(t *testing.T) {
					requireFilteredIsIterate(t, r, f)
				})
			}
		})
	}
}

// A block the filter excludes is not read, so its failure is not reported; one it reads is reported as a failed block.
func TestExportJSONLFilteredFailedBlock(t *testing.T) {
	t.Parallel()

	p := writeReaderPack(t, readerPackConfig{codec: CodecZstd}, hourRecords(3, 3))
	require.Len(t, p.blocks, 3)
	b := &p.blocks[1]
	file := flipByte(slices.Clone(p.file), b.offset+uint64(b.onDiskLen)-1)
	r := mustOpen(t, file, ReaderOptions{})
	require.True(t, r.Blocks()[1].Indexed)

	h1, h2 := blockTestHour+hourNs, blockTestHour+2*hourNs
	_, res, err := filteredExport(t, r, Filter{TimeTo: new(h1)})
	require.NoError(t, err)
	require.True(t, res.Complete(), "the failed block is outside the filter: %v", res.Incomplete)

	_, res, err = filteredExport(t, r, Filter{TimeFrom: new(h1), TimeTo: new(h2)})
	require.NoError(t, err)
	require.Len(t, res.Incomplete, 1)
	require.Equal(t, IncompleteReasonCorruptBlock, res.Incomplete[0].Reason)
	require.Equal(t, 1, res.Incomplete[0].Block)
	requireFilteredIsIterate(t, r, Filter{TimeFrom: new(h1), TimeTo: new(h2)})
}

// The reader budgets fail the filtered export as they fail the canonical one,
// except a block over MaxBlockLen the filter excludes, which is not read.
func TestExportJSONLFilteredBudgets(t *testing.T) {
	t.Parallel()

	big := []Record{testDataRecord(0, blockTestHour, 1), bigDataRecord(1, blockTestHour+hourNs, 5000), testDataRecord(2, blockTestHour+2*hourNs, 1)}
	h1 := blockTestHour + hourNs

	t.Run("a block over MaxBlockLen", func(t *testing.T) {
		t.Parallel()

		r := mustOpen(t, writeReaderPack(t, readerPackConfig{}, big).file, ReaderOptions{MaxBlockLen: 4096})
		out, res, err := filteredExport(t, r, Filter{TimeFrom: new(blockTestHour + 2*hourNs)})
		require.NoError(t, err, "the big block is excluded, so it is not read")
		require.Len(t, jsonlLines(t, out), 2)
		require.True(t, res.Complete())

		out, res, err = filteredExport(t, r, Filter{Epochs: []uint32{1}})
		require.ErrorIs(t, err, ErrReadLimit)
		lines := jsonlLines(t, out)
		require.Len(t, lines, 2, "the header line and the first block's line are written before the big block")
		for _, d := range res.Incomplete {
			require.NotEqual(t, IncompleteReasonLimit, d.Reason)
		}
	})
	t.Run("a footer over MaxFooterLen", func(t *testing.T) {
		t.Parallel()

		r := mustOpen(t, writeReaderPack(t, readerPackConfig{codec: CodecZstd}, hourRecords(3, 4)).file, ReaderOptions{MaxFooterLen: 16})
		out, _, err := filteredExport(t, r, Filter{TimeTo: new(h1)})
		require.ErrorIs(t, err, ErrReadLimit)
		require.Empty(t, out)
	})
	t.Run("a walk stopped at MaxWalkedBlocks", func(t *testing.T) {
		t.Parallel()

		r := mustOpen(t, writeReaderPack(t, readerPackConfig{codec: CodecZstd, open: true}, hourRecords(3, 4)).file, ReaderOptions{MaxWalkedBlocks: 2})
		out, _, err := filteredExport(t, r, Filter{TimeTo: new(h1)})
		require.ErrorIs(t, err, ErrReadLimit)
		require.Empty(t, out)
	})
}

// An invalid filter, a done ctx and a failing writer fail the filtered export as they fail Iterate and ExportJSONL.
func TestExportJSONLFilteredErrors(t *testing.T) {
	t.Parallel()

	r := mustOpen(t, writeReaderPack(t, readerPackConfig{codec: CodecZstd}, hourRecords(2, 3)).file, ReaderOptions{})

	var out bytes.Buffer
	res, err := ExportJSONLFiltered(t.Context(), r, Filter{TimeFrom: new(blockTestHour + 1), TimeTo: new(blockTestHour)}, &out)
	require.ErrorIs(t, err, ErrInvalidQuery)
	require.Zero(t, out.Len())
	require.Equal(t, Result{}, res)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ExportJSONLFiltered(ctx, r, Filter{Kinds: []Kind{KindData}}, &out)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, out.Len())

	errWrite := errors.New("write failed")
	_, err = ExportJSONLFiltered(t.Context(), r, Filter{Kinds: []Kind{KindData}}, &failingWriter{err: errWrite})
	require.ErrorIs(t, err, errWrite)
	_, err = ExportJSONLFiltered(t.Context(), r, Filter{}, shortWriter{})
	require.ErrorIs(t, err, io.ErrShortWrite)
}

// shortWriter accepts one byte fewer than each write it is given, without an error.
type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	return max(len(p)-1, 0), nil
}

// canonicalLinesByRecord returns the canonical line of each record of data by its block and seq,
// from a Reader with the budgets of opts but the fuzz target's largest block budget,
// or false when that export fails: the reference a filtered export under opts is compared with.
// Within a validated block seqs increase, so a block and a seq name one record.
func canonicalLinesByRecord(t *testing.T, data []byte, opts ReaderOptions) (map[[2]uint64]string, bool) {
	t.Helper()

	opts.MaxBlockLen = jsonlFuzzLimit
	ref, err := openBytes(t, data, opts)
	if err != nil {
		return nil, false
	}
	var w bytes.Buffer
	if _, err := ExportJSONL(t.Context(), ref, &w); err != nil {
		return nil, false
	}
	run := iterate(t, ref, Query{Payloads: true})
	lines := jsonlLines(t, w.String())[1:]
	require.Len(t, lines, len(run.items))
	out := make(map[[2]uint64]string, len(lines))
	for k, it := range run.items {
		out[[2]uint64{uint64(it.block), it.rec.Seq}] = lines[k]
	}

	return out, true
}

// requireCanonicalLines requires each of lines to be the canonical line of the record of items at the same index,
// when the reference export of data exists.
func requireCanonicalLines(t *testing.T, data []byte, opts ReaderOptions, lines []string, items []iterItem) {
	t.Helper()

	canonical, ok := canonicalLinesByRecord(t, data, opts)
	if !ok {
		return
	}
	for k, it := range items {
		require.Equal(t, canonical[[2]uint64{uint64(it.block), it.rec.Seq}], lines[k], "record %d", k)
	}
}

// filterOf returns the Filter a fuzz input describes:
// each bit of sel adds a predicate, and width > 0 a time range from from.
func filterOf(sel uint8, from, width int64) Filter {
	var f Filter
	if width > 0 {
		f.TimeFrom, f.TimeTo = new(from), new(from+width)
	}
	if sel&1 != 0 {
		f.Kinds = []Kind{Kind(sel >> 4 & 3)}
	}
	if sel&2 != 0 {
		f.Dirs = []Dir{Dir(sel >> 6)}
	}
	if sel&4 != 0 {
		f.Epochs = []uint32{uint32(sel >> 4), 1}
	}
	if sel&8 != 0 {
		f.SF = []SF{{Stream: 1, Function: 3}, {Stream: 6, Function: 11}}
	}
	if sel&16 != 0 {
		f.SessionIDs = []uint16{0x1234, 0x000A}
	}
	if sel&32 != 0 {
		f.SystemBytes = &[4]byte{1, 2, 3, 4}
	}
	f.IncludeUnavailable = sel&64 != 0

	return f
}

// FuzzExportJSONLFiltered exports mutated packs under fuzzed budgets and filters.
// It never panics; a successful export is the header line and the canonical lines of Iterate's records under the filter,
// with Iterate's Result; a failed one fails only on a reader budget,
// with nothing written for the footer or the walk, and the lines of the blocks before it for a block.
// No IncompleteReasonLimit defect is ever listed.
func FuzzExportJSONLFiltered(f *testing.F) {
	big := []Record{testDataRecord(0, blockTestHour, 1), bigDataRecord(1, blockTestHour+hourNs, 5000), testDataRecord(2, blockTestHour+2*hourNs, 1)}
	for _, file := range [][]byte{
		sweepPack(f, CodecZstd, true),
		jsonlExactPack(f),
		writeReaderPack(f, readerPackConfig{codec: CodecZstd}, pruneTestRecords()).file,
		writeReaderPack(f, readerPackConfig{codec: CodecZstd, open: true}, pruneTestRecords()).file,
	} {
		for _, sel := range []uint8{0, 1, 2, 4, 8, 0x18, 0x40 | 8, 0x23} {
			f.Add(file, int64(0), int64(0), uint16(0), sel, blockTestHour, hourNs)
		}
	}
	f.Add(writeReaderPack(f, readerPackConfig{}, big).file, int64(4096), int64(0), uint16(0), uint8(0), blockTestHour+2*hourNs, hourNs)
	f.Add(writeReaderPack(f, readerPackConfig{}, big).file, int64(4096), int64(0), uint16(0), uint8(4), int64(0), int64(0))

	f.Fuzz(func(t *testing.T, data []byte, maxBlock, maxFooter int64, maxWalked uint16, sel uint8, from, width int64) {
		data = bytes.Clone(data)
		resealBlocks(data)
		opts := ReaderOptions{
			MaxPackMetadataLen: jsonlFuzzLimit,
			MaxBlockLen:        min(positiveOr(maxBlock, jsonlFuzzLimit), jsonlFuzzLimit),
			MaxFooterLen:       min(positiveOr(maxFooter, jsonlFuzzLimit), jsonlFuzzLimit),
			MaxWalkedBlocks:    int(maxWalked),
		}
		r, err := openBytes(t, data, opts)
		if err != nil {
			return
		}
		flt := filterOf(sel, from, width)
		if from > 0 && width > 0 && from+width < from {
			return
		}

		var w bytes.Buffer
		res, err := ExportJSONLFiltered(t.Context(), r, flt, &w)
		for _, d := range res.Incomplete {
			require.NotEqual(t, IncompleteReasonLimit, d.Reason, "a budget is never listed")
		}
		q := Query{Filter: flt, Payloads: true}
		run, iterErr := runQuery(t.Context(), r, q)
		require.NoError(t, iterErr)
		lines := jsonlLines(t, w.String())

		bootstrapLimit := errors.Is(soleFooterErr(t, run.res), ErrReadLimit) ||
			slices.ContainsFunc(run.res.Incomplete, func(d Defect) bool { return d.Reason == IncompleteReasonLimit && d.Block < 0 })
		blockLimit := slices.IndexFunc(run.res.Incomplete, func(d Defect) bool { return d.Reason == IncompleteReasonLimit && d.Block >= 0 })
		if err == nil {
			require.False(t, bootstrapLimit, "a footer or walk budget fails the export")
			require.Negative(t, blockLimit, "a block budget fails the export")
			require.Len(t, lines, 1+len(run.items))
			require.Equal(t, renderJSONLHeader(t, r), lines[0]+"\n")
			requireRecordLines(t, lines[1:], run.items)
			requireCanonicalLines(t, data, opts, lines[1:], run.items)
			requireSameResultAs(t, run.res, res, false)

			return
		}
		// A bytes.Reader never fails, and ctx is never cancelled, so only a budget fails the export.
		require.ErrorIs(t, err, ErrReadLimit)
		if bootstrapLimit {
			require.Empty(t, lines, "nothing is written for a footer or walk budget")
			return
		}
		require.GreaterOrEqual(t, blockLimit, 0, "a block over MaxBlockLen")
		limitBlock := run.res.Incomplete[blockLimit].Block
		require.NotEmpty(t, lines)
		require.Equal(t, renderJSONLHeader(t, r), lines[0]+"\n")
		before := slices.DeleteFunc(slices.Clone(run.items), func(it iterItem) bool { return it.block >= limitBlock })
		requireRecordLines(t, lines[1:], before)
		requireCanonicalLines(t, data, opts, lines[1:], before)
	})
}
