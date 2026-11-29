package tracepack

import (
	"context"
	"errors"
	"io"
	"slices"

	"github.com/arloliu/go-secs/tracepack/internal/format"
)

// ExportJSONL writes the canonical JSONL export of the pack r reads to w
// (the tracepack format specification §15, the tracepack JSONL specification).
//
// The export is a header line, from the file header and the pack metadata as stored,
// then one record line per record r.Iterate(ctx, Query{Payloads: true}, fn) yields, in the same order:
// the records of every block the read validates, in file order, a block whose records disagree with its F-2 entry included.
// A failed block is left out, and nothing marks its place.
// Every record header field is written as stored, reserved bits and unknown enum values included,
// with the block's record_header_len, the header's extension area, and the payload;
// a transport-event or annotation record whose payload is a valid TLV body also carries the body, rendered by name.
// A record whose payload is not a valid body is written without it and adds nothing to the Result.
// The output depends on the pack's bytes alone: two exports of one pack are byte-identical.
//
// The header line names the schema, which follows from the pack's format minor:
// tracepack-jsonl/1 for a pack of minor 0, so the export of a format 1.0 pack is the one versions since v0.15.0 write
// (v0.15.0 renamed tool_id to equipment_id under every schema, keeping its value),
// tracepack-jsonl/2 for minor 1, which names the additions of format 1.1
// (thinning, the encryption tags of redaction_policy, the siv of a redaction entry, the quality bit unobserved),
// and tracepack-jsonl/3 for any other minor, which also names recorder_instance_name and device of format 1.2
// and keeps unknown whatever a later minor adds.
//
// The Result is the one that Iterate call returns:
// the defects Open found, the coverage entries of the pack metadata that intersect the query,
// a crash gap for every stop-unclean boundary of the pack, from its footer or from the records of its walked blocks,
// and the defect of every block that failed or disagrees with its F-2 entry;
// FooterErrs as Iterate sets it, a footer error alone not making the Result incomplete.
// ExportJSONL fails, wrapping ErrReadLimit, wherever a reader budget keeps part of the pack from the read,
// so that an export that succeeds never depends on ReaderOptions:
// before writing anything when the footer was not used because it is over MaxFooterLen, which Iterate reports only in FooterErrs,
// or the forward walk stopped at MaxWalkedBlocks, which Iterate reports as an IncompleteReasonLimit defect;
// and when it reaches a block over MaxBlockLen, also such a defect in Iterate, after the lines of the blocks before it.
// No IncompleteReasonLimit defect is ever listed in the Result.
//
// ExportJSONL may write a line in several pieces, so a line may take several Write calls;
// the pieces are currently at most 64 KiB, a size that may change.
// Beyond the block it reads, as Iterate holds it, and the Result's diagnostics,
// its memory does not grow with the length of a payload, a value or an entry list.
//
// Parameters:
//   - ctx: cancels the export; it is checked before the header line and before each block.
//   - r: the pack; its file header and pack metadata passed Open, so every pack it reads has an export.
//   - w: receives the export.
//
// Returns:
//   - Result: the status of the read; on an error it holds what was found before the error.
//   - error: an error wrapping ErrReadLimit for a reader budget, as above;
//     ctx's error, wrapped; a ReadAt error, as Iterate returns it, wrapping ErrSourceRead, or io.ErrUnexpectedEOF alone for a short read;
//     or a write error of w, wrapped, io.ErrShortWrite for a Write that accepts fewer bytes without an error.
//     On an error the bytes already written stay written, and the caller discards them: they are not an export.
func ExportJSONL(ctx context.Context, r *Reader, w io.Writer) (Result, error) {
	// The zero filter selects every record and prunes no block, as Query{Payloads: true} does.
	return ExportJSONLFiltered(ctx, r, Filter{}, w)
}

// ExportJSONLFiltered writes the filtered export of the pack r reads to w:
// the records f selects, each line byte for byte its line in ExportJSONL (the tracepack JSONL specification §10).
//
// The export is ExportJSONL's header line, unchanged, every redaction entry of the pack metadata included,
// then the record line of each record r.Iterate(ctx, Query{Filter: f}, fn) yields, in the same order.
// It is not the canonical export, and nothing in its bytes says it is filtered: a caller that keeps it marks it so.
// The zero Filter gives ExportJSONL's bytes and Result.
//
// The Result is the one that Iterate call returns, under ExportJSONL's rule for the reader budgets:
// the export fails, wrapping ErrReadLimit, before writing anything when the footer is over MaxFooterLen
// or the forward walk stopped at MaxWalkedBlocks, and at a block it reads over MaxBlockLen;
// no IncompleteReasonLimit defect is ever listed in the Result.
// A block the filter excludes by its F-2 entry and F-3 summary is not read,
// so it is neither reported as failed nor over MaxBlockLen.
// Memory and the pieces a line is written in are as for ExportJSONL.
//
// Parameters:
//   - ctx: cancels the export; it is checked before the header line and before each block.
//   - r: the pack.
//   - f: selects the records, as Query.Filter does for Iterate.
//   - w: receives the export.
//
// Returns:
//   - Result: the status of the read; on an error it holds what was found before the error.
//   - error: an error wrapping ErrInvalidQuery, before anything is read or written, for a TimeFrom after its TimeTo;
//     otherwise the errors of ExportJSONL.
//     On an error the bytes already written stay written, and the caller discards them.
func ExportJSONLFiltered(ctx context.Context, r *Reader, f Filter, w io.Writer) (Result, error) {
	q := Query{Filter: f}
	if err := q.validate(); err != nil {
		return Result{}, err
	}

	res := r.startResult(&q.Filter)
	if err := r.exportLimitErr(); err != nil {
		res.Incomplete = slices.DeleteFunc(res.Incomplete, func(d Defect) bool { return d.Reason == IncompleteReasonLimit })

		return res, err
	}
	if err := ctx.Err(); err != nil {
		return res, wrapf("tracepack: export JSONL: %w", err)
	}

	jw := newJSONLWriter(w)
	if err := writeJSONLHeader(jw, r); err != nil {
		return res, err
	}

	return r.exportBlocks(ctx, jw, &q.Filter, res)
}

// jsonlBodyRegistry returns the registry of the body of a record of kind,
// or nil for a kind whose records carry no body (the tracepack JSONL specification §6).
func jsonlBodyRegistry(kind Kind) *jsonlRegistry {
	if kind == KindTransportEvent {
		return jsonlTransportEventRegistry
	}
	if kind == KindAnnotation {
		return jsonlAnnotationRegistry
	}

	return nil
}

// writeJSONLRecord writes the record line of record j of the block d, whose gathered record header is h,
// under schema (the tracepack JSONL specification §6) and returns the first write error of jw.
// The fields come from the record header as stored, so reserved and retired bits survive.
func writeJSONLRecord(jw *jsonlWriter, schema *jsonlSchema, d *decodedBlock, h *format.RecordHeader, j int) error {
	payload := d.payload(j)

	jw.beginObject()
	jw.key("seq")
	jw.u64(h.Seq)
	jw.key("ts_utc_ns")
	jw.i64(h.TSUTCNs)
	jw.key("mono_ns")
	jw.i64(h.MonoNs)
	jw.key("epoch")
	jw.num(h.Epoch)
	jw.key("payload_len")
	jw.num(h.PayloadLen)
	jw.key("trailing_bytes")
	jw.num(h.TrailingBytes)
	jw.key("quality")
	jw.bitSet(schema.quality, uint32(h.Quality))
	jw.key("kind")
	jw.enum(jsonlKindNames, h.Kind)
	jw.key("dir")
	jw.enum(jsonlDirNames, h.Dir)
	jw.key("fidelity")
	jw.enum(jsonlFidelityNames, h.Fidelity)
	jw.key("decode_status")
	jw.enum(jsonlDecodeStatusNames, h.DecodeStatus)
	jw.key("field_validity")
	jw.bitSet(jsonlFieldValidityNames, uint32(h.FieldValidity))
	jw.key("record_flags")
	jw.bitSet(jsonlRecordFlagNames, uint32(h.RecordFlags))
	jw.key("record_header_len")
	jw.num(uint32(d.env.RecordHeaderLen))
	if d.env.RecordHeaderLen > format.RecordHeaderLen {
		jw.key("header_extra")
		jw.base64(h.Extra)
	}
	jw.key("payload")
	jw.base64(payload)
	// Only the kind and the payload decide the body; jsonlValidBody checks any other kind as an annotation.
	if reg := jsonlBodyRegistry(Kind(h.Kind)); reg != nil && jsonlValidBody(Kind(h.Kind), payload) {
		jw.key("body")
		reg.render(jw, payload)
	}
	jw.endObject()

	return jw.endLine()
}

// exportBlocks writes the record line of every record the filter f selects, in every block of r that f does not prune,
// in file order, reading each block and selecting its records as Iterate does,
// and adds each block's defect to res, and the crash gaps of each walked block's records after it.
// It checks ctx before each block, and fails at a block over MaxBlockLen instead of listing it.
func (r *Reader) exportBlocks(ctx context.Context, jw *jsonlWriter, f *Filter, res Result) (Result, error) {
	pool := r.blockBufs()
	buf := pool.get(blockSizes{})
	defer pool.put(buf)
	schema := jsonlSchemaOf(r.hdr.FormatMinor)
	capture := UUID(r.hdr.CaptureID)
	gaps := crashGaps{from: f.TimeFrom, to: f.TimeTo}
	fields := f.hasFieldPredicate()
	for i := range r.blocks {
		if err := ctx.Err(); err != nil {
			return res, wrapf("tracepack: export JSONL: %w", err)
		}
		if r.prunes(i, f) {
			continue
		}

		d, def, err := r.readBlock(i, buf)
		if err != nil {
			return res, err
		}
		if def != nil && def.Reason == IncompleteReasonLimit {
			return res, wrapf("tracepack: export JSONL: %w", def.Err)
		}
		if def != nil {
			res.Incomplete = append(res.Incomplete, *def)
		}
		if d == nil {
			continue
		}
		if !r.blocks[i].Indexed {
			gaps.addRecords(0, capture, d)
			res.Incomplete = gaps.flush(res.Incomplete)
		}
		for j := range d.count() {
			h := d.header(j)
			if !f.matchHeader(&h) {
				continue
			}
			if fields {
				rec := storedRecord(&h, d.payload(j))
				if hh := rec.HSMSHeader(); !f.matchFields(&hh) {
					continue
				}
			}
			if err := writeJSONLRecord(jw, schema, d, &h, j); err != nil {
				return res, err
			}
		}
	}

	return res, nil
}

// exportLimitErr returns the reader budget the bootstrap reached,
// as the error ExportJSONL fails with before writing anything:
// the footer, or its blocks' F-3 lists, over MaxFooterLen, or a forward walk that stopped at MaxWalkedBlocks.
func (r *Reader) exportLimitErr() error {
	if errors.Is(r.footerErr, ErrReadLimit) {
		return wrapf("tracepack: export JSONL: %w", r.footerErr)
	}
	if r.walkStop != nil && r.walkStop.Reason == IncompleteReasonLimit {
		return wrapf("tracepack: export JSONL: %w", r.walkStop.Err)
	}

	return nil
}
