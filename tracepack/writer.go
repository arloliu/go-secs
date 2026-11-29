package tracepack

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	"github.com/arloliu/go-secs/tracepack/internal/codec"
	"github.com/arloliu/go-secs/tracepack/internal/format"
)

// DefaultBlockThreshold is the uncompressed block size at which a Writer closes a block
// when WriterOptions.BlockThreshold is zero: 4 MiB (the tracepack format specification §6).
const DefaultBlockThreshold = 4 << 20

// fileHeaderRedactionPresent is file header flag bit 0, redaction-present (the tracepack format specification §4).
const fileHeaderRedactionPresent uint32 = 1

// Sentinel errors returned by Writer.
// Each stands alone, belonging to no family; a writing call marks those its input determines with ErrRefused (see ErrRefused).
var (
	// ErrSeqOrder reports a record seq that is not above the previous record's,
	// a first record whose seq is not the pack's seq_start,
	// or a seq above the 2^63-1 limit of the tracepack format specification §2.
	// A writer never renumbers a seq it received (the tracepack format specification I-12),
	// so a caller holding an earlier record opens another Writer for it.
	//
	// From an append, of a Writer or a SegmentWriter, the record was not added and the writer is still usable;
	// from SegmentWriter.Close, which found no seq left for the stop boundary, the SegmentWriter has failed.
	ErrSeqOrder = errors.New("tracepack: record seq out of order")
	// ErrPayloadTooLarge reports a record payload too large for any block:
	// a block's uncompressed_len, 44 header bytes plus the payload for a record alone,
	// must not exceed 2^31-1 (the tracepack format specification §2).
	// From an append, of a Writer or a SegmentWriter, the record was not added and the writer is still usable.
	ErrPayloadTooLarge = errors.New("tracepack: record payload too large")
	// ErrFieldValidity reports a data or control record whose field_validity marks an HSMS header field
	// whose bytes its payload lacks, a writer defect every writer rejects when the record is appended
	// (the tracepack format specification §7.2).
	// The record was not added and the Writer is still usable.
	ErrFieldValidity = errors.New("tracepack: field_validity marks a field the payload lacks")
	// ErrMetadataCommitment reports a contradiction with what the pack metadata or the file header commits to,
	// wrapped in a *FieldError naming the commitment.
	//
	// Append returns it for a record the committed metadata cannot describe:
	// a classified decode_status in a pack without classifier ("classifier"),
	// an oversized record in a pack without max_frame_len ("max_frame_len"),
	// a quality.redacted record in a pack that is neither an extract nor masked at write ("pack_role")
	// or whose file header does not set redaction-present ("redaction-present"),
	// or a quality.unobserved record of a stream and function the pack's thinning does not declare ("thinning");
	// and, in a pack masked at write, a record whose Marking fails a check of the tracepack semantics specification §8
	// against the redaction entries naming it ("redaction"), also wrapping ErrRedactionDefect:
	// a record carrying quality.redacted that no entry names, a record an entry names that does not carry it,
	// or an entry that does not fit the record, such as a range outside its payload or a data record's entry without siv.
	// The record was not added and the Writer is still usable.
	//
	// NewWriter returns it when WriterOptions.Facts.AnyRedacted would set redaction-present
	// in a pack that is neither an extract nor masked at write ("redaction-present"),
	// and for pack metadata that breaks a writer rule of format 1.1 (the tracepack format specification §5):
	// a pack masked at write, one whose role is not extract and that carries redaction_policy,
	// whose policy lacks encryption_algorithm or encryption_key_id ("encryption_algorithm", "encryption_key_id"),
	// that does not carry exactly one classifier ("classifier") or carries more than one max_frame_len ("max_frame_len");
	// or an extract whose policy carries an encryption tag, or one of whose entries carries siv
	// ("encryption_algorithm", "encryption_key_id", "siv");
	// and, in a pack masked at write, for redaction entries a reader would report at bootstrap, also wrapping ErrRedactionDefect:
	// an entry failing a check on its own or out of order ("redaction"),
	// or entries without the redaction-present flag that opts.Facts.AnyRedacted sets ("redaction-present").
	// It writes nothing and returns no Writer.
	//
	// Close returns it when the file header set redaction-present but no written record carries quality.redacted ("redaction-present"),
	// and, in a pack masked at write, when a redaction entry names a seq no appended record carried ("redaction");
	// it writes neither footer nor trailer, and the Writer has failed.
	ErrMetadataCommitment = errors.New("tracepack: record contradicts the pack metadata")
	// ErrValidation reports that an encoded block failed the checks a validating Writer runs before writing it
	// (the tracepack format specification §12: the decoded body against I-2);
	// the block was not written and the Writer has failed.
	ErrValidation = errors.New("tracepack: block failed validation")
	// ErrWriterFailed reports a call on a Writer or a SegmentWriter that an earlier failure left unusable.
	// The error wraps the failure that caused it beside ErrWriterFailed,
	// so it also matches that failure's sentinels, such as ErrValidation or ErrPublishUncertain:
	// a caller tests ErrClosed and ErrWriterFailed before any sentinel of a record or of the sink.
	// It is never marked ErrRefused, since it reports the writer's prior state, not the call's input.
	//
	// A Writer fails on any failed write, short write included, sync, validation or block encoding,
	// and on any error of Close's finalize, a refusal included.
	// A failure before Close writes the footer leaves the pack unfinalized;
	// a failure of the footer-and-trailer write or of the sync after it may leave a finalized pack,
	// which the Writer still reports as failed, since it cannot vouch for it.
	// Either way the caller discards the output and starts a new pack.
	// A SegmentWriter fails as SegmentWriter describes; the segments it committed before stay published.
	ErrWriterFailed = errors.New("tracepack: writer failed")
	// ErrClosed reports a call on a Writer or a SegmentWriter after a Close that completed without error:
	// the output is complete and kept, a finalized pack or the committed segments.
	// It is never marked ErrRefused.
	ErrClosed = errors.New("tracepack: writer closed")
	// ErrScopeBreach reports a pack period or a record outside the one scope a pack holds
	// (the tracepack storage specification §2): every pack but an extract holds the records of one UTC hour,
	// and its period lies inside that hour.
	//
	// NewWriter returns it for a pack that is not an extract whose period is empty or not inside one UTC hour;
	// it writes nothing and returns no Writer.
	// WriteClose returns it for a Trigger outside the UTC hour of the period, writing nothing.
	// From NewWriter and WriteClose it also wraps ErrInvalidArgument, the period or the trigger being an option.
	//
	// Append returns it for a record whose ts_utc_ns lies in another UTC hour than the period of a pack that is not an extract;
	// a record of the period's hour outside the period is accepted, since a clock step within the hour puts it there
	// (the tracepack storage specification §4, Merge).
	// The record was not added and the Writer is still usable.
	ErrScopeBreach = errors.New("tracepack: record outside its pack's scope")
	// ErrRefused marks an error that the call's own arguments or options, or the records written, determine,
	// so the same sequence of calls with the same input fails the same way.
	// ErrValidation, for one, is determined by every record of the block it closed, not only the call's own record.
	// It is added beside the error's own sentinel, such as ErrSeqOrder or ErrValidation, and does not change the error's text;
	// it says nothing about whether the Writer is still usable, which the sentinel beside it says.
	//
	// The writing calls add it: NewWriter, Writer.Append, Writer.Flush and Writer.Close, WriteClose,
	// NewSegmentWriter, and SegmentWriter's Append, AppendFrame, AppendEvent, Tick, Rotate and Close.
	// They add it to an error wrapping ErrSeqOrder, ErrPayloadTooLarge, ErrFieldValidity, ErrMetadataCommitment,
	// ErrValidation, ErrScopeBreach, ErrInvalidRecord, ErrRequiredTag, ErrFieldValue, ErrFieldLength,
	// ErrAnnotationText or ErrReservedTag, and to an invalid argument or option, which wraps ErrInvalidArgument,
	// such as a nil WriterOptions.Meta, or a value of the pack metadata or of an AppendEvent event that the encoding refuses;
	// and to an error for a format limit the records written reach, such as a block's F-3 entry list too long for the footer's u32 summary_len,
	// which does not wrap ErrInvalidArgument, since the call has no argument that caused it.
	//
	// It is never added to an error of Merge, of ctx, or of the writer's prior state (ErrWriterFailed, ErrClosed),
	// nor to an error of the destination, a Syncer, a SegmentSink or a SegmentFile,
	// nor to an error that holds one of those beside a refusal.
	// An error from the caller's own io.Writer, Syncer, SegmentSink or SegmentFile is returned wrapped, its chain intact,
	// with no marker added, so one that wraps ErrRefused itself still matches it.
	// An unmarked error other than ErrWriterFailed and ErrClosed, which a caller tests first, may be transient:
	// a caller that retries a failed write retries it, with a new writer once the old one failed.
	ErrRefused = errors.New("tracepack: refused for the call's input")
)

// Syncer flushes written bytes to stable storage, such as *os.File.
//
// A Writer's output and its durability operation are separate capabilities (the tracepack format specification §12):
// a Writer without a Syncer makes no durability promise.
type Syncer interface {
	Sync() error
}

// WriterOptions configures NewWriter.
type WriterOptions struct {
	// Meta is the pack metadata written at the start of the pack; required.
	// NewWriter copies it and does not modify it; the Writer sets seq_start from NextSeq when AssignSeq is set.
	// Unless the pack is an extract, its period is not empty and lies inside one UTC hour, the hour of every record (see ErrScopeBreach).
	Meta *PackMeta
	// Facts are the facts about the pack's records and scope that Meta is validated against.
	// Facts.AnyRedacted also sets the file header's redaction-present flag,
	// without which Append rejects a record carrying quality.redacted;
	// only an extract and a pack masked at write may set it (see ErrMetadataCommitment).
	Facts PackFacts
	// Uncompressed writes the block bodies and the footer with CodecNone;
	// otherwise they are written with CodecZstd, as the tracepack format specification §2 recommends.
	Uncompressed bool
	// CompressionLevel is the zstd level of the block bodies and the footer; the zero value is CompressionDefault.
	// It has no effect with Uncompressed, but an undefined value fails NewWriter either way.
	CompressionLevel CompressionLevel
	// BlockThreshold is the uncompressed block size, in bytes, at which a block is closed;
	// zero means DefaultBlockThreshold, and a negative value or one above 2^31-1 is refused.
	// A block never exceeds it, except a block holding a single record larger than it.
	BlockThreshold int
	// SkipValidation turns off the check a Writer runs on every encoded block before writing it:
	// by default it decodes the block and checks it against I-2
	// (the tracepack format specification §12, which recommends it).
	// The check commits nothing to the pack metadata, since a reader checks every block it reads.
	SkipValidation bool
	// Sync, when set, is called after every block is written and after the trailer.
	Sync Syncer
	// AssignSeq makes the Writer assign each record's seq, starting from NextSeq;
	// otherwise the caller sets Record.Seq, starting at Meta.SeqStart and strictly increasing, with gaps allowed.
	AssignSeq bool
	// NextSeq is the first seq the Writer assigns when AssignSeq is set.
	NextSeq uint64
	// PackID identifies the pack file; the zero UUID makes NewWriter generate a UUIDv7.
	PackID UUID
	// CaptureID identifies the capture; the zero UUID makes NewWriter generate a UUIDv7.
	// A capture that rolls into several packs passes the same CaptureID to each Writer.
	CaptureID UUID
	// Now returns the time NewWriter stamps the file header's writer_start_utc_ns with,
	// and the time part of a pack_id or capture_id it generates as a UUIDv7;
	// nil means time.Now.
	// A supplied PackID or CaptureID is written as it is.
	Now func() time.Time
	// DetectClockSteps makes the Writer apply the clock anchor rule of the tracepack semantics specification §4 to every record with MonoPresent set.
	// The anchor starts at (Meta.CaptureOriginUTCNs, 0);
	// when a record's drift (TSUTCNs − anchor wall) − (MonoNs − anchor mono) exceeds Meta.ClockStepToleranceNs in magnitude,
	// the Writer closes and writes the open block, writes a clock-step transport event whose clock_step_ns is the drift,
	// with the record's timestamps and epoch, alone in a block of its own,
	// and takes it as the new anchor before it appends the record.
	// A clock-step event with mono that the caller appends is not checked:
	// the Writer closes the block holding it, so it is written and synced, and then takes it as the anchor.
	// It requires a capture-clock pack and AssignSeq, since the event takes the seq before the record's.
	// Without it the Writer stores what it receives, including a producer's clock-step events.
	DetectClockSteps bool

	// anchor, when set with DetectClockSteps, is the clock anchor the Writer starts from in place of (Meta.CaptureOriginUTCNs, 0),
	// so a capture written as several packs carries its anchor from one pack to the next.
	anchor *clockAnchor
	// allowScopeBreach turns off the scope checks that return ErrScopeBreach,
	// so a test can write the out-of-scope packs a merge or a reader must handle.
	allowScopeBreach bool
	// formatMinor, which only a merge sets, is the smallest format_minor the Writer writes:
	// the largest minor of the merge's inputs, so a minor-1 input without a format 1.1 feature merges to minor 1
	// (the tracepack format specification §14).
	// The Writer writes the larger of it and the minor its own metadata needs, so a feature is never written under minor 0.
	formatMinor uint16
	// scratch, set only by tests, is the pool the Writer takes its buffers from and gives them back to; nil means defaultWriterScratch.
	scratch scratchPool[writerScratch]
}

// clockAnchor is the clock anchor of the tracepack semantics specification §4:
// the wall and monotonic times of the capture origin or of the last durable clock-step event.
type clockAnchor struct {
	wall int64
	mono int64
}

// packCommitments are what a pack's metadata and file header commit its records to:
// a classifier tag, a max_frame_len tag, the pack role and profile, the redaction-present flag
// and the streams and functions thinning declares.
type packCommitments struct {
	hasClassifier  bool
	hasMaxFrameLen bool
	packRole       PackRole
	// maskedAtWrite reports a pack of the masked-at-write profile (maskedAtWrite),
	// which, like an extract, may hold redacted records.
	maskedAtWrite    bool
	redactionPresent bool
	// thinned holds every stream and function the metadata's thinning declares.
	thinned map[SF]struct{}
}

// Writer writes one tracepack file: the file header and pack metadata when it is created,
// then its records in blocks, and on Close the footer and the trailer (the tracepack format specification §12).
//
// Every pack but an extract holds one scope (the tracepack storage specification §2):
// the Writer refuses an empty period, a period across UTC hours and a record of another hour than the period's, with ErrScopeBreach.
//
// A Writer is not safe for concurrent use.
// Any failed write, sync, validation or block encoding, and any error of Close's finalize, a refusal included, leaves it failed:
// every later call returns an error wrapping ErrWriterFailed, and the caller discards the output (see ErrWriterFailed).
// An error the call's own input determines also wraps ErrRefused, which a later call's ErrWriterFailed does not.
type Writer struct {
	out       io.Writer
	packID    UUID
	captureID UUID
	syncer    Syncer
	codec     Codec
	level     CompressionLevel
	threshold int
	validate  bool
	assignSeq bool
	// scoped makes Append refuse a record whose UTC hour is not hour, the hour of the pack's period.
	scoped bool
	hour   int64
	// detectSteps enables the clock anchor rule, with tolerance and the anchor (anchorWall, anchorMono).
	detectSteps bool
	tolerance   uint64
	anchorWall  int64
	anchorMono  int64
	// The written pack metadata and file header commit every record appended to packCommitments.
	packCommitments
	// marking, in a pack masked at write, is the Marking every record appended is checked against; nil in any other pack.
	marking *appendMarking
	// seqStart is the pack's seq_start, which the first record's seq must equal.
	seqStart uint64
	// nextSeq is the smallest seq the next record may carry, and the seq AssignSeq gives it.
	nextSeq uint64
	// offset is the file offset of the next byte written.
	offset uint64
	block  blockBuilder
	// blocks summarizes every block written, in file order, for the footer.
	blocks []blockSummary
	// bodyBuf, encBuf and valBuf are reused across blocks.
	bodyBuf []byte
	encBuf  []byte
	valBuf  validateBuf
	// scratch is the pool the Writer's buffers came from, and sc the scratch that held them;
	// a successful Close gives them back through sc.
	scratch scratchPool[writerScratch]
	sc      *writerScratch
	// encodedHook, set only by tests, changes an encoded block body before it is validated and written.
	encodedHook func(enc []byte) []byte
	// maxF3ListLen is the longest F-3 entry list the footer's u32 summary_len can state;
	// tests lower it to reach the check.
	maxF3ListLen uint64
	// footerBudget, when not 0, bounds two values, each on its own.
	// The first is footerCounted, the sum of the appended blocks' footerCost:
	// the bytes each block adds to the decoded footer, its F-2 entry and F-3 list,
	// plus an estimate of the memory the Writer holds for the block until Close,
	// its kept summary with the summary's contents, its copy of a verbatim F-3 list, and the F-2 entry buildFooter builds for it.
	// appendBlock rejects a block that would take footerCounted past the budget, before it writes or keeps anything of it.
	// The second is the footer's length, decoded and on disk, as a reader's MaxFooterLen bounds both:
	// Close computes the decoded length from the footer's sections and checks it before it assembles the footer,
	// then checks the encoded length before it writes the footer.
	// Every error wraps ErrMergeLimit and leaves the Writer failed.
	// Close's other working memory is not counted on its own:
	// the F-3 section and the F-5 statistics it builds before the first check derive from what the blocks counted,
	// and the encoded footer, built after that check, is at most a few bytes longer than the decoded one.
	// Blocks closed by Append are not counted: a budget is set only by a merge, which appends every block with appendBlock.
	footerBudget  uint64
	footerCounted uint64
	// formatMinor is the format_minor of the file header NewWriter wrote.
	formatMinor uint16
	// metaLen is the pack metadata's length; footerAt, footerLen and footerDecodedLen are the footer's offset and lengths,
	// on disk and decoded, set by a Close that writes it: with the blocks' summaries, the lengths CheckBudgets checks.
	metaLen          uint32
	footerAt         uint64
	footerLen        uint64
	footerDecodedLen uint64
	closed           bool
	// failure is the error that left the Writer failed; nil while it is usable.
	failure error
}

// NewWriter validates the options, then writes the file header and the pack metadata to w
// (the tracepack format specification §4, §5 and §12 step 1).
//
// With opts.AssignSeq the pack metadata's seq_start is opts.NextSeq.
// A pack that is not an extract needs a period inside one UTC hour, its scope.
//
// The file header's format_minor is 2 when the pack holds a format 1.2 feature, recorder_instance_name or device;
// else 1 when it holds a format 1.1 feature, and 0 otherwise
// (the tracepack format specification §14).
// The format 1.1 features are
// a redaction entry in a pack whose role is not extract, a redaction_policy with the encryption tags,
// a redaction entry with siv, or a thinning entry.
// The pack metadata decides it, since every record that is a format 1.1 feature needs one of them:
// a redacted record outside an extract needs a pack masked at write, whose policy carries the encryption tags,
// and an unobserved record needs the thinning entry of its stream and function.
//
// A pack masked at write, one whose role is not extract and that carries redaction_policy
// (the tracepack storage specification §4, Masking), must carry both encryption tags, exactly one classifier,
// and at most one max_frame_len, and is written with given seqs only, without AssignSeq or DetectClockSteps,
// since its entries bind each record's seq before the Writer sees the record.
// Its redaction entries pass the checks a reader runs on them at bootstrap (the tracepack semantics specification §8),
// and the Writer checks the Marking of every record appended against them (see Append).
// An extract's policy carries no encryption tag, and none of its entries carries siv.
// A thinning entry whose stream is above 127 or whose function is above 255 is refused, since no record can match it.
//
// Parameters:
//   - w: the output; bytes are written in file order and never rewritten.
//   - opts: see WriterOptions.
//
// Returns:
//   - *Writer: the Writer, positioned after the pack metadata; nil on error.
//   - error: a *FieldError from PackMeta.Validate, an invalid option,
//     a *FieldError wrapping ErrFieldValue for pack_role repair or the retired pack_role 5,
//     or for a thinning entry outside the stream and function ranges,
//     a *FieldError wrapping ErrMetadataCommitment when opts.Facts.AnyRedacted is set in a pack that is neither an extract
//     nor masked at write, or when the metadata breaks a writer rule of format 1.1 (see ErrMetadataCommitment),
//     an error for AssignSeq in a pack masked at write,
//     an error wrapping ErrScopeBreach when the pack is not an extract and its period is empty or not inside one UTC hour,
//     an error wrapping ErrSeqOrder for a seq_start, or a NextSeq under AssignSeq, above 2^63-1,
//     an error wrapping a *FieldError naming the first value of opts.Meta the encoding refuses (see FieldError),
//     such as a string that is not valid UTF-8, a u64 above 2^63-1 or a malformed Unknown entry,
//     or the error of writing the header,
//     which is io.ErrShortWrite when w takes fewer bytes than it was given without reporting an error.
//     An error opts determines, every error above but the header write's, also wraps ErrInvalidArgument and ErrRefused.
func NewWriter(w io.Writer, opts WriterOptions) (*Writer, error) {
	var err error
	if opts.CaptureID, err = idOrNew(opts.CaptureID, opts.Now); err != nil {
		return nil, refuse(err)
	}

	wr, err := startWriter(w, opts)
	if err != nil {
		return nil, refuse(err)
	}

	return wr, nil
}

// startWriter does the work of NewWriter, but writes opts.CaptureID as given, the nil UUID included,
// so a pack written from another pack keeps that pack's capture exactly.
//
// Every error of checking or encoding opts is marked as the caller's argument (argument), so it matches ErrInvalidArgument:
// for NewWriter the options are its own, for WriteClose and NewSegmentWriter they derive from theirs,
// and Merge validates the pack metadata it derives from its inputs before it calls startWriter.
func startWriter(w io.Writer, opts WriterOptions) (*Writer, error) {
	if err := checkOptions(&opts); err != nil {
		return nil, argument(err)
	}

	meta := *opts.Meta
	if opts.AssignSeq {
		meta.SeqStart = opts.NextSeq
	}

	var err error
	if opts.PackID, err = idOrNew(opts.PackID, opts.Now); err != nil {
		return nil, err
	}

	// In a pack masked at write the Writer checks the Marking of its records (the tracepack semantics specification §8);
	// an extract keeps the rules of format 1.0.
	var am *appendMarking
	if maskedAtWrite(&meta) {
		if am, err = newAppendMarking(meta.RedactionPolicy, meta.Redaction, opts.Facts.AnyRedacted); err != nil {
			return nil, argument(err)
		}
	}

	head, minor, err := encodeHead(&meta, &opts)
	if err != nil {
		return nil, err
	}

	if _, err := writeFull(w, head); err != nil {
		return nil, wrapf("tracepack: write file header and pack metadata: %w", err)
	}

	threshold := opts.BlockThreshold
	if threshold == 0 {
		threshold = DefaultBlockThreshold
	}

	wr := &Writer{
		out:         w,
		packID:      opts.PackID,
		captureID:   opts.CaptureID,
		syncer:      opts.Sync,
		codec:       CodecZstd,
		threshold:   threshold,
		validate:    !opts.SkipValidation,
		assignSeq:   opts.AssignSeq,
		detectSteps: opts.DetectClockSteps,
		seqStart:    meta.SeqStart,
		nextSeq:     meta.SeqStart,
		offset:      uint64(len(head)),
		marking:     am,
		formatMinor: minor,
		metaLen:     uint32(len(head) - format.FileHeaderLen),

		maxF3ListLen: math.MaxUint32,

		packCommitments: packCommitments{
			hasClassifier:    len(meta.Classifiers) > 0,
			hasMaxFrameLen:   len(meta.MaxFrameLens) > 0,
			packRole:         meta.PackRole,
			maskedAtWrite:    maskedAtWrite(&meta),
			redactionPresent: opts.Facts.AnyRedacted,
			thinned:          thinnedSFs(meta.Thinning),
		},
	}
	wr.takeScratch(opts.scratch)
	wr.level = opts.CompressionLevel
	if opts.Uncompressed {
		wr.codec = CodecNone
	}
	if meta.PackRole != PackRoleExtract && !opts.allowScopeBreach {
		// checkOptions checked the period.
		wr.scoped, wr.hour = true, hourOf(meta.PeriodStart)
	}
	if opts.DetectClockSteps {
		// checkOptions made this a capture-clock pack, whose metadata carries both values.
		wr.tolerance = *meta.ClockStepToleranceNs
		wr.anchorWall = *meta.CaptureOriginUTCNs
		if opts.anchor != nil {
			wr.anchorWall, wr.anchorMono = opts.anchor.wall, opts.anchor.mono
		}
	}

	return wr, nil
}

// checkOptions rejects options NewWriter cannot honor; startWriter marks its error as the caller's argument (argument).
func checkOptions(opts *WriterOptions) error {
	if opts.Meta == nil {
		return errors.New("tracepack: WriterOptions.Meta is nil")
	}
	if err := checkCompressionLevel("WriterOptions", opts.CompressionLevel); err != nil {
		return err
	}
	if opts.BlockThreshold < 0 || int64(opts.BlockThreshold) > int64(format.MaxLen32) {
		return fmt.Errorf("tracepack: WriterOptions.BlockThreshold %d outside 0 to %d", opts.BlockThreshold, format.MaxLen32)
	}

	seqStart := opts.Meta.SeqStart
	if opts.AssignSeq {
		seqStart = opts.NextSeq
	}
	if seqStart > format.MaxU64 {
		return wrapf("tracepack: seq_start %d above %d: %w", seqStart, format.MaxU64, ErrSeqOrder)
	}

	if err := checkClockOptions(opts); err != nil {
		return err
	}

	// Readers still read a pack of role repair, but no writer makes a new one (the tracepack storage specification §2),
	// so the role is refused before the rules a repair pack's metadata would have to meet.
	if opts.Meta.PackRole == PackRoleRepair {
		return &FieldError{Field: "pack_role", Err: ErrFieldValue}
	}
	if err := opts.Meta.Validate(opts.Facts); err != nil {
		return err
	}
	if err := checkFormat11(opts); err != nil {
		return err
	}

	return checkPeriod(opts)
}

// maskedAtWrite reports whether m is the pack metadata of the masked-at-write profile of format 1.1:
// a pack whose role is not extract and that carries redaction_policy (the tracepack storage specification §4, Masking).
func maskedAtWrite(m *PackMeta) bool {
	return m.PackRole != PackRoleExtract && m.RedactionPolicy != nil
}

// hasSIV reports whether e carries siv, as MarshalBinary writes it.
func hasSIV(e RedactionEntry) bool {
	return e.HasSIV || len(e.SIV) > 0
}

// formatMinorOf returns the format_minor the pack metadata m needs (the tracepack format specification §14):
// 2 when it holds a format 1.2 feature (recorder_instance_name or device), else 1 when it holds a format 1.1 feature, else 0.
// The record features need a metadata feature the Writer checks for (see NewWriter), so m alone decides.
func formatMinorOf(m *PackMeta) uint16 {
	p := m.RedactionPolicy
	switch {
	case m.RecorderInstanceName != nil, m.Device != nil:
		return 2
	case m.PackRole != PackRoleExtract && len(m.Redaction) > 0,
		p != nil && (p.EncryptionAlgorithm != nil || p.EncryptionKeyID != nil),
		slices.ContainsFunc(m.Redaction, hasSIV),
		len(m.Thinning) > 0:
		return 1
	default:
		return 0
	}
}

// checkFormat11 rejects pack metadata that breaks a writer rule of format 1.1 (the tracepack format specification §5):
// a thinning entry no record can match, an extract carrying encryption, and the profile rules of a pack masked at write.
func checkFormat11(opts *WriterOptions) error {
	m := opts.Meta
	for _, t := range m.Thinning {
		if t.Stream > streamMask || t.Function > math.MaxUint8 {
			return &FieldError{Field: "thinning", Err: wrapf("stream %d, function %d: %w", t.Stream, t.Function, ErrFieldValue)}
		}
	}

	p := m.RedactionPolicy
	if m.PackRole == PackRoleExtract {
		// An extract's policy holds neither encryption tag, so no entry of an extract carries siv.
		switch {
		case p != nil && p.EncryptionAlgorithm != nil:
			return &FieldError{Field: "encryption_algorithm", Err: ErrMetadataCommitment}
		case p != nil && p.EncryptionKeyID != nil:
			return &FieldError{Field: "encryption_key_id", Err: ErrMetadataCommitment}
		case slices.ContainsFunc(m.Redaction, hasSIV):
			return &FieldError{Field: "siv", Err: ErrMetadataCommitment}
		}

		return nil
	}
	if p == nil {
		return nil
	}

	var field string
	switch {
	case p.EncryptionAlgorithm == nil:
		field = "encryption_algorithm"
	case p.EncryptionKeyID == nil:
		field = "encryption_key_id"
	case len(m.Classifiers) != 1:
		field = "classifier"
	case len(m.MaxFrameLens) > 1:
		field = "max_frame_len"
	case opts.AssignSeq:
		return errors.New("tracepack: WriterOptions.AssignSeq and DetectClockSteps in a pack masked at write, " +
			"whose redaction entries bind each record's seq before the Writer sees it")
	default:
		return nil
	}

	return &FieldError{Field: field, Err: ErrMetadataCommitment}
}

// thinnedSFs returns the set of the streams and functions thinning declares;
// checkFormat11 has checked that each fits a record's stream and function.
func thinnedSFs(thinning []Thinning) map[SF]struct{} {
	if len(thinning) == 0 {
		return nil
	}

	set := make(map[SF]struct{}, len(thinning))
	for _, t := range thinning {
		set[SF{Stream: uint8(t.Stream), Function: uint8(t.Function)}] = struct{}{}
	}

	return set
}

// checkPeriod refuses the period of a pack that is not an extract when it is empty or not inside one UTC hour,
// the pack's scope (the tracepack storage specification §2).
func checkPeriod(opts *WriterOptions) error {
	m := opts.Meta
	if m.PackRole == PackRoleExtract || opts.allowScopeBreach {
		return nil
	}
	if _, ok := periodHour(m.PeriodStart, m.PeriodEnd); !ok {
		return wrapf("tracepack: period [%d, %d) of a %s pack is empty or not inside one UTC hour: %w",
			m.PeriodStart, m.PeriodEnd, m.PackRole, ErrScopeBreach)
	}

	return nil
}

// checkClockOptions rejects DetectClockSteps where the Writer cannot apply the clock anchor rule.
// Validating the metadata of a capture-clock pack then guarantees capture_origin_utc_ns and clock_step_tolerance_ns.
func checkClockOptions(opts *WriterOptions) error {
	if !opts.DetectClockSteps {
		return nil
	}
	if !opts.AssignSeq {
		return errors.New("tracepack: WriterOptions.DetectClockSteps requires AssignSeq, so a clock-step record can take the seq before its record")
	}
	if opts.Meta.TimeSource != TimeSourceCaptureClock {
		return fmt.Errorf("tracepack: WriterOptions.DetectClockSteps requires time_source capture-clock, not %s", opts.Meta.TimeSource)
	}

	return nil
}

// encodeHead encodes the file header followed by meta, with the pack and capture ids of opts,
// and the format_minor meta needs, or opts.formatMinor when that is larger; it returns that format_minor too.
func encodeHead(meta *PackMeta, opts *WriterOptions) ([]byte, uint16, error) {
	metaBytes, err := meta.MarshalBinary()
	if err != nil {
		// The metadata is the caller's, so an encoding refusal of it is the caller's argument (refuse).
		return nil, 0, argument(err)
	}
	if uint64(len(metaBytes)) > math.MaxUint32 {
		return nil, 0, argument(fmt.Errorf("tracepack: pack metadata of %d bytes exceeds its u32 length field", len(metaBytes)))
	}

	h := format.FileHeader{
		FormatMajor:      format.FormatMajor,
		FormatMinor:      max(formatMinorOf(meta), opts.formatMinor),
		PackMetadataLen:  uint32(len(metaBytes)),
		PackMetadataCRC:  format.CRC(metaBytes),
		WriterStartUTCNs: clockOr(opts.Now)().UnixNano(),
		PackID:           format.UUID(opts.PackID),
		CaptureID:        format.UUID(opts.CaptureID),
	}
	if opts.Facts.AnyRedacted {
		// The flag is set only in an extract, and from format 1.1 in a pack masked at write
		// (the tracepack format specification §4).
		if meta.PackRole != PackRoleExtract && !maskedAtWrite(meta) {
			return nil, 0, argument(&FieldError{Field: "redaction-present", Err: ErrMetadataCommitment})
		}
		h.Flags |= fileHeaderRedactionPresent
	}

	head := format.AppendFileHeader(make([]byte, 0, format.FileHeaderLen+len(metaBytes)), &h)

	return append(head, metaBytes...), h.FormatMinor, nil
}

// writeFull writes b to w and returns what w reports it wrote;
// a write that takes fewer bytes than b without an error is io.ErrShortWrite,
// since the rest of b would otherwise be silently missing from the file.
// Every write to a Writer's destination or a segment's file goes through it,
// and it marks the error as the destination's (externalError).
func writeFull(w io.Writer, b []byte) (int, error) {
	n, err := w.Write(b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}

	return n, external(err)
}

// syncOut syncs s and marks its error as the Syncer's (externalError).
func syncOut(s Syncer) error {
	return external(s.Sync())
}

// clockOr returns now, or time.Now when now is nil.
func clockOr(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}

	return now
}

// idOrNew returns id, or a new UUIDv7 whose time part is now's when id is the nil UUID
// (the tracepack format specification §2 recommends UUIDv7 for pack_id and capture_id);
// a nil now means time.Now.
func idOrNew(id UUID, now func() time.Time) (UUID, error) {
	if !id.IsZero() {
		return id, nil
	}

	u, err := newUUIDv7(now)
	if err != nil {
		return UUID{}, wrapf("tracepack: generate UUIDv7: %w", err)
	}

	return UUID(u), nil
}

// newUUIDv7 returns a new UUIDv7 whose time part is now's, a nil now meaning time.Now.
// crypto/rand's Reader uses operating system calls documented never to fail, on all but Linux before 3.17,
// so the writing calls document no error of it;
// the error is still checked and marked external (externalError), so a failing Reader is an I/O failure, never a refusal.
func newUUIDv7(now func() time.Time) (format.UUID, error) {
	u, err := format.GenerateUUIDv7(clockOr(now), rand.Reader)

	return u, external(err)
}

// canonicalHeader builds the record header the Writer stores for r under seq,
// where ev is r's decoded transport-event payload, or nil:
// mono_ns is 0 unless MonoPresent,
// field_validity is 0 for a record that is neither data nor control,
// record_flags is derived from MonoPresent,
// quality.capture-boundary is derived, overriding r.Quality,
// and quality.correlation-incomplete is added for epoch 0.
// Retired and reserved bits of quality and field_validity are cleared,
// so the block summary's quality_union covers only stored bits;
// bit 7, unobserved, is kept, since Append refuses a record carrying it unless it is unobserved by design.
func canonicalHeader(r *Record, seq uint64, ev *TransportEvent) format.RecordHeader {
	h := format.RecordHeader{
		Seq:           seq,
		TSUTCNs:       r.TSUTCNs,
		Epoch:         r.Epoch,
		PayloadLen:    uint32(len(r.Payload)),
		TrailingBytes: r.TrailingBytes,
		Kind:          uint8(r.Kind),
		Dir:           uint8(r.Dir),
		Fidelity:      uint8(r.Fidelity),
		DecodeStatus:  uint8(r.DecodeStatus),
	}
	if r.hasHSMSFrame() {
		h.FieldValidity = uint8(r.FieldValidity & fieldValidityMask)
	}

	q := r.Quality & qualityMask &^ QualityCaptureBoundary
	if ev != nil && ev.Event == EventCaptureBoundary {
		q |= QualityCaptureBoundary
	}
	// Epoch 0 is unknown, which forces correlation-incomplete (the tracepack format specification I-7);
	// the bit has other causes too, so a caller's bit on another epoch is kept.
	if r.Epoch == 0 {
		q |= QualityCorrelationIncomplete
	}
	if r.MonoPresent {
		h.MonoNs = r.MonoNs
		h.RecordFlags = uint8(recordFlagMonoPresent)
	}
	h.Quality = uint16(q)

	return h
}

// subSat returns a − b, saturated to the int64 range.
func subSat(a, b int64) int64 {
	d := a - b
	// The difference overflows only when a and b differ in sign and d's sign differs from a's.
	if (a >= 0) != (b >= 0) && (d >= 0) != (a >= 0) {
		if a >= 0 {
			return math.MaxInt64
		}

		return math.MinInt64
	}

	return d
}

// magnitude returns |v|, which for math.MinInt64 only a uint64 holds.
func magnitude(v int64) uint64 {
	if v < 0 {
		return uint64(-(v + 1)) + 1
	}

	return uint64(v)
}

// isClockStep reports whether ev is a clock-step event.
func isClockStep(ev *TransportEvent) bool {
	return ev != nil && ev.Event == EventClockStep
}

// transportEventOf decodes r's payload when r is a transport-event record, for the block summary.
// A payload that does not decode contributes nothing to the summary.
func transportEventOf(r *Record) *TransportEvent {
	if r.Kind != KindTransportEvent {
		return nil
	}

	ev, err := parseTransportEvent(r.Payload)
	if err != nil {
		return nil
	}

	return ev
}

// decodeEvent returns transportEventOf(r), decoding r's payload once.
// With check it also returns an error wrapping ErrInvalidRecord, as eventPayloadError gives it,
// for a transport-event or annotation record whose payload does not decode (the tracepack format specification §8),
// with the decoder's own error, never ErrCorrupt, as checkEventPayload does.
func decodeEvent(r *Record, check bool) (*TransportEvent, error) {
	var (
		ev  *TransportEvent
		err error
	)
	switch {
	case !check:
		ev = transportEventOf(r)
	case r.Kind == KindTransportEvent:
		ev, err = parseTransportEvent(r.Payload)
	case r.Kind == KindAnnotation:
		_, err = parseAnnotation(r.Payload)
	default:
		// A record of another kind has no payload rule here.
	}
	if err != nil {
		return nil, eventPayloadError(r.Kind, err)
	}

	return ev, nil
}

// eventPayloadError returns the error with which a writer refuses a record of kind whose payload does not decode, err.
func eventPayloadError(kind Kind, err error) error {
	return wrapf("tracepack: %s record payload: %w: %w", kind, ErrInvalidRecord, err)
}

// checkPayload rejects r when no block can hold its payload,
// or when r is a data or control record whose field_validity marks a field its payload lacks
// (the tracepack format specification §7.2).
func checkPayload(r *Record) error {
	if len(r.Payload) > maxPayloadLen {
		return wrapf("tracepack: payload of %d bytes above %d: %w", len(r.Payload), maxPayloadLen, ErrPayloadTooLarge)
	}
	if r.hasHSMSFrame() {
		if beyond := r.FieldValidity & fieldValidityMask &^ capturedFields(len(r.Payload)); beyond != 0 {
			return wrapf("tracepack: field_validity marks %s, but the payload is %d bytes: %w", beyond, len(r.Payload), ErrFieldValidity)
		}
	}

	return nil
}

// clockDrift applies the clock anchor rule of the tracepack semantics specification §4 to r, whose decoded event is ev or nil,
// against anchor a and the tolerance:
// it reports whether r's drift exceeds the tolerance, and the drift.
// A record without mono, and a clock-step event, which becomes the anchor itself, are never a step.
func clockDrift(r *Record, ev *TransportEvent, a clockAnchor, tolerance uint64) (int64, bool) {
	if !r.MonoPresent || isClockStep(ev) {
		return 0, false
	}

	drift := subSat(subSat(r.TSUTCNs, a.wall), subSat(r.MonoNs, a.mono))

	return drift, magnitude(drift) > tolerance
}

// Append adds r to the pack.
//
// In a pack that is not an extract it rejects a record whose ts_utc_ns lies in another UTC hour than the period,
// and accepts one of the period's hour outside the period (see ErrScopeBreach).
// It closes the open block first when r's ts_utc_ns lies in another UTC hour than the block's records
// (the tracepack format specification I-13), which only an extract holds,
// or when r would push the block past the size threshold;
// a record larger than the threshold is written alone in its own block.
// With WriterOptions.AssignSeq, Append assigns the next seq and stores it in r.Seq;
// otherwise r.Seq must equal seq_start for the first record and exceed the previous seq after that.
// It rejects a data or control record whose field_validity marks a field its payload lacks;
// a clear bit over present bytes is kept, as a log conversion needs (the tracepack format specification §7.2).
// It rejects a transport-event or annotation record whose payload does not decode (the tracepack format specification §8),
// as UnmarshalTransportEvent and UnmarshalAnnotation decode it:
// a tag or enum value this package does not know is preserved, so a payload of a newer writer is accepted.
// A record carrying quality.unobserved must be a data record unobserved by design
// (the tracepack semantics specification §2):
// its stream and function available and declared in the pack metadata's thinning, its payload longer than 14 bytes,
// its message text zero-filled, its decode_status not-attempted, its trailing_bytes 0, and quality.redacted clear.
// In a pack masked at write, Append checks the Marking of r against the redaction entries naming its seq
// (the tracepack semantics specification §8), both ways:
// r carries quality.redacted exactly when an entry names it, it is a data record or an annotation,
// and each entry fits it, as a reader checks the record when it reads it;
// the entries are the ones NewWriter wrote, whatever the caller changed in its pack metadata since.
// Append copies r.Payload and does not modify any field of r other than Seq under AssignSeq:
// the header it stores is canonical as described on Record, whatever r holds.
// With WriterOptions.DetectClockSteps, a record whose drift exceeds the tolerance is preceded by a clock-step record,
// written with the seq before r's in a block of its own after the open block is closed;
// a clock-step event r with mono closes the block holding it and becomes the anchor once written.
// Closing a block writes it, and unless WriterOptions.SkipValidation is set checks it first,
// so Append may return the error of the block it closed.
//
// Returns:
//   - error: ErrPayloadTooLarge, ErrFieldValidity, ErrSeqOrder,
//     a *FieldError wrapping ErrMetadataCommitment, and also ErrRedactionDefect for a Marking that fails,
//     an error wrapping ErrInvalidRecord for a record carrying quality.unobserved whose own fields break the rule above,
//     or for a transport-event or annotation record whose payload does not decode, wrapping the decode error too,
//     or an error wrapping ErrScopeBreach, with r not added, no seq taken and the Writer still usable;
//     an error wrapping ErrValidation, an error encoding the block, or a write or sync error, after which the Writer has failed;
//     ErrWriterFailed, wrapping the failure, on a failed Writer, or ErrClosed on a closed one.
//     An error r, or a record before it in the block, determines also wraps ErrRefused.
func (w *Writer) Append(r *Record) error {
	return refuse(w.addRecord(r, true))
}

// addRecord does the work of Append, without adding ErrRefused (refuse).
// With checkEvent it refuses a transport-event or annotation record whose payload does not decode;
// without it, as for a SegmentWriter, which checked the record itself, it stores such a payload as received.
func (w *Writer) addRecord(r *Record, checkEvent bool) error {
	if err := w.usable(); err != nil {
		return err
	}

	ev, err := w.checkRecord(r, checkEvent)
	if err != nil {
		return err
	}
	if w.marking != nil {
		if err := w.marking.check(r); err != nil {
			return err
		}
	}
	if w.scoped && hourOf(r.TSUTCNs) != w.hour {
		return wrapf("tracepack: record at %d ns in UTC hour %d, the pack's period in hour %d: %w",
			r.TSUTCNs, hourOf(r.TSUTCNs), w.hour, ErrScopeBreach)
	}

	seq, err := w.seqFor(r)
	if err != nil {
		return err
	}

	if drift, step := w.clockStep(r, ev); step {
		if seq >= format.MaxU64 {
			return wrapf("tracepack: seq %d leaves no seq for the clock-step record before it: %w", seq, ErrSeqOrder)
		}
		if err := w.writeClockStep(r, seq, drift); err != nil {
			return err
		}
		seq++
	}

	recordLen := recordHeaderLen + len(r.Payload)
	if !w.block.empty() && (hourOf(r.TSUTCNs) != w.block.hour || exceedsLimit(w.block.size(), recordLen, w.threshold)) {
		if err := w.closeBlock(); err != nil {
			return err
		}
	}

	h := canonicalHeader(r, seq, ev)
	w.block.add(&h, r.Payload, ev)
	w.nextSeq = seq + 1
	if w.marking != nil {
		w.marking.carry(seq)
	}
	if w.assignSeq {
		r.Seq = seq
	}
	if w.detectSteps && r.MonoPresent && isClockStep(ev) {
		return w.adoptClockStep(r)
	}

	if w.block.size() >= w.threshold {
		return w.closeBlock()
	}

	return nil
}

// checkRecord checks r's payload against its kind and the pack's commitments,
// and returns r's decoded transport event, or nil, as decodeEvent does with checkEvent.
func (w *Writer) checkRecord(r *Record, checkEvent bool) (*TransportEvent, error) {
	if err := checkPayload(r); err != nil {
		return nil, err
	}
	if err := w.checkCommitments(r); err != nil {
		return nil, err
	}

	return decodeEvent(r, checkEvent)
}

// Flush closes the open block, writing it and, with a Syncer, syncing it; it does nothing when no record is pending.
//
// Returns:
//   - error: as for Append's block close, an error wrapping ErrValidation, an error encoding the block, or a write or sync error,
//     after which the Writer has failed; ErrWriterFailed, wrapping the failure, on a failed Writer, or ErrClosed on a closed one.
func (w *Writer) Flush() error {
	return refuse(w.flushBlock())
}

// flushBlock does the work of Flush, without adding ErrRefused (refuse).
func (w *Writer) flushBlock() error {
	if err := w.usable(); err != nil {
		return err
	}
	if w.block.empty() {
		return nil
	}

	return w.closeBlock()
}

// Continuation is what a finalized pack leaves its capture: the seq the capture's next pack starts at, if any.
//
// A capture's last seq is 2^63-1 (the tracepack format specification §2), which a consumer's close of a capture holds
// (the tracepack storage specification §4, Closing a capture left open):
// after a pack whose last record has it, no seq follows, and a capture never restarts at seq 0.
// The zero Continuation reports no continuation.
type Continuation struct {
	seq uint64
	ok  bool
}

// Next returns the seq the capture's next pack starts at.
//
// Returns:
//   - seq: the seq after the pack's last record, or its seq_start when it holds no record; 0 when ok is false.
//   - ok: false when no seq follows the pack's last record, so the capture has no next pack.
func (c Continuation) Next() (seq uint64, ok bool) {
	return c.seq, c.ok
}

// Close flushes the open block, then writes the footer and the trailer that finalize the pack,
// and with a Syncer syncs after the trailer (the tracepack format specification §10 to §12).
//
// The trailer is the commit: a failed Writer writes neither footer nor trailer, so its pack stays unfinalized;
// but an error from the footer-and-trailer write itself, or from the sync after it, may come after the trailer reached the output.
// Close does not close the underlying output.
//
// A pack whose last record has seq 2^63-1 closes successfully, and its Continuation reports no next pack.
// In a pack masked at write, Close refuses a redaction entry naming a seq no appended record carried.
//
// Returns:
//   - Continuation: where the capture continues in another pack: the seq after the pack's last record,
//     or its seq_start when it holds no record; no continuation after the last seq, and the zero Continuation on error.
//   - error: as for Flush, or the error of writing or syncing the footer and trailer, after which the Writer has failed;
//     an error, before the footer is written, for a block summary too long for the footer's u32 summary_len, marked ErrRefused;
//     a *FieldError wrapping ErrMetadataCommitment, also leaving the Writer failed and writing neither footer nor trailer,
//     when the file header set redaction-present but no written record carries quality.redacted ("redaction-present"),
//     or, in a pack masked at write, when a redaction entry names a seq no appended record carried ("redaction");
//     ErrWriterFailed, wrapping the failure, on a failed Writer, and ErrClosed when already closed.
//     An error the pack's records determine also wraps ErrRefused.
func (w *Writer) Close() (Continuation, error) {
	c, err := w.closePack()

	return c, refuse(err)
}

// closePack does the work of Close, without adding ErrRefused (refuse).
func (w *Writer) closePack() (Continuation, error) {
	if err := w.flushBlock(); err != nil {
		return Continuation{}, err
	}

	if err := w.finalize(); err != nil {
		w.failure = err
		return Continuation{}, err
	}

	w.closed = true
	w.giveScratch()
	if w.nextSeq > format.MaxU64 {
		return Continuation{}, nil
	}

	return Continuation{seq: w.nextSeq, ok: true}, nil
}

// PackID returns the pack_id written in the file header:
// WriterOptions.PackID, or the UUIDv7 NewWriter generated.
func (w *Writer) PackID() UUID {
	return w.packID
}

// CaptureID returns the capture_id written in the file header:
// WriterOptions.CaptureID, or the UUIDv7 NewWriter generated.
func (w *Writer) CaptureID() UUID {
	return w.captureID
}

// FormatVersion returns the format version NewWriter wrote in the file header:
// the pair Open reports for the pack as PackHeader.FormatMajor and PackHeader.FormatMinor.
// The pack metadata decides it before the first record, so FormatVersion is valid from NewWriter on,
// and on a Writer that failed or closed as well.
func (w *Writer) FormatVersion() (major, minor uint16) {
	return format.FormatMajor, w.formatMinor
}

// CheckBudgets reports whether a Reader opened with opts reads the whole pack w wrote, after a Close that completed without error:
// Open succeeds and uses the footer, and no block is over the block budget.
// So a writer learns what reading its pack back would find, without reading it: the Writer kept every length the budgets bound.
// A zero field of opts takes its default, and a negative one is refused, as Open takes and refuses them;
// WholeReadThreshold, HeadWindow, TailWindow and FooterOffset change only how Open reads, not what it accepts.
//
// Parameters:
//   - opts: the options of the readers the pack must suit.
//
// Returns:
//   - error: nil when every budget admits the pack.
//     Else an error wrapping ErrReadLimit for the first length over its budget, in file order,
//     whose text names the length and the limit:
//     the pack metadata over MaxPackMetadataLen, which fails Open;
//     the footer, on disk then decoded, over MaxFooterLen, which leaves Open reading the pack without it;
//     or a block's body, then its uncompressed_len, over MaxBlockLen, which a read reports as an incomplete block.
//     An error wrapping ErrInvalidArgument for a negative field of opts;
//     ErrNotFinalized before Close, and ErrWriterFailed, wrapping the failure, on a failed Writer.
//     None is marked ErrRefused.
func (w *Writer) CheckBudgets(opts ReaderOptions) error {
	if w.failure != nil {
		return wrapf("tracepack: check budgets: %w: %w", ErrWriterFailed, w.failure)
	}
	if !w.closed {
		return wrapf("tracepack: check budgets before Close: %w", ErrNotFinalized)
	}
	if msg := negativeOption("ReaderOptions", opts.budgets()...); msg != "" {
		return argument(errors.New("tracepack: " + msg))
	}

	o := opts.withDefaults()
	if err := metadataBudgetErr(w.metaLen, o.MaxPackMetadataLen); err != nil {
		return err
	}
	if err := footerLenBudgetErr(w.footerAt, w.footerLen, o.MaxFooterLen); err != nil {
		return err
	}
	if err := footerDecodedBudgetErr(w.footerAt, w.footerDecodedLen, o.MaxFooterLen); err != nil {
		return err
	}
	for i := range w.blocks {
		b := &w.blocks[i]
		if err := blockBudgetErr(b.onDiskLen, b.uncompressedLen, o.MaxBlockLen); err != nil {
			return wrapf("tracepack: block %d at offset %d: %w", i, b.offset, err)
		}
	}

	return nil
}

// anchor returns the clock anchor in force, which a Writer keeps after Close and after a failure,
// so the next pack of the capture can start from it.
// It is meaningful only with WriterOptions.DetectClockSteps.
func (w *Writer) anchor() clockAnchor {
	return clockAnchor{wall: w.anchorWall, mono: w.anchorMono}
}

// usable reports why w cannot take a call, if it cannot.
func (w *Writer) usable() error {
	if w.failure != nil {
		return wrapf("%w: %w", ErrWriterFailed, w.failure)
	}
	if w.closed {
		return ErrClosed
	}

	return nil
}

// seqFor returns the seq r is written under: the next assigned seq, or r.Seq checked against the order rules.
func (w *Writer) seqFor(r *Record) (uint64, error) {
	seq := w.nextSeq
	if !w.assignSeq {
		seq = r.Seq
	}

	if err := w.checkSeq(seq); err != nil {
		return 0, err
	}

	return seq, nil
}

// checkSeq checks seq, the seq of the next record written, against I-12:
// the pack's first seq is seq_start, every seq is above the last seq written, and none is above 2^63-1.
func (w *Writer) checkSeq(seq uint64) error {
	switch {
	case seq > format.MaxU64:
		return wrapf("tracepack: seq %d above %d: %w", seq, format.MaxU64, ErrSeqOrder)
	case len(w.blocks) == 0 && w.block.empty() && seq != w.seqStart:
		return wrapf("tracepack: first seq %d, seq_start is %d: %w", seq, w.seqStart, ErrSeqOrder)
	case seq < w.nextSeq:
		return wrapf("tracepack: seq %d after seq %d: %w", seq, w.nextSeq-1, ErrSeqOrder)
	}

	return nil
}

// clockStep applies the clock anchor rule of the tracepack semantics specification §4 to r against the anchor in force (clockDrift),
// when the Writer detects clock steps.
func (w *Writer) clockStep(r *Record, ev *TransportEvent) (int64, bool) {
	if !w.detectSteps {
		return 0, false
	}

	return clockDrift(r, ev, w.anchor(), w.tolerance)
}

// writeClockStep closes and writes the open block,
// then writes a clock-step transport event for r under seq, alone in its own block,
// so it is durable before r is appended (the tracepack semantics specification §4),
// and takes it as the new clock anchor.
// The event carries r's timestamps and epoch, and clock_step_ns = drift.
func (w *Writer) writeClockStep(r *Record, seq uint64, drift int64) error {
	if !w.block.empty() {
		if err := w.closeBlock(); err != nil {
			return err
		}
	}

	ev := &TransportEvent{Event: EventClockStep, ClockStepNs: &drift}
	payload, err := ev.MarshalBinary()
	if err != nil {
		return wrapf("tracepack: encode clock-step event: %w", err)
	}

	step := Record{
		TSUTCNs: r.TSUTCNs, MonoNs: r.MonoNs, MonoPresent: true, Epoch: r.Epoch,
		Kind: KindTransportEvent, Dir: DirLocal, Fidelity: FidelityNotApplicable, DecodeStatus: DecodeStatusNotApplicable,
		Payload: payload,
	}
	h := canonicalHeader(&step, seq, ev)
	w.block.add(&h, step.Payload, ev)
	w.nextSeq = seq + 1

	return w.adoptClockStep(&step)
}

// adoptClockStep closes the open block, which holds r, a clock-step event,
// and only once that block is written and synced takes r as the new clock anchor:
// the anchor moves only at a durable clock-step event (the tracepack semantics specification §4).
func (w *Writer) adoptClockStep(r *Record) error {
	if err := w.closeBlock(); err != nil {
		return err
	}

	w.anchorWall, w.anchorMono = r.TSUTCNs, r.MonoNs

	return nil
}

// closeBlock encodes the open block, validates it unless WriterOptions.SkipValidation is set,
// writes envelope and body, syncs, and records the block's summary.
// Any failure leaves the Writer failed, so no trailer can follow a block that was not written whole.
func (w *Writer) closeBlock() error {
	if err := w.writeBlock(); err != nil {
		w.failure = err
		return err
	}

	w.block.reset()

	return nil
}

// writeBlock does the work of closeBlock, returning its first error.
func (w *Writer) writeBlock() error {
	s := &w.block.summary
	w.bodyBuf = w.block.body(w.bodyBuf)
	uncompressedLen := len(w.bodyBuf)

	enc, c, err := encodeBlock(w.codec, w.level, w.encBuf, w.bodyBuf)
	if err != nil {
		return wrapf("tracepack: encode block: %w", err)
	}
	if c == CodecZstd {
		w.encBuf = enc
	}
	if w.encodedHook != nil {
		enc = w.encodedHook(enc)
	}

	if w.validate {
		if err := validateEncoded(c, &w.valBuf, enc, s, uncompressedLen); err != nil {
			return wrapf("%w: block of seq %d-%d: %w", ErrValidation, s.firstSeq, s.lastSeq, err)
		}
	}

	env := format.BlockEnvelope{
		Codec:           uint8(c),
		RecordHeaderLen: recordHeaderLen,
		BodyLen:         uint32(len(enc)),
		UncompressedLen: uint32(uncompressedLen),
		RecordCount:     s.recordCount,
		BodyCRC:         format.CRC(enc),
		FirstSeq:        s.firstSeq,
	}

	var envBuf [format.EnvelopeLen]byte
	if err := w.write(format.AppendBlockEnvelope(envBuf[:0], &env), "block"); err != nil {
		return err
	}
	if err := w.write(enc, "block"); err != nil {
		return err
	}

	return w.finishBlock(*s, &env)
}

// finishBlock syncs the block just written, whose envelope is env, and keeps s, the summary of its records,
// for the footer, placed as env and the block's position say, without its epoch index.
func (w *Writer) finishBlock(s blockSummary, env *format.BlockEnvelope) error {
	if w.syncer != nil {
		if err := syncOut(w.syncer); err != nil {
			return wrapf("tracepack: sync block: %w", err)
		}
	}

	onDiskLen := format.EnvelopeLen + uint64(env.BodyLen)
	s.offset = w.offset - onDiskLen
	s.onDiskLen = uint32(onDiskLen)
	s.uncompressedLen = env.UncompressedLen
	s.bodyCRC = env.BodyCRC
	s.recordHeaderLen = env.RecordHeaderLen
	s.epochIndex = nil
	w.blocks = append(w.blocks, s)

	return nil
}

// appendBlock writes raw, the envelope and on-disk body of a block a full read validated in another pack, byte for byte,
// and keeps a copy of s, the summary its records give (summaryOf), for the footer (the tracepack format specification §10).
// The block keeps its codec and record header length whatever the Writer's options.
// f3, when not empty, is the block's F-3 entry list as the other pack's footer stores it (rawF3),
// which the footer then holds byte for byte in place of the list built from s, while F-5 still aggregates s;
// the Writer keeps its own copy of f3, so f3 may alias a Reader's F-3 section and the caller may reuse it afterwards.
// A non-empty f3 must state the same summary as s;
// the caller checks it, as a full read checks a block against its footer (checkSummary).
// appendBlock does not parse f3, and a list that disagrees with s gives a footer whose F-5, the aggregate of s,
// is not the aggregate of its F-3 lists, so the footer fails the validation of the tracepack format specification §10.
//
// It requires no open block, and checks from s what Append checks of each record:
// I-12 (the pack's first seq is seq_start, every block's first seq is above the last seq written, no seq above 2^63-1),
// I-13 (the block's records lie in one UTC hour), and the commitments of the written pack metadata and file header.
// raw's envelope must agree with s on record_count and first_seq, and hold exactly the body that follows it.
// With a footer budget it then counts the block against the budget,
// and a block over it is an error wrapping ErrMergeLimit, returned before raw is written or s or f3 copied.
// Any error leaves the Writer failed.
func (w *Writer) appendBlock(raw []byte, s *blockSummary, f3 []byte) error {
	if err := w.usable(); err != nil {
		return err
	}

	if err := w.writeRawBlock(raw, s, f3); err != nil {
		w.failure = err
		return err
	}

	return nil
}

// writeRawBlock does the work of appendBlock, returning its first error.
func (w *Writer) writeRawBlock(raw []byte, s *blockSummary, f3 []byte) error {
	env, err := w.checkAppendBlock(raw, s)
	if err != nil {
		return err
	}
	if err := w.countFooter(s, f3); err != nil {
		return err
	}
	if err := w.write(raw, "block"); err != nil {
		return err
	}

	kept := s.clone()
	if len(f3) > 0 {
		kept.verbatimF3 = bytes.Clone(f3)
	}
	if err := w.finishBlock(kept, &env); err != nil {
		return err
	}
	w.nextSeq = s.lastSeq + 1
	if w.marking != nil {
		// Only the block's seq runs are carried: a seq in a gap between them names no record of the block.
		for _, r := range s.seqRanges {
			w.marking.carryRange(r.first, r.last)
		}
	}

	return nil
}

// countFooter counts the block of s, with the verbatim F-3 list f3 or none, against the footer budget when there is one:
// it adds the block's footerCost to footerCounted.
// A block that would take footerCounted past the budget is an error wrapping ErrMergeLimit, and is not counted.
func (w *Writer) countFooter(s *blockSummary, f3 []byte) error {
	if w.footerBudget == 0 {
		return nil
	}

	// footerCounted never passes footerBudget, so the subtraction cannot wrap.
	cost, left := footerCost(s, f3), w.footerBudget-w.footerCounted
	if cost > left {
		return wrapf("tracepack: block of seq %d-%d needs %d bytes of the footer budget of %d, %d are left: %w",
			s.firstSeq, s.lastSeq, cost, w.footerBudget, left, ErrMergeLimit)
	}
	w.footerCounted += cost

	return nil
}

// checkAppendBlock returns raw's envelope once raw and s pass the checks of appendBlock.
//
// Only Merge appends blocks: input blocks of a valid footer it checked against the archive's scope,
// and new blocks encodeRawBlock checked.
// So an error here, ErrSeqOrder and the commitment checks included, reports a defect of this package,
// not a fault of an input or an option, and Merge returns it as it is, adding neither ErrMergeInput nor ErrInvalidArgument.
func (w *Writer) checkAppendBlock(raw []byte, s *blockSummary) (format.BlockEnvelope, error) {
	if !w.block.empty() {
		return format.BlockEnvelope{}, errors.New("tracepack: append a block while a block is open")
	}
	env, err := format.UnmarshalBlockEnvelope(raw)
	if err != nil {
		return format.BlockEnvelope{}, wrapf("tracepack: append a block: %w", err)
	}
	switch {
	case uint64(len(raw)) != format.EnvelopeLen+uint64(env.BodyLen):
		return format.BlockEnvelope{}, fmt.Errorf("tracepack: block of %d bytes, its envelope states a %d-byte body", len(raw), env.BodyLen)
	case env.RecordCount != s.recordCount || env.FirstSeq != s.firstSeq:
		return format.BlockEnvelope{}, fmt.Errorf("tracepack: block envelope states %d records from seq %d, its summary %d from seq %d",
			env.RecordCount, env.FirstSeq, s.recordCount, s.firstSeq)
	}
	if err := w.checkSeq(s.firstSeq); err != nil {
		return format.BlockEnvelope{}, err
	}
	switch {
	case s.lastSeq > format.MaxU64:
		return format.BlockEnvelope{}, wrapf("tracepack: seq %d above %d: %w", s.lastSeq, format.MaxU64, ErrSeqOrder)
	case hourOf(s.tsMin) != hourOf(s.tsMax):
		return format.BlockEnvelope{}, fmt.Errorf("tracepack: block of seq %d-%d has records in more than one UTC hour", s.firstSeq, s.lastSeq)
	}

	if err := w.checkCommitmentFacts(s.commitmentFacts()); err != nil {
		return format.BlockEnvelope{}, err
	}

	return env, nil
}

// finalize writes the footer built from the written blocks, encoded with the Writer's codec and level,
// then the trailer, then syncs (the tracepack format specification §12 step 3).
// It writes nothing when the header set redaction-present but the pack's quality_union lacks quality.redacted:
// the flag promised a redacted record, so the pack cannot be finalized under it (the tracepack format specification §4).
func (w *Writer) finalize() error {
	if w.marking != nil {
		if err := w.marking.checkCarried(); err != nil {
			return err
		}
	}
	if uint64(len(w.blocks)) > math.MaxUint32 {
		// The records written determine the blocks, so it is a limit they reach, not an argument of the call.
		return recordLimit(fmt.Errorf("tracepack: %d blocks exceed the u32 block_count", len(w.blocks)))
	}

	footer, stats, err := buildFooter(w.blocks, w.maxF3ListLen, w.footerBudget)
	if err != nil {
		return err
	}
	if w.redactionPresent && !stats.qualityUnion.HasAny(QualityRedacted) {
		return &FieldError{Field: "redaction-present", Err: ErrMetadataCommitment}
	}

	enc, err := codec.EncodeLevel(uint8(w.codec), w.level.codecLevel(), nil, footer)
	if err != nil {
		return wrapf("tracepack: encode footer: %w", err)
	}
	// A reader's MaxFooterLen bounds the footer on disk as well as decoded,
	// and zstd stores an incompressible footer a few bytes longer than it is.
	if n := uint64(len(enc)); w.footerBudget != 0 && n > w.footerBudget {
		return wrapf("tracepack: footer of %d bytes on disk exceeds the budget of %d: %w", n, w.footerBudget, ErrMergeLimit)
	}

	tr := format.Trailer{
		FooterOffset:          w.offset,
		FooterLen:             uint64(len(enc)),
		FooterUncompressedLen: uint64(len(footer)),
		BlockCount:            uint32(len(w.blocks)),
		FooterCRC:             format.CRC(enc),
		RecordCount:           stats.recordCount,
		TrailerVersion:        format.TrailerVersion,
		FooterCodec:           uint8(w.codec),
	}
	if n := len(w.blocks); n > 0 {
		tr.LastSeq = w.blocks[n-1].lastSeq
	}
	w.footerAt, w.footerLen, w.footerDecodedLen = tr.FooterOffset, tr.FooterLen, tr.FooterUncompressedLen

	if err := w.write(format.AppendTrailer(enc, &tr), "footer and trailer"); err != nil {
		return err
	}
	if w.syncer != nil {
		if err := syncOut(w.syncer); err != nil {
			return wrapf("tracepack: sync trailer: %w", err)
		}
	}

	return nil
}

// write writes b, the named part of the file, in full and advances the file offset by what was written.
// A short write is an error, so the caller fails the Writer rather than write past a gap.
func (w *Writer) write(b []byte, what string) error {
	n, err := writeFull(w.out, b)
	w.offset += uint64(n)
	if err != nil {
		return wrapf("tracepack: write %s: %w", what, err)
	}

	return nil
}

// checkCommitments rejects r when the pack metadata and file header c describes cannot describe it
// (the tracepack format specification §4 and §5, the tracepack semantics specification §2 and §8).
func (c *packCommitments) checkCommitments(r *Record) error {
	if err := c.checkUnobserved(r); err != nil {
		return err
	}
	classified := r.DecodeStatus != DecodeStatusNotAttempted && r.DecodeStatus != DecodeStatusNotApplicable

	return c.checkCommitmentFacts(classified, r.DecodeStatus == DecodeStatusOversized, r.Quality.HasAny(QualityRedacted))
}

// checkUnobserved rejects r when it carries quality.unobserved but is not a data record unobserved by design
// (the tracepack semantics specification §2):
// an error wrapping ErrInvalidRecord when r's own fields break the rule,
// and a *FieldError wrapping ErrMetadataCommitment when the pack's thinning does not declare its stream and function.
func (c *packCommitments) checkUnobserved(r *Record) error {
	if !r.Quality.HasAny(QualityUnobserved) {
		return nil
	}

	h := r.HSMSHeader()
	var why string
	switch {
	case r.Kind != KindData:
		why = "a " + r.Kind.String() + " record"
	case len(r.Payload) <= fieldSystemBytesEnd:
		why = fmt.Sprintf("a payload of %d bytes, which holds no message text", len(r.Payload))
	case !h.Available.HasAny(FieldValidityStreamAndW) || !h.Available.HasAny(FieldValidityFunction):
		why = "its stream or function unavailable"
	case slices.ContainsFunc(r.Payload[fieldSystemBytesEnd:], func(b byte) bool { return b != 0 }):
		why = "a message text that is not zero-filled"
	case r.DecodeStatus != DecodeStatusNotAttempted:
		why = "decode_status " + r.DecodeStatus.String()
	case r.TrailingBytes != 0:
		why = fmt.Sprintf("%d trailing bytes", r.TrailingBytes)
	case r.Quality.HasAny(QualityRedacted):
		why = "quality.redacted, but an unobserved record is never masked"
	default:
		// r is unobserved by design; only its stream and function remain to check.
	}
	if why != "" {
		return wrapf("tracepack: unobserved record with %s: %w", why, ErrInvalidRecord)
	}

	if _, declared := c.thinned[SF{Stream: h.Stream, Function: h.Function}]; !declared {
		return &FieldError{Field: "thinning", Err: wrapf("unobserved S%dF%d: %w", h.Stream, h.Function, ErrMetadataCommitment)}
	}

	return nil
}

// checkCommitmentFacts rejects records that are classified, oversized or redacted, as the flags say,
// when the pack metadata and file header c describes cannot describe them.
// A redacted record needs an extract or a pack masked at write.
func (c *packCommitments) checkCommitmentFacts(classified, oversized, redacted bool) error {
	var field string
	switch {
	case classified && !c.hasClassifier:
		field = "classifier"
	case oversized && !c.hasMaxFrameLen:
		field = "max_frame_len"
	case redacted && c.packRole != PackRoleExtract && !c.maskedAtWrite:
		field = "pack_role"
	case redacted && !c.redactionPresent:
		field = "redaction-present"
	default:
		return nil
	}

	return &FieldError{Field: field, Err: ErrMetadataCommitment}
}

// takeScratch takes the Writer's buffers from pool, or from defaultWriterScratch when pool is nil.
func (w *Writer) takeScratch(pool scratchPool[writerScratch]) {
	if pool == nil {
		pool = defaultWriterScratch
	}
	sc := pool.get()
	w.scratch, w.sc = pool, sc
	w.block.headers, w.block.payloads, w.bodyBuf, w.encBuf = sc.headers[:0], sc.payloads[:0], sc.body[:0], sc.enc[:0]
	w.valBuf = validateBuf{decoded: sc.val.decoded[:0], rows: sc.val.rows[:0], offs: sc.val.offs[:0]}
	*sc = writerScratch{}
}

// giveScratch gives the buffers of w, closed, back to its pool, unless they hold more than maxPooledWriterScratch bytes,
// and drops them from w.
// Nothing reads them once w is closed: every call after Close returns ErrClosed, and Close copied what it returns.
func (w *Writer) giveScratch() {
	sc := w.sc
	*sc = writerScratch{
		headers: w.block.headers[:0], payloads: w.block.payloads[:0], body: w.bodyBuf[:0], enc: w.encBuf[:0],
		val: validateBuf{decoded: w.valBuf.decoded[:0], rows: w.valBuf.rows[:0], offs: w.valBuf.offs[:0]},
	}
	w.block.headers, w.block.payloads, w.bodyBuf, w.encBuf, w.valBuf, w.sc = nil, nil, nil, nil, validateBuf{}, nil
	if keepScratch(sc.bytes(), maxPooledWriterScratch) {
		w.scratch.put(sc)
	}
}
