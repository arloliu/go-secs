# tracepack spec — change history

Status: current (2026-11-29) — spec v2.45.
Section numbers in each entry refer to the numbering of the version it describes.
The finding→fix tables below are the record of every review round;
the review reports, the texts of the applied proposals P1, P3 and P6, and the single-file v2.5 are kept outside the repository;
the last text of proposal P9 is in the repository history at commit `cd5c171`, and those of P7 and P8 at `e77da98`.
The decision log and the outcome of every proposal are listed in `README.md`.

## tracepack-go.md notes

- 2026-09-27: the equipment-gateway producer row of §2 names the path that exists (HSMS device → message-encoding adapter → EAP bus adapter → JetStream) instead of a `secs-recorder` device that was only planned,
  and records what that path lacks today (generation id, start/stop event, monotonic time); open question 2 added.
- 2026-09-28: brought up to the go-secs v2.6.0 observers, and to spec v2.10.
  §2 records through `WithWireObserver` and `WithSocketObserver` instead of a conn wrapper and maps `epoch` from `Socket`;
  the equipment-gateway paragraph says what v2.6.0 exposes and what the gateway, still on v2.3.0 without a recorder device, lacks.
  §5.1 drops the branch note on `CauseHandlerExit` and gains the `SocketRefused` row;
  §5.2 takes lifecycle epochs and times from `LifecycleEvent.Socket` and `At`, keeping the drop-oldest caveat;
  §5.3 takes socket events from `WithSocketObserver`, with the `socket-close` cause mapping and the note that it can differ from the lifecycle cause;
  §5.4 notes the session, socket and generation `TxEvent` carries;
  the new §5.5 maps wire events to records, the outbound time being the [SEM §4] hand-to-socket time.
  Open questions 1 and 2 are answered;
  question 3, on marking a record that reached the recorder after its ordering window, is added.
- 2026-09-30: §3 names each operation's report after it, as `MergeReport` and `ExtractReport` already were:
  `Verify` returns a `VerifyReport`, and `Repair` and `Recover` return a `RepairReport` and a `RecoverReport` that hold the `VerifyReport` of their input.
- 2026-10-02: the §3 `MergeIterate` bullet follows the code:
  capture order holds the representatives of the versions a capture has yet to yield,
  and time order the representative of every selected record not yet yielded, not every block holding one;
  the heap outside `MaxHeldBytes` holds the block descriptors and clusters `MergeIterate` builds before reading, where it said "the plan of the read".
- 2026-10-10: the §3 `NewDirSink` bullet gains the option `DirSinkNoReplace()`, under which `Commit` never replaces a file at a key
  and reports an existing one as `ErrSegmentExists` or `ErrSegmentConflict` (G5-197).
- 2026-10-11: §3 follows tracepack v0.4.0.
  `FindTransaction` states its signature and `PackSource`'s one method, `Readers(ctx, hour)`, in place of the shape the v0.4.0 implementation plan was to set;
  `NewReaderSource(readers)` groups by the UTC hour of the period, accepts every role but `extract` and states its refusals,
  and the sentence on a `Close` that closes nothing is dropped, the caller owning the readers.
  The `ExportJSONL` bullet lists crash gaps among the defects of its `Result`.
  The `Writer` bullet names `Uncompressed` for the codec option, the `Reader` bullet the bootstrap bytes a `Reader` retains and their bound,
  and the `MergeIterate` bullet the capture-order reads it does not prefetch, the prefetched blocks' share of `MaxHeldBytes` and its concurrent `ReadAt` calls;
  `Merge`'s `ErrMergeInput` also names a `scope_generation` that contradicts the role and a repeated `pack_id`.
  No rule changed.
- 2026-10-12: brought up to spec v2.33 (format 1.1).
  §1 adds `tink-go` for AES-SIV, its raw `daead/subtle` primitive only (G5-245).
  §2 names the gateway as the capture's producer over the durable bus, publishing frame captures (G5-200, G5-249).
  §3 adds the bus codec, the descriptor codec, masking preparation, the format 1.1 `Writer` with its terminal `Close`, the close writer and restore (G5-226, G5-246, G5-247);
  `Open` decodes the metadata by the pack's minor and reports recoverable redaction defects without failing;
  `Merge` carries masks and `thinning` with the refusals of [STO §4]; `SegmentWriter` is the standalone recorder; the `Recover` bullet is removed (G5-227).
  §7 drops `recover` from the commands whose return is open.
- 2026-10-12: §3 follows tracepack v0.5.0, naming the exported identifiers in place of the shapes the v0.5.0 implementation plan was to set.
  The `Writer` bullets: `Close` returns a `Continuation`, whose `Next() (seq, ok)` reports no continuation after seq 2^63 − 1 (G5-231);
  classification happens before masking, outside the `Writer`, through `DeriveBusRecord` and the capture's `Classifier`,
  so the sketched classification option for given-seq records is dropped;
  a pack masked at write is written with given seqs only, its profile rules and the checks of unobserved records stated.
  The bus codec and descriptor codec bullets name their constants, `BusEnvelope`, `BusRecord`, `CheckBusMessage`, `EncodeBusBody` and the helpers,
  and the descriptor refusals of G5-252 and G5-254;
  masking preparation and restore name `redact.Policy`, `Compile`, `(*Compiled).Mask`, `Keys`, `PackPolicy` and `redact.Restore`, with what `Restore` refuses;
  the close writer is `WriteClose` with `CloseOptions`.
  The `Reader` bullet names `UnmarshalPackMetaMinor`, `NewPackInfoMinor`, `PackHeader.RedactionDefects`, `Item.Redaction` and `Reader.Unobserved`,
  replacing per-record `Redacted` and `Unobserved` fields that do not exist;
  `Merge` lists its format 1.1 refusals, G5-253 included, and its entry conflicts;
  `ExportJSONL` its schema by minor; the documentation bullet the new audiences and the `redact` example;
  §1 says only `redact` links Tink, and §4 adds `classify.NewNamed` (G5-250).
  No rule changed.
- 2026-10-18: §7 states the minimal CLI of phase 6c as the owner decided it:
  the exit codes and output streams (G5-263), `dump --jsonl -o` and an export that fails (G5-264), what `verify` reports and how it exits (G5-265),
  and how `find` names its primary and its packs (G5-266);
  the text of the `verify` and `find` reports stays outside the contract before tracepack v1.0.0.
  No rule of the format changed.
- 2026-10-20: the implementation plan `tracepack-impl-plan.md` is closed, its work done:
  phases 0 to 6c, 8 and 9 shipped by tracepack v0.6.0, and 6b3 and the extract writer of phase 7 dropped (G5-199, G5-206, G5-207);
  its last text is at commit `7aec66d`.
  `tracepack-go.md` §1 takes the plan's import rules;
  the corpus catalogue no longer refers to phases of the plan that would extend it.
  No rule changed.
- 2026-10-25: the §3 `FindTransactions` bullet says that the lookups of an hour run on up to `runtime.GOMAXPROCS(0)` goroutines,
  none when that is 1 or less, `fn` on the calling goroutine, and that up to that many lookups' `MaxStateBytes` are charged at once (G5-275).
  No rule of [SEM §7.2] changed.
- 2026-10-25: the §3 `WriteClose` bullet bounds its byte-identical retry to tracepack v0.9.0 and later:
  v0.8.0 and earlier wrote a zstd close by default, whose retry by a later version writes other bytes (G5-272 unchanged).
- 2026-10-30: the §3 `Reader` bullet says how it reads a block lying wholly inside its retained bytes:
  a compressed block is decoded from them in place, into the read's own buffers, and a None block is copied first, so no `Item` aliases them.
  No rule changed.
- 2026-10-30: §1 records the AVX-512 header-section transpose kernels on amd64, their selection at start-up and the `purego` build tag.
  No rule changed.
- 2026-10-30: the §3 `Merge` bullet names `MaxParallelOpens` and how `Merge` opens its inputs concurrently and checks them in input order,
  and the `Reader` bullet how a `ReadAt` panic in a concurrent bootstrap read reaches `Open`'s caller (G5-278).
  No rule of [STO §4] changed.
- 2026-10-30: the §3 `Writer`, `SegmentWriter` and `Merge` bullets name `CompressionLevel`, the zstd level of the bodies and footer they encode (G5-276).
- 2026-10-30: the §3 `MergeIterate` bullet says `MaxHeldBytes` reserves each held block's exact sizes and decides admission on them alone,
  and that a held block may reuse a buffer given back by an earlier read when each slice is at most an eighth larger than it needs,
  the capacities held staying within 9/8 of the limit (G5-277).
- 2026-10-31: the §3 masking bullet gives `(*Compiled).Mask` and the `redact.Keys` methods a `context.Context` first:
  `Mask` checks it before each key request and passes it to `Keys`; `Restore` is unchanged (G5-281).
  No rule of [SEM §8] changed.
- 2026-10-31: the §3 `Reader` bullet no longer names `NewPackInfo` and `NewPackInfoMinor`, which are removed with `PackInfo` and `Reader.Info`,
  and the `ExportJSONL` bullet speaks of `FooterErrs` alone, `Result.FooterErr` being removed (G5-282).
  No format rule changed.
- 2026-10-31: the §3 bus codec bullet makes `BusLayout1` the untyped string `"1"`, compared with `BusEnvelope.Layout` directly,
  and the `SegmentWriter` bullet names the classifier's build-info name `classify.Name()`, a function (G5-283).
  The root `Classifier` interface is unchanged; `classify.Frame` now takes its limit as a `uint64`, the type of `Classifier.MaxFrameLen()`.
  No rule of [STO §4] or [SEM §3] changed.
- 2026-10-31: the §3 `FindTransaction` and `FindTransactions` bullets name the key's and the range's capture field `CaptureID`,
  as `TxKey{CaptureID, Seq, Hour}` and `TxRange{CaptureID, From, To}`, and `TxKeyOf` its parameter `captureID`;
  the `ExportJSONL` bullet names the reader-budget defect `IncompleteReasonLimit` (G5-283).
  The Go names of the incomplete reasons and verification outcomes gain their type's name as a prefix;
  their `String()` values are unchanged.
  No format rule and no JSONL name changed.
- 2026-10-31: the §3 `NewDirSink` bullet takes a `DirSinkOptions` struct, `NewDirSink(root, prefix, opts DirSinkOptions)`,
  whose `NoReplace` field replaces the option `DirSinkNoReplace()`,
  and the `Merge` bullet names `MaxOpenBlocks`'s default, `DefaultMaxOpenBlocks` (64) (G5-283).
  No rule of [STO §3] or [STO §7] changed.
- 2026-10-31: the §3 `Reader`, `MergeIterate` and `FindTransaction` bullets state one rule for option values (G5-284):
  a zero option field takes its default and a negative one is refused, with the function's argument error,
  a plain error from `Open`, `Verify` and `Merge`, an error wrapping `ErrInvalidQuery` from `MergeIterate`, `FindTransaction` and `FindTransactions`;
  a negative reader, merge-iterate or transaction budget used to take its default.
  No format rule changed.
- 2026-10-31: the §3 `SegmentWriter` bullet gives `AppendFrame` the producer's quality bits as a last parameter,
  `AppendFrame(ctx, at, dir, epoch, frame, quality Quality)`, kept as `Append` keeps `Record.Quality`'s:
  undefined bits dropped, the derived bits the writer's, and `unobserved` and `redacted` checked as for `Append` (G5-285).
  No rule of [SEM §6] changed.
- 2026-10-31: §3 gains the `ErrRefused` bullet beside the `Writer`'s sentinels (G5-286):
  the writing calls mark with it every error their own arguments, options or records determine,
  never an error of `Merge`, `ctx`, the writer's prior state or a supplied implementation, and leave the error text unchanged.
  No format rule changed.
- 2026-10-31: the §3 masking bullet states the bound of the redaction entries, which stay in the pack metadata (G5-279):
  the readers' `MaxPackMetadataLen`, 64 MiB by default, the default interoperability budget, with `Merge`'s `ErrMergeLimit`.
  The §3 documentation bullet names the Compatibility section of the package documentation and the README, the v1 compatibility promise (G5-280),
  and §7 states that the CLI's flags, exit codes, stdout/stderr split and `dump --jsonl` bytes are contract and the text of the `verify` and `find` reports is not.
  No format rule changed.
- 2026-10-31: the §3 `Query`, `FindTransaction` and `FindTransactions` bullets follow the Go names that misled a caller (G5-287):
  an `Item` names its record's reader as `Input`, beside a defect's `Pack`;
  `TxOptions.MaxHours` is the lookup's hour count, `Searched` holds `TxHour`s, and `TxClass` is tested with `HasAny` and `HasAll`.
  `MergeOptions.WriterTag`, the archive's writer tag, and the `Has` methods of `Quality` and `FieldValidity`, now `HasAny` beside `HasAll`, are not named in the spec.
  Scope keeps its meaning of capture and UTC hour; no format rule changed.
- 2026-10-31: the §3 bus codec bullet places the codec in the subpackage `tracepack/bus`, its names without the `Bus` prefix (G5-288):
  `bus.Record`, `bus.Envelope`, `bus.CheckMessage`, `bus.Layout1`, …, with behavior and error text unchanged;
  §1 adds that the root package never imports `bus`, the descriptor codec bullet keeps `EncodeDescriptor` and `DecodeDescriptor` in the root package,
  and the `Writer` and documentation bullets name `bus.DeriveRecord`.
  No rule of [STO §4] changed.
- 2026-10-31: the §3 `Reader`, `Query` and `FindTransaction` bullets give an `Item` what a caller needs without its Reader (G5-289):
  `Item.HSMSHeader`, the HSMS header of the record as stored whatever `Query.Payloads`,
  `Item.Unobserved` and `TxRecord.Unobserved`, `Reader.Unobserved` of the pack the record or version was yielded from,
  and `Item.Clone` and `Record.Clone`, copies sharing no mutable storage with the read, the errors inside redaction defects excepted.
  No format rule changed.
- 2026-10-31: the §3 `CaptureDescriptor` bullet names the fields of `HSMSTimers` by their unit, `T1Ms`..`T8Ms`, milliseconds as stored (G5-290),
  and states the unit rule: fields that mirror stored values carry the stored units,
  while inputs that state a caller's intent take `time.Time` and `time.Duration`.
  The `hsms_timers` nested tags and JSONL keys are unchanged; no format rule changed.
- 2026-10-31: the §3 `FindTransaction` bullet gives `TxResult` the methods `Complete`, `Matches` and `PrimaryVersions` (G5-291):
  `Complete` reports an empty `Incomplete`, where a conflict bearing on the lookup is a `TxGapConflict` gap;
  `Matches` and `PrimaryVersions` return pointers into `Records` to the valid matches and the primary's versions, nil when none,
  and `Records` keeps every diagnostic version.
  No rule of [SEM §7.2] changed.
- 2026-10-31: the §3 `NewDirSink` bullet returns `*DirSink`, which has `Close` (G5-292):
  `Close` waits for the sink's `Create`, `Commit` and `Abort` in progress, then closes `root`;
  afterwards `Create` and the `Commit` of a segment not yet committed fail, publishing nothing,
  and the `Abort` of such a segment leaves its temporary file under `.partial/`.
  No rule of [STO §3] changed.
- 2026-10-31: the §3 `FindTransaction` bullet states when a lookup is done reading an hour's packs (G5-293):
  once it enters its next `PackSource.Readers` call, or once it returns, it issues no read of them and has none in flight,
  on success, error and cancellation alike, and afterwards uses only their decoded header and metadata,
  so the caller may close that hour's backing objects while the `Reader` values stay valid until the call returns.
  No API is added; no rule of [SEM §7.2] changed.
- 2026-10-31: corrected to match the code:
  §1 says the internal AES-SIV package is used by `tracepack/redact` and the module's internal corpus generator;
  the §3 `Record` bullet names `MonoNs` with `MonoPresent`, not a `Mono` field;
  the §3 `Writer` bullet says `WriterOptions` carries `CaptureID`, `NextSeq` and the `PackMeta`,
  not `PackMeta` the capture's ids and next seq;
  the §3 `ErrRefused` bullet says a caller's own implementation's error is returned wrapped, its chain intact (G5-286);
  the §3 `SegmentWriter` bullet names the writer tag's fallbacks `tracepack/devel` and `tracepack/unknown`;
  and §4 says `classify.New` names `go-secs/(devel)` in a Go workspace build, `go-secs/unknown` when the build info does not name go-secs,
  and the required version under a local `replace`.
  No rule changed.
- 2026-10-31: the §3 `MergeIterate` bullet states that a `ReadAt` that panics makes the read panic on the caller's goroutine when it reaches that block,
  and that a block read ahead and never reached is dropped with its panic, as the code now does;
  the §3 `ExportJSONL` bullet says it fails wherever a reader budget keeps part of the pack from the read,
  a footer over `MaxFooterLen` being reported by `Iterate` only in `FooterErrs`, not as an `IncompleteReasonLimit` defect.
  No rule changed.
- 2026-10-31: the §3 `Writer` bullet says `Writer.Append` refuses a transport-event or annotation record whose payload is not a valid TLV body with `ErrInvalidRecord` (G5-294),
  the record not added and the `Writer` still usable, a tag or enum value it does not know preserved, and `Merge` copying such a record as it is;
  the bus codec bullet adds such a payload to what `bus.ErrMalformed` marks, inline in `bus.CheckMessage` and by claim-check in `bus.CheckPayload`.
  No API is added.
- 2026-10-31: the §3 bus codec bullet follows [STO §4] of v2.40 (G5-295):
  `bus.CheckMessage` marks a layout-1 record of another kind, kind 0 included, with `bus.ErrMalformed`, inline and by claim-check alike,
  and a message of an unknown `Tpk-Layout` with the new `bus.ErrUnsupportedLayout`, deferred with an alert, in place of `bus.ErrMalformed`;
  `bus.CheckPayload` never returns it, and `bus.DeriveRecord`'s refusal of another kind is unreachable after `bus.CheckMessage`.
  The bullet also says `bus.CheckStart` and `bus.CheckPayload` report the caller's mistakes with `tracepack.ErrInvalidArgument` (G5-296).
- 2026-10-31: §3 gains the error taxonomy bullet (G5-296):
  `ErrCorrupt`, which `ErrChecksum` and `ErrInvalidFooter` also match, `ErrNotFinalized`, and `ErrInvalidArgument`, which `ErrInvalidQuery` and `ErrInvalidKey` also match,
  one sentinel per fault on every read path, codec errors as `*FieldError`, and the rule that each line of an error's text names `tracepack: ` at most once.
  The `ErrRefused` bullet names `ErrInvalidArgument` for an invalid argument or option and no longer lists the random source, which never fails;
  the `Reader` bullet's option errors, `EncodeDescriptor(nil)`, the `NewDirSink` prefix and a `SegmentFile` call after `Commit` or `Abort` wrap `ErrInvalidArgument`,
  `Create`, `Commit` and `Abort` after `(*DirSink).Close` wrap `fs.ErrClosed`,
  and a `Now()` at `SegmentWriter.Close` that is not representable is `ErrInvalidRecord`, a refusal.
  No format rule changed.
- 2026-10-31: the §3 `SegmentWriter` bullet states what a later `Close` returns (G5-297):
  an error wrapping `ErrWriterFailed` and the failure after a failure, an earlier `Close`'s included, and `ErrClosed` after a `Close` that succeeded, with no sink call;
  a `Close` refused because `ctx` was done before any sink call still leaves the writer usable.
  No format rule changed.
- 2026-11-01: §3 gains `(*Reader).Verify` (G5-298), `(*Record).CaptureBoundary` (G5-299),
  and the bus helpers `bus.RecordHeaderLen`, `bus.PeekHeader` and `bus.ParsePayloadDigest` (G5-300).
  The error taxonomy bullet gains `ErrSourceRead`, which marks a failed `ReadAt`, a short read excepted (G5-301).
  No format rule changed.

## Changes vs v1 (summary)

All 15 P1 + 2 P2 findings of the v1 review were addressed in v2:
wire grammar and checksum ranges deferred with structural contracts kept (§2.2, §11);
commit sequence and validated-prefix recovery (§2.3–2.8);
true min/max time pruning, late-record packs, non-rejecting `Append` (§2.2, §3.5, §5);
transaction identity with capture/epoch/direction/F0 (§4.2);
never-exclude summaries and honest Bloom sizing (§4.1–4.2);
secondary-index completeness markers (§4.3);
full-byte PType/SType, `field_validity`, decode-status table (§3.1, §3.4);
provenance separated from grade, structured quality bits (§3.3, §3.1);
mono-time origin (§3.5);
transport-event table with frozen enums (§3.6);
converter entry contract (§7);
exclusive keys, single publisher, additive corrections (§5);
header + trailer bootstrap (§2.4);
`schema_version` frozen at 1 (§9);
module path `github.com/arloliu/go-secs/v2/tracepack` (§1.4).
The v2 review's closure table records which of these it accepted as closed or legitimately deferred.

## Changes v2 → v2.1 / v2.2 (review finding → where)

| v2 review finding | v2.1 |
|---|---|
| P0 Complete day manifest can omit later evidence | §5 publication snapshots: `sealed` + `amendment` marker, ordered unseal → upload → manifest → re-seal, crash rules |
| P0 Adjacent-pack lookup can omit a reply | §4.2 `unmatched` only after all packs of the (capture, epoch) via the manifest capture index; else `incomplete` with scope; §4.4 (d), §6 |
| P0 Repair/supersession erase incompleteness | §2.4 and §5 machine-readable `coverage`, inherited along the chain, surfaced as `incomplete`; supersession = complete replacement; overlapping replacements prohibited, `conflicted` otherwise |
| P1 Primary seq not unique across rolls | §3.1 `(pack_id, seq)` as the record reference; §3.2 annotations; §4.2 key |
| P1 Reply matching omits stream; outcomes conflated | §4.2 candidate / protocol-valid (same stream incl. F0) / observed outcome, with go-secs citations |
| P1 Lifecycle-derived epochs | I-7 epoch bound by the conn wrapper; `epoch = 0` + `correlation-incomplete` otherwise; §3.6 lifecycle limits cited; `lifecycle_coverage` header tag |
| P1 Quality-bit eligibility undefined | §3.7 effective flags, `quality_evaluated`, correction re-flagging, consumer rule |
| P1 Lifecycle causes ≠ socket events | §3.6 socket events require a socket source or are `inferred`; precedence and no double emission |
| P1 Finalization contradiction | I-5 trailer is the single commit; §2.3 no post-trailer header rewrite |
| P2 Decode-status applicability | §3.4 branches by kind/provenance before the table |
| Impl notes: complete-frame time fixed; source refs per kind; exactly one parsed message; §6 reference wording | §3.5, §3.2, §7.2, header line |

v2.2: the confirmatory review's residual P1 (lifecycle-event epoch attribution) fixed in §3.6.

## Changes v2.2 → v2.3 (owner decisions G5-30..G5-34, 2026-09-26)

| Topic | Change | Where |
|---|---|---|
| Language neutrality (G5-30) | Part A defined only by SEMI E37 / E5 and this text; go-secs citations are informative; Go placement, API and source mapping moved to Annex G; document split into Parts A / B / G | §1.1, §3.3, §3.4, §3.6, §4.2, Annex G |
| Observed vs derived | record-header Class column; payload authoritative (I-10); derived fields are classifier opinions with a `classifier` tag (I-11) | §2.3, §2.4, §3.1 |
| decode_status definitions | predicates rewritten on bytes per E37 §8 / E5 §9 instead of go-secs calls; `max_frame_len` tag for `oversized`; empty message text is `ok` | §3.4 |
| Portable encoding rules (G5-31) | integers ≤ 2^63 − 1; UUID in RFC 9562 byte order; POSIX ns time; UTF-8 strings; CRC-32/ISO-HDLC pinned; index hashes must be spec'd algorithms; enum registry | §2.7 |
| Codec (G5-32) | codec field in block envelope and trailer; `0=none`, `1=zstd` (RFC 8878, no dictionary); readers MUST support both; new codec = major bump | §2.4, §2.6, §2.7, §8 |
| Footer / trailer fields (G5-33) | field tables; footer split into F-1..F-5 with a fixed-size block index array (F-2) and an epoch table; trailer gains codec, uncompressed length, record count and its own CRC | §2.5, §2.6, I-4, I-5 |
| Bootstrap (G5-34) | trailer stays at the end (front index considered and rejected, rationale recorded); one-round bootstrap via manifest footer location or speculative tail read; whole-object read for small packs | §2.9, §5 |
| Terminology | "pack header" → **pack metadata**; §3.1 is the **record header**; "zstd frame" → **block body**; terminology table and structure diagrams | §2.1, §2.2 |
| Longevity | canonical JSONL export; conformance corpus section | §7, §9 |
| Numbering | §7 converter → §6, §8 CLI → §7, §9 versioning → §8, new §9 conformance, §6 Go API → Annex G.2 | — |

## Changes v2.3 → v2.4 (owner decisions G5-35..G5-37, 2026-09-26)

| Topic | Change | Where (v2.4) |
|---|---|---|
| Document split (G5-37) | wire spec is language-agnostic and contains no go-secs citations or VE-program references; Go placement, API, go-secs mappings, CLI and the equipment-gateway question moved to `tracepack-go.md`; change history moved to this file | spec §1.1, `tracepack-go.md` |
| Capture model (G5-35) | per-record `evidence` + `provenance` replaced by per-record `fidelity` (wire-exact / re-encoded / reconstructed / synthesized) and pack-level `capture_method` (raw-stream / decoded-message / log / generator), `vantage` and `recorder`; evidence grades become a derived view | spec §3.5 |
| Fixed layouts (G5-36) | byte layouts of file header (80 B), block envelope (40 B, adds `first_seq` and `envelope_crc`), record header (56 B) and trailer (64 B); TLV entry encoding, value types and tag registry; all enum and bit registries; CRC byte ranges | spec §2.5–§2.7, §2.9, §3.1, §3.3 |
| Record header | positional copy rule identical for data and control; `record_header_len` allows appended fields in minor versions; `quality.no-mono` tied to `mono_present` | spec §3.1, §3.2 |
| Event and annotation payloads | TLV bodies with defined tags; generic `cause` enum plus `cause_raw`; `base64:` prefix convention replaced by a `bytes` tag | spec §3.4 |
| Generic names | `time_source` = capture-clock / source-log / generator; `sml_dialect` → `source_dialect`; tcp-* events → socket-* | spec §2.6, §3.3 |
| Footer | `footer_layout_version` in F-1; deferral reasons stated | spec §2.8, §11 |
| Limits | `body_len`, `uncompressed_len`, `payload_len` ≤ 2^31 − 1 | spec §2.4 |
| Versioning | readers accept any minor within their major (was: minor ≤ own), so unknown tags, enum values and record-header bytes are forward-compatible | spec §8 |
| field_validity | stream and W share one bit (same wire byte) | spec §3.3 |

## Changes v2.4 → v2.5 (owner decisions G5-38..G5-44, 2026-09-26)

Driven by the traffic-log-service scenario (MinIO storage, periodic segment flush, hourly merge, query API).

| Topic | Change | Where (v2.5) |
|---|---|---|
| Record identity (G5-38) | `seq` is capture-scoped; the global record reference is (`capture_id`, `seq`); duplicates must be byte-identical and are deduplicated | I-12, §3.2, §3.4 annotation tags, §4.2, `coverage` nested tags |
| Hour-aligned blocks (G5-39) | a block never spans a UTC hour, so merges move blocks without decoding | I-13 |
| Footer layout fixed (G5-40) | F-1 prologue 72 B, F-2 entry 80 B (adds `last_seq`, `body_crc`), F-3 and F-5 as TLV lists, merge rule; only index structures (F-3 reserved tags, F-4) stay deferred; no provisional layout | I-14, §2.8, §4.1, §11 |
| Stored vs effective quality (G5-41) | stored bits are writer-local; cross-record conclusions are computed at query time from F-5 `boundary` / `epoch` and the catalog | §3.9 |
| Pack roles and lineage (G5-42) | `pack_role`, `compaction_level`, `compacted_from`, `recorder_instance_id`, `previous_capture_id`, `extract_filter`; `stop-unclean` boundary | §2.6, §3.3 |
| Storage profile (G5-43) | two tiers (staging segments, hourly archives), unique keys with `pack_id`, block-copy merge, readiness by seq contiguity, deletion delay, catalog contract replacing manifest.json sealed/amendment | §5 |
| Troubleshooting metadata (G5-44) | optional tags: site, equipment model / software, host software, endpoints, connect mode, device id, HSMS timers; UUIDv7 recommended | §2.4, §2.6 |

### v2.5 review round 1 fixes

| Finding | Fix |
|---|---|
| P0 corrections vs byte-identical duplicates | I-12 identity resolved after supersession; byte-identity required only within the active view |
| P0 CRC used as block-equality proof | §5.3: drop an overlapping block only on byte-for-byte equal codec + body; every other overlap resolved per record |
| P0 stop-unclean looks contiguous | §5.3 recovery sets gap_start/gap_end; §5.4 completeness barrier; lookups in open epochs never `unmatched` |
| P1 F-5 not derivable from per-block data | §2.8 F-3 required with `content_bytes`, `epoch`, `boundary`, `seq_range`; F-5 = aggregate of F-2 + F-3 |
| P1 CRC-valid malformed footer | §2.8 footer validation checklist, envelope vs F-2 agreement, fallback to forward walk |
| P1 unavailable copy fields could match | §3.2 zero on write, "cannot match" in filters |
| P1 singular active archive vs size-cap parts | §5.3 active archive set as merge input, atomic replacement |
| P1 `CauseHandlerExit` not on main | Go doc notes it exists only on `fix/robustness-batch2` |
| P2 CLI scope / import boundary | Go doc defers `grep`/`tx`; plan allows `cmd/tracepack` to import go-secs |

### v2.5 review round 2 fixes

| Finding | Fix |
|---|---|
| R2-1 P0 cross-hour segment retired after one hour's merge | §5.3 hour slices; a segment stays `registered` until every slice is consumed; §5.4 readers use active packs + unconsumed slices |
| R2-2 P0 stop-unclean interval not conservative | §3.7 clock-step rule (durable `clock-step` event before stepped records, `clock_step_tolerance_ns`); §5.3 gap bounds widened by the tolerance, unbounded after a step or with nothing recovered; `seq_start` tag for empty recovery |
| R2-3 P1 barriers not reconstructible from footers | F-3/F-5 `boundary` carry `gap_start`/`gap_end`; `epoch` carries `close_seq` |
| R2-4 P1 merge omits corrections/repairs | §5.3 merge inputs = active view of H regardless of role; inherited coverage |
| R2-5 P1 shard sets vs supersession conflict | §5.5 replacement sets (`replacement_set_id/size/index`), completeness of a set, conflict only between different complete sets |
| R2-6 P1 footer accepts fabricated coverage | §2.8 validation: seq-set vs record_count, count sums, F-5 recomputed; empty-pack case |
| R2-7 P1 MergeIterate ordering | Go doc: capture order streaming; time order via F-2 ts_min watermark with bounded memory |
| R2-8 P1 reply before primary can match | §4.2 eligibility window; closure defined; `unmatched` needs a closed window |
| R2-9 P1 F-5 count overflow | F-5 count arrays are u64 arrays |

### v2.5 review round 3 fixes

| Finding | Fix |
|---|---|
| R3-1 P1 cross-hour corrections/repairs lose other hours | §5.3 archive/correction/repair packs are hour-scoped; multi-hour corrections become per-hour replacement sets; coverage copied per hour |
| R3-2 P1 clock bounds not provable | §3.7 clock anchor fixed at capture origin or last durable clock-step (no accumulation); §5.3 durability contract with liveness anchor; gap bounds computed from monotonic times, never from recovery wall time; unprovable side omitted |
| R3-3 P1 deleted shard hides siblings on rebuild | §5.5 replacements always supersede whole sets; set members agree on size/supersedes/capture/hour |
| R3-4 P1 later epoch taken as closure | §4.2 closure needs evidence for the queried epoch (`close_seq` or clean stop) |
| P2 watermark ties | Go doc: strict `<` watermark, drain at end |
| P2 footer checks | §2.8 per-block bound checks, overflow checks, empty-pack F-5 |
| P2 deletion-delay anchor | §5.3 delay counted from the publication consuming the last slice |
| P2 plan alignment | u64 array helper, MergeIterate memory, replacement-set validation, recovery contract helpers |

### v2.5 review round 4 fixes

| Finding | Fix |
|---|---|
| R4-1 P1 cross-hour replacement sets contradict hour-scoped rules | root cause removed: segments roll at every UTC hour change, so every pack except an extract has one scope (capture, hour); hour slices and cross-hour sets deleted |
| R4-2 P1 recovery uses stale liveness state after a roll | liveness anchor rewritten at spool rotation and after a durable clock-step; recovery reconciles spool and anchor taking the newest of each fact |
| R4-3 P1 deleted intermediate generation breaks rebuild | supersession chains replaced by `scope_generation`: the active view is the highest complete generation plus generation-0 packs outside its cumulative `compacted_from`; deletion order no longer matters |
| P2 monotonic coordinates | clock anchor capture-relative, initial (`capture_origin_utc_ns`, 0) |
| P2 coverage-only hours | a pack's scope comes from its period; queries consult `coverage` intervals directly |

### v2.5 review round 5 fixes

| Finding | Fix |
|---|---|
| R5-1 P1 single-pack repair drops healthy siblings | repairs and corrections are generation-0 patches that replace exactly the packs they name (segments or members of the current generation); only merges create generations; patches accepted only when their targets are in the view |
| R5-2 P1 period-based selection misses records after a same-hour clock step | record-bearing packs selected by actual `ts_min`/`ts_max`; period only defines scope; coverage and barriers by their own intervals |
| P2 claim vs active generation | claimed vs highest complete generation distinguished; claims after rebuild; late completion of an interrupted upload is a valid, visible outcome |
| P2 generation-wide compacted_from | replicated identically across set members |
| P2 stale corpus wording | replaced; new vectors for R5-1, R5-2 and interrupted claims |

### v2.5 review round 6 fixes

| Finding | Fix |
|---|---|
| R6-1 P1 deleting a patched member hides siblings | §5.3 deletion separated from view exclusion: members stay until a higher complete generation exists; generation-0 packs until listed in G's `compacted_from` |
| R6-2 P1 pre-rebuild upload outranks newer generation | §5.1 publisher epochs fenced by exclusive fence objects; generations ranked by (`publisher_epoch`, `scope_generation`) |
| P2 serialization across merge construction | §5.4 claim records the view; publication revalidates or retries; patches carry `patch_base` and stale patches are outside the view |
| P2 patch coverage inheritance | §5.5 a patch carries its targets' existing coverage |
| P2 companion alignment | Go doc and plan: allocated claim number, patch-aware view, identical `compacted_from` |

### v2.5 review round 7 fixes

| Finding | Fix |
|---|---|
| R7-1 P1 rejected merge upload activates on rebuild | §5.2 commit objects; §5.4 commit protocol (upload → validate → commit object → visible/deletable); §5.3 view admits only committed generations and patches |
| P2 rejected patch with matching base | covered by the commit protocol: rejected patches never get a commit object |
| P2 set members agree on publisher_epoch | §5.5 agreement list; plan validation |
| P2 fence-collision claim | §5.2 narrowed: single publisher per tool, epochs acquired after the previous publisher stopped |

### v2.5 review round 8 fixes

| Finding | Fix |
|---|---|
| R8-1 P1 abandoning after the commit object exists | §5.4 commit object is the commit point; serialization spans validation to installation; recovery rolls forward when the object exists and, when the write outcome is unknown, cancels by committing a new generation under the new epoch; rebuild equals the last committed view |
| P2 reconstruction inputs | §5.4 catalog derivable from packs plus commit and fence objects; `ActiveView` takes commit objects |
| P2 step-4 deletion wording | §5.4 installation makes deletable only packs satisfying §5.3 Deletion |

### v2.5 review round 9 — VERDICT: ready

Consensus reached. Non-blocking refinements applied: recovery treats lost attempt state as an unknown outcome, fixes the cancellation input to the last committed view,
re-applies itself to an interrupted cancellation; crash vectors split by generation / patch / no earlier generation / crash during cancellation;
§5.3 wording "surviving packs and commit objects".

## v2.5 split into four documents (2026-09-26)

Content unchanged; section numbers changed. Old → new:
§1 → [OVW §1]; §1.1 → [OVW §2]; §1.2 → [FMT §1]; §2.1–§2.2 → [OVW §3–§4]; §2.3 → [FMT §3]; §2.4 → [FMT §2];
§2.5–§2.7 → [FMT §4–§6]; §2.8 → [FMT §10]; §2.9–§2.11 → [FMT §11–§13]; §3.1–§3.2 → [FMT §7.1–§7.2]; §3.3 → [FMT §9]; §3.4 → [FMT §8];
§3.5–§3.9 → [SEM §2–§6]; §4.x → [SEM §7.x]; §5.1–§5.5 → [STO §2–§6]; §6 → [STO §7]; §7 → [FMT §15]; §8 → [FMT §14];
§9 → [FMT §16] (vectors distributed to [FMT §16], [SEM §8], [STO §8]); §10–§11 → [OVW §5–§6]; Appendix A → [FMT Appendix A].
Invariants keep their numbers (I-1..I-14) in [FMT §3]. The single-file version is kept outside the repository.
Split review S1: no P1; three P2 Depends-on list gaps fixed ([FMT] now lists its semantic/storage dependencies; [SEM] and [STO] lists completed).
Split review S2: VERDICT ready; two remaining P2 Depends-on refinements applied ([FMT] adds [STO §5], [STO §7], [SEM §7.1–§7.3], corpus parts; [STO] lists I-7, [FMT §8], [FMT §16] as shared dependencies and qualifies the local-file-system sentence).

## Changes v2.5 → v2.6: block body split (proposal P1, owner decisions G5-49..G5-55, 2026-09-26)

Source: proposal P1 revision 7.1 (kept outside the repository); seven review rounds (round 7 ready).
Format version stays 1.0, because nothing is released.

Summary:
- [FMT §6] the decoded block body is a header section (all record headers, `record_header_len` bytes each) followed by a payload section;
  the codec still covers the whole body with one frame.
- [FMT §6] envelope offset 6 and [FMT §10] F-2 offset 76 carry `u16 record_header_len` (≥ 56); pack metadata tag 0x0014 is retired and not reused.
  Blocks are self-describing, which fixes a latent misparse of blocks copied between packs of different header lengths.
- [FMT I-2] states the length equation with the stride and requires codec completion;
  [FMT §6] adds the header-only read level and attested blocks.
- [FMT §5] tag 0x0030 `blocks_validated`; [FMT §12] the commitment precedes the blocks, each block is validated before it is written, and a failed check withholds the trailer.
- [SEM §7.4] provisional and authoritative query modes and the `header-validated` status; [SEM §7.1] and [SEM §7.2] follow them.
- [STO §4] merge: verbatim copy, duplicates only on equal envelope and body, equal-stride coalescing, record-level resolution by stride,
  in-memory validation of new encodings, and optional attestation that never changes what a merge copies, publishes or makes deletable;
  recorders SHOULD attest their segments. [STO §6] `blocks_validated` is per pack.
- [FMT I-10], [FMT I-13], [FMT I-14], [FMT §2], [FMT §7], [FMT §13], [FMT §14], [FMT §16], [STO §8], [OVW §3], [OVW §4] Figures 1–2,
  `tracepack-go.md` and `tracepack-impl-plan.md` updated to match.
- Moved out: storage handling of defective merge inputs (proposal P2, deferred by the owner to after the pilot); no per-record extension area (annotations instead).
- Benchmark (tpkbench, kept outside the repository; illustrative): a header-prefix decode takes ≈ 0.55 ms per 4 MiB block against ≈ 3.0–3.3 ms for a whole-body decode.

### P1 review round 1 fixes

| Finding | Fix |
|---|---|
| P1 duplicate-block rule unsafe with block-local stride | [STO §4] duplicates only on equal envelope + body; [FMT §16] different-framing vector |
| P1 header-only results declared valid without a validation level | [FMT I-2], [FMT §6] full / header-only / attested; [SEM §7.4] `header-validated`; [FMT I-10] filter semantics; full reads for payloads and multi-pack seqs; merger validation and `blocks_validated` |
| P2 mixed-stride coalescing | [STO §4] equal-stride coalescing; new output block on stride change; no normalisation |
| P2 benchmark defects | proposal only (benchmark fixed, claims narrowed) |
| P2/P3 overstated benefits | proposal only |
| Stride placement | [FMT §6], [FMT §10] block-local stride with bounds, overflow checks and preserved unknown bytes; tag 0x0014 retired |
| Extension area | not reserved (G5-55) |

### P1 review round 2 fixes

| Finding | Fix |
|---|---|
| P1 header-copy filtering not payload-authoritative | [SEM §7.4] provisional and authoritative modes; non-attested blocks never excluded by copies or derived indexes; empty results still carry the status; [FMT §16] S6F11 / S1F3 vectors |
| P2 attestation success and finalization semantics | [FMT §5], [FMT §12] commitment before blocks, validation before each write, trailer withheld, no byte repair; [FMT §6] attested only when finalized; [STO §4] new merge encodings validated |
| Attestation justified? | owner kept it (G5-52) |
| P2 benchmark "every path" claim | proposal only |
| P2 affected text for merge validation | [FMT I-13], [FMT I-14], [FMT §10], [SEM §7.2], Go API, impl plan |
| Multi-pack seq rule | [SEM §7.4] scoped by (`capture_id`, `seq`), applied before filters |

### P1 review round 3 fixes

| Finding | Fix |
|---|---|
| P1 mandatory validation can block the [STO §5] cancellation merge | [STO §4] a readable I-10 defect publishes non-attested output; [STO §8] vector |
| P2 index-only exclusions escape `header-validated` | [SEM §7.4] status triggered by reliance, read or not; [FMT §16] paired vectors with and without the index |
| P2 affected-text omissions | [SEM §7.1], [STO §8], [FMT §16] conformance criterion, impl-plan phases 2, 3 and 5 |

### P1 review rounds 4–6

Rounds 4–6 found that the storage profile does not define how a merge handles input blocks that fail I-2, a gap that pre-dates P1.
Owner decision after round 6 (G5-54): the storage rules they introduced (failure classes, member boundaries at undecodable blocks,
finalization-based membership, repair-first recovery) were removed from P1 and recorded in `proposals/p2-merge-input-defects.md`;
member restart and the per-attempt destination factory were removed as unnecessary, because attestation is decided before a member's metadata is written.
What remained:

| Finding | Fix |
|---|---|
| R4 P1 failed replacement encodings could make healthy inputs deletable | [STO §4] new encodings validated in memory; a failed coalesced encoding falls back to verbatim copies, a failed resolution publishes nothing; [STO §8] injection vectors |
| R4 P2 phase-6 corpus | impl plan phase 6: expected query results and statuses generated and checked |
| R5/R6 P2 phase-5 completion criterion | impl plan phase 5 "Done when" replaced |
| R4 P2 restarting a started member | no longer needed: attestation is decided before a member's metadata (`tracepack-go.md` `Merge` stages the member) |

### P1 review round 7 — VERDICT: ready

Refinements applied before the normative edit:
conformance vectors with the disagreement only in a non-attested pack, an attested control, a rejected attestation attempt and an optional labelled nonconforming fixture ([FMT §16]);
a zero-encode assertion with coalescing disabled and `Verify` exactness only for validating merges (impl plan phase 5);
the record-level-resolution failure vector ([STO §8]);
the whole [FMT §7.1] sentence replaced, including the tag reference;
the query mode in the CLI and the staged `Merge` member (`tracepack-go.md`).

### P1 application review A1 — VERDICT: ready

| Finding | Fix |
|---|---|
| P2 impl-plan phase 3 disagreement fixtures "attested and not" | replaced by the non-attested disagreement, the attested control and the labelled nonconforming fixture of [FMT §16] |
| P2 Go zero-copy guidance stronger than its source | `tracepack-go.md` states the full conditions: stride equals struct size, matching field offsets, alignment, little-endian host, buffer lifetime |
| P3 history narration in FMT | [FMT §13] trailer rationale reworded in the present tense; the informative codec comparison in [FMT Appendix A] is kept as rationale |
| P3 changelog dispositions and P2 deferral provenance | round 4–6 entry separates transferred rules from removed ones; G5-54 names when the owner deferred P2 |

## Changes v2.6 → v2.7: object lifecycle and cold reads (proposal P3, owner decisions G5-56..G5-65, 2026-09-26)

Source: proposal P3 revision 7 (kept outside the repository); six review rounds (round 6 ready).
Format version stays 1.0; [FMT] content is unchanged.

Summary:
- [STO §3] packs, commit objects and fence objects are removed only by Deletion and Retention;
  storage lifecycle rules may only transition `archive/` objects to another storage class, never expire objects, and never touch `staging/`, `commit/` or `fence/`;
  the highest-numbered fence object is never deleted.
- [STO §2] a new publisher epoch also exceeds every `publisher_epoch` on a pack the catalog indexes (O1).
- [STO §4] Deletion: a commit object is deleted only by the component that deleted every pack it commits, right after the last one;
  commit objects it cannot account for wait for retention, and the deleting component acts only for indexed scopes.
  Readiness is defined for captures with scopes outside the index.
- [STO §5] the catalog MAY index only a window of scopes: eviction of settled scopes is one transaction serialized with every admission, and catalog reads return one consistent snapshot.
  Scopes that are not indexed are read through listing views built from a coherent observation, accept no admissions, and make results `incomplete` with reason `cold`.
  Per-capture end evidence is recorded from every segment or converter archive presented for registration, indexed or not, and never removed;
  a rebuild reads every retained pack, MAY index only the window, and starts after the lost catalog's deleting component has stopped.
  Retention is a logical boundary with the terminal outcome **removed**, followed by physical deletion of packs, then commit objects, then catalog entries.
- [STO §6] the coverage of a patch not yet folded applies directly in the view.
- [STO §8] library vectors join the corpus; service vectors (end evidence, window and lifecycle) are listed separately and are not part of the [FMT §16] corpus.
- [SEM §1], [SEM §6], [SEM §7.2] and [SEM §7.4] take completeness from [STO §5], read listing views where the catalog does not index a scope, and report `cold`.
- [OVW §2], [OVW §5] (clock reset past retention; end evidence removed by retention), [OVW §6] (window and retention as service parameters; P4; P5),
  `tracepack-go.md` (`Result.Incomplete` reason and scope, `Result.Removed`, `PackSource`, `ActiveView`, CLI removed outcome) and `tracepack-impl-plan.md` phases 5 and 6 updated to match.
- Moved out: admissions for scopes that are not indexed (proposal P4); capture end evidence beyond the retained packs and rebuilds that read only the window (proposal P5, G5-61..G5-64 deferred by G5-65).
- Cost: a rebuild bootstraps every retained pack, about 6.5 million for 1500 tools over 6 months; it is a disaster path.

### P3 review round 1

| Finding | Resolution (v2.7) |
|---|---|
| P1 pack and commit listings can activate a cancelled patch during concurrent recovery | [STO §5] No admissions outside the index, Coherent observation; cold admissions → P4 |
| P1 neighbour completeness interval unsound; distant barriers undiscoverable | neighbour rule dropped; [STO §5] Completeness `cold`; [STO §5] Per capture evidence from every presented segment |
| P1 re-import before registration too late to ignore staging | [STO §5] listing views include `staging/`; registration outside the index rejected |
| P1 window-only rebuild loses unsettled old scopes | [STO §5] Restart and rebuild: listing views; pending work waits for retention (or P4) |
| P1 re-importing an old scope blocks readiness | no re-import; [STO §4] Readiness starts on indexed scopes in the window |
| P2 retention order can expose an older generation | [STO §5] Retention: logical removal boundary |
| P2 re-import numbering and claim identity | P4 |
| P2 affected-text inventory | proposal §4.7 |

### P3 review round 2

| Finding | Resolution (v2.7) |
|---|---|
| P1 paginated commit listing can activate a cancelled patch | [STO §5] Coherent observation step (1); [STO §8] pagination vector |
| P1 orphan-commit cleanup from an unordered absence observation | [STO §4] Deletion: commit objects deleted by the component that deleted their packs; orphans left to retention |
| P1 eviction does not hand readers and admissions off atomically | [STO §5] Window (serialized eviction, consistent snapshot, listing-view fallback), Transactions, Serialization |
| P1 cold barriers can invalidate indexed results | [STO §5] Per capture, Completeness, Restart and rebuild (revision 6); the fallback of revisions 3–5 → P5 |
| P2 retention in-flight contract; false orphan invariant | [STO §5] Retention |
| P2 definitions and vectors vs the narrowed model | [STO §5] Coherent observation (late segments), Listing view (capture discovery); [STO §4] Readiness; [STO §8] settled and unsettled vectors |
| O1 scope | [STO §2] uncommitted packs included; [STO §5] Restart and rebuild states the all-fences-lost lower bound |
| P2 quote-level inventory | applied per the checklist |

### P3 review round 3

| Finding | Resolution (v2.7) |
|---|---|
| P1 a cold-only successor hides the condition that activates the conservative barrier | P5 for rebuilds that read only the window; [STO §5] Restart and rebuild reads the boundary from every retained pack; [STO §8] cold recovered boundary |
| P2 observation proof valid only for append-only commits | [STO §5] Coherent observation premises (i) and (ii); [STO §4] Deletion only for indexed scopes; rebuild after the deleting component stops |
| P2 retained end evidence must precede the synthetic fallback | no fallback; [STO §5] Completeness takes end evidence from per-capture entries |
| P2 serialization wording | [STO §5] Window, Serialization |
| P2 readiness with no indexed scope in the window | [STO §4] Readiness |
| P2 metadata-only view vs validated footer evidence | [STO §5] Coherent observation step (3); [SEM §6] |
| P2 `Result.Incomplete` reason for ordinary queries | `tracepack-go.md` `Result`, `FindTransaction` |
| P2 commit-deletion authorization inferred from `ActiveView` | `tracepack-go.md` `ActiveView`; impl plan phase 5 |
| P2 removed-hour terminal outcome for streaming output | [STO §5] Retention; `tracepack-go.md` `Result.Removed` and §7; impl plan phase 6 |

### P3 review round 4

| Finding | Resolution (v2.7) |
|---|---|
| P1 a crash between the boundary pack and its end object hides the barrier | P5 |
| P2 registry caching needs an observation and refresh contract | P5; [STO §5] Window puts per-capture entries in the scope snapshot |
| P2 bounded-end vector contradicts the epoch rule | [STO §5] Per capture (epoch closures, kept after eviction), Completeness; [STO §8] bounded unclean end vector |
| P2 segment view sentence | [STO §5] recovery bullet |
| P2 per-capture fields from registry-only evidence | P5 |
| P2 successor ordering for every writer | P5 |
| P2 epoch barrier and closure sentences not inventoried | [STO §5] Completeness ("still open") |
| P2 removed outcome through the CLI | `tracepack-go.md` §7; impl plan phase 6 |
| P2 converter end object | P5; [STO §5] Per capture includes converter archives presented for registration |

### P3 review round 5

Round 5 returned a new class of P1 introduced by the round-4 fix; the owner split the scope (G5-65).

| Finding | Resolution (v2.7) |
|---|---|
| P1 a write-ahead clean end closes epochs before the final records are uploaded | P5; end evidence enters the catalog only with the pack that holds the boundary ([STO §5] Per capture) |
| P2 registry observation and crashed-writer qualification | P5 |
| P2 disputed clean-stop `close_seq` | P5 |

### P3 review round 6 — VERDICT: ready

| Finding | Resolution (v2.7) |
|---|---|
| P2 the catalog observation must include barriers of captures outside the selected scopes | [STO §5] Window; `tracepack-go.md` `PackSource`; [STO §8] entirely cold capture |
| P2 clean-end eviction vector needs an eligibility-window qualification | [STO §8] clean end evicted, with the companion `cold` transaction lookup |
| P3 unconditional derivability sentence left standing | [STO §5] opening paragraph replaced whole |
| Recommended vectors | [STO §8] rebuild ordering, registration during a rebuild |

### P3 application review A1 — VERDICT: ready

| Finding | Fix |
|---|---|
| P3 the service-vector exclusion gave an inaccurate reason ("rather than bytes"), although corpus vectors already include rebuilds, paginated observations and moving retention boundaries | [STO §8] the split is stated by ownership: corpus vectors exercise views and what a reader or pack source computes; service vectors exercise catalog transactions and lifecycle execution |
| owner follow-up (2026-09-27): STO §3 named no actor for deleting lower-numbered fence objects, which Deletion and Retention do not cover | [STO §3] the removal rule covers packs and commit objects; lower-numbered fence objects MAY be deleted by the component that performs §4 Deletion |

## Changes v2.8 → v2.9: stateless recorder over a durable bus (owner decisions G5-80, G5-86, 2026-09-27)

Source: the log-service review of the specification and the owner's answers; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [STO §4] (new bullet) Recorder over a durable bus: producers assign capture identity and seq and publish to a bus that persists before acknowledging;
  the recorder is a set of stateless consumers that acknowledge only after the segment is durable; redelivery replaces spool recovery;
  interleaved segments of one scope are normalized by the merge;
  the capture descriptor supplies the producer-owned pack metadata through the catalog, and a record whose descriptor is unknown is deferred;
  closing a crashed producer's capture is split out as proposal P7 after review rounds 2 and 3, and such a capture stays `open` until then.
- [SEM §4] and [SEM §5] name the producer as the clock-step actor for a durable-bus capture; the pack writer preserves the events and nothing re-checks the rule.
- [FMT I-7] and [FMT §5] `flush_interval_ns` follow the producer's role and the consumer's flush interval; [STO §2] a bus consumer writes a subset per segment and may write several; [STO §3] takeover on lease expiry and the late commit-object write.
- [STO §8] durable-bus vectors.
- [SEM §5] a socket-refusal notification may source the transition record [FMT I-7] requires for an accepted-then-refused socket.
- [FMT I-12] seq may be assigned by the producer that hands the writer its records; a writer never renumbers a received seq.
- [STO §3] tool leases in the catalog for multi-instance publishing, a new publisher epoch per acquisition (G5-87); [OVW §6] ingest partitioned by tool deferred as a second-phase optimization.
- `tracepack-go.md` §2 and `tracepack-impl-plan.md` phase 2 updated: the writer accepts producer-assigned seqs.

## Changes v2.7 → v2.8: redaction by masking extracts (proposal P6, owner decisions G5-66..G5-76, 2026-09-27)

Source: proposal P6 revision 3 (kept outside the repository); two review rounds (round 2 ready).
Format version stays 1.0, because nothing is released.
E5 message structures and paths: the E5 redaction-paths research note, from SEMI E5-0813 (kept outside the repository).

Summary:
- [SEM §8] (new) redaction: records are stored in full; a consumer that is not privileged receives an extract written under a redaction policy.
  The policy's item rules (S/F, path pattern, domain) match on payload values; the screened message text is every captured byte after the frame prefix.
  Leaf contents are zero-filled with item headers and localized-string headers kept; an invalid text or an unresolved pattern gets one whole-text mask; texts without content are never masked.
  Each mask has an entry with an HMAC-SHA-256 digest; masked values are unavailable for every analysis; readers validate entries per record.
  An informative baseline covers S7, S13F6, S15 and S16 recipe content, with S10, S14 and S2F41 / S2F49 as per-site candidates.
  The conformance vectors move to [SEM §9].
- [FMT §5] tags 0x0031 `redaction_policy` and 0x0032 `redaction` with their nested registries; [FMT §9] `digest_algorithm`;
  [FMT §4] `redaction-present` defined; [FMT §2] redaction digests; [FMT §16] redaction vectors.
- [FMT I-8], [FMT I-11], [FMT §7.2], [FMT §8], [FMT §13] and [FMT §15] scoped for masked extracts: stored packs keep every byte; extracts are never repaired into patches; downloads to consumers that are not privileged are masked extracts.
- [SEM §2], [SEM §3], [SEM §6] and [SEM §7.3] follow: evidence grades and reclassification apply only to values that are not masked.
- [STO §2] `extract` row and [STO §3] access requirement; [OVW §1], [OVW §2] and [OVW §6] (policy file format and key management; capture-time redaction with escrow, as a cost analysis);
  `tracepack-go.md` (`Extract`, `Reader` validation, `Repair` rejects extracts, `dump --sml` rendering) and `tracepack-impl-plan.md` (new phase 7) updated to match.
- Moved out: the policy file format, key management, the access-control model and capture-time redaction with an escrowed original (G5-72, G5-74).

### P6 review round 1

| Finding | Resolution (v2.8) |
|---|---|
| P1 the whole-text range was undefined for over-long captures, so bytes beyond the declared length could escape | [SEM §8] Message text: every captured byte after the 14-byte prefix, whatever the declared length; a writer that cannot screen fails the extract; [FMT §16] declared-length vectors |
| P2 path resolution and localized-string validity not total | [SEM §8] Paths: every step requires a list, a failed branch fails the pattern, an empty `*` succeeds; a 1-byte format-22 body is invalid |
| P2 empty matches and range validation underspecified | [SEM §8] Masking (target bytes, empty targets yield no entry) and Marking (canonical ranges, already-zero bytes included, reader validation) |
| P2 C8/C11 contradicted by denial replies | [SEM §8] a valid text without content bytes is never masked; baseline note; denial vectors |
| P2 digest representability and comparison | [SEM §8] Policy (domain length) and Digest (algorithm, key id, byte-equal domain, encoding-sensitive equality); two test keys ([FMT §2], [FMT §16]) |
| P2 precedence for interpreted values and rendering | [SEM §8] Masked record; [SEM §2] evidence grades; `tracepack-go.md` §7 rendering |
| P2 F-4 rule vs [FMT I-3] | [SEM §8] F-4 skips `redacted` records and marks the block `partial`; [SEM §7.3] |
| P2 inventory gaps and contradictory acceptance criteria | [FMT I-8], [FMT I-11], [FMT §7.2], [FMT §8], [FMT §13]; [SEM §1]–[SEM §3]; impl plan §4 and phase 7 criteria; [OVW §2] phases; repair rejects extracts |
| P3 "a policy that names the wrong path" | proposal only (limits narrowed to unresolved paths) |

### P6 review round 2 — VERDICT: ready

| Finding | Resolution (v2.8) |
|---|---|
| P2 the reader's checklist and the fallback scope were incomplete | [SEM §8] Marking: structural checks at bootstrap, per-record checks at read time, wholly masked records, annotation scope, FMT rejection rules kept separate |
| P2 when validation happens was unclear | [SEM §8] Marking; `tracepack-go.md` `Reader`: a defect affects only its records; [FMT §16] early/late vector |
| P2 extraction from masked inputs | [SEM §8] Marking; `tracepack-go.md` `Extract`: masked inputs rejected before output; [FMT §16] vector |
| P2 remaining inventory rows | [FMT §8] `raw`; [SEM §7.3] `partial`; `tracepack-go.md` `Reader`; impl plan phase 7 keeps F-4 out of scope |

### P6 application review A1 — VERDICT: ready

| Finding | Fix |
|---|---|
| P2 `digest_algorithm` listed among the payload enums | moved to the pack-metadata enums of [FMT §9], noted as nested in `redaction_policy` |
| P2 FMT Depends-on omitted the redaction contract | [FMT] Depends on adds [SEM §8] |
| P2 impl plan phase 6 corpus scope reached phase-7 work | phase 6 generates the [FMT §16] vectors except the redaction vectors; phase 7 generates and accepts them |
| Proposal gap: the extract-input vector rejected any extract, the rule only masked ones | vector aligned with the rule in [FMT §16] and P6: an unscreened extract holds records in full and is a valid source (owner decision G5-76) |

## Go reference implementation: module path (owner decision G5-77, 2026-09-27)

Specification version unchanged (v2.8); only `tracepack-go.md` and `tracepack-impl-plan.md` change.
- Module path `github.com/arloliu/go-secs/v2/tracepack` (R3-4) → `github.com/arloliu/go-secs/tracepack`, nested in `tracepack/`, tags `tracepack/vX.Y.Z`:
  the go command resolves the old path to the directory `v2/tracepack/`, so it would not be fetchable outside the repository.
- Local development through `go.work`; a released tracepack requires a released go-secs v2 version; phase 0 verifies resolution from outside the repository.

## Go reference implementation: repository integration and release order (owner decisions G5-78, G5-79, 2026-09-27)

Specification version unchanged (v2.8); only `tracepack-go.md` and `tracepack-impl-plan.md` change.
- `go.work` stays local and gitignored;
  `tracepack/go.mod` has no `replace` and requires a `main` pseudo-version until a go-secs release suffices (impl plan §2.1).
- Phase 0 gains the Makefile targets, a separate CI job (blocking workspace leg, advisory `GOWORK=off` consumer leg) and the `tracepack/vX.Y.Z` release steps.
- go-secs v2.5.0 is released first; the first tracepack release requires v2.5.0 or later.

## Changes v2.9 → v2.10: outbound observation time (2026-09-28)

Source: the go-secs v2.6.0 recorder prototype, which timed the frames it sent when their write returned
and so recorded replies up to 170 µs before the frames they answered; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [SEM §4] a frame the vantage sends itself is observed complete when it is handed to the socket, not when the send returns,
  so its `ts_utc_ns` never follows that of a reply the peer sends in answer.

## Changes v2.10 → v2.11: coverage matching (owner decision G5-89, 2026-09-28)

Source: the Go reader, whose `Iterate` must report a `coverage` hit as `incomplete` ([FMT §13])
while no nested tag of `coverage` is required; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [FMT §5] a reader matches a `coverage` entry by its own seq range and time interval, both inclusive;
  an absent bound is unbounded, an inverted entry intersects every query of its capture,
  and an entry without `capture_id` belongs to the pack's capture.
- [STO §5] Completeness points at that rule.
- [FMT §16] the provisional S1F3 vector with its F-3 S/F structure present waits for that structure,
  which format 1.0 does not define ([SEM §7.1], [OVW §6]); the header-scan variant stays.
- Whether a writer must fill every nested tag stays open for `Repair`, which writes all of them.

## Changes v2.11 → v2.12: copy-field availability follows field_validity (owner decision G5-90, 2026-09-29)

Source: the Go reader, which took a copy field's availability from the payload in authoritative mode on a non-attested block
and from `field_validity` otherwise,
so a log-converted record whose source lacked System Bytes matched a query for its placeholder bytes only when its pack was not attested; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [FMT §7.2] `field_validity` also records which identities a log conversion established from its source ([STO §7]);
  availability follows the stored bit alone, and the payload supplies only the value.
- [SEM §7.4] authoritative evaluation keeps the payload's values and the stored availability.
- [FMT §7.2], [FMT §12] a set bit requires the field's bytes in the payload: an attesting writer rejects a record that lacks them, a full read and `verify` report it, and an authoritative query treats the field as unavailable.
- [SEM §2] the reconstruction contract keeps an identity its source lacks unavailable, whatever placeholder bytes the frame needs.
- [FMT §16] query vectors for a clear bit over payload bytes and for a set bit over missing bytes, in both modes, attested and not.
- Rejected alternative: the writer computing `field_validity` from the payload length, which would break the converter contract of [STO §7].

## Changes v2.12 → v2.13: format revision (proposal P9, owner decisions G5-91..G5-99, 2026-09-29)

Source: the weight and small-message overhead review of 2026-09-29 (kept outside the repository), the owner discussion of the same day,
and proposal P9 after six review rounds (round 6 ready).
P9 is closed: applied as v2.13; its last text is at commit `cd5c171`.
Format version stays 1.0, redefined in place once, before any production use ([FMT §14]):
the byte layout of the header section and of the record header changed, and packs written by tracepack v0.1.0 are unsupported.

Evidence (measured with the tracepack Writer before this revision, zstd default level, block validation on; the benchmark is kept outside the repository):
*idle* traffic is Linktest every 30 s, S1F3/S1F4 every 5 s and S1F1/S1F2 every 60 s (30.7 wire bytes per message);
*busy* adds S6F11 every 1–3 s, an S6F1 trace every 1 s and S2F41 every 5 min (77.7 wire bytes per message).

| Bytes per record, one block per pack | idle, 5 min pack | idle, 1 h pack | busy, 1 h pack |
|---|---|---|---|
| tracepack (row layout, 56-byte header) | 29.1 | 21.6 | 55.3 |
| zstd of timestamp, direction and frame | 10.0 | 9.5 | 44.6 |
| zstd of SML text | 11.8 | 11.9 | 61.8 |
| wire | 30.7 | 30.7 | 77.7 |

- The record header cost about 17 bytes per record after compression, whatever the message size; a timestamp and a direction alone cost about 5.7.
- Transposing the header section into byte columns, with every field kept, lowered the header cost from 17.2 to 9.6 bytes per record (idle) and from 16.7 to 9.2 (busy);
  a higher zstd level does not close the gap (row layout 21.4 → 19.8 bytes per record at the best level, columnar about 14.5 at every level).
- Closing a block every second multiplies the idle cost by 4.8 and the busy cost by 2.3, hence merge coalescing.
- One 4 MiB block of busy traffic (31,505 records): compressed 1,816,820 → 1,532,637 bytes (−15.6 %); encode 14.8 → 11.8 ms; full decode 2.57 → 3.31 ms (untranspose 0.66 ms).
- Columnar block body by record-header content, bytes per record (idle / busy, one hour): 56-byte header 14.7 / 49.3; without the copies 13.8 / 47.8;
  with `mono_ns` as a residual 11.2 / 45.6 and without `mono_ns` 9.2 / 43.8 (both rejected); payloads only 3.8 / 38.5.
  `trailing_bytes`, `fidelity` and `decode_status` each cost under 0.1 bytes per record.

Summary:
- [FMT §6] the header section stores the record headers column by column, byte `j` of record `i` at `j × record_count + i`;
  every rule on a record header reads the gathered bytes, and a block of one record is laid out as before (G5-92).
  Every block read is full: the header-only read level is removed, and [FMT I-2] runs on the gathered headers before any record is used (G5-98).
- [FMT §7.1] the record header is 44 bytes and no longer copies the HSMS message header (`session_id`, `stream`, `function`, `ptype`, `stype`, `system_bytes`, `record_flags.W`);
  the extension area starts at byte 44 (G5-97, G5-98).
  [FMT §7.2] predicates read those fields from the payload, available only where `field_validity` is set;
  every writer rejects a set bit whose bytes the payload lacks when the record is appended.
  [FMT I-10] and the `copy` class are retired, and [FMT I-11] no longer names a quality bit.
- Retired, numbers never reused (G5-94, G5-96, G5-98):
  pack-metadata tags `schema_version` (0x0001) and `blocks_validated` (0x0030), never written even from preserved unknown entries ([FMT §5]);
  F-3 `max_payload_len` (0x0004) and `content_bytes` (0x0006), F-5 `content_bytes` now summing F-2 `uncompressed_len` ([FMT §10]);
  `quality` bits 3 (`decode-failed`) and 6 (`no-mono`) and `record_flags` bit 0 (W) ([FMT §9]);
  `pack_role` 5 (`correction`), with every correction rule ([FMT] I-6, I-11, I-12, §5, §9; [SEM §1], [SEM §6]; [STO §1], [STO §2], [STO §6], [STO §8]; [OVW §3], [OVW §6]).
- [FMT §5], [STO §6] a replacement set has exactly one member: a merge writes one archive per scope whatever its size, and other set values reject the file (G5-94).
- [FMT §10] F-4 is an absent, undefined slot and F-3 tags 0x0010–0x001F are reserved without a planned structure; [FMT §2] the index-hash rule is removed;
  [SEM §7.1]–[SEM §7.4] define no index of HSMS header fields or ids: queries scan payloads, and the provisional and authoritative query modes with `header-validated` are removed (G5-97, G5-98).
- [SEM §6] readers offer derived predicates instead of the retired bits: a decode state (malformed, clean or unknown, where unknown never counts as clean) and no monotonic time;
  exclusion by `decode_status_counts` counts unknown elements as possibly malformed.
- [SEM §8] redaction item rules match the S/F in payload bytes 6 and 7 whatever `field_validity` says, as they matched the payload before.
- [SEM §7.2] a primary without an available SessionID or System Bytes has no key, and a reply-direction record in its window whose key or S/F fields are unavailable turns `unmatched` into `incomplete` (G5-99, from application review A1); [SEM §9] vector.
- [FMT §12] a writer SHOULD validate each block after encoding it (decode, gather, I-2) and commits nothing to the pack metadata;
  [FMT §13] bootstrap checks the file header and format version; [FMT §14] records the one-time redefinition and the deployment precondition;
  [FMT §16] vectors for HSMS header fields, gathered headers, `record_header_len` 45–55, retired tags, and a tracepack v0.1.0 sample.
- [STO §2] only `segment`, `archive` and `repair` packs take part in views, merges, registration and deletion; any other role is reported and left to Retention.
  [STO §4] a merger SHOULD coalesce small blocks by a greedy grouping up to its block size threshold (G5-93); attestation is removed;
  a bus consumer no longer owns `schema_version`.
  [STO §8] vectors follow.
- [OVW §3], [OVW §4] terminology and Figures 2 and 3 follow; [OVW §6] footer indexes are no longer planned.
- `tracepack-go.md` §3, §5.5 and §7 and `tracepack-impl-plan.md` (the format-revision step, phases 2, 3, 5, 6 and 7) updated;
  phase 4 is `Verify`, then `Repair` once proposal P10 is decided; `Recover`, the liveness anchor and the spool helpers wait for a local-spool recorder (G5-91, G5-95).
- Moved out: a storage view without commit and fence objects, as proposal P10 (G5-95).
- Corrected while applying: P9 said a one-record block of tracepack v0.1.0 reads correctly under the new layout.
  That held for the transposition alone; with the 44-byte header it passes I-2 but its fields from byte 36 on are misread ([FMT §14]).
  The owner decision (such packs are unsupported, detection not guaranteed) is unchanged.

### P9 review round 1

| Finding | Resolution (v2.13) |
|---|---|
| P0 ×4 on the storage view without commit objects: witness eligibility after a repair, containment proof, listing coherence against deletion, catalog visibility of durable segments | split out as proposal P10 (G5-95); not applied |
| P1 ×3 on that view: byte identity at the bus boundary, byte-for-byte re-emission by a repair, the completeness observation contract | open in P10 |
| P1 the v0.1.0 compatibility wording overstated detection | [FMT §14] such packs are unsupported, detection is not guaranteed, deployment precondition; [FMT §16] sample |
| P1 the retirements lacked a read-side contract | per-tag write, read, reserved-number and validation rules in [FMT §5] and [FMT §10]; plan scope follows the deferred `Recover` |
| P2 the measurements could not be verified in review | labelled as measured outside the repository; the format-revision step adds an in-repository benchmark |

### P9 review round 2

| Finding | Resolution (v2.13) |
|---|---|
| P1 an unknown role could still enter the active view | [STO §2] roles in the tiers; [STO §5] registration |
| P1 the change table left correction rules and the plan stale | every correction rule removed or narrowed to repairs (Summary) |
| P1 retiring F-3 `content_bytes` conflicted with the footer merge rule | [FMT §10] F-5 aggregates F-2 or F-3 values; copied F-3 lists keep retired tags as data; [FMT §5] retired numbers never written from preserved entries |
| P1 the coalescing SHOULD had no run rule | [STO §4] greedy grouping in seq order by header length and threshold; a group of one is copied verbatim |
| P1 the validating writer needed a transpose-aware path | [FMT §12] decode, gather the headers, then I-2 |
| P1 versioning needed the owner's explicit exception | [FMT §14] one-time exception; [FMT §16] corpus identified by spec version |
| P2 benchmark reproduction | a done criterion of the format-revision step |

### P9 review round 3

| Finding | Resolution (v2.13) |
|---|---|
| P1 bus-consumer metadata still required `schema_version` | [STO §4] removed from the values a consumer owns |
| P2 the Go guidance still allowed a struct view of the header section | `tracepack-go.md` §3: only of the gathered row buffer |

### P9 review round 4 (after G5-97 and G5-98)

| Finding | Resolution (v2.13) |
|---|---|
| P1 P9 still kept removed read behavior | [FMT I-2], [FMT §6] every read full; [FMT §12] validation untransposes before I-2 |
| P1 the 44-byte minimum was missing from footer rules and extension guidance | [FMT §6], [FMT §7.1], [FMT §10] F-2 and footer validation; extension area from byte 44; 45–55 vector |
| P1 attestation and validation-status rules outside the change table | removed from [FMT] I-14, §12, §13, [STO §4], [STO §6], [STO §8] |
| P1 deleted index designs still had normative dependencies | [FMT §2] hash rule, [SEM §7.3] extraction, [SEM §8] F-4 marking and I-10 citation removed; [FMT §10] F-4 slot kept absent |
| P1 an unknown `decode_status` could pass the candidate rule | [SEM §6] three-valued decode state; exclusion by `decode_status_counts` |
| P1 the corpus edit missed validity and redaction cases | [FMT §16] HSMS header field vectors, redaction selected by payload S/F, no validation statuses |
| P1 the Go API and plan edit lists were incomplete | impl plan format-revision step; `tracepack-go.md` §3, §5.5, §7 |
| P2 retired-tag and present-F-4 input treatment | [FMT §10]; [FMT §16] vector |

### P9 review round 5

| Finding | Resolution (v2.13) |
|---|---|
| P1 a retired quality bit remained in two rules | [FMT I-11], [FMT §7.2] |
| P1 removed index designs had unnamed normative uses | [FMT §10] F-3 range reserved without a planned structure; [SEM §7.1], [SEM §7.4] scan payload fields |
| P1 later phases still required validation statuses and the F-4 rule | impl plan phases 6 and 7 |
| P2 the Boolean decode API | `DecodeStatus.Malformed` and `DecodeStatus.Clean` ([SEM §6], `tracepack-go.md` §3) |

### P9 review round 6 — VERDICT: ready

| Finding | Resolution (v2.13) |
|---|---|
| P2 name the retired Go role constant | impl plan format-revision step (`PackRoleCorrection`) |
| P2 P10's retired-bit example | P10 §3 item 3 (P10 rejected later, G5-101; text at `69767cf`) |

### P9 application review A1

| Finding | Fix |
|---|---|
| P1 the Go payload helper reported every field of a short frame unavailable | `tracepack-go.md` §3: unavailable per field, when its bit is clear or its bytes are missing |
| P1 transaction outcome undefined when key fields are unavailable (open since before v2.13) | [SEM §7.2] unavailable key fields (owner decision G5-99); [SEM §9] vector; impl plan phase 5 test |
| P2 `tracepack-go.md` claimed to implement v2.13 before the code does | it targets v2.13; the code follows with the format-revision step |

### P9 application review A2 — VERDICT: ready

No findings: the three A1 findings are resolved, and G5-99 agrees with the eligibility window, the completeness rule and [FMT §7.2].

## Changes v2.13 → v2.14: verification outcomes (owner decision G5-100, 2026-09-29)

Source: planning the Go `Verify`, which found the four outcomes of [FMT §13] named but not defined; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [FMT §13] verification and recovery: a block fails on its envelope, body CRC, codec, I-2 or F-2 envelope agreement;
  with a valid footer, a block whose envelope fails is passed by its F-2 entry, and each block's records are checked against its F-2 entry and F-3 summary.
  The outcome is the first that applies of `corrupt-middle`, `unfinalized`, `finalized-truncated`, `finalized-inconsistent` (new) and `finalized-consistent`.
- [FMT §13] writer defects in a validated block (a `field_validity` bit beyond the payload; a transport-event or annotation record with a nonzero `field_validity` or an invalid TLV body;
  seqs not increasing across blocks; a block over two UTC hours) are reported and never change the outcome.
- [FMT §13] the report states finalization, the end of the validated prefix and, with a valid footer, the seq ranges and time intervals of the failed blocks;
  an unreadable file header or pack metadata is an error.
  The guarantee covers every validated block, and the validated prefix without the footer.
- [FMT §10], [FMT §13] a block whose envelope agrees with its F-2 entry but whose records do not is read, and the read is `incomplete`,
  so that every validated block is readable, as `finalized-inconsistent` promises.
  A reader that prunes by a valid footer trusts it, so an index that misstates a block consistently can hide that block's records from a pruned read;
  `verify` reports such an index.
- [FMT I-5], [FMT §11] a trailer that places the footer before the end of the pack metadata does not finalize the file, as a reader already treated it.
- [FMT §16] verification vectors, one per outcome, plus a writer defect of each kind.
- [OVW §6] the deferred item is locating blocks after an envelope the walk cannot account for, in a pack without a valid footer.
- `tracepack-go.md` §3: `Verify` takes options and returns an error for an unreadable pack.

### Verification outcome review rounds 1–3 — VERDICT (round 3): ready

| Finding | Resolution (v2.14) |
|---|---|
| P1 a pruned read trusts a valid footer whose index misstates a block while staying consistent with itself | [FMT §10] the limitation stated; `verify` reports such an index |
| P1 the I-12 and I-13 writer defects cannot coexist with a valid footer | [FMT §13] they come with an invalid or disagreeing footer, which makes the outcome `finalized-inconsistent` when no earlier outcome applies |
| P1 a trailer placing the footer inside the pack metadata met I-5 while the reader rejected it | [FMT I-5], [FMT §11] |
| P1 ×2 boundary multiplicity in the F-3 comparison, the footer budget error; P2 ×2 test construction | the Go implementation plan |

## Proposal P10 rejected (owner decision G5-101, 2026-09-29)

P10 (a storage view without commit and fence objects) is closed as rejected; its last text is at commit `69767cf`.
The storage profile does not change: the catalog stays a cache rebuilt from the packs plus the commit and fence objects ([STO §5]),
and `Repair` follows [STO §2], §5 and §6, with `patch_base` supplied by its caller.
The review findings listed as open in P10 under the v2.13 entry are closed with it.

## Changes v2.14 → v2.15: repair (owner decisions G5-102..G5-106, 2026-09-30)

Source: planning the Go `Repair`, which found the patch's content, its lost ranges and the cases it must refuse unspecified; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [FMT §5] a writer writes `capture_id`, `seq_first`, `time_start` and `time_end` in every `coverage` entry it declares, and `seq_last` when the upper bound is known (G5-102);
  inherited entries are carried as data, unknown nested tags included.
  The `seq_start` row gives a patch without records the damaged pack's `seq_start`.
- [FMT §13] repair: every validated block copied byte for byte, those after a failed block included (G5-105);
  the footer rebuilt from the copied records, never propagated;
  `supersedes` names only the damaged pack, also a patch (G5-104).
- [FMT §13] new `coverage`: a trusted valid footer gives each failed block's F-3 seq ranges within its F-2 times;
  a footer that a validated block disagrees with, or no valid footer, gives one entry per lost run, bounded by the seqs of its validated neighbours, within the scope's hour (G5-106);
  the residual trust is stated.
- [FMT §13] repair writes nothing for a `finalized-consistent` pack, a pack that is not stored, a period outside one hour or a block outside it,
  an I-12 or I-13 writer defect, a lost run without a seq between its neighbours, or records breaching the metadata's commitments (G5-103).
- [STO §6] a patch keeps the scope, capture, period, capture-level tags and compaction lineage of the pack it repairs, with `scope_generation` 0.
- [FMT §16] repair vectors.
- `tracepack-go.md` §3: `Repair` takes the pack as `io.ReaderAt` and size, a destination and options, and states its refusals and its error contract.
- Impl plan phase 5: the view question of a patch naming a patch is settled before `ActiveView`.

### Repair plan review rounds 1–3 — VERDICT (round 3): ready

| Finding | Resolution (v2.15) |
|---|---|
| P0 a valid footer that misstates a failed block would make the patch under-report the loss | G5-106: the footer is trusted as for pruning, unless a validated block disagrees with it; residual trust stated in [FMT §13] |
| P0 an empty interval between a failed block's neighbours would drop its loss | G5-103: repair is refused |
| P1 the scope hour as a loss interval assumed a stored pack inside one hour | G5-103: a pack that is not stored, a period outside one hour and a block outside it are refused |
| P1 inherited `coverage` entries could lose unknown nested tags | [FMT §5]: carried as data, nested order and reserved bytes normalized |
| P0 ×1, P1 ×8 capture identity, analysis and budget errors, arithmetic and footer limits, the Writer seam, source changes, the error contract, test fixtures | the Go implementation plan |

## Changes v2.15 → v2.16: transitive supersession (owner decision G5-107, 2026-09-30)

Source: the view question of a patch naming a patch, which G5-104 left to the design of `ActiveView`; no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [STO §4] a patch based on G (a commit object, and `patch_base` = G's `replacement_set_id`) removes the packs it names from the view,
  also when a later patch names it, so supersession is transitive (G5-107).
  A patch may name patches in the view,
  and no chain of `supersedes` is circular because patch registration is serialized.
- [STO §4] Merge's cumulative `compacted_from` lists every generation-0 pack that a patch based on G names,
  those of a replaced patch included,
  so a segment that a replaced patch replaced is folded and becomes deletable.
- [STO §5] a coherent observation lists the replaced patches whose `supersedes` the view applies.
- [STO §8] vector: a patch of a patch, for a segment and for the generation's member,
  through a rebuild, the folding merge and deletions.
- [FMT §5] `supersedes` removes the named packs, not only segments,
  and they stay removed when a later patch replaces the patch;
  [FMT §13] repair of a patch says so.
- Impl plan phase 5: `ActiveView` and `Merge` follow the rule.

## Changes v2.16 → v2.17: merge (owner decisions G5-108..G5-112, 2026-09-30)

Source: planning the Go `ActiveView` and `Merge` (impl plan phase 5a), whose four review rounds found the merge's inputs, conflicts, lineage and output metadata underspecified;
no proposal document.
Format version stays 1.0, redefined in place under the extended exception of [FMT §14]:
`classifier` and `max_frame_len` became repeatable, and `compacted_from` is absent from a pack whose lineage list is empty,
so a reader written for v2.13 to v2.16 rejects some packs a v2.17 writer writes, while every pack those versions wrote stays valid.
Publication evidence, checked 2026-09-30:
the remote's only tracepack tag is `tracepack/v0.1.0` (`git ls-remote --tags origin 'tracepack/*'`);
the Go module proxy lists only `v0.1.0` for `github.com/arloliu/go-secs/tracepack`;
the only tracepack GitHub release is `tracepack/v0.1.0`, "writer and classifier" (2026-09-28),
whose changelog entry records a writer and no reader, built on spec v2.10, before the v2.13 redefinition (`tracepack/CHANGELOG.md`).
No reader of the redefined format has been published.

Summary:
- [FMT §5] `classifier` and `max_frame_len` are repeatable: a recorder or converter writes one value, a merger every distinct value of its inputs;
  with several `max_frame_len` values the pack does not say which one a record was classified under (G5-108).
  [FMT I-11] names the classifiers; [SEM §3] `oversized` is decided against the `max_frame_len` in force where the record was classified.
- [FMT §5] `compacted_from` is present when a pack's lineage list is non-empty — a generation's as its merge folds it ([STO §4]), a patch's inherited from the pack it repairs ([STO §6]) — and absent otherwise, whatever `compaction_level` is (G5-111);
  [STO §7] item 9: a converter's archive has none, and neither has a merge whose view holds only such an archive.
- [FMT §5] the `seq_start` of an archive without records is the largest `seq_start` of the merge's inputs (G5-112).
- [FMT §14] the in-place redefinition of format 1.0 stays open until the first published release of a reader of the redefined format,
  and the changes of v2.17 fall inside it.
- [FMT I-12] a merge that finds a conflict fails (G5-110); [FMT I-14] a merger reads every input block in full.
- [STO §4] Merge: every block of every input is read in full, and an input that is not `finalized-consistent` fails the merge, which publishes nothing;
  the input is repaired first (G5-109).
  Each input's period and blocks lie in the scope's hour, a non-empty input's `seq_start` is its first record's seq, and its records keep its own commitments;
  a `finalized-consistent` input that breaches these is not repaired by Repair and waits for an operator.
  The capture-level tags are listed and equal in every input, `source_ref` as the same ordered list, duplicates included.
- [STO §4] Merge: overlaps are clusters of chained F-2 seq ranges;
  a one-block cluster is copied with its F-3 list, exact duplicates are dropped after they were read, and every other cluster is resolved record by record;
  resolved records fill new blocks within the block size threshold, an oversized record alone.
- [STO §4] Merge: a record conflict fails the merge, which publishes nothing and reports every conflict; both versions stay in the view (G5-110).
- [STO §4] Merge: the archive's file header and pack metadata tag by tag,
  with the period clamped to the i64 range, each `coverage` entry carried once, and the tags and unknown top-level entries that are not carried.
- [STO §4] Deletion: the rules made precise under a complete-observation premise:
  members ranked below G, committed or not; patches based below G, on a missing generation or on none while G exists;
  uncommitted patches based on G kept.
- [STO §8] vectors: defective inputs, inputs breaching their scope or metadata, a conflict of three versions, mixed classifiers, interleaved bus segments, a reordered `source_ref`,
  a converter's archive merged twice, an incomplete set, a stale patch whose base is gone, and an archive without records;
  the two existing conflict vectors now fail the merge.
- Proposal P2: G5-109 settles the first two bullets of its §1; P2 stays deferred for its recovery items.
- `tracepack-go.md` §3: `ActiveView` takes a complete observation and `PackInfo` values built only from decoded bytes;
  `Merge` takes the `View`, requires `OnConflict`, returns `ErrMergeInput`, `ErrMergeConflict` and `ErrMergeLimit`, and states what an error leaves in `dst`.
- Impl plan: phase 5 split into 5a (`ActiveView`, `Merge`, Writer seams; in progress), 5b (`MergeIterate`) and 5c (`FindTransaction`, `PackSource`, listing views, retention).

### Merge plan review rounds 1–4 — VERDICT (round 4): ready

| Finding | Resolution (v2.17) |
|---|---|
| P0 deduplicating `source_ref` would break annotations' `source_index` | [STO §4] `source_ref` is a capture-level tag: the same ordered list in every input, duplicates included |
| P0 the Writer's checks miss an input's scope and its own commitments | [STO §4] per-input checks of period, block hours and own commitments; Repair leaves such a `finalized-consistent` input to an operator |
| P0 a non-empty input's `seq_start` could disagree with its first record and pass into the archive | [STO §4] per-input check: `seq_start` equals the first record's seq |
| P1 a converter's archive has no generation-0 ancestors for `compacted_from` | G5-111: [FMT §5], [STO §7] item 9 |
| P1 the `seq_start` of an archive without records was undefined | G5-112: [FMT §5] |
| P1 oversized records in record-level resolution | [STO §4] the new-block size rule; the archive's period clamped to the i64 range |
| P1 the `ActiveView` validation boundary | [STO §4] Deletion: the precise rules under a complete-observation premise; `tracepack-go.md` §3 |
| P1 ×2 conflict diagnostics lost on cancellation or without a callback | G5-110; `tracepack-go.md` §3: a required `OnConflict`, and `ErrMergeConflict` only once every block was compared |
| P2 `compacted_from` order and `coverage` equality | [STO §4] a `coverage` entry carried once, compared on its nested entries; the order in the Go implementation plan |
| P2 ×2 the format-version explanation and its publication evidence | [FMT §14] the redefinition stays open until a reader of it is published; the dated evidence in this entry |
| P1 ×6, P2 ×1 output identities and trust in the `View`, the memory bound, `PackInfo` built from decoded bytes (×2), verbatim F-3 amplification and pending coalescing units against the output footer budget, task checkpoints | the Go implementation plan |

## Changes v2.17 → v2.18: epoch closure and capture-boundary records (owner decisions G5-113, G5-114, 2026-10-01)

Source: checking merged footers against footers recomputed from their records by [FMT §10] (impl plan phase 5a),
which found that the text did not say which record `close_seq` names when two end an epoch, nor what makes a record a capture-boundary record;
no proposal document.
Format version stays 1.0: no byte changes.
The rules write down what the Go writer, footer validation and `verify` already do.

Summary:
- [FMT §10] an F-3 `epoch` entry's `close_seq` is the lowest seq among the block's records that end the epoch, socket-close events and clean `stop`s;
  the aggregation rule takes the minimum `close_seq` present in place of "kept when present" (G5-113).
- [FMT §10] a capture-boundary record is a transport-event record whose payload is a valid TLV body with `event` = capture-boundary;
  quality bit 0 does not make a record one, and an absent `boundary_kind` is written as 0 (unknown);
  a transport-event record whose payload is not a valid TLV body adds no `boundary` entry and no `close_seq` (G5-114).
- [FMT §10] the epoch a record ends is the one in its own record header, so a clean `stop` sets `close_seq` only in its own epoch's entry;
  the capture's end is shown by the `stop` `boundary` entry (G5-114), to which [SEM §7.2] closure evidence now points.
- [FMT §16] vectors:
  an epoch ended by a socket-close event and then a clean `stop`, in one block and across two blocks, with an F-5 stating the higher seq invalid,
  and in one block an F-3 entry stating it, with F-5 recomputed from it, `finalized-inconsistent`;
  quality bit 0 on a record that is not a capture-boundary record; a transport-event record whose payload is not a valid TLV body.

## Changes v2.18 → v2.19: the `seq_start` writer defect (owner decision G5-115, 2026-10-01)

Source: the merge plan's last review round, which found that `Merge` refuses an input whose `seq_start` is not its first record's seq,
while `verify` did not report it and repair refused such a `finalized-consistent` pack as needing no repair;
no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [FMT §13] a new writer defect: a first validated block whose first seq is not `seq_start`,
  or, when a failed block precedes it, not above `seq_start`;
  footer validation does not check it, so a finalized pack with it alone is `finalized-consistent`.
- [FMT §13] repair writes a patch for a `finalized-consistent` pack with that defect, as for a `finalized-inconsistent` one,
  its `seq_start` the first record's seq and no new `coverage`; the refusal for `finalized-consistent` applies only without the defect.
- [STO §4] the merge-input paragraph says repair corrects this breach, while the other breaches of a `finalized-consistent` input still need an operator.
- [FMT §16] verification and repair vectors for the defect.

## Changes v2.19 → v2.20: reads over several packs (owner decisions G5-116..G5-119, 2026-10-01)

Source: planning `MergeIterate` (impl plan phase 5b), whose plan review found that the text left open how copies of a record in several packs are compared, ordered and reported;
no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [SEM §7.4] Evaluation: a read over several packs selects scopes by capture and hour and reads every pack of their active views;
  forms overlap clusters across them, with a pre-read of blocks without an F-2 entry (G5-117);
  excludes a cluster only whole (G5-118); compares the stored record header and payload of every copy before filtering;
  yields every selected version of a conflict, marked, and lists every conflict of a compared cluster (G5-119), failing rather than omitting one under a limit;
  its guarantees cover the packs read and hold only where the indexes are true.
- [SEM §7.4] the order of such a read: capture order interleaved block by block (G5-116), time order through a watermark over the clusters' `ts_min`,
  the version order of a conflicting record, and the discovery order of the listed conflicts.
- [SEM §7.4] query table: row (a) reads every pack of the selected scopes' active views and excludes clusters, not packs or blocks; row (e) likewise.
- [STO §5] Completeness: time queries select scopes by hour and read every pack of their active views; record times exclude clusters, never packs.
- [FMT I-12] a reader yields every version of a conflict, marked, instead of keeping one copy.
- `tracepack-go.md` §3: `MergeIterate` takes `MergeIterateOptions` (`Order`, `MaxHeldBytes`, `MaxConflicts`); its memory is bounded in held block bytes, not by one hour per capture;
  `Result` carries `Conflicts` and `FooterErrs`, and defects and items name their pack.
- [SEM §9] vectors for reads over several packs.

### MergeIterate plan review rounds 1–5 and spec review rounds 1–2 — VERDICT (plan round 5, spec round 2): ready

| Finding | Resolution (v2.20) |
|---|---|
| P1 a misstated footer can break identity for truthful packs too | [SEM §7.4] the guarantees hold for the packs read as a whole, only where every block read and excluded is truthful; the absence of a mismatch report certifies nothing |
| P1 conflict truncation would omit a conflict from a successful read | [SEM §7.4] a bounded conflict list fails the read instead; `tracepack-go.md` §3 `MaxConflicts` |
| P1 conflict order depended on traversal; determinism unscoped | [SEM §7.4] discovery order per order, and determinism for the same ordered packs, bytes, query, order and limits |
| P1 the query table pruned packs before clustering | [SEM §7.4] row (a) and Selection; [STO §5] Completeness (spec round 1, P0) |
| P1 the one-hour memory bound does not hold for clusters spanning hours | `tracepack-go.md` §3 and the impl plan §4: held block bytes, bounded by a caller limit, not the process heap |
| P0 (spec round 1) excluded blocks also need a true F-3 summary | [SEM §7.4] Scope of the guarantees |
| P1 ×3 (spec round 1) time-order cluster key and drains, the representative of a version, computed summaries of blocks without an F-2 entry | [SEM §7.4] Exclusion, Conflicts and Order |
| P0 ×3, P1 ×11, P2 ×4 memory reservation, cancellation, ownership, loader outcomes, footer diagnostics, the test reference and read counts, validation | the Go implementation plan |

## Changes v2.20 → v2.21: transaction lookup from a primary (owner decisions G5-120..G5-138, 2026-10-02..03)

Source: planning `FindTransaction` and `PackSource` (impl plan phase 5c, split into 5c1..5c3 by G5-120),
whose plan review found that [SEM §7.2] left open how a lookup is bounded, what makes a record a primary, a bound or a closure, how conflicts and a defective index affect it, and how its source stays consistent;
no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [SEM §7.2] a lookup from a primary named by capture, seq and hour (G5-122, G5-124): definitions of the primary (G5-125), candidate, possible reply, same-key and possible same-key primary, closing record and outcome records;
  the window bounded only by records read (G5-135), evidence closures checked against them;
  conflicts at or above the primary, and blocks disagreeing with their F-2 entry, making it `incomplete` (G5-126, G5-132..G5-134);
  the comparison covering the scopes read (G5-136); the scopes read, bounded by the caller and searched above the primary only (G5-121, G5-129);
  the conditions that prevent `unmatched`, and the result rules (G5-127).
  The closure-evidence sentence now names a record that ends the epoch or a clean `stop` record, not the `close_seq` and `boundary` entries.
- [SEM §6] the epoch-wide effective-quality rule as a lookup evaluates it (G5-130); F-5 entries do not establish closure for a lookup.
- [SEM §7.4] row (d) finds a primary, then runs §7.2's lookup.
- [STO §5] Observation of a lookup (G5-128): one observation per lookup, fixed before any record is read, its scopes from one catalog snapshot or a coherent observation, never switched;
  Completeness: which epochs a `stop-unclean` leaves open is decided per reader — other queries from the per-capture entry, a transaction lookup only from a closing record it read (G5-135).
- [FMT §10] a transaction lookup relies on neither `close_seq` nor a `boundary` entry alone and reads the record they name.
- [STO §5] Completeness: a `stop-unclean` gap interval whose start exceeds its end meets every time range (G5-137).
- [SEM §7.2] an evidence closure contradicts the records only when no version's bytes at its seq are the closing event; a conflicted closing seq is reported as the conflict only (G5-138).
- [STO §8] the "bounded unclean end evicted" service vector restated for G5-135; two observation vectors.
- [SEM §9] lookup vectors.
- `tracepack-go.md` §3: `FindTransaction(ctx, src, TxKey, TxOptions)`, `TxResult`, `PackSource.Observe` and `Observation`; the listing-backed source, the evidence provider and `(*Reader).Stats()` wait for 5c2 (G5-123, G5-131).
- Impl plan: 5c split into 5c1 (`PackSource`, `FindTransaction`), 5c2 (listing-backed source) and 5c3 (retention).

### FindTransaction plan review rounds 1–5 and precision pass — VERDICT (precision pass): no P0; precision fixes applied

| Finding | Resolution (v2.21) |
|---|---|
| P0 a lookup's source calls could see different states | [STO §5] Observation of a lookup (G5-128) |
| P0 a conflicting record could bound or empty the window; conflicts across scopes went unseen | [SEM §7.2] any conflict at or above the primary → `incomplete` (G5-132), conflicts across scopes by seq and hours (G5-133) |
| P0 an unevaluated pack could yield `unmatched` | [SEM §7.2] a pack with `quality_evaluated` false prevents `unmatched` |
| P0 a primary's unavailable stream could fake or hide a match | [SEM §7.2] association key vs match fields; decidable candidates |
| P0 a skipped `ordering-uncertain` record below the primary | [SEM §7.2] `ordering-uncertain` at any seq of the scopes read (G5-130) |
| P0 a footer-claimed `close_seq` could empty a window | [SEM §7.2], [STO §5] closure only from records read (G5-135) |
| P0 stopping early hid a later scope's version | [SEM §7.2] every scope up to the caller's bound is read |
| P0 another version in an earlier, unread hour | [SEM §7.2] the comparison covers the scopes read (G5-136) |
| P1 a defective index breaks order and identity | [SEM §7.2] such a block makes the lookup `incomplete` (G5-134) |
| P1 an uncertain later primary with unavailable fields | [SEM §7.2] possible same-key primaries end eligibility |
| P1 coverage matched on seqs alone | [SEM §7.2] [FMT §5]'s conjunction: the window's seqs and the hours read |
| P1 cold fallback after the observation | [STO §5] cold scopes are fixed inside the observation, never switched |
| P0 ×3, P1 ×4, P2 (spec round 1) open window overriding a match, the closing `stop` in the epoch-wide rule, the old unavailable-field rule, decision wording, verify/merge coverage claim, observation lifecycle, kept versions | [SEM §6], [SEM §7.2], [STO §5], `tracepack-go.md` §3, decision log |
| P0 (spec round 2) evidence-only closure left in older text | [SEM §7.2] result preface, [STO §5] Completeness split per reader, [FMT §10] |

## Changes v2.21 → v2.22: store-backed source and listing views (owner decisions G5-139..G5-148, 2026-10-03..04)

Source: planning the store-backed `PackSource` (impl plan phase 5c2),
whose plan review found that [STO §3] left the text of keys open, that [STO §5] did not say how a source establishes the coherent observation's premise against a catalog it cannot see or what a gone segment of unknown hour does,
and that [SEM §7.2] said nothing of a conflicted scope or of a record outside its scope's hour;
no proposal document.
Format version stays 1.0: no byte changes.

Summary:
- [STO §3] `tool_id` percent-encoding (G5-141) and canonical lowercase UUIDs in keys (G5-143);
  a segment's `seq_first` checked only when its first seq is known or the segment is known empty (G5-147).
- [STO §5] a listed segment of any hour that is gone when read fails the observation (G5-144);
  premise (i) confirmed by the catalog per scope, from the snapshot to a check after the scope's last read (G5-139);
  a conflicted scope reported as such, its packs not read (G5-142).
- [SEM §7.2] a conflicted scope is not read and prevents `unmatched` (G5-142); a record outside its scope's hour makes the lookup `incomplete` (G5-146);
  coverage and barriers meet the time range of the hours scheduled, which a conflicted hour belongs to; [SEM §9] vectors.
- `tracepack-go.md` §3: `NewStoreSource` over `ObjectStore` and `Catalog`, key builders and `ErrInvalidKey` (G5-148), `(*Reader).Stats()` and `AddPackEvidence`, `SourceScope.Conflicted`, the `Barriers` range rule;
  the searched scope and `Cold` for `Iterate` and `MergeIterate` wait for a query over a source (G5-140).
- Impl plan: 5c2 rewritten.

### Store-backed source plan review rounds 1–5 and precision pass — VERDICT (precision pass): no P0; precision fixes applied

| Finding | Resolution (v2.22) |
|---|---|
| P0 a pack listed under one hour but holding another's period | pack validation in the source (impl plan 5c2) |
| P0 a malformed key of the queried capture skipped as another capture's | [STO §3] one spelling per key (G5-141, G5-143); keys parsed before classification |
| P0 a gone segment skipped could shrink the result | [STO §5] the observation fails (G5-144, revised) |
| P0 a record of another hour read as the primary's or the reply's | [SEM §7.2] scope breach (G5-146) |
| P0 adapter buffers reused before the source copies them | `tracepack-go.md` §3 returned values are the source's |
| P1 the listing contract, remote reads, memory bounds, excluded roles, barrier ranges, confirmation interval, conflicted scopes, evidence fold | `tracepack-go.md` §3, [STO §5] (G5-139, G5-142, G5-145) |

## Changes v2.22 → v2.23: writing segments without traps, a local source (owner decisions G5-149..G5-155, 2026-10-04)

Source: proposal P11 (closed by this version; its text is removed),
written after a consumer-side review of the Go module found that writing a segment took a hand-built pack metadata and hand-built records,
and that several mistakes were accepted when written and failed later, in a merge or a lookup.
Format version stays 1.0: no byte changes.

Summary:
- [SEM §5], [FMT §8] a `start`, `stop` or `stop-unclean` boundary carries no seq range; its record's seq places it (G5-149).
- [STO §4] a recorder without a durable spool keeps the other Flush rules, writes no `flush_interval_ns`, and leaves its capture `open` when it crashes;
  [STO §5] such a capture shows the restart as one over a durable bus does (G5-150).
- [SEM §4] any `capture_origin_mono_ns` value is valid, 0 included (G5-151), the question impl plan phase 8 had open.
- `tracepack-go.md` §3: the `Writer` refuses a record outside its period's UTC hour and a period across an hour, and validates unless told not to (G5-152);
  `CaptureDescriptor`, `SegmentWriter`, `SegmentSink` and `NewDirSink` (G5-153); `NewReaderSource`, `HourOf` and `TxKeyOf` (G5-154);
  one package, documented by audience, with runnable examples (G5-155).
- Impl plan: phase 5d.

Proposal P11 outcome: applied as v2.23; Q1–Q6 decided as proposed (G5-149..G5-151, G5-154, G5-155), its §3–§6 as G5-152 and G5-153.

### v2.23 review round 1 — VERDICT: fix-then-ready (2 P0, 7 P1, 2 P2), all applied (the size rule completed in round 2)

| Finding | Resolution (v2.23) |
|---|---|
| P0 `Complete` did not cover the barriers of captures the readers do not hold | `tracepack-go.md` §3 `NewReaderSource`: `Complete` asserts every accepted pack of the tool; evidence partial without it, and while any reader has no used footer (G5-154) |
| P0 the frame helper made placeholder identities of a log capture available, and set `mono_ns` for any time source | `AppendFrame` refuses a `log` capture; `mono_ns` only for `capture-clock` (G5-153) |
| P1 local generations taken as committed without saying which | giving a generation or patch asserts it was accepted (G5-154) |
| P1 `DirSink` temporary files listed beside the segments | temporary files under `.partial/`, outside every key area |
| P1 the sink's tool could disagree with the descriptor's | `SegmentInfo` carries `tool_id`; `NewDirSink` takes no tool |
| P1 the kind of a frame without SType | data unless the frame holds a nonzero SType |
| P1 `MaxSegmentBytes` measurement and overshoot | bytes handed to the sink, checked before each appended record, soft; `Tick` and `Rotate` without a segment do nothing |
| P1 no way to ask for `none` | `Uncompressed` option |
| P1 `flush_interval_ns` wording also excluded bus consumers | [FMT §5], [STO §4] name the standalone recorder |
| P2 phase 8 still listed the questions G5-149 and G5-151 settle; changelog Status line | impl plan phase 8, changelog Status |

### v2.23 review round 2 — VERDICT: fix-then-ready (no P0, 1 P1, 3 P2), all applied

| Finding | Resolution (v2.23) |
|---|---|
| P1 the soft size limit could not put an oversized record in a segment of its own | such a record shares its segment; only the `Writer` isolates it, in a block |
| P2 `NewDirSink` prefixes escaping the root | prefix refused unless empty or a relative path without empty, `.` or `..` components |
| P2 how often the sink's `Abort` runs | `Commit` and `Abort` at most once each per segment, `Abort` once after a failed `Commit`; `Close` after a failure makes no sink call (round 3) |
| P2 no accessor for the generated `capture_id` | `SegmentWriter.CaptureID()` |

### v2.23 review round 3 (precision) — VERDICT: fix-then-ready (3 P2), all applied

| Finding | Resolution (v2.23) |
|---|---|
| P2 `NewDirSink` prefixes with `\` or a volume | refused |
| P2 the terminal-call wording contradicted `Abort` after a failed `Commit` | counts per call stated; round 2 row corrected |
| P2 `CaptureID()` untested | phase 5d test |

## Changes v2.23 → v2.24: the segment writer's contracts (owner decision G5-156, 2026-10-05)

Source: the phase 5d plan reviews r1–r3 (the phase 5d writing plan, kept outside the repository), which found the v2.23 sketch of `SegmentWriter`, `NewDirSink` and `NewReaderSource` short of contracts an implementation needs;
no proposal document.
Format version stays 1.0; FMT, SEM and STO are unchanged.

Summary (`tracepack-go.md` §3):
- `SegmentWriter`: a `ctx` on every method that can create, commit or abort a segment, checked before the first mutation;
  representable times, refused rather than clamped; the `start`, `stop` and `stop-unclean` boundaries the writer owns refused from the caller (`ErrInvalidRecord`);
  a refusal before any mutation, which leaves the writer usable, apart from a failure after it, which does not;
  the published, uncertain (`ErrPublishUncertain`) and unpublished outcomes of a failure, the `Abort` count and the joined error.
- `SegmentSink`: `Commit(ctx)`; `Write`, `Sync` and `Abort` bounded by the sink.
- `NewDirSink`: `root` must exist; every commit syncs the directories from the key's up to `root`; directory syncs skipped on Windows.
- `NewReaderSource`: evidence-only readers, validation across both sets, and `Complete` covering the evidence a catalog would hold (G5-156).
- Impl plan: phase 5d names its plan.

| Plan review finding | Resolution (v2.24) |
|---|---|
| r1 P1 `Complete` missed rejected or removed packs' evidence | `Evidence` readers; `Complete` sharpened (G5-156) |
| r1 P1 §3 called every `Writer` error terminal, and a roll could precede a refusal | refusal before any mutation; failure after it terminal |
| r1 P1 period arithmetic overflow | representable times, no clamping |
| r1 P1 `DirSink` ancestry durability, failure after the rename | directory-sync chain, `ErrPublishUncertain` |
| r1 P2 `Write` and `Sync` without context | bounded by the sink |
| r2 P1 seq capacity, the clock-step's extra seq | refusal on seq capacity; `Close` without a seq for `stop` |
| r2 P1 directory syncs not retry-safe | the whole chain on every commit |
| r2 P2 validation across view and evidence readers; cancellation vs publication | union validation; publication-aware failure outcomes |
| r3 P2 `Abort` error composition | cause first, `Abort` error joined after it |

### v2.24 review — VERDICT: fix-then-ready (3 P1, 3 P2), all applied

| Finding | Resolution (v2.24) |
|---|---|
| P1 `Rotate()` without `ctx` in the roll list | `Rotate(ctx)` |
| P1 the writer-owned `start` and `stop` records underdefined | their kind, dir, fidelity, decode status and `mono_ns` |
| P1 `Close` with an unrepresentable `Now()`, and the abort on every failure | stated: terminal, one `Abort` of the open segment on any failure |
| P2 "survives `UnixNano`" imprecise | the round-trip predicate |
| P2 views computed once; `Observe`'s argument checks | stated |
| P2 a path outside the repository | named without a path |

### v2.24 amendment during implementation (owner decision G5-157, 2026-10-06)

`tracepack-go.md` §3 `NewDirSink`: files 0640 and directories 0750; a prefix whose first component is `.partial` is refused.

### v2.24 amendment during implementation (owner decision G5-158, 2026-10-06)

`tracepack-go.md` §3 `NewReaderSource`: under `Complete`, the scope of each evidence reader is not indexed, as a catalog that rejected its registration reports it.

### v2.24 wording fix (2026-10-06)

[STO §4] *Recorder over a durable bus*, *Capture descriptor and pack metadata*: `capture_origin_utc_ns`, `capture_origin_mono_ns` and `clock_step_tolerance_ns` are producer-owned values required when `time_source = capture-clock`, as [FMT §5] says, no longer listed as always-required.
The same paragraph now ties `source_dialect` and `source_ref` to `capture_method = log` and `source_tz` to `time_source = source-log`, as [FMT §5] does.

### v2.24 amendments after the post-implementation review (owner decisions G5-159, G5-160, 2026-10-06)

`tracepack-go.md` §3:
- `NewDirSink` performs every file-system operation through its root opened as an `os.Root` (G5-159),
  and refuses a prefix whose first component names the same directory as `<root>/.partial/`, as a case variant does on a case-folding file system.
- `SegmentWriter` refuses, with `ErrInvalidRecord`, a transport-event or annotation payload that does not decode or a nonzero `field_validity` on one (G5-160).
- `NewReaderSource` refuses an evidence reader whose period is empty or not inside one UTC hour, whose scope would otherwise be unknown.

### v2.24 amendment after post-implementation review r2 (owner decision G5-161, 2026-10-06)

`tracepack-go.md` §3 `NewDirSink`: refuses a symbolic link at `<root>/.partial` and at every directory component of a key, and fails on `js`; its threat model is a misconfigured root, not a concurrent writer of `root`.

## Changes v2.24 → v2.25: the retention boundary on the reader side (owner decisions G5-162..G5-165, 2026-10-07)

Source: the phase 5c3 retention plan and its reviews r1–r3, kept outside the repository; no proposal document.
Format version stays 1.0; FMT and SEM are unchanged.

Summary:
- `tracepack-go.md` §3: the `Retention` provider and its contract; the hour a record belongs to and the hours a read covers;
  the checks of `Iterate` and `MergeIterate` and the whole-read `ErrRemoved` beside `Result.Removed`; `FindTransaction`'s `ErrRemoved` for a removed primary hour;
  `SourceScope.Removed` and `NewStoreSource`'s checks, final sample and gone-object rule; one provider for the source and the lookup.
  The forward reference to the retention boundary in `NewStoreSource`'s paragraph is gone.
- [STO §5] Retention: a reader may end its whole read with the outcome removed.

### v2.25 review — VERDICT: fix-then-ready (3 P1, 3 P2), all applied

| Finding | Fix |
|---|---|
| P1 [STO §5]'s whole-read sentence superseded every hour, the Go text only the removed ones | [STO §5] supersedes what was emitted of each removed hour |
| P1 a provider failure at the check after an I/O failure dropped the I/O cause | joined after the I/O cause |
| P1 a shared staging listing not stopped once every scope depending on it is removed | stated |
| P2 a removed scope with readers had no consumer-side rule | a source error, as a conflicted one with readers |
| P2 the covered hours' bound, charge and walked-block pass unstated | stated |
| P2 a provider failure after a failed `Observe` | joined after the `Observe` cause |

### v2.25 correction during implementation (2026-10-08)

`tracepack-go.md` §3 Retention: the provider's freshness rule was stated backwards ("a cache may lag, never lead, the deleting component");
a provider that lags the deletions lets a check pass after an object of the hour was deleted, which breaks the check's proof.
It now reads: a provider never falls behind the deleting component; running ahead is safe; a cache is safe only if the deleting component waits out its staleness.

## Changes v2.25 → v2.26: the canonical JSONL export (owner decisions G5-166..G5-172, 2026-10-09)

Source: the phase 6a JSONL plan and its reviews r1–r4, kept outside the repository; no proposal document.
Format version stays 1.0; no byte layout changes.

Summary:
- New `tracepack-jsonl.md` [JSONL]: the byte form of schema `tracepack-jsonl/1` —
  text form, value forms (64-bit integers as strings, G5-167), names and their binding to the schema, TLV objects, header and record lines, body validity,
  the records exported (validated blocks, G5-169; budget refusals fail, G5-171), packs without an export, schema versions, an example.
- [FMT §2]: a writer writes no BOM, a reader keeps a leading U+FEFF; the UTF-8 rule binds a known tag's value.
- [FMT §5]: the TLV rules split into framing (every entry), the rules of known tags, and unknown tags, which may repeat and are never interpreted;
  "a repeated tag the registry does not mark repeatable rejects the file" now reads for known tags only, since an unknown tag has no registry entry.
- [FMT §13]: the exact reasons a reader rejects a pack at bootstrap; every other metadata requirement binds writers; a reader's own limits are not rejections.
- [FMT §15]: the byte form is [JSONL]; damaged and rejected packs. [FMT §16]: a vector rejected at bootstrap has an expected rejection instead of JSONL.
- [OVW §2] lists [JSONL]; [OVW §6] keeps only the catalog schema deferred.
- `tracepack-go.md` §3: `ExportJSONL`'s signature, `Result`, errors and memory (G5-168, G5-171, G5-172); §7: local paths only (G5-170).
- `tracepack-impl-plan.md`: phase 6 split into 6a, 6b and 6c (G5-166); the `tracepack/jsonl` package row removed;
  phase 7 gains the reader prerequisite that a recoverable redaction-entry defect does not fail `Open`.

### v2.26 review — VERDICT: fix-then-ready (3 P1, 2 P2), all applied

| Finding | Fix |
|---|---|
| P1 [FMT §13] rejected metadata breaking "a rule of §5", writer commitments included | names the entry-list rules only; [SEM §8]'s bootstrap checks on redaction entries are reports, not rejections |
| P1 truncation and conformance vectors still demanded JSONL, a report or a patch for cuts inside the header or metadata | [FMT §16] splits those cuts off as bootstrap rejections; a reader conforms with the expected rejection; impl plan 6b and 6c done criteria likewise |
| P1 the nesting limit of known `tlv` values was dropped | [FMT §5]: at most 32 levels, unknown `tlv` values never descended into |
| P2 the valid-body predicate was stated in [JSONL] and [FMT §8] | [FMT §8] defines a valid TLV body; [JSONL §6] references it |
| P2 [OVW] counted three normative documents | count removed |

## Changes v2.26 → v2.27: the conformance corpus, part 1 (owner decisions G5-173..G5-183, 2026-10-09)

Source: the phase 6b1 corpus plan and its reviews r1–r3, kept outside the repository; no proposal document.
Format version stays 1.0; no byte layout changes.

Summary:
- New `tracepack-corpus.md` [CORPUS], schema `tracepack-corpus/1`:
  what each kind of implementation reproduces; the corpus layout, manifest and identification; JSON conventions (G5-176);
  the schemas of `primitives.json`, `verify.json`, `rejection.json` (one code per bootstrap reason), `queries.json` with the table of when a read reports each `incomplete` reason,
  `fields.json`, `repair.json`, `truncation.json` (G5-178), `footer.json` and `classify.json`;
  the comparison of zstd vectors across encoder versions and the hand-built damaged frames (G5-175, G5-180);
  the item-validity checklist with its format-code table; the readings of [FMT §16] clauses; the catalogue mapping every [FMT §16] and single-pack [SEM §9] clause to vectors or to a later phase (G5-173, G5-182).
- [FMT §7.2]: HSMS header fields are read at their positions for control records too, SType interpretation being the consumer's;
  a field is available only when its bit is set and the payload holds it, never in a record that is neither data nor control;
  a predicate on several fields, such as S/F, needs each of them, and the request for unavailable fields satisfies the whole predicate.
- [FMT §13]: the report's failed-block causes (`corrupt-block`, `unknown-codec`, the codec examined only after the envelope, its F-2 agreement and the body CRC hold), its writer-defect kinds and their order;
  the walked blocks compared with the trailer's totals only for a finalized pack without a valid footer whose walk did not stop; the validated prefix of a pack without blocks ends with its pack metadata;
  the entry-list rejection covers the required tags of nested registries; nothing to repair is decided before every refusal, with no precedence among the refusals (G5-183);
  pointers to [CORPUS] for the report's JSON form, the rejection codes and the `incomplete` reasons of a read.
- [FMT §16]: points to [CORPUS]; maximum-value integers past the limit; one invalid footer per validation clause;
  the epoch-closure clause corrected: an F-3 `close_seq` is the minimum of its block, F-5's of the pack, so across two blocks each F-3 entry states its own record's seq;
  control frames read positionally; a partly unavailable S/F; the hand-built damaged frames; truncation stored as a base pack and a table (G5-178);
  bootstrap vectors, one per reason and per kind of entry-list rule, and a record-conditioned missing tag that opens;
  the repair refusals under G5-183; the two clauses that need reads over several packs catalogued with [SEM §9] (G5-182); conformance moved to [CORPUS §1].
- [SEM §3]: `oversized` compares the captured length, length field included; a vector checked against `oversized` carries one `max_frame_len`;
  the format-22 rule (G5-181); the checklist is [CORPUS §7]. [SEM §8]: the 1-byte format-22 rule now comes from §3. [SEM §9]: mapped by [CORPUS §9.2].
- [JSONL §1], [JSONL §8]: point to [CORPUS].
- [OVW §2] lists [CORPUS]; [OVW §6] no longer defers the item-validity checklist.
- `tracepack-go.md` §3: `WriterOptions.Now`, passed down by `SegmentWriter` to its segments and generated ids (G5-174); `RepairOptions.Now` and `MergeOptions.Now` (G5-179);
  `Repair` reports nothing to repair before any refusal (G5-183).
- `tracepack-impl-plan.md`: `internal/corpus` row; 6b split into 6b1, 6b2 and 6b3 with done criteria, those of 6b2 and 6b3 provisional, 6c after 6b1 (G5-173); phase 4 no longer defers the nonzero `capture_origin_mono_ns` vector;
  phase 7 gains the missing-nested-tag bootstrap vector; the zstd risk row follows G5-180.
- `tracepack-decisions.md`: G5-173..G5-183; a Rationale or Rejected line not taken from the owner's decision or a review is marked *(editorial)*.

### v2.27 review — VERDICT: fix-then-ready (8 P1, 3 P2), all applied

| Finding | Fix |
|---|---|
| P1 `footer.json`'s `stored` required F-2, a fixed-layout table, to parse as an entry list, and framing alone left a mistyped or missing projected value without a projection | [CORPUS §5.8] defines a structurally readable footer: the footer's CRC and decoding, F-1's section bounds, F-2 read by its fixed layout with its summaries inside F-3, F-3 and F-5 framed, and type checks on the nested `epoch`, `close_seq`, `seq` and `boundary_kind` the projection reads; `stored` omitted when one fails, aggregate disagreements still projected |
| P1 the report's trailer-totals comparison and its failed-block cause depended on the reference implementation's order of checks | [FMT §13]: the totals compared only for a finalized pack without a valid footer whose walk did not stop; `unknown-codec` only when the envelope, its F-2 agreement and the body CRC hold, `corrupt-block` otherwise; [CORPUS §5.2] and the `truncated` row of [CORPUS §5.4] reference it |
| P1 "an array is always present" contradicted the optional arrays, and several arrays had no total order | [CORPUS §4]: an array key's presence follows its schema, a present empty array is `[]`, a coverage object follows [JSONL §4]; orders for repair `coverage_added` (by failed block then `seq_first`, or by lost run, the tail last), footer projection ties (entries kept with their multiplicity, secondary keys), filter `kinds` and `dirs` (numeric enum value) and `primitives.json` `uuids` (by bytes) |
| P1 `classify.json` compared `trailing_bytes` where [FMT §7.2] gives it no meaning, left `max_frame_len` optional, and described the `oversized` boundary two ways | [CORPUS §5.9]: `trailing_bytes` 0 for every status but `ok-with-trailing`, the export unchanged; `max_frame_len` always present; [CORPUS §7]: the boundary cases are frames of M and M + 1 bytes under one `max_frame_len` M |
| P1 the zstd mismatch path compared `basic-unknown-codec` by decoded equivalence, which its undecodable block cannot meet | [CORPUS §6.1] keys the mismatch path on dependence on the encoder (an encoder-made zstd block or footer), not on the manifest's `codec`; other bodies compared byte for byte, the footer not compared there; `basic-unknown-codec`'s other blocks and footer are codec `none` and its body no encoder's output, so it is compared byte for byte on every path |
| P1 the implementation plan derived every identifier from the vector's id, dropping the codec siblings' shared identity seed | impl plan 6b1: the vectors that differ only in codec, the truncation base packs included, share one identity seed; [CORPUS §3] names the siblings, `basic-codec-mixed` among them |
| P1 `framing-header-section-overflow` could be met by a product that does not overflow | [CORPUS §9.4]: `record_count` 2^18 × `record_header_len` 16384 = 2^32, above every valid `uncompressed_len`, so the block fails, while 32-bit arithmetic wraps it to 0 |
| P1 [CORPUS §9.3] planned every [STO §8] vector in 6b3, the Service vectors included | the corpus vectors of [STO §8] only; the Service vectors stay outside the corpus, the recovery vectors deferred; impl plan 6b3 likewise |
| P2 [FMT §7.2] said availability never follows the payload's extent, beside a rule that needs it | "Payload presence alone never makes a field available" |
| P2 inferred Rationale and Rejected lines read as owner decisions; 6b2 and 6b3 done criteria read as settled | `tracepack-decisions.md` marks them *(editorial)*, keeping those the plan or its reviews record; impl plan labels the 6b2 and 6b3 done criteria provisional |
| P2 the phase table gave 6b1 the document status `active` | `in-progress` in the phase table and the 6b1 heading; the plan's Status stays `active` |

## Changes v2.27 → v2.28: where the forward walk stops (owner decision G5-184, 2026-10-09)

Source: an owner question raised while the phase 6b1 corpus vectors were built; no proposal document.
Format version stays 1.0; no byte layout changes.

Summary:
- [FMT §13]: without a valid footer, the envelope the forward walk cannot account for is one that fails any check of the block envelope — its magic, its CRC, or a field outside its range —
  so a CRC-valid envelope with an out-of-range field stops the walk too (G5-184);
  the same sentence names the two stops already in force: too few bytes left before the end of the block region for an envelope, and an envelope whose body ends past that end.
- [CORPUS §3]: `spec_version` 2.28, since the goldens follow this version.
- [FMT §16]: the repair `seq_start` vectors' direction is stated as the record's seq above and below `seq_start` (editorial).
- [CORPUS §7]: a well-formed control message (`control-ok`, the control `ok` of [SEM §3]) and three more pairs of the order of evaluation
  (`length-mismatch-and-bad-ptype`, `bad-stype-and-control-with-body`, `oversized-and-item-decode-error`) join the cases;
  the [CORPUS §9.4] row of `sem-decode-status-classified` names them (editorial: added coverage, schema `tracepack-corpus/1` unchanged).

## Neutral names for the log source and the gateway (owner decision G5-185, 2026-10-10)

Specification version unchanged (v2.28); editorial only, no rule changes.
- The equipment automation program's log is the EAP log, and its converter is `eapconv` in `veq/cmd/eapconv` (`tracepack-go.md` §1, §2 and §6, `tracepack-impl-plan.md` §1).
- The site's gateway and its parts are named for what they do: the equipment gateway, its HSMS device, a message-encoding adapter and the EAP bus adapter
  (`tracepack-go.md` §2 and §8, proposal P8, the `tracepack-go.md` notes above).
- The decision log rewords G3-20, G3-PLACE, G3-27, G4-28, R3-6, G5-80, G5-82, G5-85 and G5-86 to these names; the decisions are unchanged.

## Changes v2.28 → v2.29: a log of several tools (owner decisions G5-186, G5-187, 2026-10-10)

Source: a question from the log converter's implementation, on how the nothing-dropped rule applies when one log yields several captures; no proposal document.
Format version stays 1.0; no byte layout changes.

Summary:
- [STO §7] item 7: an input holding the traffic of several tools yields one capture per tool,
  and the entries and lines of no tool form one more capture under the logging program's configured identity as `tool_id`;
  every input byte range is covered by exactly one record or annotation of exactly one capture of the run, and no capture repeats another's bytes;
  the `decode_status` counts are reported per capture (G5-186).
- [STO §7] item 8: `capture_id` is one per `tool_id` per converter run per source file set, matching [FMT I-7];
  every pack of every capture of the run lists the same `source_ref` entries in the same order, so a `source_index` names the same file in each (G5-187).
- [STO §8]: a vector of a log holding two tools' traffic and lines of neither, converted into three captures that list the same `source_ref` entries.
- `tracepack-go.md` §6: the EAP converter writes one capture per tool and one for the EAP's own lines.
- [CORPUS §3]: `spec_version` 2.29; no golden changes.

## Changes v2.29 → v2.30: the conformance corpus, part 2 (2026-10-10)

Source: the phase 6b2 corpus plan and its reviews r1–r3, kept outside the repository; no proposal document.
Its rules were lead decisions of the corpus, part 2, ratified afterwards as owner decisions G5-188..G5-191 (v2.31).
Format version stays 1.0; no byte layout changes.

Summary:
- [CORPUS], schema `tracepack-corpus/2`:
  the class `multi-pack`, a vector of numbered packs `pack-<n>.tpk`, each with its `pack-<n>.verify.json`, and `reads.json`, `lookups.json` or both, without an export (§2, §3);
  packs named by number in every result, hours as `i64` strings (§4);
  §1 binds reads over several packs and transaction lookups, and a read's stated conflict bound is the one reader limit a golden depends on;
  `reads.json` (§5.10): each read's packs in the order given, its order, filter and optional conflict bound,
  and its items, `incomplete` reasons per pack, conflicts and unused footers, or the `conflict-limit` error with the conflicts found so far;
  pruning stays outside the contract;
  `lookups.json` (§5.11): each lookup's source, primary and hours scheduled, and the projection of its result: the outcome, the primary's fields present as available, the window's end,
  every kept version with its role labels and flags,
  the canonical facts (one per condition of [SEM §7.2] and [STO §5] Completeness, a barrier one fact with its bases, the existence facts without witness, a total order),
  and the early returns of a lookup whose primary is missing, conflicts within its scope's read, or has no association key;
  §8 reads the source a lookup's `source` denotes from the vector's packs, view order included;
  §9 maps every clause of [SEM §9] to a vector, to a test of the reference implementation (read counts and a cluster excluded whole), or to phase 7, with the group prefixes `multi-` and `tx-`,
  and the two [FMT §16] clauses of G5-182 to `multi-payload-only-conflict` and `tx-candidate-selection`;
  §10 records the schema values; §3: `spec_version` 2.30.
- [FMT §16]: the files of a vector are those [CORPUS §2] gives for its class; a `multi-pack` vector holds each pack's `verify` report and the results of its reads and lookups, and no JSONL;
  conformance is producing the files [CORPUS §1] lists for each class.
- [SEM §9]: an extract beside its source is planned with phase 7; no rule of [SEM] changes.
- `tracepack-impl-plan.md`: 6b2 in progress, with its scope and done criteria; phase 7 gains the read of an extract beside its source.

Editorial clarifications, specification version unchanged (v2.30), no rule changes:
- [CORPUS §5.10]: in capture order a conflict is discovered per seq, in the clusters the read does not exclude,
  as a capture advances to its next selected record, as [SEM §7.4] states.
- [CORPUS §5.11] Early-return results: the lookups that end after the primary's scope are those whose primary is missing,
  conflicts within its scope's read, or has no association key, as [SEM §7.2] states;
  a primary whose versions conflict only across scope reads is no early return,
  and a result is an early return exactly when it holds `no-key` and no `conflict` fact at p naming more than one hour.
- [CORPUS §5.11] `key.hour`: when p also has a version in a later hour, the hour is that of the version the lookup starts from,
  and the lookup finds the later version as a conflict at p, as [SEM §7.2] Identity across the scopes read states.

## Changes v2.30 → v2.31: the corpus part 2 ratified, converter identities and outputs (owner decisions G5-188..G5-196, 2026-10-10)

Source: the owner's answers to the questions left by the corpus, part 2, and from the log converter's implementation; no proposal document.
Format version stays 1.0; no byte layout changes.

Summary:
- The rules of the corpus, part 2 (v2.30), are ratified as G5-188..G5-191,
  with two qualifications: the pack numbers of a `multi-pack` vector are local to it, and the conflict bound is the only reader limit a golden depends on, `reads.json` `max_conflicts` alone (G5-188, G5-189).
- [STO §7] item 8 and the new Reproducible output: a converter MAY reuse a `capture_id` for a reproducible re-run, whose inputs include the source contents and their order,
  and a `pack_id` only for byte-identical output, whose inputs fix every input of the bytes, `writer_start_utc_ns` included;
  an existing id naming different bytes fails the conversion, which never overwrites it;
  `capture_id` is one per `tool_id` per source file set per logical conversion (G5-192, superseding the "per converter run" of G5-186).
  In [FMT §2], a converter's deterministic ids are an exception to the UUIDv7 recommendation, and readers never rely on an id's order.
  In [FMT I-7], a converter assigns `capture_id` when it establishes a logical conversion.
  In [FMT §4], `writer_start_utc_ns` of reproducible output is a fixed time the conversion selects.
- [STO §7] item 9: a converter MAY write generation-0 segments, one capture and hour each, outside the recorder's flush, spool and recovery contract and without `flush_interval_ns`;
  a direct converter archive is the first generation of a scope with no accepted packs, follows a merge's claim, fencing and commit protocol, and enters a view only with its commit object;
  a rejected one gives per-capture evidence only (G5-193, correcting G5-84).
  [STO §2] (the role table and generations), [STO §5] (admissions outside the index, transactions, serialization), [STO §6] and [FMT §5] (`scope_generation`, `flush_interval_ns`) say so.
  [STO §8] adds a vector: a converter segment of a scope that is not indexed read through its listing view, beside a rejected converter archive whose records it excludes.
  [STO §7] item 8 also states that a converter's seqs count across the capture's hours and its start and stop boundaries appear once per capture.
- [SEM §7.2]: yield order exempts no version from classification and no seq read from the checking of closure claims (G5-194);
  an early return keeps only the primary's versions, reports the conditions [CORPUS §5.11] lists, and does not perform the completeness evaluation of a keyed lookup (G5-191);
  a scope read that yields one seq in two places may read the scope's view again to keep every version of that seq, and is still one read of that scope (G5-196).
- [CORPUS §5.11] Early-return results: the facts not reported are those of the completeness evaluation, not all of them depending on classification;
  the scope read's conflicts and unused footers stay in their own fields (G5-191).
- [CORPUS §3]: `spec_version` 2.31; schema `tracepack-corpus/2` unchanged.
- G5-195 states that only a bounding `stop` of the primary's epoch keeps that epoch's boundary at e from being reported, as [SEM §7.2] and [CORPUS §5.11] already require.

## Changes v2.31 → v2.32: simplification against the stated purpose (owner decisions G5-198..G5-212, 2026-10-10)

Source: the owner's simplification rulings (G5-198..G5-208) and the two open points of the amendment plan (G5-209, G5-210); no proposal document.
Format version stays 1.0; no byte, no writer requirement and no canonical export changes.
v2.32 applies the rulings that tracepack v0.4.0 implements; G5-200, G5-205, G5-207 and G5-208 are applied with proposal P8 in a later version.

Summary:
- Scope ([OVW §1]): the v1.0 non-goals of G5-198; the format is documented for any reader, and the Go module is the only implementation (G5-199).
- No tag, enum value or bit is retired.
  `scope_generation` and `publisher_epoch` of an archive are the publisher's values and rank nothing;
  `replacement_set_*` are identity only; `compacted_from` and `supersedes` are lineage only, a merge writing in `supersedes` the `pack_id` of every `archive` input;
  `patch_base` and `pack_role` `repair` are no longer written, and stay known values that readers read and export ([FMT §5], [FMT §9], [STO §2], G5-201, G5-202).
- [STO]: the catalog contract, its window, listing views, coherent observation, per-capture evidence, completeness over a capture and retention are the service's (G5-201);
  §5 keeps its number as a stub with an informative paragraph.
  A reader is given its packs and reads their union, deduplicated by (`capture_id`, `seq`); there is no active view, generation ranking, publisher fencing, tool lease or commit object.
  A merge takes the packs its caller gives and refuses any role other than `segment` or `archive`.
  Deletion: a pack may be deleted only after a merge that took it as an input succeeded, while that merge's archive is retained or itself deleted under the same rule;
  lineage tags are never the evidence for a deletion.
  §6 is now archive identity; §8 lists implementation tests of the Go module instead of corpus vectors.
  The recorder durability contract and the durable-bus text keep their rules, only their catalog and completeness wording changing (G5-205).
- Repair is removed: `verify --repair`, the patch construction of [FMT §13] and the repair vectors (G5-202).
- [SEM §7.2]: a transaction lookup returns `matched`, `ambiguous` or `not-found`, each with an `incomplete` flag and its reasons;
  `not-found` states nothing about records outside the packs given (G5-204).
  The proof of `unmatched` is removed: per-capture evidence, closure from footers, contradictions, conflicted views and not-indexed scopes.
  Each hour is read unfiltered, `seq > p` restricting only classification; the early-return list moves here from [CORPUS §5.11].
  The epoch-boundary condition is defined once and referenced from [SEM §6].
- Index defects: when a read or lookup detects that a block it read disagrees with its F-2 entry or its F-3 summary, or that another footer value disagrees with the records it describes, it reports `incomplete` with that defect, and every other fact is best-effort (G5-203).
  A reader checks every block it reads against its F-2 entry and MAY check it against its F-3 summary; it need not recompute every footer value.
  Other defects keep their guarantees.
- Crash gaps: a read or lookup reports `incomplete` for a `stop-unclean` gap meeting its time range, from the F-5 `boundary` entries of the packs given and the boundary records decoded in packs without a valid footer;
  a lookup evaluates it once against the hours it schedules ([SEM §7.4], G5-209).
  The normal-read reporting rules move from [CORPUS §5.4] to [SEM §7.4].
- [CORPUS]: schema `tracepack-corpus/3` asserts format reading only: exports, rejections, footers, fields, primitives and truncation exports;
  verification, queries, classification, reads over several packs and lookups become tests of the Go module (G5-199, G5-210);
  the kept fixtures of the `repair` role are format-reading coverage, repair itself being removed (G5-202).
  §5.2, §5.4, §5.6 and §5.9–§5.11 are stubs.
- `tracepack-go.md`: the store, catalog, view, retention, repair and extract APIs leave the sketch; `ErrPublishUncertain`, the sinks and `SegmentWriter` stay (G5-205);
  the CLI is `dump --jsonl`, `verify` and `find`, after phase 8 (G5-206).
- `tracepack-impl-plan.md`: per-component statuses; 6b3 dropped; phase 7 split, its reader obligation moving to phase 8; new phase 9, the simplification (tracepack v0.4.0).

- After an independent format and performance review (G5-211, G5-212):
  [FMT §2] bounds the Zstandard window a frame declares (8 MiB or its decoded length, never above 64 MiB);
  [FMT §10], [FMT §11] and [FMT §14] fix `trailer_version` and `footer_layout_version` at 1 within major 1, another value leaving the footer unused and the pack read by the forward walk;
  [FMT §14] records that the in-place redefinition exception closed on 2026-10-10 with tracepack v0.2.0;
  `tracepack-go.md` and phase 9 add one request per small pack, prefetching in `MergeIterate`, and `zstd` as the default codec of `Writer` and `Merge`.

Proposals closed:
- P2 (merge-input defects and cancellation merges) closed, superseded by G5-201/G5-202; last text at `0f66458`.
- P4 (cold-scope admissions) closed, superseded by G5-201/G5-202; last text at `b433b96`.
- P5 (capture registry) closed, superseded by G5-201/G5-202; last text at `b433b96`.
P7 stays deferred and P8 draft; both are rewritten with the version that applies G5-200.

Review rounds (amendment plan, then the applied spec, kept outside the repository):

| Round | Finding | Resolution |
|---|---|---|
| r1 P0 | deletion by `compacted_from` inclusion could lose records, and two archives could authorize deleting each other | deletion only after a successful merge took the pack as input, with its archive retained (acyclic) |
| r1 P0 | retiring `supersedes` changed a writer requirement and the canonical export | no tag retired; `supersedes` kept as merge lineage |
| r1 P0 | removing `ErrPublishUncertain` broke the frozen recorder contract | kept |
| r1 P0 | best-effort applied to every read defect | limited to index/record disagreement (G5-203) |
| r1 P0 | the corpus still bound diagnostics | corpus scope decided by assertion (G5-210) |
| r1 P1 | lookup reasons omitted reader limits; coverage matched by disjunction | every incomplete-read cause propagated; coverage on seqs and time together |
| r1 P1 | crash-gap evidence source undefined | footers of the packs given (G5-209) |
| r1 P1 | corpus §8, zstd and truncation migration; rules left without a home (I-12, durable-bus gaps, effective quality, early returns, physical removal); impl-plan statuses | migration map and replacement texts |
| r2 P0 | footer recomputed values omitted | kept |
| r2 P1 | effective quality contradicted the clean-stop exception | one definition in [SEM §7.2] |
| r2 P1 | unfiltered scope read lost with [CORPUS §5.11] | moved to [SEM §7.2] |
| r2 P1 | removed schema sections stranded normative rules | rules moved to [SEM §7.4], [FMT §13]; stubs |
| r2 P1 | archive row promised whole-scope completeness | records of the verified inputs only |
| r2 P1 | `Extract` promise and phase-7 reader obligation orphaned | `Extract` removed; reader obligation to phase 8 |
| r3 P1 | crash gaps propagated from the unfiltered read bypassed the lookup's time bounds | evaluated once against the hours scheduled |
| r4 | — | ready |
| apply r1 P0 | [SEM §7.2]/[SEM §7.4] guaranteed `incomplete` and the defect only for F-2 disagreement, and said an F-3-only disagreement reports nothing | one detected-disagreement rule: a detected F-2, F-3 or other footer disagreement reports `incomplete` with the defect (`index-mismatch`), every other fact best-effort; F-2 checked always, F-3 MAY be checked; a false summary of a block never read stays undetected |
| apply r1 P1 | early returns propagated crash gaps through the generic read-defect paths | crash gaps excluded from both paths and evaluated once against the primary's hour; one meeting that hour explains a missing primary as a read defect does (`not-found` + `incomplete`) |
| apply r1 P1 | lookup checks on bare seqs across hours of several captures | primary, window, gaps, versions and conflicts scoped to the primary's capture, identities compared as (`capture_id`, `seq`); all packs of each hour still read, crash gaps of any capture kept |
| apply r1 P1 | I-12's byte-identity MUST over every pack given contradicted legacy repair versions and extract masking | obligation on writers and mergers separated from the reader's comparison rule; repair versions and masked records are reported conflicts that make no file invalid |
| apply r1 P1 | phase 9 done-when required deferred tests | limited to v0.4.0's scope; recovery and spool cases (G5-205) and the extract case (phase 8) stay deferred |
| apply r1 P1 | the sink contract compared deadlines to the removed `Object` | comparison deleted |
| apply r1 P2 | phase statuses mixed lifecycle values with dispositions | Status column holds `pending`/`done` only, dispositions in a Note column; 6b3 and phase 7 listed as closed phases |
| apply r1 P2 | this entry listed repair among operations becoming Go tests | removed; kept `repair`-role fixtures are format-reading coverage |
| apply r1 P2 | [FMT §10] implied a lookup reads the record a footer entry names | a closure bounds the window only through a closing record decoded during the lookup's reads; footer entries are never chased |
| apply r1 P2 | the reference Writer's treatment of `pack_role` 4 unstated; `dump --sml` described in the present tense | the Writer refuses role 4 for new output, readers keep it known; `dump --sml` labelled deferred |
| apply r1 P2 | [OVW §1] redaction sentence unqualified | qualified "in format 1.0" |
| apply r1 judged | crash-gap deduplication across packs could discard differing gap evidence | boundaries with differing gap bounds are each evaluated |
| apply r2 P2 | [FMT §10] wording excluded the same-key primary as a window bound | a closure bounds the window only through a decoded closing record |
| apply r2 | — | ready |

## Changes v2.32 → v2.33: format 1.1, the durable-bus contract and write-time encryption (owner decisions G5-213..G5-251, 2026-10-11)

Source: the rulings G5-213..G5-232, taken after consulting the Virtual Equipment, the log service and the gateway designs,
the rulings on the open points of the amendment plan (G5-233..G5-248) and of its first review (G5-249..G5-251), and proposals P7 and P8, now closed.
Format 1.1 is defined; every format 1.0 file stays valid, and its canonical export is unchanged.
v2.33 applies the rulings that tracepack v0.5.0 implements.

Summary:
- Format 1.1 ([FMT §14]): the pack metadata tag `thinning`, the nested tags `encryption_algorithm`, `encryption_key_id` (of `redaction_policy`) and `siv` (of `redaction`),
  the enum `encryption_algorithm` and the `quality` bit 7 `unobserved`;
  a pack of any role but `extract` may hold masked records.
  No tag, enum value or bit is retired; `flush_interval_ns`, `seq_start` and `boundary_kind` 4 narrow their meaning without a byte changing.
- Version-aware reading ([FMT §5], [FMT §14]): an addition is known only in a pack of its minor or later,
  so a format 1.0 pack holding its number opens and exports as before; a pack of a newer minor is read with the newest registry.
- The minor a writer writes ([FMT §14]): 1 exactly when the pack holds a format 1.1 feature, else 0; the close's seq and boundary alone need none.
  A merge writes the largest minor of its inputs, refuses an input of a newer minor, and refuses an input whose bytes would gain a meaning under the output's minor (bit 7 of a minor-0 input).
  Deployment precondition: tracepack v0.4.0 and earlier merge without these checks, dropping `thinning`, and `redaction_policy` from a policy-bearing input without a `redacted` record;
  packs of format 1.1 are merged only by tracepack v0.5.0 or later.
  [FMT §14] records, as informative text, what a reader of format 1.0 does with a pack of format 1.1.
- Encryption of originals ([SEM §8], G5-220, G5-221, G5-228..G5-230, G5-234, G5-243, G5-245):
  a consumer masks a capture at write and keeps each original encrypted in place with RFC 5297 AES-SIV-CMAC under a 64-byte per-capture key;
  the 16-byte synthetic IV is the entry's `siv`, the 53-byte associated data binds the ciphertext to its record and first offset, and restore is all or nothing per record;
  the digest key spans captures; overlapping matches are refused before use (G5-236), annotation masks keep no original (G5-238),
  overlapping encrypted entries and `siv` defects are recoverable.
  The extract rules of format 1.0 stay (G5-244).
- Records unobserved by design ([SEM §2], [STO §4], G5-208, G5-224, G5-225, G5-237):
  the FDC service's interval polls, identified other than by stream and function and declared in `thinning`, are kept with zero-filled message text and `quality.unobserved`, unclassified and never masked.
- [STO §4] "Recorder over a durable bus": the scope of the bus, frame captures on the capture clock (G5-249);
  producer duties for leadership changes, overlapping producers, seq assigned before buffering and the reserved seq 2^63 − 1 (G5-200, G5-218, G5-231, G5-242);
  the bus message of layout 1 with its headers, sizing, preflight and the messages never written (G5-216, G5-219, G5-241, G5-251);
  large records by claim-check with its lifetime invariant (G5-217);
  clear-text protection by TLS and encryption at rest, no age limit (G5-207, G5-213);
  masking with the per-capture fixity of the classifier configuration, policy and keys (G5-214, G5-222, G5-250);
  and the close of a capture left open at seq 2^63 − 1 (G5-223, G5-231, G5-240).
  Merge carries masks and `thinning` and refuses masked inputs that differ, or a masked input beside an unmasked one (G5-232, G5-235, G5-239).
- The durable-spool recorder is removed: the spool, the liveness anchor and recovery ([STO §4], [SEM §4], G5-227), closing G5-205.
- Coverage entries of another capture count in a read whose packs hold their capture ([FMT §5], [SEM §7.2], [SEM §7.4], G5-215).
- [JSONL]: schema `tracepack-jsonl/2` names the format 1.1 additions; an exporter writes `/1` for a pack of minor 0 and `/2` otherwise (G5-233).
- [CORPUS]: schema `tracepack-corpus/4`, with a per-vector export schema, the published digest and encryption test keys and AES-SIV cases, a footer projection with gap bounds and seq ranges,
  and the redaction, unobserved, close and version-aware vectors.
- `tracepack-go.md` and `tracepack-impl-plan.md`: the API of phase 8 and its scope (G5-226, G5-245..G5-247); `Recover` removed.

Proposals closed (G5-248):
- P8 (the bus message unit and large records) closed: its rules are in [STO §4] (G5-216..G5-219); last text at `e77da98`.
- P7 (closing a crashed producer's capture) closed:
  its publish fence by the reserved seq 2^63 − 1, its interrupted closure by the service's database and an identical retry, its capture without a descriptor left open,
  and its arrivals after the close read normally with the gap reporting `incomplete` (G5-201, G5-231, G5-240); last text at `e77da98`.

Review rounds (amendment plan, kept outside the repository):

| Round | Finding | Resolution |
|---|---|---|
| plan review r1 P0 | the associated-data label's length | the 21 label bytes pinned in hex, one S2V component of 53 bytes, a known-answer case (a false positive about the length) |
| plan review r1 P0 | the new tags could invalidate format 1.0 packs | additions known only from minor 1 |
| plan review r1 P0 | the thinning rule broadened by the descriptor declaration | the FDC interval-poll restriction normative; the declaration necessary, never sufficient |
| plan review r1 P0 | the classifier name alone did not fix redelivered bytes | the classifier configuration fixed per capture, `max_frame_len` included (G5-250) |
| plan review r1 P0 | the bus layout lost what log captures need | the bus serves frame captures on the capture clock (G5-249) |
| plan review r1 P0 | a close called format 1.0 unconditionally | its minor by the feature rule |
| plan review r1 P1 | masking at append had no metadata-preparation lifecycle | masking prepared over the flush batch before the `Writer` |
| plan review r1 P1 | whole-text masks promised a valid item | structure kept for resolved item masks only; whole-text ciphertext opaque |
| plan review r1 P1 | the terminal close and its bounds undefined | a terminal `Close`, checked `i64` bounds, historical `stop-unclean` readable |
| plan review r1 P1 | bus wire choices left to the implementer | sizing, a reversible tool token, the digest form and its checks, a raw descriptor codec |
| plan review r1 P1 | the account of v0.4.0 overstated | corrected |
| plan review r1 P1 | the corpus schemas could not hold the new expectations | exact `/4` schemas and a clause-to-vector map |
| plan review r1 P1 | amendment targets omitted | each given replacement text; the orderly-stop requirement kept |
| plan review r1 | an open point: a `start` the consumer cannot accept | never written, an alert, later records deferred until an operator acts (G5-251) |
| plan review r2 P0 | `fidelity` and derived fields not scoped by record kind | both scoped by kind, with [SEM §2]'s per-record exceptions |
| plan review r2 P0 | a merge missed entries naming a record without `redacted` | Marking checked both ways by merges and by masking preparation |
| plan review r2 P1 | overlapping encrypted entries had no reader rule | a recoverable cross-entry disjointness rule |
| plan review r2 P1 | the terminal `Close` signal ambiguous | success with "no continuation", distinct from errors |
| plan review r2 P1 | the account of v0.4.0 incomplete | an over-limit range element, and the old merge's policy loss |
| plan review r2 P1 | the capacity preflight did not prove the `start` fits | the header block bound covers claim-check headers; `max_payload` at least 4140; the final message checked |
| plan review r2 P1 | corpus fixtures and ordering | one pack per vector; full ordering with tie-breaks; new group prefixes |
| plan review r2 P1 | the `classifier` and `max_frame_len` rows and the `derived` class unamended | replaced |
| plan review r2 P2 | stale wording and test ownership | corrected |
| plan review r3 P0 | the classifier rows invalidated legacy extracts | profile-scoped writer rules; extracts keep the format 1.0 rules |
| plan review r3 P1 | claim-check deletion not coordinated with producer retries | a lifetime invariant over the producer's retry horizon |
| plan review r3 P1 | producer exhaustion left no seq for the `stop` | ordinary records up to 2^63 − 4, then a `clock-step` and the `stop`, and a new capture |
| plan review r3 P1 | a mixed-minor merge could give bit 7 a meaning | the promotion refusal; a featureless minor-1 input valid |
| plan review r3 P1 | the clear-text protections of G5-207 and G5-213 missing | required for the stream and the bucket |
| plan review r3 P2 | the manifest's `format_version` | the format revision the corpus targets |
| plan review r4 P1 | the close seq called the largest `u64` | the largest seq format major 1 permits |
| plan review r4 P1 | the encryption tags' scope | required only in a masked-at-write policy |
| plan review r4 P2 | a malformed merge instruction | split |
| precision pass P1 | a missing `siv` cannot be told at bootstrap | a present `siv` checked at bootstrap, its presence at read; all recoverable |
| precision pass P1 | the consumer close against [SEM §4] | an explicit exception to the anchor rule |
| precision pass P1 | the claim-check lifetime omitted accepted references | the invariant covers them; *Already staged* an explicit exception |
| precision pass P2 | a normative paragraph cited P8 | the citation dropped |
| precision pass | — | ready |
| apply consistency review | — | no findings; spec v2.33 ratified by the owner (2026-10-12) |

After ratification, the v0.5.0 task plan added G5-252 (2026-10-12):
[STO §4] *Capture descriptor and pack metadata* states that a descriptor holding a tag the consumer does not know does not decode, so its `start` is not accepted (G5-251).
Its fact check added G5-253 and G5-254 (2026-10-12):
[STO §4] Merge and [FMT §5] refuse an input outside extracts whose policy lacks either encryption tag, whatever its minor,
and [STO §4] states that a `thinning` entry with a stream above 127 or a function above 255 makes its descriptor undecodable.

## Changes v2.33 → v2.34: the open points after tracepack v0.5.0 (owner decisions G5-256..G5-262, 2026-10-14)

Source: the owner's rulings on the points tracepack v0.5.0 implemented without an explicit decision, after an outside review of each.
Format 1.1 is unchanged: no tag, enum value, bit or byte changes, and no canonical export changes;
the corpus goldens are unchanged and keep `spec_version` `"2.33"` ([CORPUS §3]).
Only G5-256 changes what an implementation does; tracepack v0.5.1 implements it.
G5-257..G5-262 state as normative what tracepack v0.5.0 already does.

Summary:
- A capture descriptor whose `hsms_timers` holds a nested tag other than T1 to T8 does not decode, so its `start` is not accepted;
  stored packs and merges still skip the tag ([STO §4], G5-256).
- A `start` lacking its descriptor header or carrying one not in padded standard base64 is not accepted, the header on another record is ignored,
  and a claim-check `start` is checked once its object is fetched and verified ([STO §4] *Bus message*, G5-257).
- A message whose `Tpk-Payload-Ref` is absent or empty and whose `Tpk-Payload-Digest` is not empty is malformed ([STO §4] *Large records*, G5-258).
- A capture descriptor carries only the producer-owned tags: a known pack-metadata tag the consumer owns, or one a durable bus does not use, makes it undecodable as an unknown tag does ([STO §4], G5-259).
- Which records a bootstrap redaction defect masks: those an entry failing its own checks names, those both entries of an out-of-order consecutive pair name, and none for a disagreeing `redaction-present` ([SEM §8] *Marking*, G5-260).
- A merge refuses, in any input whatever its minor, a `redaction` entry without `redaction_policy`, a bootstrap defect of the entries or of `redaction-present`, and an entry naming a seq the input holds no record of ([STO §4] Merge, G5-261).
- A policy's item rule with a stream above 127 makes the policy invalid, and a record to be screened that already carries `redacted` cannot be screened, so a bus consumer defers it ([SEM §8], G5-262).

Review rounds (amendment plan, kept outside the repository):

| Round | Finding | Resolution |
|---|---|---|
| plan precision pass P2 | the refusal of a redacted record omitted the unobserved bypass | the refusal concerns records to be screened; [GO §3] keeps the unobserved exception |
| plan precision pass P2 | the paired-header rule counted an empty digest | an absent or empty reference with a non-empty digest is malformed |
| plan precision pass P2 | the claim-check `start` check named every error of `CheckBusMessage` | it names `ErrBusNotAccepted` |
| plan precision pass P2 | two line anchors were off by one | corrected before applying |
| plan precision pass P2 | the descriptor and merge sentences read awkwardly in place | the aside parenthesized; the antecedent of "with it" spelled out |
| plan precision pass | — | fix-then-ready, all applied |
| apply consistency review P2 | the paired-header qualification missed [GO §3] and this summary | both state an absent or empty reference with a non-empty digest |
| apply consistency review | — | fix-then-ready, applied |
| ratification | — | spec v2.34 ratified by the owner (2026-10-14), after the Virtual Equipment project reported no conflict |

## Changes v2.34 → v2.35: deferral to a parking stream and masking stability (owner decisions G5-267, G5-268, 2026-10-25)

Source: two requests of the Virtual Equipment project's log service (tracekeep) design review, answered by the tracepack maintainers and ratified by the owner.
Format 1.1 is unchanged: no tag, enum value, bit or byte changes, and no canonical export changes;
the corpus goldens are unchanged and keep `spec_version` `"2.33"` ([CORPUS §3]).
Neither ruling changes what tracepack v0.6.0 does:
G5-267 concerns the log service's consumer, which tracepack does not implement,
and G5-268 states as normative what [SEM §8] and the `redact-` corpus vectors already fix.

Summary:
- A consumer defers a message by a negative acknowledgement with a delay or by moving it to a parking stream of the same bus;
  a moved message stays deferred on the bus under the conditions of [STO §4] *Deferral*: the traffic stream's retention and protection,
  body, `Nats-Msg-Id` and the headers [STO §4] defines unchanged, the original acknowledged only after the copy is stored,
  no republish to the traffic stream, no termination by age or delivery count, and the claim-check object kept while the copy needs it (G5-267).
  *Large records* step 4, *Capture descriptor and pack metadata* and *Masking* refer to *Deferral* instead of naming the negative acknowledgement;
  *Clear-text protection* covers a parking stream, and *Durability*, *Large records* and *Capture descriptor and pack metadata* let a move to it precede the acknowledgement.
- The masked record and the `redaction` entries [SEM §8] gives for one record, policy and key set are fixed byte for byte within format major 1,
  so the masker is not a per-capture setting; a correction that brings a masker back to [SEM §8] is stated in this changelog and the module's as a change of masking output;
  the classifier's fields, stricter policy validity, resource limits and pack-file bytes are outside the guarantee ([FMT §14], [STO §4] *Masking*, [GO §3], G5-268).
- The overview's list of decisions reaches G5-268.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| request review | parking needed the claim-check lifetime invariant to count a parked copy | condition 5 of *Deferral* |
| request review | the log service's quiescence test and claim-object retention ignored a parking stream | fixed in the log service's design (seed v13), outside this spec |
| ratification | — | G5-267 and G5-268 ratified by the owner (2026-10-25) |
| apply consistency review P2 | *Durability*, the `start`'s registration and the staged-object sentence still required staging before any acknowledgement | each lets a move to a parking stream precede it |
| apply consistency review P2 | the correction exception named only the spec changelog and omitted its [FMT I-12] consequence | both changelogs named; the conflict across a correction stated in [STO §4] *Masking* |
| apply consistency review | — | fix-then-ready, applied |

## Changes v2.35 → v2.36: termination of a record version (owner decision G5-269, 2026-10-25)

Source: a question of the Virtual Equipment project's log service (tracekeep) design review, answered by the tracepack maintainers and ratified by the owner.
Format 1.1 is unchanged: no tag, enum value, bit or byte changes, and no canonical export changes;
the corpus goldens are unchanged and keep `spec_version` `"2.33"` ([CORPUS §3]).
The ruling concerns the log service's consumer, which tracepack does not implement, so tracepack v0.7.0 already implements v2.36.

Summary:
- An operator terminates a record version, its `capture_id` and `seq` with one 44-byte record header and one payload digest;
  every message of that version, an original or a parking copy, before or after the termination, is acknowledged under it without another act of the operator,
  and a message of another version of the seq is not covered ([STO §4] *Deferral*, *Termination*, G5-269).
  *Deferral* condition 4 acknowledges a parked copy under such a termination.
- A message acknowledged under a termination no longer needs its claim-check object, as one acknowledged as already staged;
  the sweeper example counts both ([STO §4] *Large records*, G5-269).
- The overview's list of decisions reaches G5-269.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| request review | condition 4 named an operator terminating a copy, so a later copy of a terminated version waited for another act | a termination names a version and covers every message of it |
| ratification | — | G5-269 ratified by the owner (2026-10-25) |
| apply consistency review P2 | *Durability*, the staged-object sentence, the `start`'s registration and the deferral of a record without a descriptor still forbade an acknowledgement under a termination | each lets a termination acknowledge the message |
| apply consistency review P2 | *Deferral* condition 5 kept the object for a copy a termination covers | it keeps the object unless the copy will be acknowledged as already staged or under a termination, and a message of another version still keeps it |
| apply consistency review P3 | the version's record header could be read as the derived one | the 44 bytes as the message's body carries them, before any derivation; one version only when all four parts agree |
| apply consistency review | — | fix-then-ready, applied |

## Changes v2.36 → v2.37: format 1.2, `recorder_instance_name` (owner decision G5-270, 2026-10-25)

Source: a request of the Virtual Equipment project's log service (tracekeep) for device selection, answered by the tracepack maintainers and ratified by the owner.
Format 1.2 changes no byte of formats 1.0 and 1.1 and no export of their packs.
Implemented by tracepack v0.8.0.

Summary:
- [FMT §5] gains the pack metadata tag 0x0034 `recorder_instance_name`, utf8, optional, from format 1.2:
  the human-readable name of the deployment whose stable identity is `recorder_instance_id`, never interpreted by tracepack (G5-270).
- [FMT §14] defines format 1.2: a writer writes `format_minor` 2 exactly when the pack holds the tag;
  a merger of format 1.1 refuses a pack of format 1.2, and an informative note says what a reader of format 1.1 does with one.
  [FMT §15] and [JSONL §3.1], [JSONL §5], [JSONL §9] add the export schema `tracepack-jsonl/3` for minor 2 and later; `/1` and `/2` keep their bytes.
- [STO §4]: the tag is a producer-owned descriptor value and a capture-level tag of a merge;
  the producer keeps it with its `recorder_instance_id`;
  the descriptor counts toward the 4096-byte header block of a `start`.
- [CORPUS]: schema `tracepack-corpus/5`, `spec_version` `"2.37"`, `format_version` `"1.2"`;
  `basic-future-minor` moves to minor 3 and tag 0x0035; `basic-new-tags-segment-1-1` and `basic-recorder-instance-name` are added.
- [GO]: `CaptureDescriptor.RecorderInstanceName` and `PackMeta.RecorderInstanceName`.
- The overview's list of decisions reaches G5-270.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| request review | a private tag or the service's catalog could carry the name | a registered tag, so a pack read without the catalog names its connection (G5-233's rationale) |
| request review | the export schema rule "/2 for every other value" would label a minor-2 pack `/2` | `/2` for minor 1, `/3` for every later minor |
| request update | the requester's value became a bare device name that may hold `/` | no character constraint; any valid UTF-8 value, the empty string included |
| ratification | — | G5-270 ratified by the owner (2026-10-25) |
| apply consistency review P2 | the corpus README still named `tracepack-corpus/4`, format 1.1, future minor 2 and `/2` for every nonzero minor | it names `/5`, `2.37`, format 1.2, minor 3 and the three-schema rule; the `/4` note is historical |
| apply consistency review P2 | no regression pinned 0x0034 across the minor boundary or in a merge of minor-1 and minor-2 inputs | tests: any type unknown below minor 2, a wrong type or invalid UTF-8 rejected from minor 2, `/1`–`/3` rendering, and a mixed-minor merge refused in both orders |
| apply consistency review P3 | [FMT §16] named only formats 1.0 and 1.1 | it names format 1.2 |
| apply consistency review | — | fix-then-ready, applied; confirmation pass ready |

## Changes v2.37 → v2.38: batch pairing, uncompressed close segments and the producer SDK's descriptor (owner decisions G5-271..G5-274, 2026-10-25)

Source: the tracepack maintainers' performance review and v1.0 shape review, with the Virtual Equipment project and its log service (tracekeep) consulted.
Format 1.2, the canonical export and the corpus goldens are unchanged.
Implemented by the tracepack release after v0.8.0.

Summary:
- [SEM §7.2] gains *Pairing a time range*: a batch that pairs every primary of one capture in a time range, reading each hour once,
  each pairing being the lookup's result over the hour observations the batch takes (G5-271, G5-273).
- [STO §4] *Closing a capture left open*: a close segment's block and footer are written with the none codec, so its bytes depend on no compressor (G5-272).
- [GO] §3: `FindTransactions` with `TxRange`, `TxRangeOptions`, `TxPairing` and `TxRangeResult`; `CloseOptions` loses `Uncompressed`.
- [GO] §2: a gateway recording its own connection to the tool through the go-secs observers has `vantage = host` and writes `quality_evaluated = true`, with the condition each stored bit is set on (G5-274).
- The overview's list of decisions reaches G5-274.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| plan review 1 | a cached conflict shared with a pairing could be changed by a callback and reach later pairings; the lookup needs its readers before its first item; equivalence needs a fixed observation; range validation, the cache budget, scheduling and the comparator were incomplete | owned pairings over an immutable cache; a two-step hour source; the observation contract; validation as a single lookup's; a nominal budget; one scheduling rule; a strict comparator and an independent enumeration oracle |
| plan review 2 | variable-sized cache parts were not charged; temporary memory was said to be bounded where it is not; a refused reservation lost its capture and seq; cancellation of the batch's own loops was unspecified | variable charges; the memory contract split by kind; the lookup copies what it keeps after charging it; one wrapper for refused reservations; cancellation points |
| plan review 3 | copying a large diagnostic result and sorting keys could not be cancelled; error values are shared | the batch's counter counts that work and brackets the sort; error values are shared as immutable |
| plan review 4 | — | ready |

## Changes v2.38 → v2.39: the v1.0 API freeze (owner decisions G5-279..G5-294, 2026-10-30)

Source: the tracepack maintainers' v1.0 API review and the redaction-entry placement research, with the log service (tracekeep) consulted.
Format 1.2, the canonical export bytes and the corpus goldens are unchanged.
Implemented by tracepack v0.12.0.

Summary:
- Redaction entries stay in the pack metadata for format major 1, bounded by the readers' 64 MiB default metadata budget (G5-279).
- The v1 compatibility promise: what tracepack v1 guarantees and what it does not; `tracepack-jsonl/1`–`/3` and `tracepack-corpus/5` are no longer drafts (G5-280).
- [GO] §3: `redact.Keys` and `Mask` take a ctx (G5-281); `PackInfo`, `Reader.Info` and `Result.FooterErr` go and `RecordFlags` is unexported (G5-282);
  `BusLayout1`, `classify.Name`, `classify.Frame`, `CaptureID`, the `IncompleteReason` and `VerifyOutcome` names, `DirSinkOptions` and `DefaultMaxOpenBlocks` (G5-283);
  a negative option field is refused (G5-284); `AppendFrame` takes quality bits (G5-285); `ErrRefused` (G5-286);
  the masking bullet states the metadata bound (G5-279), and the documentation bullet names the Compatibility section (G5-280).
- [GO] §3: `Item.Input`, `MergeOptions.WriterTag`, `HasAny` and `HasAll`, and the transaction lookup's `MaxHours`, `DefaultTxMaxHours` and `TxHour` (G5-287).
- [GO] §1 and §3: the bus codec moves to the subpackage `tracepack/bus`, its names without the `Bus` prefix (G5-288).
- [GO] §3: `Item.HSMSHeader`, `Item.Unobserved`, `TxRecord.Unobserved`, `Item.Clone` and `Record.Clone` (G5-289); `HSMSTimers.T1Ms`..`T8Ms` (G5-290);
  `TxResult.Complete`, `Matches` and `PrimaryVersions` (G5-291); `*DirSink` with `Close` (G5-292); the point after which a caller may close an hour's packs (G5-293).
- [FMT] §8 and §13, [STO] §4 and §8, [GO] §3: a writer refuses a transport-event or annotation record whose payload is not a valid TLV body,
  and a durable-bus consumer treats one as malformed, its seq a seq gap; a reader still reports one another writer stored (G5-294).
- [GO] §7: the text of the `verify` and `find` reports is not a contract.
- The overview's list of decisions reaches G5-294.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| plan review 1 | `AppendFrame` quality assumed validation `Append` does not do; `ErrRefused`'s scope and inventory disagreed; negative options had no fixed error contract or order; spec targets were unassigned; 450,000 entries was stated as a bound | `Append`'s semantics exactly; one definition with an inventory; each function's existing argument-error contract after its existing checks; each task names its spec lines; a byte budget, the count an example |
| plan review 2 | the 64 MiB limit is a reader budget, not a write check; `ErrMergeLimit` is Merge-only; the `RecordFlags` rename collided with a test helper; the corpus promise contradicted the corpus rule | the default interoperability budget; `ErrMergeLimit` and `ErrReadLimit` out of the inventory; a distinct internal name; the corpus rule kept and made permanent |
| plan review 3 | a destination's error wrapping a sentinel could be marked as a refusal; the plain-error list was incomplete; the Merge check position broke precedence | marking by origin with an external marker; the complete classified appendix; the check at the end of the Merge option checks |
| plan review 4 | the input marker's name collided; `Writer.Flush` was not covered; a failed Writer's later errors could be marked | `argError`; unexported `append`, `flush` and `close` with public wrappers; prior-state sentinels excluded |
| plan review 5 | `SegmentWriter` stored marked errors as its failure; an F-3 list error was missing | `SegmentWriter` calls the unexported implementations; the error added |
| plan review 6 | a caller's own `ErrRefused` passed through the external marker; joined causes had no rule | passthrough stated as the contract; a chain holding any external error stays unmarked |
| plan review 7 | Merge's exclusion contradicted the passthrough | tracepack never adds the marker to a Merge error; a destination's own passes through |
| plan review 8 | — | ready |

## Changes v2.39 → v2.40: the error taxonomy (owner decisions G5-295..G5-297, 2026-10-31)

Source: the tracepack maintainers' error-handling review (Claude and Codex), with the log service (tracekeep) and the Virtual Equipment project (veq) consulted.
Format 1.2, the canonical export bytes and the corpus goldens are unchanged.
Implemented by the tracepack release after v0.12.0.

Summary:
- [STO §4] *Bus message*: a layout fixes the record kinds its messages carry, and a layout-1 record of another kind, kind 0 included, is malformed, its seq a seq gap;
  a producer that emits a new kind uses a new `Tpk-Layout`, and a consumer that finds a layout it does not know defers the message with an alert under *Deferral* instead of counting its seq as a gap;
  consumers that know a layout are deployed before any producer emits it.
  [STO §8] lists both cases (G5-295).
- [GO] §3: `bus.ErrUnsupportedLayout` and the kind check of `bus.CheckMessage` (G5-295);
  `bus.CheckStart` and `bus.CheckPayload` report the caller's mistakes with `tracepack.ErrInvalidArgument`, no longer `bus.ErrMalformed` (G5-296).
- [GO] §3: the public error taxonomy: `ErrCorrupt`, which `ErrChecksum` and `ErrInvalidFooter` also match, `ErrNotFinalized`, and `ErrInvalidArgument`, which `ErrInvalidQuery` and `ErrInvalidKey` also match;
  codec errors as `*FieldError`; option and argument errors of `Open`, `Verify`, `Merge`, the codecs and `DirSink`; `fs.ErrClosed` after `(*DirSink).Close`;
  and the rule that each line of an error's text names `tracepack: ` at most once (G5-296).
- [GO] §3: a later `SegmentWriter.Close` returns `ErrWriterFailed` after a failure and `ErrClosed` after a success (G5-297).
- The overview's list of decisions reaches G5-297.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| plan review 1 | the first-match action table omitted the writer's lifecycle errors; mapping a missing nested tag to `ErrRequiredTag` changed a corpus rejection code; static prefix rules could not meet their own acceptance test; deterministic faults at some boundaries were unclassified; the guard test asked more than the diagnostic contract | one table per call family, `ErrClosed` and `ErrWriterFailed` first; the corpus classifier inspects the TLV entry before the required-tag fallback, no vector changed; a rendering helper; every boundary inventoried; the guard asserts each declared classifier |
| plan review 2 | the lifecycle table conflated an unusable object with disposable output; deterministic read and merge failures reached the transient fallback; the prefix helper contradicted keeping a caller's text; two plain `DirSink` errors were outside the inventory | usability and disposition decided apart; `ErrNotPrimary` and the writer tag's `ErrInvalidArgument` placed, Merge's failures inventoried; caller text relaxed in one respect, the error value unchanged; both documented as environment faults |
| plan review 3 | the text-adapter recipe contradicted the helper's rendering contract | the text is fmt's rendering with the original operands, later namespaces removed per line |
| plan review 4 | a whole-error count contradicted per-line joins; one sentinel-chain example prescribed an output its texts cannot give | the count is per line, joined fixtures assert their exact text; each example's output follows from unchanged sentinel texts; no redesign needed, ready |

## Changes v2.40 → v2.41: consumer helpers (owner decisions G5-298..G5-301, 2026-11-01)

Source: tracekeep's wish list for the release after v0.13.0, triaged with tracekeep; the owner approved the plan.
Format 1.2, the canonical export bytes and the corpus goldens are unchanged.
Implemented by the tracepack release after v0.13.0.

Summary:
- [GO] §3: `(*Reader).Verify`, the report of `Verify` for a Reader already open (G5-298).
- [GO] §3: `(*Record).CaptureBoundary`, the boundary kind of a capture-boundary transport event (G5-299).
- [GO] §3: `bus.RecordHeaderLen`, `bus.PeekHeader` and `bus.ParsePayloadDigest`, for a consumer that resolves a message before checking it (G5-300).
- [GO] §3: `ErrSourceRead` marks a failed `ReadAt`, a short read excepted, and the read and `Merge` tables test it right after ctx's error (G5-301).
- The overview's list of decisions reaches G5-301.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| plan review 1 | the `ReaderAt` sentinel missed `Merge`'s open-worker Goexit, would add a second classification to a short read that `Merge` reports as `ErrMergeInput`, and could not exclude sentinels a caller's own error carries; the header peek's contract and its test disagreed on normalization; test and document inventories were incomplete | the sentinel deferred; the peek returns the header as stored and its test normalizes a copy before comparing; inventories completed |
| plan review 2 | the gates named the wrong working directory for the `make` targets | Go commands from `tracepack/`, `make` targets from the repository root; ready |
| plan review 3 | the narrowed `ErrSourceRead` resolves the round-1 findings; the documentation still promised no other match, and the test inventory lacked negative guards and boundary cases | the contract says the module adds no class while the caller's chain stays; unmarked cases and explicit `io.ErrUnexpectedEOF` tested; ready |

## Changes v2.41 → v2.42: live log converter (owner decision G5-302, 2026-11-03)

Source: tracekeep's proposal P3, the host log feed, approved by the owner.
Format 1.2, the canonical export bytes, the corpus goldens and the module's behavior are unchanged.

Summary:
- [STO §7]: a live converter consumes an unbounded stream of entries and writes generation-0 segments with `flush_interval_ns`,
  its captures claiming no byte-exact coverage and each pack naming its capture's one source file (G5-302).
- [STO §4] *Scope of the bus*: a live converter of a non-tracepack feed is a log conversion and never publishes over the bus (G5-302).
- [FMT §5]: `flush_interval_ns` is also written by a live converter, never by a converter of finite input.
- [GO] §2: the producer table gains tracekeep's log ingest; the godoc of `PackFacts.DurableRecorder` and `PackMeta.FlushIntervalNs` names the live converter.
- The overview's list of decisions reaches G5-302.

## Changes v2.42 → v2.43: equipment identity (owner decisions G5-303..G5-305, 2026-11-06)

Source: tracekeep's rework of capture identity, with the owner's decisions; the owner approved the plan.
A one-time pre-v1 reset (G5-303): format 1.2, `tracepack-jsonl/1`–`/3` and `tracepack-corpus/5` are redefined in place, keeping their values.
Implemented by tracepack v0.15.0.

Summary:
- [FMT §5]: tag 0x0002 is named `equipment_id`; tag 0x0035 `device`, utf8, optional, format 1.2 (G5-304);
  `recorder_instance_id` and `recorder_instance_name` describe a recording series and its source (G5-305).
- [FMT §14]: format 1.2 also adds `device`, a format 1.2 feature; packs of format 1.2 are merged only by tracepack v0.15.0 or later.
- [JSONL §3.1], [JSONL §9]: every schema names tag 0x0002 `equipment_id`, and `/3` names `device`; the schemas were rewritten in place.
- [CORPUS §9]: every export names `equipment_id`; `basic-future-minor` moves to tag 0x0036; `basic-new-tags-segment-1-1-device` and `basic-device` are added.
- [STO §3]: keys write `<equipment_id>`. [STO §4]: the equipment token; the recording series; `device` in the descriptor and among the capture-level tags. [STO §7]: equipment wording.
- [SEM §7], overview, spec `README.md`: equipment wording.
- [GO] §2, §3: `EquipmentID`, `Device`, `EscapeEquipmentID`, `bus.EquipmentToken`, `bus.ParseEquipmentToken`.
- The overview's list of decisions reaches G5-305.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| plan review 1 | the shared TLV registry was missing from the inventory; tag 0x0035 was already the corpus's unknown-tag sentinel; the in-place addition of `device` needed its own exception and an older merger drops it; regenerating goldens could bless unrelated changes; two exported names and compound identifiers escaped the rename search; rejection and ownership tests were missing | the registry row added; the sentinel moved to 0x0036; G5-303 bounds the reset and raises the merger version; an independent baseline comparison; `EscapeEquipmentID`, `bus.ParseEquipmentToken` and a substring search; the tests listed |
| plan review 2 | the manifest's title renames and new entries conflicted with the strict comparison; the zero-match search conflicted with the retained CHANGELOG history | both allowed explicitly, reviewed by hand |
| plan review 3 | none | ready |

## Changes v2.43 → v2.44: corrections from the deep review of v0.15.0 (2026-11-06)

Source: a deep external review of the released tracepack v0.15.0, at the owner's request.
No new decision: the changes apply G5-303..G5-305 where v2.43 left text behind.
Format 1.2, the JSONL schemas and every corpus pack and export are unchanged; the corpus manifest's `spec_version` changes.
Implemented by tracepack v0.15.1.

Summary:
- [STO §7] items 7 and 8: a log converter writes one capture per recording series (G5-305), where it wrote one per `equipment_id`:
  by source where the input interleaves several, by `equipment_id`, and by `device` where it attributes entries to devices;
  a reproducible `capture_id` also derives from the source and `device`. `tracepack-go.md` §6 follows.
- [CORPUS §3]: the manifest's `spec_version` is `"2.43"`, so the goldens rewritten by the reset are told apart from those of v2.37.
- [FMT §14]: v2.37 added `recorder_instance_name` only; `device` is stated as v2.43's in-place addition, unknown to readers before tracepack v0.15.0.
- [GO] §3: the export of a format 1.0 pack is unchanged from v2.43 on, not across the reset.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| deep spec review | converter partitioning by `equipment_id` merged two series of one piece of equipment into one capture; the corpus kept spec version 2.37 after the reset; export stability and the version of `device` were misstated | one capture per series; `spec_version` 2.43; the wording scoped to v2.43 |
| confirmation review | partitioning by `equipment_id` and `device` still merged the series of two sources of one device | the source is part of the partition and of a reproducible `capture_id` |
| deep code review | no production defect; the mixed-minor `device` merge test passed on an earlier differing tag; missing negative cases | the test isolates `device`; absent-versus-empty merges, the `FieldError` of a malformed `device` and a descriptor with invalid UTF-8 tested |

## Changes v2.44 → v2.45: masking cost, the Writer's budget check and a filtered export (owner decisions G5-306..G5-309, 2026-11-29)

Source: three asks of tracekeep, sent at the owner's instruction, and the plan `tracepack-redaction-and-export-plan.md`,
whose rulings the owner gave through tracekeep.
Format 1.2, the JSONL schemas, masking's output and the corpus goldens are unchanged.
Implemented by tracepack v0.16.0.
The plan was closed with its work done in tracepack v0.16.0; its last text is at commit `937638eb`.

Summary:
- Decisions: redaction entries stay in the pack metadata for format major 1, and format 2.0 is not taken (G5-306);
  `Mask` keeps no key-derived state across calls (G5-308).
- [GO] §3: `(*Writer).FormatVersion` and `(*Writer).CheckBudgets`, so a writer learns its pack's version and whether every reader budget admits it without reopening it (G5-307);
  `Open` lowers its first round's sizing options to half the `int` range and drops a footer hint the range cannot hold, so it never panics where `int` is 32 bits.
- [JSONL §10]: the filtered export, the canonical header line and the canonical lines of the records a filter selects from one pack (G5-309);
  the example moves to §11. [GO] §3: `ExportJSONLFiltered`.
- The overview's list of decisions reaches G5-309.

Review rounds:

| Round | Finding | Resolution |
|---|---|---|
| plan review 1 | the Writer's nil-iff promise failed where `int` is 32 bits, since `Open`'s first round could panic on positive sizing options; the Writer methods had no specified tests; the masking gate checked values but not ownership of the returned storage; the reopen benchmark had no baseline | the first round bounded in the Reader; a test matrix against a real `Open`; ownership, retention and concurrency tests; the benchmark compares two paths in one run |
| masking review | on an error the equivalence test compared only the error text; no walker seed outgrew the path buffer | the results compared first; seeds 25 levels deep and with a three-digit index |
| Writer review | no finding | — |
| filtered export review | the fuzz target compared record fields but not whole canonical lines; a test comment cited the example as §10 | the fuzz target compares each line with the canonical export's; §11 cited |
