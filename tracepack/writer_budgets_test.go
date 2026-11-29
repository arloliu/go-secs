package tracepack

import (
	"bytes"
	"context"
	"io"
	"math"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arloliu/go-secs/tracepack/internal/format"
)

// budgetPack is a pack written for the budget tests, with the Writer that closed it.
type budgetPack struct {
	w    *Writer
	file []byte
}

// writeBudgetPack writes recs into a new pack configured by c and closes it.
func writeBudgetPack(t *testing.T, c readerPackConfig, recs []Record) budgetPack {
	t.Helper()

	meta := readerTestMeta()
	if len(recs) > 0 {
		meta.SeqStart = recs[0].Seq
	}
	var buf bytes.Buffer
	w, err := NewWriter(&buf, WriterOptions{
		Meta: meta, Facts: PackFacts{AnyClassified: true},
		Uncompressed: c.codec == CodecNone, BlockThreshold: c.threshold, SkipValidation: !c.validate,
		allowScopeBreach: true,
	})
	require.NoError(t, err)
	for i := range recs {
		require.NoError(t, w.Append(&recs[i]))
	}
	_, err = w.Close()
	require.NoError(t, err)

	return budgetPack{w: w, file: buf.Bytes()}
}

// readsWhole reports whether a Reader opened on file with opts reads the whole pack:
// Open succeeds and uses the footer, and no block read is over the block budget.
// Every way it does not must be a read limit.
func readsWhole(t *testing.T, file []byte, opts ReaderOptions) bool {
	t.Helper()

	r, err := Open(t.Context(), bytes.NewReader(file), int64(len(file)), opts)
	if err != nil {
		require.ErrorIs(t, err, ErrReadLimit)
		return false
	}
	if err := r.Header().FooterErr; err != nil {
		require.ErrorIs(t, err, ErrReadLimit)
		return false
	}
	res, err := r.Iterate(t.Context(), Query{}, func(*Item) error { return nil })
	require.NoError(t, err)
	for _, d := range res.Incomplete {
		require.Equal(t, IncompleteReasonLimit, d.Reason, "a defect other than a read limit: %v", d.Err)
		return false
	}

	return true
}

// budgetPacks returns the packs the budget tests check: several blocks under each codec,
// incompressible and compressible ones, with and without the Writer's block validation, and a pack without a block.
func budgetPacks(t *testing.T) map[string]budgetPack {
	t.Helper()

	recs := func() []Record {
		r := hourRecords(2, 3)
		for i := range r {
			r[i].Seq = uint64(i)
		}
		r = append(r, randomDataRecord(6, blockTestHour+2*hourNs, 6000), textDataRecord(7, blockTestHour+2*hourNs+1, 9000))

		return r
	}

	return map[string]budgetPack{
		"zstd":           writeBudgetPack(t, readerPackConfig{codec: CodecZstd, threshold: 4096, validate: true}, recs()),
		"zstd unchecked": writeBudgetPack(t, readerPackConfig{codec: CodecZstd, threshold: 4096}, recs()),
		"none":           writeBudgetPack(t, readerPackConfig{codec: CodecNone, threshold: 4096, validate: true}, recs()),
		"no block":       writeBudgetPack(t, readerPackConfig{codec: CodecZstd, validate: true}, nil),
	}
}

// budgetLengths returns the lengths of file the reader budgets bound, each with the field that bounds it:
// the pack metadata, the footer on disk and decoded, and the largest block body and uncompressed_len, when there is a block.
func budgetLengths(t *testing.T, file []byte) map[string]int64 {
	t.Helper()

	r := mustOpen(t, file, ReaderOptions{})
	tr := layoutOf(t, file).tr
	out := map[string]int64{
		"MaxPackMetadataLen pack metadata": int64(r.hdr.PackMetadataLen),
		"MaxFooterLen footer_len":          int64(tr.FooterLen),
		"MaxFooterLen decoded":             int64(tr.FooterUncompressedLen),
	}
	for _, b := range r.Blocks() {
		out["MaxBlockLen body_len"] = max(out["MaxBlockLen body_len"], int64(b.OnDiskLen)-format.EnvelopeLen)
		out["MaxBlockLen uncompressed_len"] = max(out["MaxBlockLen uncompressed_len"], int64(b.UncompressedLen))
	}

	return out
}

// withBudget returns ReaderOptions whose field, named by the first word of name, is n.
func withBudget(name string, n int64) ReaderOptions {
	switch {
	case len(name) >= 18 && name[:18] == "MaxPackMetadataLen":
		return ReaderOptions{MaxPackMetadataLen: n}
	case len(name) >= 12 && name[:12] == "MaxFooterLen":
		return ReaderOptions{MaxFooterLen: n}
	default:
		return ReaderOptions{MaxBlockLen: n}
	}
}

// CheckBudgets is nil exactly when a Reader with the same options reads the whole pack,
// at each length one byte under, at and one byte over its budget, with the defaults and with every pack shape.
func TestCheckBudgetsAgreesWithOpen(t *testing.T) {
	t.Parallel()

	for name, p := range budgetPacks(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, p.w.CheckBudgets(ReaderOptions{}))
			require.True(t, readsWhole(t, p.file, ReaderOptions{}))
			for field, n := range budgetLengths(t, p.file) {
				for _, limit := range []int64{n - 1, n, n + 1} {
					if limit < 1 {
						continue
					}
					opts := withBudget(field, limit)
					err := p.w.CheckBudgets(opts)
					whole := readsWhole(t, p.file, opts)
					require.Equal(t, whole, err == nil, "%s at %d of %d: %v", field, limit, n, err)
					if err != nil {
						require.ErrorIs(t, err, ErrReadLimit)
						require.NotErrorIs(t, err, ErrRefused)
					}
				}
			}
		})
	}
}

// CheckBudgets reports the first length over its budget in file order, naming the length and the limit.
func TestCheckBudgetsOrder(t *testing.T) {
	t.Parallel()

	p := budgetPacks(t)["zstd"]
	l := budgetLengths(t, p.file)
	meta, onDisk, decoded := l["MaxPackMetadataLen pack metadata"], l["MaxFooterLen footer_len"], l["MaxFooterLen decoded"]
	require.Less(t, onDisk, decoded, "zstd stores the footer shorter than it decodes")
	blocks := mustOpen(t, p.file, ReaderOptions{}).Blocks()

	// The first block body over the limit, in file order, and the first block whose uncompressed_len is over it.
	firstOver := func(limit int64, body bool) int {
		for i, b := range blocks {
			if body && int64(b.OnDiskLen)-format.EnvelopeLen > limit || !body && int64(b.UncompressedLen) > limit {
				return i
			}
		}

		return -1
	}
	var random, text int
	for i, b := range blocks {
		if b.OnDiskLen-format.EnvelopeLen > b.UncompressedLen {
			random = i
		}
		if b.UncompressedLen > 2*(b.OnDiskLen-format.EnvelopeLen) {
			text = i
		}
	}
	randomBody := int64(blocks[random].OnDiskLen) - format.EnvelopeLen
	textUncompressed := int64(blocks[text].UncompressedLen)

	tests := []struct {
		name string
		opts ReaderOptions
		want string
	}{
		{"metadata first", ReaderOptions{MaxPackMetadataLen: meta - 1, MaxFooterLen: 1, MaxBlockLen: 1},
			"pack metadata at offset 80: " + strconv.FormatInt(meta, 10) + " bytes exceed MaxPackMetadataLen " + strconv.FormatInt(meta-1, 10)},
		{"footer on disk before blocks", ReaderOptions{MaxFooterLen: onDisk - 1, MaxBlockLen: 1},
			"footer_len " + strconv.FormatInt(onDisk, 10) + " exceeds MaxFooterLen " + strconv.FormatInt(onDisk-1, 10)},
		{"footer decoded", ReaderOptions{MaxFooterLen: onDisk},
			"footer_uncompressed_len " + strconv.FormatInt(decoded, 10) + " exceeds MaxFooterLen " + strconv.FormatInt(onDisk, 10)},
		{"a block body", ReaderOptions{MaxBlockLen: randomBody - 1},
			"block " + strconv.Itoa(firstOver(randomBody-1, true)) + " at offset"},
		{"a block's uncompressed_len", ReaderOptions{MaxBlockLen: textUncompressed - 1},
			"uncompressed_len " + strconv.FormatInt(textUncompressed, 10) + " exceeds MaxBlockLen"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := p.w.CheckBudgets(tt.opts)
			require.ErrorIs(t, err, ErrReadLimit)
			require.ErrorContains(t, err, tt.want)
			require.False(t, readsWhole(t, p.file, tt.opts))
		})
	}

	// A body over the limit is reported before its own uncompressed_len, block by block in file order.
	err := p.w.CheckBudgets(ReaderOptions{MaxBlockLen: 1})
	require.ErrorContains(t, err, "block 0 at offset "+strconv.FormatUint(blocks[0].Offset, 10)+": body_len")
}

// A negative option is refused as Open refuses it.
func TestCheckBudgetsNegativeOptions(t *testing.T) {
	t.Parallel()

	p := budgetPacks(t)["zstd"]
	for _, f := range (ReaderOptions{}).budgets() {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()

			opts := negativeReaderOption(f.name)
			err := p.w.CheckBudgets(opts)
			require.ErrorIs(t, err, ErrInvalidArgument)
			require.ErrorContains(t, err, f.name)
			require.NotErrorIs(t, err, ErrRefused)
			_, openErr := Open(t.Context(), bytes.NewReader(p.file), int64(len(p.file)), opts)
			require.ErrorIs(t, openErr, ErrInvalidArgument)
		})
	}
}

// negativeReaderOption returns ReaderOptions with the field name at -1.
func negativeReaderOption(name string) ReaderOptions {
	var o ReaderOptions
	switch name {
	case "WholeReadThreshold":
		o.WholeReadThreshold = -1
	case "HeadWindow":
		o.HeadWindow = -1
	case "TailWindow":
		o.TailWindow = -1
	case "MaxPackMetadataLen":
		o.MaxPackMetadataLen = -1
	case "MaxFooterLen":
		o.MaxFooterLen = -1
	case "MaxBlockLen":
		o.MaxBlockLen = -1
	case "MaxWalkedBlocks":
		o.MaxWalkedBlocks = -1
	default:
		panic("unknown option " + name)
	}

	return o
}

// CheckBudgets answers only after a Close that completed:
// ErrNotFinalized before it and ErrWriterFailed on a failed Writer, never marked ErrRefused.
func TestCheckBudgetsWriterStates(t *testing.T) {
	t.Parallel()

	newWriter := func(t *testing.T, out io.Writer, opts WriterOptions) *Writer {
		t.Helper()

		if opts.Meta == nil {
			opts.Meta = repairTestMeta()
		}
		w, err := NewWriter(out, opts)
		require.NoError(t, err)

		return w
	}
	rec := func(seq uint64) *Record {
		r := testDataRecord(seq, blockTestHour+int64(seq), 1)
		return &r
	}

	t.Run("before Close", func(t *testing.T) {
		t.Parallel()

		w := newWriter(t, &bytes.Buffer{}, WriterOptions{})
		require.ErrorIs(t, w.CheckBudgets(ReaderOptions{}), ErrNotFinalized)
		require.NoError(t, w.Append(rec(0)))
		require.NoError(t, w.Flush())
		err := w.CheckBudgets(ReaderOptions{})
		require.ErrorIs(t, err, ErrNotFinalized)
		require.NotErrorIs(t, err, ErrRefused)
	})
	t.Run("a failed write", func(t *testing.T) {
		t.Parallel()

		out := &failAfterWriter{limit: math.MaxInt}
		w := newWriter(t, out, WriterOptions{})
		out.limit = out.buf.Len() + 10
		require.NoError(t, w.Append(rec(0)))
		require.Error(t, w.Flush())
		err := w.CheckBudgets(ReaderOptions{})
		require.ErrorIs(t, err, ErrWriterFailed)
		require.ErrorIs(t, err, errTestWrite)
		require.NotErrorIs(t, err, ErrRefused)
	})
	t.Run("a failed finalize", func(t *testing.T) {
		t.Parallel()

		// The header promises a redacted record that no record carries, so Close refuses to finalize.
		w := newWriter(t, &bytes.Buffer{}, WriterOptions{Meta: extractMinorMeta(0), Facts: PackFacts{AnyRedacted: true}})
		require.NoError(t, w.Append(rec(0)))
		_, err := w.Close()
		require.ErrorIs(t, err, ErrMetadataCommitment)
		err = w.CheckBudgets(ReaderOptions{})
		require.ErrorIs(t, err, ErrWriterFailed)
		require.ErrorIs(t, err, ErrMetadataCommitment)
		require.NotErrorIs(t, err, ErrRefused)
	})
	t.Run("a failed trailer sync", func(t *testing.T) {
		t.Parallel()

		// The block's sync is the first; the trailer's, the second, fails.
		w := newWriter(t, &bytes.Buffer{}, WriterOptions{Sync: &syncFailer{ok: 1}})
		require.NoError(t, w.Append(rec(0)))
		require.NoError(t, w.Flush())
		_, err := w.Close()
		require.ErrorIs(t, err, errTestSync)
		err = w.CheckBudgets(ReaderOptions{})
		require.ErrorIs(t, err, ErrWriterFailed)
		require.ErrorIs(t, err, errTestSync)
	})
	t.Run("a completed Close", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		w := newWriter(t, &buf, WriterOptions{})
		require.NoError(t, w.Append(rec(0)))
		_, err := w.Close()
		require.NoError(t, err)
		require.NoError(t, w.CheckBudgets(ReaderOptions{}))
		require.ErrorIs(t, w.Append(rec(1)), ErrClosed)
		require.NoError(t, w.CheckBudgets(ReaderOptions{}), "a call after Close leaves the answer")
	})
}

// A pack whose blocks were copied raw, as Merge and WriteClose copy them, is checked by the summaries the copy kept.
func TestCheckBudgetsRawBlocks(t *testing.T) {
	t.Parallel()

	src := budgetPacks(t)["zstd"]
	r, blocks := readSourceBlocks(t, src.file)
	opts := copyOptions(r, blocks, CodecZstd)
	var out bytes.Buffer
	w, err := startWriter(&out, opts)
	require.NoError(t, err)
	for i := range blocks {
		require.NoError(t, w.appendBlock(blocks[i].raw, &blocks[i].sum, nil))
	}
	_, err = w.Close()
	require.NoError(t, err)

	for field, n := range budgetLengths(t, out.Bytes()) {
		if field[:11] != "MaxBlockLen" {
			continue
		}
		for _, limit := range []int64{n - 1, n} {
			o := withBudget(field, limit)
			require.Equal(t, readsWhole(t, out.Bytes(), o), w.CheckBudgets(o) == nil, "%s at %d of %d", field, limit, n)
		}
	}
}

// FormatVersion returns the version Open reports for the pack, from NewWriter on, after Close and on a failed Writer.
func TestWriterFormatVersion(t *testing.T) {
	t.Parallel()

	encrypted := func() *PackMeta { m := repairTestMeta(); m.RedactionPolicy = encryptedPolicy(); return m }
	named := func() *PackMeta { m := repairTestMeta(); m.RecorderInstanceName = new("eqp"); return m }
	tests := []struct {
		name   string
		meta   *PackMeta
		forced uint16
		minor  uint16
	}{
		{"minor 0", repairTestMeta(), 0, 0},
		{"minor 1", encrypted(), 0, 1},
		{"minor 2", named(), 0, 2},
		{"a merge's minor above the metadata's", repairTestMeta(), 2, 2},
		{"the metadata's minor above a merge's", named(), 1, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			w, err := startWriter(&buf, WriterOptions{Meta: tt.meta, formatMinor: tt.forced})
			require.NoError(t, err)
			major, minor := w.FormatVersion()
			assert.Equal(t, format.FormatMajor, major)
			assert.Equal(t, tt.minor, minor)
			_, err = w.Close()
			require.NoError(t, err)

			h := mustOpen(t, buf.Bytes(), ReaderOptions{}).Header()
			major, minor = w.FormatVersion()
			assert.Equal(t, h.FormatMajor, major)
			assert.Equal(t, h.FormatMinor, minor)
		})
	}

	t.Run("a failed Writer", func(t *testing.T) {
		t.Parallel()

		out := &failAfterWriter{limit: math.MaxInt}
		w, err := NewWriter(out, WriterOptions{Meta: named()})
		require.NoError(t, err)
		out.limit = out.buf.Len() + 10
		r := testDataRecord(0, blockTestHour, 1)
		require.NoError(t, w.Append(&r))
		_, err = w.Close()
		require.Error(t, err)
		major, minor := w.FormatVersion()
		assert.Equal(t, [2]uint16{1, 2}, [2]uint16{major, minor})
	})
}

// The shared budget checks cap each limit where a length within it would not be addressable,
// which only a 32-bit int reaches.
func TestBudgetCapsAtTheIntRange(t *testing.T) {
	t.Parallel()

	small := strconv.IntSize == 32
	assert.Equal(t, small, metadataBudgetErr(math.MaxUint32, math.MaxInt64) != nil)
	assert.Equal(t, small, blockBudgetErr(math.MaxUint32, 1, math.MaxInt64) != nil)
	assert.Equal(t, small, blockBudgetErr(format.EnvelopeLen, math.MaxUint32, math.MaxInt64) != nil)
	assert.Equal(t, small, footerLenBudgetErr(80, 1<<40, math.MaxInt64) != nil)
	assert.Equal(t, small, footerDecodedBudgetErr(80, 1<<40, math.MaxInt64) != nil)
	require.ErrorIs(t, metadataBudgetErr(101, 100), ErrReadLimit)
	require.NoError(t, metadataBudgetErr(100, 100))
}

// Open's first round stays addressable whatever its sizing options:
// withDefaults lowers the windows and the whole-read threshold to half the int range,
// and a hint whose suffix read is not addressable is not used.
func TestFirstRoundSizingBounds(t *testing.T) {
	t.Parallel()

	o := ReaderOptions{WholeReadThreshold: math.MaxInt64, HeadWindow: math.MaxInt64, TailWindow: math.MaxInt64}.withDefaults()
	assert.Equal(t, int64(maxFirstRoundWindow), o.WholeReadThreshold)
	assert.Equal(t, int64(maxFirstRoundWindow), o.HeadWindow)
	assert.Equal(t, int64(maxFirstRoundWindow), o.TailWindow)
	assert.LessOrEqual(t, uint64(o.HeadWindow)+uint64(o.TailWindow), uint64(math.MaxInt), "a whole read within the two windows is addressable")

	const size = math.MaxInt64 / 2
	r := &Reader{size: size, opts: ReaderOptions{FooterOffset: format.FileHeaderLen, MaxFooterLen: math.MaxInt64}.withDefaults()}
	n := r.size - format.TrailerLen - format.FileHeaderLen
	assert.Equal(t, n <= math.MaxInt-format.TrailerLen, r.hintUsable())
}

// zeroReaderAt serves zeros for any read, an object of any claimed size that costs no memory.
type zeroReaderAt struct{}

func (zeroReaderAt) ReadAt(p []byte, _ int64) (int, error) {
	clear(p)
	return len(p), nil
}

// Where int is 32 bits, Open of an object over 2 GiB with sizing options beyond the int range fails as for any bad object,
// instead of panicking on a buffer it cannot make:
// a whole-read threshold above the object no longer reads it whole, and a hint whose suffix is too long is not used.
// Windows lowered to half the int range are memory the options ask for, so they are checked only by TestFirstRoundSizingBounds.
func TestOpenSizingBeyondTheIntRange(t *testing.T) {
	t.Parallel()

	if strconv.IntSize != 32 {
		t.Skip("only a 32-bit int can be exceeded by an object's size")
	}
	for _, opts := range []ReaderOptions{
		{WholeReadThreshold: math.MaxInt64},
		{FooterOffset: format.FileHeaderLen, MaxFooterLen: math.MaxInt64},
	} {
		_, err := Open(context.Background(), zeroReaderAt{}, 3<<30, opts)
		require.ErrorIs(t, err, ErrNotTracepack)
	}
}

// BenchmarkReopenFormat compares a flush that reopens its segment to read the format minor and check the readers' budgets
// with the Writer answering both, for a segment holding 100,000 redaction entries.
func BenchmarkReopenFormat(b *testing.B) {
	const n = 100_000
	seqs := make([]uint64, n)
	recs := make([]Record, n)
	for i := range n {
		seqs[i], recs[i] = uint64(i), redactedRecord(uint64(i))
	}
	var buf bytes.Buffer
	w, err := NewWriter(&buf, WriterOptions{Meta: maskedMeta(true, seqs...), Facts: PackFacts{AnyRedacted: true}})
	require.NoError(b, err)
	for i := range recs {
		require.NoError(b, w.Append(&recs[i]))
	}
	_, err = w.Close()
	require.NoError(b, err)
	file := buf.Bytes()

	b.Run("reopen", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			r, err := Open(b.Context(), bytes.NewReader(file), int64(len(file)), ReaderOptions{})
			if err != nil {
				b.Fatal(err)
			}
			if r.Header().FormatMinor != 1 {
				b.Fatal("minor")
			}
		}
	})
	b.Run("writer", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := w.CheckBudgets(ReaderOptions{}); err != nil {
				b.Fatal(err)
			}
			if _, minor := w.FormatVersion(); minor != 1 {
				b.Fatal("minor")
			}
		}
	})
}
