# tracepack — Go reference implementation

Status: current (2026-11-29)
Implements tracepack v2.45 (format 1.2): `tracepack-format.md` [FMT], `tracepack-jsonl.md` [JSONL], `tracepack-corpus.md` [CORPUS], `tracepack-semantics.md` [SEM], `tracepack-storage.md` [STO]; overview in `tracepack-overview.md`.
Where this document and the normative tracepack documents disagree, the normative tracepack documents wins.
Citations name a file and symbol in `github.com/arloliu/go-secs/v2` on `main`;
line numbers are avoided because they drift.

## 1. Placement and dependencies

- Nested Go module `github.com/arloliu/go-secs/tracepack` in the repository's `tracepack/` directory, with its own `go.mod` and its own tags `tracepack/vX.Y.Z` (G5-77; precedent `benchmarks/go.mod`).
  The path carries no `/v2`: for a module in `tracepack/`, the go command resolves `github.com/arloliu/go-secs/v2/tracepack` to the directory `v2/tracepack/`, so that path would not be fetchable outside the repository.
- The go-secs dependency carries no `replace` directive, and `go.work` stays local (G5-78).
  A released tracepack requires a released go-secs, at least v2.5.0 (G5-79).
- Only `classify` imports go-secs, and `cmd/tracepack` would too, for SML rendering, once `dump --sml` returns (G5-206);
  `tracepack` never imports `redact` or `bus`, and `internal/corpus` never imports `classify`.
  Internal packages never appear in public signatures.
- Reference CLI `tracepack/cmd/tracepack` in the same module is the explicit exemption from the root "no binary" rule.
- The EAP log converter lives in `veq/cmd/eapconv`.
- Dependencies: `github.com/klauspost/compress/zstd` (pure Go; it offers no seekable format, so independent block bodies are the design)
  and `hash/crc32` (`crc32.ChecksumIEEE` is the spec's CRC-32/ISO-HDLC);
  and, for the encryption of originals, `github.com/tink-crypto/tink-go/v2`, of which the module uses only the raw AES-SIV primitive `daead/subtle`,
  so Tink's keyset format never enters a pack (G5-228, G5-245).
  The dependency is the tracepack module's own and does not reach the go-secs root module;
  inside the module only the internal AES-SIV package imports it,
  which only `tracepack/redact` and the module's internal corpus generator use,
  so a program that does not import `redact` links no Tink code;
  the module's tests check Wycheproof's AES-SIV-CMAC vectors for 512-bit keys and the corpus's cases.
  No CGO.
  On amd64 the header-section transpose ([FMT §6]) has AVX-512 F and BW assembly kernels, chosen once at start-up when CPUID and XCR0 show the CPU and the OS support them;
  they place every byte where the pure-Go code does, which every other host and the `purego` build tag use.

## 2. Recorders and their capture descriptors

How each Go-side producer fills the spec's capture model ([SEM §2]):

| Producer | `capture_method` | `vantage` | default `fidelity` | `recorder` example |
|---|---|---|---|---|
| a go-secs application recording the frames `hsms.WithWireObserver` reports (go-secs v2.6.0 or later), before HSMS decoding | `raw-stream` | `host` or `equipment`, by the application's role | `wire-exact` | `<app>/<ver> go-secs/2.6.0` |
| an equipment gateway, frames re-emitted via `ToBytes()`: today its HSMS device → message-encoding adapter → EAP bus adapter → JetStream path; a recorder device on the go-secs v2.6.0 observers is planned, not built; the gateway is the capture's producer over the durable bus (G5-200), publishing either wire frames through the observers (`raw-stream`) or its devices' decoded messages re-encoded (`decoded-message`, G5-249), and thinning the FDC service's polls (G5-225) | `decoded-message` | `intermediary` | `re-encoded` | `<gateway>/<ver> <bus-adapter>` |
| the gateway recording its own HSMS connection to the equipment through the go-secs v2.6.0 observers, with the log service's producer SDK (G5-274) | `raw-stream` | `host`: the gateway is that connection's host endpoint, and its frames are observed at its own socket | `wire-exact` | `tracekeep-producer/<ver> go-secs/<ver>` |
| `eapconv` converting EAP SML logs | `log` | where the EAP ran (normally `host`) | `reconstructed` | `eapconv/<ver>` |
| tracekeep's log ingest, a live converter ([STO §7], G5-302) of a host's SML traffic log, its entries parsed upstream and fed through NATS JetStream, writing segments with `SegmentWriter.Append` under `PackFacts.DurableRecorder` | `log` | `host` | `reconstructed` | `tracekeep/<ver>` |
| VE or test fixtures producing expected traffic | `generator` | `none` | `synthesized` | `veq/<ver>` |

The `intermediary` vantage of the gateway row describes its decoded-message path through the bus adapter;
a gateway recording the frames of its own connection to the equipment is that connection's endpoint, so its vantage is `host` (G5-274).
A recorder on the go-secs observers writes `quality_evaluated = true` and evaluates every stored condition (G5-274):
`correlation-incomplete` exactly when it writes `epoch = 0`;
never `direction-inferred`, since the wire observer reports each frame's direction;
and `ordering-uncertain` on a record it cannot place in causal order among the capture's records.
A recorder that cannot evaluate a condition writes `quality_evaluated = false`, and every lookup over its packs is then `incomplete` ([SEM §7.2]).
A recorder on the go-secs observers also installs `hsms.WithSocketObserver`
and assigns `epoch` ([FMT I-7]) from the `Socket` value every go-secs observer event carries (§5):
a per-capture `u32` counter keyed by the connection and its `Socket` values, starting at 1,
because `Socket` is unique only within one connection.
In the durable-bus deployment ([STO §4]) the producer also assigns `capture_id`, `recorder_instance_id` and `seq`, and the writer stores them as received;
the producer publishes each record as the bus message of [STO §4], for a frame capture (`raw-stream` or `decoded-message`) on the capture clock (G5-249).
A producer without socket identity writes `epoch = 0` and `correlation-incomplete`.
As of 2026-09-28, go-secs v2.6.0 (release pending) exposes what the equipment gateway's path lacked:
socket and generation identity on wire, socket, lifecycle and transaction events,
the wire and socket observers,
and event times that carry a monotonic reading (`WireEvent.At`, `SocketEvent.At`, `LifecycleEvent.At`).
The equipment gateway itself still runs go-secs v2.3.0 and has no recorder device:
its path carries no generation id, no start/stop event or instance id,
and only a wall-clock string taken when the adapter converts the message (`SourceTimeStamp`, host-local time zone, no monotonic reading),
so its records get `epoch = 0`, `correlation-incomplete` and no monotonic time (`mono_present` clear) until the gateway moves to go-secs v2.6.0 and records through the observers.
Recorders flush `segment` packs to the staging tier; the merger (a service component using `Merge`) writes `archive` packs ([STO]).
The query service, its catalog database and the live-tail interface are designed separately.

## 3. API sketch (non-binding)

- `Record` mirrors the spec's record header (`MonoNs` with `MonoPresent`, false when `mono_present` is clear).
  A helper returns each HSMS header field from the payload as a value and an availability, separately ([FMT §7.2]);
  it reports a field unavailable when its `field_validity` bit is clear, when the payload lacks that field's bytes, and for kinds without an HSMS frame,
  so a short frame still yields the fields it holds.
  A second helper computes the `field_validity` of a raw frame from its length, for writers of raw captures.
  `(*Record).CaptureBoundary() (BoundaryKind, bool)` decodes a transport-event record's payload and returns its boundary kind and true for a `capture-boundary` event,
  `BoundaryKindUnknown` when the event carries no `boundary_kind`; any other record, or a payload that does not decode, gives `BoundaryKindUnknown` and false, never an error (G5-299).
  `DecodeStatus.Malformed` is true only for known malformed values, and `DecodeStatus.Clean` only for known values outside the malformed set;
  an unknown value is neither, so `!Malformed()` never proves a clean decode ([SEM §6]).
- `Writer`: `NewWriter(w io.Writer, WriterOptions)`, the layer under `SegmentWriter` and `Merge`;
  options: the pack metadata, `Uncompressed` (false writes block bodies and the footer with `zstd`, true with `none`, as in `SegmentWriterOptions` and `MergeOptions`, G5-211),
  `CompressionLevel` (the zstd level of those bodies and the footer: `CompressionDefault`, the zero value, `CompressionFastest` or `CompressionBest`, as in `SegmentWriterOptions` and `MergeOptions`;
  an undefined value fails the constructor before any I/O, `Uncompressed` or not, G5-276), block size threshold,
  `Now` (G5-174: the clock that stamps `writer_start_utc_ns` and gives the time part of a `pack_id` or `capture_id` the writer generates as a UUIDv7; nil means `time.Now`),
  and validation, on unless `SkipValidation` is set (G5-152): a validating writer decodes each encoded block, gathers its record headers and checks I-2 before writing it,
  and on a failed check returns an error without writing the block or the trailer ([FMT §12]); nothing is committed to the pack metadata.
  The writer transposes the record headers into the header section when it assembles a block body ([FMT §6]);
  it may feed the header and payload buffers to the encoder in turn instead of concatenating them.
  `WriterOptions` carries `CaptureID`, `NextSeq` and the `PackMeta` with every pack metadata tag;
  the `Writer` rejects `pack_role` 5, refuses `pack_role` 4 (`repair`) for new output ([FMT §9], G5-202), and rejects replacement-set values other than size 1 and index 0;
  readers keep role 4 a known role and read packs that carry it.
  The `Writer` drops retired tag numbers from the unknown entries it preserves ([FMT §5]).
  For every pack but an `extract`, `NewWriter` refuses a period that is empty or not inside one UTC hour,
  and `Append(*Record)` refuses a record whose `ts_utc_ns` lies in another UTC hour than the period with `ErrScopeBreach`, the Writer still usable (G5-152);
  a record of the period's hour outside the period is accepted, since a same-hour clock step puts it there ([STO §4] Merge).
  `Append` assigns the capture-scoped `Seq` ([FMT I-12])
  and closes the current block before a record from another UTC hour ([FMT I-13]), which only an `extract` holds;
  it rejects a record whose set `field_validity` bit names bytes its payload lacks ([FMT §7.2]).
  `Flush`; `Close() (Continuation, error)` writes footer + trailer ([FMT §12]) and returns where the capture continues:
  `Continuation.Next() (seq uint64, ok bool)` gives the following segment's start seq, `ok` false after the capture's last seq (below).
  `FormatVersion() (major, minor uint16)` returns the version `NewWriter` wrote in the file header,
  the pair `Open` reports as `PackHeader.FormatMajor` and `PackHeader.FormatMinor`, valid from `NewWriter` on (G5-307).
  `CheckBudgets(ReaderOptions) error`, after a `Close` that completed without error, is nil exactly when a `Reader` with those options reads the whole pack:
  `Open` succeeds, the footer is used, and no block is over `MaxBlockLen`.
  Otherwise it returns an error wrapping `ErrReadLimit` for the first length over its budget, in file order,
  naming the length and the limit: the pack metadata, the footer on disk then decoded, then each block's body then `uncompressed_len`.
  It takes defaults and refuses negative fields as `Open` does, returns `ErrNotFinalized` before `Close` and `ErrWriterFailed` on a failed writer,
  marks nothing `ErrRefused`, and reads nothing back (G5-307).
- `CaptureDescriptor` (G5-153): the pack metadata [STO §4] gives the producer of a capture, written unchanged into every pack of it:
  `EquipmentID`, `Transport`, `CaptureMethod`, `Vantage`, `Recorder`, `RecorderInstanceID` (required, never generated: it links the captures of one recording series across restarts, [FMT I-7], G5-305),
  `RecorderInstanceName` (`*string`, from format 1.2: a segment carrying it is written as minor 2, G5-270), `Device` (`*string`, from format 1.2, likewise, G5-304), `PreviousCaptureID`, `TimeSource`, `CaptureOrigin` (`time.Time`; zero takes the time `NewSegmentWriter` runs),
  `ClockStepTolerance` (`time.Duration`; zero takes a documented default), `LifecycleCoverage`, `QualityEvaluated`,
  the log source fields and the optional site and equipment fields.
  `capture_origin_utc_ns` is `CaptureOrigin`'s wall clock and `capture_origin_mono_ns` is 0 ([SEM §4], G5-151).
  `Validate()` checks the producer-side "Required when" rows of [FMT §5] without `PackFacts`.
  The Godoc of `QualityEvaluated` names what `SegmentWriter` evaluates (`correlation-incomplete` for epoch 0, the capture-boundary bit)
  and what the producer evaluates before it sets the field (`ordering-uncertain`, `direction-inferred`, [SEM §6]).
  Every `PackMeta` field gains Godoc from the registry's *Meaning* column and the roles that require it.
  `HSMSTimers`, the nested `hsms_timers` entry, has the fields `T1Ms`..`T8Ms` (`*uint64`, nested tags 1–8), in milliseconds as stored,
  each documented with its timer's HSMS or SECS-I meaning;
  the nested tags and the JSONL keys `T1`..`T8` are unchanged (G5-290).
  Fields that mirror stored values carry the stored units: a time is `int64` nanoseconds since the Unix epoch, which `Filter` bounds take too,
  and the timers are milliseconds, named by `Ms`;
  inputs that state a caller's intent take `time.Time` and `time.Duration`.
- Bus codec (G5-226): layout 1 of the bus message, in the subpackage `tracepack/bus` (G5-288), which imports the root package and is never imported by it
  ([STO §4] *Bus message* and *Large records*); the module imports no NATS client.
  Its names carry no `Bus` prefix, and its error texts keep the module's `tracepack: ` prefix.
  The layout number, the header names, the 4096-byte bound of a header block and the smallest `max_payload` are constants:
  `bus.Layout1`, `bus.HeaderLayout`, `bus.HeaderMsgID`, `bus.HeaderDescriptor`, `bus.HeaderPayloadRef`, `bus.HeaderPayloadDigest`, `bus.HeaderBlockLimit` and `bus.MinMaxPayload`.
  `bus.Layout1` is the untyped string `"1"`, the `Tpk-Layout` value itself, so `bus.Envelope.Layout` is compared with it directly (G5-283).
  `bus.EquipmentToken`, `bus.ParseEquipmentToken` and `bus.Subject` spell the subject, `bus.MsgID` and `bus.ParseMsgID` the `Nats-Msg-Id`,
  and `bus.PayloadDigest` the claim-check digest, which `bus.ParsePayloadDigest` decodes, its error wrapping `bus.ErrMalformed` (G5-300).
  `bus.RecordHeaderLen` is the untyped constant 44, the record header a layout-1 body starts with;
  `bus.PeekHeader(body) (tracepack.Record, bool)` returns that header's fields as stored, `Payload` nil, false only for a body shorter than it,
  with no other check and no allocation, for a consumer that resolves a message before `bus.CheckMessage`, after checking `Tpk-Layout` (G5-300).
  A producer builds a `bus.Record` with `bus.NewRecord(*tracepack.Record)` and encodes it with `bus.EncodeBody(*bus.Record) ([]byte, error)`:
  the 44-byte record header with `decode_status`, `trailing_bytes` and `field_validity` zero, then the payload,
  or nothing for a claim-check record, which keeps its `PayloadLen` with no payload in memory.
  It checks a message's size with `bus.Inline` and `bus.CheckStart`, computing the length of the NATS header block itself;
  the 4096-byte bound holds for every message.
  `bus.CheckStart` reports a header block or message over its bound with `bus.ErrMalformed`,
  and a `maxPayload` below `bus.MinMaxPayload`, a negative length or a body shorter than the 44-byte record header, the caller's mistake, with an error wrapping `tracepack.ErrInvalidArgument` (G5-296).
  A consumer checks a message with `bus.CheckMessage(bus.Envelope, body) (bus.Record, error)`,
  which returns the record normalized, `decode_status`, `trailing_bytes` and `field_validity` zero whatever the producer wrote:
  `bus.ErrMalformed` marks a message never written, its seq a seq gap, a message with a non-empty `Tpk-Payload-Digest` and no or an empty `Tpk-Payload-Ref` included (G5-258),
  as is a transport-event or annotation record whose payload is not a valid TLV body ([FMT §8], G5-294)
  and a layout-1 record whose `kind` is not data, control, transport-event or annotation, kind 0 included,
  checked before the claim-check return so inline and claim-check messages are checked alike (G5-295),
  while a tag or enum value the module does not know inside a valid payload TLV body is preserved, not refused;
  `bus.ErrUnsupportedLayout` marks a message of a `Tpk-Layout` it does not know, which the consumer defers with an alert, never a seq gap (G5-295);
  and `bus.ErrNotAccepted` a `start` whose `Tpk-Capture-Descriptor` is missing, not padded standard base64 or does not decode,
  on which the consumer alerts and defers the capture's later records; the header on another record is ignored (G5-257).
  `bus.CheckPayload` checks a fetched claim-check object (`bus.ErrPayloadMismatch`, deferred),
  its payload as `bus.CheckMessage` checks an inline one (`bus.ErrMalformed`, G5-294)
  and, when its record is a `start`, the message's descriptor header (`bus.ErrNotAccepted`);
  it has no layout to check, so it never returns `bus.ErrUnsupportedLayout`,
  and it refuses a record that is not claim-check with an error wrapping `tracepack.ErrInvalidArgument` (G5-296).
  Each bus sentinel is tested before any cause it wraps, a decoder's `tracepack.ErrCorrupt` or `*tracepack.FieldError` included.
  `bus.DeriveRecord(*tracepack.Record, tracepack.Classifier)` sets the values the consumer derives by kind, an unobserved data record's included;
  its `ErrInvalidRecord` for another kind is never reached by a record `bus.CheckMessage` accepted.
  Both directions refuse a producer seq of 2^63 − 1, which only a consumer's close carries.
  `bus.EncodeBody` refuses with `bus.ErrMalformed` a record whose kind layout 1 does not carry, kind 0 included, as `bus.CheckMessage` does (G5-295);
  it also refuses a record carrying `redacted`, which a producer never sets,
  while `bus.CheckMessage` accepts a well-framed body carrying it and keeps the bit, as it keeps every defined `quality` bit.
- Descriptor codec (G5-226), in the root package: `EncodeDescriptor(*PackMeta) ([]byte, error)` and `DecodeDescriptor([]byte) (*PackMeta, error)`,
  the producer-owned entries of a capture descriptor (TLV, [FMT §5]), `thinning` included, as raw values with no default applied:
  the decoder yields the producer-owned pack-metadata values, a nonzero `capture_origin_mono_ns` and a zero `clock_step_tolerance_ns` kept, which the consumer copies.
  It refuses a top-level tag a descriptor does not carry, single or repeated (G5-259), a nested tag `thinning` or `hsms_timers` does not define (G5-252, G5-256),
  a `thinning` entry whose stream is above 127 or whose function is above 255 (G5-254), and a `capture_method` or `time_source` layout 1 does not serve,
  so the `start` carrying such a descriptor is not accepted.
  `EncodeDescriptor(nil)` is an error wrapping `ErrInvalidArgument`, and an entry's fault is a `*FieldError` as for the other codecs (G5-296).
  `CaptureDescriptor` stays the recorder-facing type, which resolves its defaults before it encodes.
- Masking preparation (G5-246), shaped by the metadata-first commit of [FMT §12], is the package `tracepack/redact`:
  it imports the root package for its types, and the root package never imports it, so readers and `Merge` need no key material.
  `redact.Policy{ID, Version, DigestKeyID, Encryption, ItemRules, AnnotationRules}` is compiled by `redact.Compile`,
  which rejects an invalid domain or path, an item rule's stream above 127 (G5-262) and, under encryption, item rules of one stream and function that can select overlapping items, before use (G5-236),
  and a value `PackPolicy` would put in `redaction_policy` that the encoding refuses, an id that is not valid UTF-8 or a version above 2^63 − 1, so a `Writer` never refuses a compiled policy.
  `(*Compiled).Mask(ctx, capture, r, unobserved, keys) (Record, []RedactionEntry, error)` masks one record and returns its `redaction` entries ([SEM §8]),
  refusing a record that already carries `redacted` and is not unobserved (`ErrRedacted`, the record deferred, G5-262),
  key access going through the `redact.Keys` interface, `DigestKey(ctx, keyID)` and `EncryptionKey(ctx, capture, keyID)`, so that custody stays with the caller.
  `Mask` checks `ctx` before each key request, returning `ctx.Err()`, and passes it to `Keys`; nothing else it does blocks (G5-281).
  An error of `Keys` is returned wrapped and may be transient; every other error of `Mask` is deterministic (G5-296).
  Its output is the one [SEM §8] fixes (G5-268): the `redact-` corpus vectors, which the module's tests regenerate through `Mask`, pin it byte for byte.
  The caller says whether the record is unobserved, from the bus record's bit 7 or `Reader.Unobserved` for a record read back,
  since a stored bit 7 means nothing in a minor-0 pack;
  an unobserved record is never masked (G5-237).
  Text nested deeper than 64 lists cannot be screened: `Mask` returns `ErrCannotScreen`, and the consumer defers the record.
  `(*Compiled).PackPolicy()` gives the `redaction_policy` value, both encryption tags included under encryption, and `redact.Digest` the digest of [SEM §8].
  The caller masks its whole flush batch, which a bus consumer already holds ([STO §4]),
  collects the entries into `PackMeta.Redaction`, ordered by seq, then by first masked offset, and then constructs the `Writer`.
  The entries stay in the pack metadata for format major 1 (G5-279), so their bound is the readers' `MaxPackMetadataLen`, 64 MiB by default,
  the default interoperability budget, and `Merge` refuses an archive whose metadata would exceed its reader budget with `ErrMergeLimit`;
  the Compatibility section of the package documentation states the limit in bytes, with 450,000 entries of 147 bytes as an example.
  A screening failure in preparation leaves no output.
  The `Writer` checks Marking at append, both ways, for every record that carries `redacted` or is named by an entry, and checks that the commitments hold;
  `NewWriter` refuses entries a reader would report at bootstrap, and `Close` an entry naming a seq no appended record carried;
  the `Writer` still writes the metadata first and holds one block.
- `Writer`, format 1.1: the existing `AssignSeq = false` path keeps each record's given seq, with its ordering checks (G5-246).
  Classification happens before masking, outside the `Writer`,
  since [STO §4] *Masking* classifies the payload as received and a classification at append would see ciphertext:
  a consumer derives each bus record's `decode_status` and `trailing_bytes` with `bus.DeriveRecord` and the capture's `Classifier`, then masks it.
  The given-seq path classifies nothing; it checks, as for every pack, that the metadata's `classifier` and `max_frame_len` cover the records.
  A pack masked at write, one that is not an `extract` and carries `redaction_policy`,
  must carry both encryption tags, exactly one `classifier` and at most one `max_frame_len` ([FMT §5], G5-243, G5-250);
  it is written with given seqs only, `NewWriter` refusing `AssignSeq` and `DetectClockSteps`,
  since its entries and their associated data bind each record's seq before the `Writer` sees the record.
  The `Writer` accepts a record carrying `QualityUnobserved` only as a data record unobserved by design ([SEM §2]) of a stream and function the pack's `thinning` declares,
  refusing one whose own fields break the rule with `ErrInvalidRecord`,
  and it refuses a `thinning` entry whose stream is above 127 or whose function is above 255 (G5-254).
  `Writer.Append` refuses a transport-event or annotation record whose payload is not a valid TLV body ([FMT §8]) with `ErrInvalidRecord`,
  the record not added, no seq taken and the `Writer` still usable, as `SegmentWriter` does (G5-294);
  a tag or an enum value it does not know is preserved, not refused ([FMT §14]).
  `Merge` copies such a record of another writer as it is.
  It writes `format_minor` by [FMT §14], from the pack metadata, with no option; only `Merge` overrides it, with the largest input minor.
  Placing records into segments by [STO §4] *Scope and order* stays with the log service.
  `Close` returns a `Continuation`, whose one method `Next() (seq uint64, ok bool)` is the only way to read a continuation seq:
  after a pack whose last record has seq 2^63 − 1, `Close` succeeds and `Next` reports `ok` false,
  so no caller can take the result for a start and a capture never restarts at seq 0 (G5-231).
  `SegmentWriter` then refuses every later record with `ErrSeqOrder`, and `Merge` and `WriteClose` treat it as success.
  `NewWriter` refuses a `seq_start` or `NextSeq` above 2^63 − 1.
- `ErrRefused` (G5-286): the writing calls — `NewWriter`, `Writer.Append`, `Flush` and `Close`, `WriteClose`, `NewSegmentWriter`,
  and the `SegmentWriter`'s `Append`, `AppendFrame`, `AppendEvent`, `Tick`, `Rotate` and `Close` —
  mark with it every error the call's own arguments or options, or the records written, determine,
  so the same sequence of calls with the same input fails the same way:
  an error wrapping `ErrSeqOrder`, `ErrPayloadTooLarge`, `ErrFieldValidity`, `ErrMetadataCommitment`, `ErrValidation`, `ErrScopeBreach`, `ErrInvalidRecord`,
  `ErrRequiredTag`, `ErrFieldValue`, `ErrFieldLength`, `ErrAnnotationText` or `ErrReservedTag`, an invalid argument or option, which wraps `ErrInvalidArgument` (G5-296),
  and a format limit the records written reach, such as a block's F-3 entry list too long for the footer's u32 `summary_len`, which does not wrap `ErrInvalidArgument`.
  It says nothing about whether the writer is still usable; the sentinel beside it does.
  It is never added to an error of `Merge`, of `ctx` or of the writer's prior state (`ErrWriterFailed`, `ErrClosed`),
  nor to an error of the destination, a `Syncer`, a sink or a segment file,
  nor to one holding such an error beside a refusal;
  the caller's own implementation's error is returned wrapped, its chain intact, with no marker added,
  so one that is `ErrRefused` still matches it.
  The marking is by origin: an error from a supplied implementation, `ctx` included, is marked external where it enters,
  and the external mark wins,
  so a destination returning an error that wraps a refusal sentinel is not taken for a refusal.
  The error text is unchanged.
- Error taxonomy (G5-296): a caller decides from public sentinels alone, each documented on the functions that return it.
  `ErrCorrupt` marks bytes that are not a valid tracepack encoding, and `ErrChecksum`, any CRC mismatch, and `ErrInvalidFooter` also match it;
  `ErrNotFinalized` marks a pack with no valid trailer, beside `ErrChecksum` or `ErrCorrupt` when a trailer is present but damaged;
  `ErrInvalidArgument` marks an argument or option the call cannot take, and `ErrInvalidQuery` and `ErrInvalidKey` also match it.
  Each parent is reached through the sentinel's `Unwrap`, so the sentinels stay comparable values with their text unchanged.
  Every read path (`Open`, `Iterate`'s `Defect.Err`, `Verify`, `MergeIterate`, the transaction lookups, `ExportJSONL`, `Merge` beside `ErrMergeInput`) gives a fault the same sentinel,
  and returns a caller's `ReadAt` error with its chain, never as corrupt.
  `ErrSourceRead` (G5-301) marks, without changing the text, an error a `ReadAt` returned other than `io.EOF`, and a `ReadAt` that did not return;
  a short read, fewer bytes with `io.EOF` or no error, is `io.ErrUnexpectedEOF` alone, which `Merge` refuses as `ErrMergeInput` while opening an input.
  The module adds no class of its own to a failed read, so the read and `Merge` tables test it right after ctx's error.
  A public encode or decode of a TLV body reports an entry's fault as a `*FieldError` naming the field, dotted for a nested tag, with `ErrRequiredTag`, `ErrFieldLength` or `ErrFieldValue`;
  a decode also wraps `ErrCorrupt`, an encode never, and a writing call marks such an error `ErrRefused`.
  The option errors of `Open`, `Verify` and `Merge`, `EncodeDescriptor(nil)` and `ParseUUID` wrap `ErrInvalidArgument`, and a nil reader from a `PackSource` `ErrInvalidQuery`.
  The field's sentinel names the fault on every path, and the call that took the value as its argument or option adds `ErrInvalidArgument`:
  `NewWriter`, `WriteClose` and `NewSegmentWriter` for every error of checking or encoding their options, and `SegmentWriter.AppendEvent` for an event the encoding refuses, each still marked `ErrRefused`;
  `Merge`, unmarked, for its options, a `WriterTag` the pack metadata cannot hold (beside the `*FieldError` naming `writer`) and a `ReplacementSetID` or `PackID` an input already uses;
  a standalone codec or `Validate` returns the field's sentinel without it.
  `Merge`'s checks of its own blocks report a defect of this package and wrap no input or argument sentinel.
  Where `Err` stays descriptive, the field beside it classifies: `Defect.Reason` for coverage and crash gaps, `TxGap`'s fields, and `WriterDefect.Kind`;
  `PackError` and `TxPackError` stay value types, found only in `FooterErrs`, `errors.As` taking a value (`var pe tracepack.PackError`), their `Err` wrapping the sentinels `PackHeader.FooterErr` lists.
  The README gives one decision table per call family, and the package documentation their order, the first match deciding.
  Each line of an error's text names `tracepack: ` at most once: the text is fmt's rendering of the wrap with every later occurrence on a line removed,
  and the error value and its chain are unchanged.
- Close writer (G5-223, G5-231, G5-240): `WriteClose(w io.Writer, opts CloseOptions) (UUID, error)` writes the close segment of [STO §4] *Closing a capture left open*,
  one `stop-unclean` record at seq 2^63 − 1 alone in a segment.
  `CloseOptions` holds `Meta`, the capture's descriptor and its consumer-owned values; `CaptureID`; `Trigger`, the close's time;
  `HighestSeqTS`, the `ts_utc_ns` of the highest seq the service staged, not the latest timestamp, nil when none is staged;
  and `PackID`, `Sync` and `Now`.
  The block and the footer are written with the none codec (G5-272), so equal options with a fixed `PackID` and `Now` write equal bytes whichever tracepack version runs the retry,
  from tracepack v0.9.0 on: v0.8.0 and earlier wrote a zstd close by default, whose retry by a later version writes other bytes.
  It computes `gap_start` and `gap_end` in checked `i64` arithmetic, each absent on overflow, and its `format_minor` follows [FMT §14].
  `Sync`, when set, is called after the block and after the trailer, as `WriterOptions.Sync` is;
  the pack id is returned with an error once the options are valid,
  since an error after the trailer reached the output may leave a finalized pack that is not durable.
  Equal options with a fixed `PackID` and `Now` write equal bytes, so a retried close is byte-identical.
- Restore (G5-247): `redact.Restore(capture UUID, r *Record, rr *RecordRedaction, policy *RedactionPolicy, key []byte) ([]byte, error)` returns a record's original payload,
  given its Marking as `Item.Redaction` reports it and the capture's encryption key, all or nothing per record ([SEM §8] Encryption);
  the caller keeps custody of the key.
  It trusts no value its caller built:
  it refuses a Marking listing a defect, its error joining every listed defect's, or wholly masked, a policy without both encryption tags (`ErrNoEncryption`),
  an algorithm other than `aes-siv-cmac-512`, before any decryption, since the associated data does not bind it (`ErrUnsupportedAlgorithm`),
  and a key that is not 64 bytes;
  and it reruns every Marking check on its own inputs.
  An annotation's masks keep no original (G5-238), so it restores no annotation.
- `SegmentWriter` (G5-153): `NewSegmentWriter(ctx, SegmentWriterOptions) (*SegmentWriter, error)` writes one capture, in capture order, as segments ([STO §4] Flush),
  as a standalone recorder (G5-150), so its segments carry no `flush_interval_ns`; it keeps its clock-anchor code, and the module exports no stand-alone clock-step detector (G5-226).
  It owns `writer` (from the module's build info, with the fallbacks `tracepack/devel` and `tracepack/unknown`), `classifier`, `max_frame_len`, `period_start`, `period_end`, `seq_start`,
  `pack_role = segment`, `compaction_level = 0` and `scope_generation = 0`, a `capture_id` it generates, and the capture's seq counter.
  `CaptureID()` returns that `capture_id` from construction on, so a recorder can persist it as the next capture's `PreviousCaptureID`.
  Options: `Capture` (a `CaptureDescriptor`, required), `Sink` (required), `FlushInterval` (divides one hour; default 5 minutes),
  `MaxSegmentBytes` (default 64 MiB), `Classifier` (optional), `Uncompressed` (false writes zstd, true writes `none`), `CompressionLevel` (G5-276), `BlockThreshold`, `SkipValidation`,
  and `Now` (default `time.Now`, for tests).
  `Now` also reaches each segment `Writer` as its `WriterOptions.Now` (G5-174),
  and gives the time part of the `capture_id` and of every segment `pack_id` the writer generates, also those it generates before a segment's `Writer` exists.
  Every method that can create, commit or abort a segment takes a `ctx`:
  `AppendFrame(ctx, at, dir, epoch, frame, quality)`, `AppendEvent(ctx, at, epoch, ev)`, `Append(ctx, r)`, `Tick(ctx, now)`, `Rotate(ctx)` and `Close(ctx)`;
  the writer stores none, checks `ctx` before its first mutation (a done `ctx` there returns its error, the writer still usable),
  passes it to the sink's `Create` and `Commit`, and checks it between sink calls.
  - Times: a time `t` is representable when `time.Unix(0, t.UnixNano()).Equal(t)` and its whole flush interval, start and exclusive end, fits in `int64` nanoseconds;
    nothing is clamped. A `CaptureOrigin` that is not representable fails `NewSegmentWriter`,
    an appended `at` that is not fails the append before any mutation (`ErrInvalidRecord`),
    and a `Now()` at `Close` that is not fails `Close` terminally with `ErrInvalidRecord`, a refusal (G5-296): it aborts the open segment and writes no `stop`.
  - Opening: a segment is opened by the first record that needs one; its period is the flush interval holding that record's `ts_utc_ns`,
    inside the record's UTC hour because the interval divides the hour; its `seq_start` is the capture's next seq and its `pack_id` a fresh UUIDv7.
  - Boundaries: `NewSegmentWriter` appends the capture's `start` boundary at `CaptureOrigin`, so the first segment opens with it,
    and `Close` appends `stop` at `Now()` before it finalizes the last segment; both have epoch 0 and no seq range ([SEM §5], G5-149).
    Each is a transport-event record, dir `local`, fidelity and decode status `not-applicable`;
    `stop` carries `mono_ns` only for a `capture-clock` descriptor when `Now()` and `CaptureOrigin` both carry a monotonic reading, as `AppendFrame` sets it, and `start` carries `mono_ns` 0 for such a descriptor when `CaptureOrigin` carries one.
    The writer owns them: `AppendEvent` and `Append` refuse a capture-boundary of kind `start`, `stop` or `stop-unclean` with `ErrInvalidRecord`,
    since a second `stop` would close epochs early; a `gap` boundary is accepted.
  - Rolls, each finalizing and committing the open segment before the record is appended:
    a record of another UTC hour than the period (by its `ts_utc_ns`, either direction; mandatory);
    a record of the same hour at or after `period_end`;
    a segment that reached `MaxSegmentBytes`;
    `Tick(ctx, now)` with `now` at or after `period_end`, so an idle segment is not held open;
    `Rotate(ctx)`.
    The size counts the bytes the segment's `Writer` has handed to the sink — file header, pack metadata and closed blocks, not the open block —
    and is checked before each record the caller appends, so the limit is soft:
    a segment can pass it by its open block, the record that closes that block and its footer,
    and a record larger than the limit shares its segment with the records before it (the `Writer` gives it a block of its own, not a segment).
    A `clock-step` record the writer inserts is not checked on its own: it goes into the segment of the record it precedes.
    `Tick` and `Rotate` with no open segment do nothing; the next record opens a segment for its own period.
    A record of the period's hour before `period_start`, after a backward clock step, stays in the open segment.
  - Clock steps: for a `capture-clock` descriptor it applies the anchor rule of [SEM §4] to every record with a monotonic reading,
    and the anchor in force carries over from one segment to the next, so a new segment never re-detects a step an earlier one recorded.
  - Records: `AppendFrame(ctx, at time.Time, dir Dir, epoch uint32, frame []byte, quality Quality)` writes a data or control record of a captured frame,
    for a capture method whose bytes establish the fields they hold: `raw-stream`, `decoded-message` and `generator`.
    For a `log` capture it fails without writing, since a reconstructed frame holds placeholder bytes for identities its source lacks ([FMT §7.2]);
    a log converter uses `Append` with the record's `field_validity`, `quality` and `decode_status` set by the converter.
    The kind is control when the frame holds its SType byte and that byte is not 0, a defined SType or not, and data otherwise, a frame too short to hold SType included;
    `field_validity` follows from the frame's length (`SetCapturedFieldValidity`), so a short frame's missing fields stay unavailable;
    `fidelity` is by [SEM §2] from the capture method (`wire-exact` for `raw-stream`, `re-encoded` for `decoded-message`, `synthesized` for `generator`);
    `ts_utc_ns` is `at`'s wall clock; for a `capture-clock` descriptor, `mono_ns` is `at` − `CaptureOrigin` when both carry a monotonic reading,
    and for any other time source, or without both readings, `mono_present` is clear ([SEM §4]);
    `decode_status` and `trailing_bytes` come from the classifier when one is set, which classifies a short or malformed frame as [SEM §3] says, and are `not-attempted` and 0 otherwise.
    `quality` is the producer's bits, which go through the record path as `Append` treats `Record.Quality` (G5-285):
    bits outside the defined set are dropped, `capture-boundary` and the epoch-0 `correlation-incomplete` are the writer's ([SEM §6]),
    and `unobserved` and `redacted` are checked as for `Append`, against the record (`ErrInvalidRecord`) and the commitments of the segments' metadata (`ErrMetadataCommitment`); no other check is added.
    A producer that knows a frame's ordering or direction is uncertain says so here, and one that passes 0 asserts those conditions do not occur.
    `AppendEvent(ctx, at, epoch, *TransportEvent)` marshals the event into a transport-event record;
    `Append(ctx, *Record)` takes a record the producer built, its `Seq` assigned by the writer and every other field as given; the classifier is not applied to it.
    Each copies what it keeps, so the caller may reuse its buffers when it returns.
  - Classifier: an interface, `Name() string`, `MaxFrameLen() uint64` (0 for none) and `Frame([]byte) (DecodeStatus, int)`,
    which `tracepack/classify` implements, so the root package does not import go-secs (impl plan §2);
    setting one writes `classifier` and, when `MaxFrameLen` is not 0, `max_frame_len` into every segment, so the caller declares no `PackFacts`.
  - Refusal: each append first checks the record without touching a segment —
    `at` representable, payload size (`ErrPayloadTooLarge`), field validity against the payload (`ErrFieldValidity`),
    the commitments the segments' metadata makes (`ErrMetadataCommitment`), the boundary kinds above (`ErrInvalidRecord`), the event's encoding,
    a transport-event or annotation record whose payload does not decode as [FMT §8] defines it or whose `field_validity` is not 0 (`ErrInvalidRecord`, G5-160),
    so `Verify` finds no writer defect in a record the writer appended,
    and seq capacity (`ErrSeqOrder`): one seq, or two when a clock-step would precede the record, up to 2^63 − 1.
    A refused record is not added, no segment is rolled or opened, and the writer stays usable;
    so a segment is opened only for a record that will be appended.
    `Close` with no seq left for `stop` finalizes the open segment without it and fails.
  - Failure: after that check, any error — of the segment's `Writer`, whatever its sentinel, of the sink, or `ctx`'s — fails the `SegmentWriter`
    and aborts the open segment exactly once, whether or not the error came from `Commit`.
    Before the sink's `Commit` renames or uploads, a failure publishes nothing of the open segment, whose records are lost;
    once `Commit` made the segment visible but before it is durable, the error wraps `ErrPublishUncertain` beside its cause, cancellation included:
    the segment is published and may not survive a system crash.
    Once `Commit` returned nil the segment is detached, so a later failure leaves it published and aborts nothing.
    The writer calls `Commit` at most once and `Abort` at most once on a segment, `Abort` exactly once after a failed `Commit`, uncertain or not;
    the error it returns joins the cause first and any `Abort` error after it.
    The seq counter is never rewound, so a loss is a seq gap, never a reused seq.
    A later `Close` makes no sink call (G5-297): on a writer that has failed, an earlier `Close` included, it returns an error wrapping `ErrWriterFailed` and the failure, unmarked;
    after a `Close` that completed without error, `ErrClosed`.
    The failure is checked first; a `Close` refused because `ctx` was done before any sink call leaves the writer usable.
  A `SegmentWriter` is not safe for concurrent use.
- `SegmentSink` (G5-153): `Create(ctx, SegmentInfo) (SegmentFile, error)`;
  `SegmentFile` is an `io.Writer` with `Sync()` (called after every block and after the trailer), `Commit(ctx)` (after a successful `Close`) and `Abort()` (after any failure).
  `Write`, `Sync` and `Abort` take no context: the sink bounds each by its own deadline.
  A `Commit` that fails after the segment became visible returns an error wrapping `ErrPublishUncertain`.
  `SegmentInfo` holds the `equipment_id`, `capture_id`, `pack_id`, `seq_first` of the segment key ([STO §3], known at open), the hour and the period,
  so a sink derives the key from the segment it writes and never from an equipment ID of its own.
  `NewDirSink(root, prefix string, opts DirSinkOptions) (*DirSink, error)` writes `<root>/<SegmentKey(prefix, info.EquipmentID, …)>`;
  it refuses with an error wrapping `ErrInvalidArgument` (G5-296), before creating any file, a prefix that is not empty or a relative `/`-separated path whose components are none empty, `.` or `..`,
  and one holding `\` or a `:`, so no platform reads it as another separator or a volume,
  and one whose first component is `.partial`, the directory of its temporary files, so no committed segment lies among them (G5-157),
  or, once it has created `<root>/.partial/`, names that same directory (`os.SameFile`), as a case variant does on a case-folding file system, a plain error,
  and uses an accepted prefix as given, never cleaned, so the file path spells the object key;
  so a local recording is laid out as the bucket is ([STO §3]).
  `root` must exist, and its own durability is the caller's; `NewDirSink` creates `<root>/.partial/` and syncs `root`.
  It performs every file-system operation through `root` opened as an `os.Root`, so no path, `.partial/` included, resolves outside `root`:
  a symbolic link leading out of `root` fails the operation that meets it (G5-159).
  It also refuses a symbolic link inside `root` where it manages directories:
  `<root>/.partial` when it creates the sink and each segment, and every directory component of a key, checked after creating them and before the rename,
  so a link cannot alias the temporary directory and a key area; such a link fails `NewDirSink` or `Create`, or `Commit` with a plain error, nothing published (G5-161).
  These plain errors, like those of a key that is not a regular file and of `NewDirSink` on `js` (below), report the environment, and retrying does not cure them (G5-296).
  These checks guard against a misconfigured root, not against a process that writes to `root` while the sink runs, which can remove segments anyway.
  `NewDirSink` fails on `js`, where `os.Root` cannot exclude a link replaced after its check.
  It creates files with mode 0640 and directories with mode 0750, so no other user reads a segment, which holds records in full ([STO §3]),
  while a group, such as one a setgid `root` gives every new file, can grant an uploader read access (G5-157).
  It writes each segment to a temporary file under `<root>/.partial/`, outside every key area of [STO §3] and on the same filesystem.
  `Commit` syncs and closes the temporary file, creates the key's missing directories, renames the file to its key,
  then syncs every directory from the key's directory up to `root`, deepest first, `root` included, on every commit,
  so a directory a failed attempt or another sink created is made durable by the next successful commit;
  an error after the rename wraps `ErrPublishUncertain`. Directory syncs are skipped on Windows, which cannot sync a directory.
  A listing of the key areas sees only committed segments, never an open or abandoned one;
  `Abort` removes the temporary file, ignoring one already gone, and a temporary file left by a crash stays under `.partial/`, which no listing reaches.
  `NewDirSink(root, prefix, DirSinkOptions{NoReplace: true})` never replaces a file at a key (G5-197, G5-283), as reproducible converter output requires ([STO §7] Reproducible output):
  `Commit` publishes by hard-linking the temporary file to its key, which fails when the key exists, even for a file another writer published meanwhile, then removes the temporary file,
  and syncs the key's directories even when that removal failed, returning the removal's error, wrapping `ErrPublishUncertain`, joined with any sync error, the temporary file staying under `.partial/` (G5-296);
  when the key exists, it compares that file's bytes with the segment's, after the link failed, never before,
  and returns an error wrapping `ErrSegmentExists` when they are identical or `ErrSegmentConflict` when they differ,
  the existing file untouched and the temporary file removed in both cases, the segment finished and a later `Abort` doing nothing;
  should that removal fail, the error also wraps its cause and the segment stays abortable, so `Abort` removes the file.
  A key that is not a regular file, such as a symbolic link, which could lead to the temporary file itself,
  fails `Commit` with a plain error once the link has failed, nothing compared or published, as a link among the key's directories does.
  Both errors arise only from a link that did not happen, and `ErrPublishUncertain` only after a link that did, so the three never overlap;
  the default, without the option, still renames over an existing file.
  A file system without hard links fails such a `Commit` with the link's error, nothing published.
  `*DirSink` holds `root` open until `(*DirSink).Close() error`, which the caller calls after the `SegmentWriter` using the sink is closed (G5-292).
  `Create`, `Commit` and `Abort` hold a shared lock for their whole operation, a `Commit` from its first root operation through its last directory sync,
  and `Close` an exclusive one, so `Close` waits for every operation in progress, then closes `root`:
  a `Commit` either completes before `Close`, with its own result, `ErrPublishUncertain` included, or starts after it.
  After `Close`, `Create` fails with an error wrapping `fs.ErrClosed`, and so does the `Commit` of a segment not yet committed, publishing nothing;
  the `Abort` of such a segment closes its temporary file and returns an error wrapping `fs.ErrClosed` saying it could not be removed, the file staying under `.partial/` (G5-296).
  A `Write`, `Sync` or `Commit` on a segment after its `Commit` or `Abort`, which the `SegmentFile` contract forbids, is an error wrapping `ErrInvalidArgument`.
  `Commit` and `Abort` of a segment already published, refused or aborted behave as before `Close`, and a second `Close` returns nil.
- `Reader`: `Open(ctx, ra io.ReaderAt, size, opts)` performs the [FMT §13] bootstrap, optionally seeded with a footer location the caller kept (e.g. from an earlier `Open` of the same object);
  the bytes it reads at bootstrap serve later block reads, so a pack up to the whole-read threshold (4 MiB by default) costs one request (G5-211).
  A zero option field takes its default and a negative one is refused, with the function's argument error:
  an error wrapping `ErrInvalidArgument` and naming the `ReaderOptions` field from `Open` and `Verify`, and from `Merge` for `MergeOptions.Reader`, before any read (G5-284, G5-296).
  `WholeReadThreshold`, `HeadWindow` and `TailWindow` are lowered to at most half the `int` range, and a `FooterOffset` hint whose read the `int` range cannot hold is not used,
  so the first round's buffers are addressable where `int` is 32 bits; elsewhere the bound is never reached (G5-307).
  The `Reader` keeps, for its lifetime, only the first round's buffers that hold blocks, the whole object or else the head and tail windows, never a footer-hint suffix:
  at most max(`WholeReadThreshold`, `HeadWindow` + `TailWindow`) bytes, outside `MergeIterateOptions.MaxHeldBytes`, `TxOptions.MaxHeldBytes` and `TxOptions.MaxStateBytes`;
  it reads a block lying wholly inside them from them, a compressed block decoded in place into the read's own buffers and a None block copied first,
  so no `Item` aliases them, and reads any other block with one `ReadAt`.
  A `ReadAt` that panics in one of its concurrent bootstrap reads makes `Open` panic on its caller with that value once the round's calls have returned (G5-278);
  one that ends its goroutine instead of returning (`runtime.Goexit`) fails `Open` with an error saying it did not return, its bytes never used (G5-296).
  `Header()`, `Blocks()` (F-2), `Iterate(ctx, Query, fn) (Result, error)`,
  and `Stats() (PackStats, bool)` (G5-131): the F-5 statistics of a pack whose footer it uses — counts, time and seq ranges, per-epoch summaries with `close_seq`, capture-boundary entries — as a fresh value, false without a used footer.
  `Open` decodes the pack metadata against the registry of the pack's `format_minor` ([FMT §5]),
  as `UnmarshalPackMetaMinor(b, minor)` does,
  while `UnmarshalPackMeta` decodes with the newest registry;
  in a minor-0 pack a number of format 1.1 keeps its 1.0 status, a top-level tag kept in `Unknown`, which `MarshalBinary` refuses to write back (`ErrReservedTag`).
  It parses the redaction entries with that registry and runs their bootstrap checks, whose defects are recoverable and never fail `Open` ([SEM §8]),
  listed in `PackHeader.RedactionDefects`, each a `RedactionDefect{Seq, Entry, Err}` wrapping `ErrRedactionDefect`; its cost grows with the entries.
  An entry keeps what was stored: a malformed `masked_ranges` in `RedactionEntry.RawMaskedRanges`, a present `siv` of any length in `SIV` with `HasSIV`,
  and a policy's encryption tags in `EncryptionAlgorithm` and `EncryptionKeyID`, each nil exactly when absent.
  Every record that carries `redacted` or is named by an entry has its Marking in `Item.Redaction`, a `RecordRedaction{Entries, WhollyMasked, Defects}`,
  validated against the record when it is read ([SEM §8] Marking), the same with or without `Query.Payloads`;
  tracepack v0.4.0 rejected some of these defects at bootstrap and checked no range against its record ([FMT §14]).
  `Reader.Unobserved(*Record)` reports bit 7 as unobserved only in a pack of minor 1 or later, `Record.Quality` keeping the stored bits;
  `Item.Unobserved` and `TxRecord.Unobserved` hold its answer for the pack the record or version was yielded from, the representative's over several packs (G5-289);
  `Filter` has no predicate for it,
  and `Unobserved`, `len(Record.Payload)` and `DecodeStatus` tell an unobserved record from an empty message text and from an abnormal reply.
  Every block read decodes the whole body and checks I-2 before any record is used ([FMT §6]);
  the reader untransposes the decoded header section into a reusable row buffer, after which every record-level path reads headers in row form.
  An implementation MAY view that row buffer without copying as a slice of a native struct (`unsafe.Slice`)
  only when the stride equals the struct's size, every field offset matches [FMT §7.1], the buffer is suitably aligned and the host is little-endian;
  the view is valid only while the buffer lives; otherwise headers are decoded field by field.
  The header section itself, stored column by column, is never such a view.
- `Query` = `Filter` plus `Payloads`, which decides only whether payloads are returned ([SEM §7.4]);
  without payloads a read over several packs still reads and compares them.
  An `Item` carries `HSMSHeader`, `Record.HSMSHeader()` of the record as stored, whatever `Payloads` (G5-289).
  An `Item` is valid only during the callback that receives it;
  `Item.Clone()` and `Record.Clone()` return copies that share no mutable storage with the read, the errors inside redaction defects excepted (G5-289).
  `Result` carries `Incomplete` and `Conflicts` side by side; neither hides the other.
  `Incomplete`'s defects (`Pack`) and every `Item` (`Input`) name the pack they come from, an index into the readers given (0 for `Iterate`, G5-287),
  and a read over several packs reports a `coverage` entry one pack holds for another capture it reads, located at the pack that holds it (G5-215);
  `FooterErrs` lists each pack whose footer was not used, outside `Incomplete`, since a finalized pack whose walk accounts for every block is complete without its footer.
- `Filter` uses typed slices (`[]SF`, `[]Kind`, `*[4]byte`) and a time range, with nil meaning "any"; no sentinel values.
  HSMS header fields are matched on payload values, available only where `field_validity` says so ([FMT §7.2]).
- `MergeIterate(ctx, readers, Query, MergeIterateOptions, fn) (Result, error)`: one read over several packs, as [SEM §7.4] resolves and orders it;
  the options carry the `Order` (capture or time, required), `MaxHeldBytes` and `MaxConflicts`;
  a zero option field takes its default and a negative one is refused, with the function's argument error, an error wrapping `ErrInvalidQuery` (G5-284);
  it prefetches the blocks of the packs it will read next instead of reading one block at a time (G5-211),
  in time order, and in capture order only when at most one capture has a cluster to read, since with several the filter decides which capture advances next.
  Prefetched blocks count against `MaxHeldBytes`, each admitted only when its whole reservation fits, so a read fails with `ErrReadLimit` exactly where it would without prefetch.
  It may issue several `ReadAt` calls concurrently on a Reader's `io.ReaderAt`, as `Open` does, and waits for all of them before it returns, whatever its outcome.
  A `ReadAt` that panics makes it panic with that value on the caller's goroutine when the read reaches the block of that `ReadAt`;
  a block read ahead that the read never reaches is dropped with its panic, as with its error.
  A `ReadAt` read ahead that ends its goroutine instead of returning fails the read when it reaches the block (G5-296);
  a panic of a block read on the caller's goroutine gives back the block's buffer and its `MaxHeldBytes` reservation before it leaves the call.
  Readers must be distinct packs (no repeated `pack_id`); the guarantees cover the readers given.
  Copies of a record are compared before the filter, identical ones yielded once, and every selected version of a `conflict` yielded with `Item.Conflict` set;
  `Result.Conflicts` lists every conflict of every compared cluster in discovery order, each with its versions in version order,
  and for each version the `pack_id`s holding it, in the order the readers were given, each once.
  An `Item` names its record's representative ([SEM §7.4]) as its pack and block.
  Capture order streams: it holds, per capture, the blocks of its current cluster that are open and the representatives of the versions it has yet to yield.
  Time order holds the blocks of the cluster being read and the representative of every selected record not yet yielded;
  a cluster can span hours, since a pack's seqs may have gaps (I-12), so this is not bounded by one hour per capture.
  `MaxHeldBytes` bounds the bytes of the block buffers held at once, each block's exact sizes reserved before it is read, and decides admission on those sizes alone;
  a held block may reuse a buffer an earlier read gave back when each of its slices is at most an eighth larger than the block needs,
  so the capacities of the buffers held stay within 9/8 of it (G5-277).
  It does not bound the process heap:
  the readers, with the bootstrap bytes each retains, the block descriptors and clusters it builds before reading, its queues, codec state, the conflict list,
  buffers given back and not yet reused, and allocator rounding lie outside it.
  `MaxConflicts` bounds how many conflicts are listed, not the size of one.
  Either limit ends the read with an error wrapping `ErrReadLimit`, returned with the `Result` found so far, instead of exceeding it or omitting a conflict.
  A block over the reader's `MaxBlockLen`, or whose stated dimensions cannot be consistent, is a defect and is skipped, as in `Iterate`.
- `FindTransaction(ctx, src PackSource, key TxKey, opts TxOptions) (TxResult, error)`: [SEM §7.2]'s lookup from a primary named by `TxKey{CaptureID, Seq, Hour}` (G5-124), over the packs its caller gives (G5-201).
  `PackSource` is `interface { Readers(ctx context.Context, hour int64) ([]*Reader, error) }`:
  the readers of every pack given for one UTC hour, of any capture, distinct `pack_id`s, in a fresh slice,
  such as `NewReaderSource` returns over packs the caller opened.
  A lookup, `FindTransaction` or `FindTransactions`,
  reads the packs `Readers` returned for an hour only during that hour's read (G5-293):
  once it enters its next `Readers` call, or once the public call returns when there is no next call,
  it issues no read of them and has no read in flight on them, on success, error and cancellation alike;
  a cancelled ctx alone is not that point, since a `ReadAt` in flight takes no context and runs until the read joins it.
  It then uses only each `Reader`'s decoded header and metadata, so the `Reader` values stay valid until the call returns
  while the caller may close the objects backing that hour's readers;
  the promise covers that hour's observation in that call only,
  not an object the source also returns for another hour or shares with another lookup.
  No API is added.
  It derives the key from the primary (G5-122) and fails with `ErrNotPrimary` when the record is not a `data` record whose function is available and odd, or is absent from a complete read (G5-125).
  `TxOptions`: `MaxHours` (the hours scheduled from `Hour`, default 2, G5-121, G5-287), `MaxHeldBytes` per read, `MaxConflicts` over the lookup and `MaxStateBytes` for the lookup's own state.
  A zero option field takes its default and a negative one is refused, with the function's argument error,
  an error wrapping `ErrInvalidQuery` before `src` is called, as `FindTransactions` refuses one of `TxRangeOptions` or its `Lookup` (G5-284).
  `TxResult` holds the outcome (`TxMatched`, `TxAmbiguous`, `TxNotFound`; zero only beside an error), the derived key with the W bit,
  the window end, every kept version as a `TxRecord` with its roles as a `TxClass` bit set (primary, candidate, possible reply, same-key primary, possible same-key primary, closing record, outcome record), which `HasAny` and `HasAll` test (G5-287), its candidate flags and `Unobserved` (G5-289),
  `Incomplete` with every reason of [SEM §7.2], beside any outcome and none hiding another, the hours read (`Searched`, each a `TxHour`), the conflicts and the footer errors.
  `(*TxResult).Complete()` reports an empty `Incomplete`:
  a conflict that bears on the lookup is a `TxGapConflict` gap there, an unrelated conflict is listed in `Conflicts` only, and footer errors alone never count.
  `Matches()` and `PrimaryVersions()` return `[]*TxRecord`, nil when none: the versions with `Valid` and those whose `Class` has `TxPrimary`, in `Records` order,
  as pointers aliasing the elements of `Records`' backing array;
  `Records` keeps every diagnostic version (G5-291).
  `TxNotFound` states nothing about records outside the packs given;
  when it detects that a block it read disagrees with its F-2 entry or its F-3 summary, or that another footer value disagrees with the records it describes,
  only `Incomplete` and that defect are guaranteed, every other fact best-effort (G5-203).
  Each hour read is one `MergeIterate` in capture order over that hour's readers.
- `FindTransactions(ctx, src PackSource, r TxRange, opts TxRangeOptions, fn func(*TxPairing) error) (TxRangeResult, error)`: [SEM §7.2] *Pairing a time range* (G5-271, G5-273).
  `TxRange{CaptureID, From, To}` selects the primaries whose `ts_utc_ns` lies in `[From, To)`;
  `TxRangeOptions` holds `Lookup`, the `TxOptions` of every primary's lookup, and `MaxCachedBytes` (default 256 MiB), which bounds, nominally, the hours held at once.
  It calls `src.Readers` once for each hour it reads, in ascending order, reads each hour once into an immutable record,
  and replays it to the lookup of every primary that needs it, so each pairing's `Result` equals `FindTransaction`'s for its key over the same observations;
  at most `MaxHours` hours are held, a primary's pairing being passed once the last of its hours scheduled is read.
  `fn` receives each `TxPairing{Key, Result}` in ascending hour, then seq, as the caller's own copy, error values shared;
  the first error (a source or read error, `ErrReadLimit` from a budget, ctx, or `fn`'s, returned as is) ends the call, and `TxRangeResult{HoursRead, Primaries}` counts what was done.
  It runs the lookups of an hour's primaries on up to `runtime.GOMAXPROCS(0)` goroutines, none when that is 1 or less (G5-275):
  `fn` is called from the calling goroutine, one pairing at a time, the outcome without cancellation is that of the lookups run one after another,
  a lookup's panic is raised again on the calling goroutine, and every goroutine has ended when the call returns;
  each lookup's `MaxStateBytes` bounds its own state, so up to that many lookups' states are charged at once.
  A callback, like `MergeIterate`'s, because the call returns that summary and an error after the last pairing.
- `NewReaderSource(readers []*Reader) (PackSource, error)` (G5-154): the readers of a lookup, opened by the caller, grouped by the UTC hour of their period, whatever their capture.
  It accepts a pack of any role but `extract`, `repair`, the retired 5 and unknown values included ([STO §2]).
  It rejects a nil reader, a reader given twice, a repeated `pack_id`, readers of more than one `equipment_id`, an `extract`, and a pack whose period is empty or not inside one UTC hour,
  each failure wrapping `ErrInvalidQuery`.
  It has no `Close` and opens or closes no reader: the caller owns the readers.
  `HourOf(time.Time) int64` returns the UTC hour of a time as `TxKey.Hour` and the key builders number it,
  and `TxKeyOf(captureID UUID, seq uint64, ts time.Time) TxKey` builds the key of a primary from its record.
- `EscapeEquipmentID`, `SegmentKey` and `ArchiveKey` build the keys of [STO §3];
  a key that cannot be built is an error wrapping `ErrInvalidKey` (G5-148), and retrying does not cure it.
- `Merge(ctx, dst io.Writer, inputs []MergeInput, opts MergeOptions) (MergeReport, error)`:
  writes one archive of one scope from the `inputs` the caller gives, normally every segment and archive of the scope it knows ([STO §4] Merge),
  with the `ScopeGeneration` and `PublisherEpoch` the caller supplies in `opts`, values tracepack ranks nothing by, and a new `ReplacementSetID` ([STO §2], [FMT §5]).
  The lineage comes from the inputs: `compacted_from` lists the inputs' own lists and every input segment, and `supersedes` names every `archive` input;
  both are lineage only, never the evidence for a deletion ([STO §4] Deletion).
  Every input block is read in full.
  A block that overlaps no other block is copied verbatim with its F-3 list;
  duplicates are dropped only on equal envelope and body bytes; every other overlap is resolved record by record;
  small blocks are coalesced by the greedy grouping of [STO §4], each new encoding validated in memory before it is written.
  Every block Merge encodes, resolved or coalesced, and the footer are encoded at `MergeOptions.CompressionLevel` (G5-276); a block copied verbatim keeps its bytes.
  The output is one archive per scope, with `replacement_set_size` 1 and `replacement_set_index` 0 ([STO §6]).
  `MergeOptions.Now` (G5-179) is the clock of the archive's `Writer`, which stamps its `writer_start_utc_ns`,
  and of the `ReplacementSetID` and `PackID` that `Merge` generates for a zero option; an id the caller supplies is kept.
  `ErrMergeInput`, wrapped with the pack and the cause, refuses an input whose role is not `segment` or `archive`, whose `scope_generation` contradicts its role, whose `pack_id` another input has, or whose scope differs from the first input's,
  one that is not `finalized-consistent`, breaches its scope or its own commitments, or differs from the others in a capture-level tag;
  the error of a failed read of an input, or `ErrReadLimit` for an input over a reader budget of `opts.Reader`, is returned naming the input, never as `ErrMergeInput`;
  record conflicts fail with `ErrMergeConflict` once every block was compared, and each conflict is passed, as it is found, to `opts.OnConflict`, which is required;
  exceeding `MaxOpenBlocks` (default `DefaultMaxOpenBlocks`, 64) or the output footer budget `MaxFooterLen` fails with `ErrMergeLimit`,
  and so does archive pack metadata longer than `opts.Reader.MaxPackMetadataLen`, the budget the next merge opens it with,
  and an archive over a limit of the format its blocks reach, a block's F-3 entry list over the u32 `summary_len` or more blocks than the u32 `block_count`, beside the error naming it (G5-296).
  `Merge` keeps up to `MaxParallelOpens` inputs opening, or opened and not yet checked (default `DefaultMaxParallelOpens`, 16; 1 opens them one after another),
  and checks them in input order (G5-278):
  while ctx is live and each input's `ReaderAt` answers independently of the others', opening fails with the input serial opening names;
  inputs after a failing one may have been read, every open has returned when `Merge` returns,
  and an open's panic is raised on the caller only when the checks reach its input.
  A `ReadAt` that ends its goroutine instead of returning (`runtime.Goexit`) on a goroutine `Merge` started fails that input's open as a failed read, never `ErrMergeInput` (G5-296).
  Once ctx is done, `Merge`, `MergeIterate` and `FindTransactions` may return ctx's error even when a read or a lookup also failed; without cancellation their error does not depend on timing.
  An error found before the archive's header leaves `dst` untouched, and after any error the caller discards `dst` and publishes nothing;
  an error of the final write or sync can leave bytes that form a finalized pack, which `Merge` still reports as a failure.
  From format 1.1 it carries the masks and `thinning` of its inputs, and refuses with `ErrMergeInput` the inputs [STO §4] Merge refuses:
  a minor newer than it implements,
  preserved bytes that would gain a meaning under the output's minor (a minor-0 input's bit 7 beside an input of minor 1 or more),
  a policy lacking either encryption tag, whatever the input's minor (G5-253),
  masked inputs that differ in policy or classifier configuration, inputs that differ in `thinning`, a masked input beside an unmasked one,
  a bootstrap defect of an input's entries, and a record failing a Marking check;
  differing entries of one record fail with `ErrMergeConflict` before `dst` is touched, each passed to `OnConflict` as an entry conflict.
  It writes the largest input `format_minor`, so a featureless minor-1 input merges to minor 1 ([FMT §14]).
- `Verify(ctx, ra, size, opts) (VerifyReport, error)`: the outcome, failed blocks, disagreements, writer defects and validated prefix of [FMT §13];
  a file header or pack metadata that cannot be read is an error, as for `Open`.
  `(*Reader).Verify(ctx) (VerifyReport, error)` gives the same report for a Reader already open, with its `ReaderOptions`, and leaves it usable;
  `Verify` is `Open` followed by it (G5-298).
- `ExportJSONL(ctx, r *Reader, w io.Writer) (Result, error)`: writes the canonical export of the pack `r` reads ([FMT §15], [JSONL]), a function of package `tracepack` (G5-168),
  schema `tracepack-jsonl/1` for a pack of minor 0, so every format 1.0 export is unchanged from v2.43 (tracepack v0.15.0) on, `tracepack-jsonl/2` for minor 1, and `tracepack-jsonl/3` otherwise ([JSONL §5]).
  It exports the records `r.Iterate(ctx, Query{Payloads: true}, …)` yields, in the same order, and returns the `Result` that call returns:
  open defects, the `coverage` entries that intersect the query, the crash gaps ([SEM §7.4] Crash gaps), and every failed block and every block or footer value found disagreeing with its records ([SEM §7.4]) in `Incomplete`, whose records are exported;
  `FooterErrs` as `Iterate` sets it, a footer error alone not making the result incomplete.
  A record whose body is not valid ([JSONL §6]) is exported without `body` and adds nothing to `Result`.
  Wherever a reader budget keeps part of the pack from the read, `ExportJSONL` fails instead (G5-171, [JSONL §7]):
  with an error wrapping `ErrReadLimit`, before writing anything, when the footer was not used because it is over `MaxFooterLen`, which `Iterate` reports only in `FooterErrs`,
  or the forward walk stopped at `MaxWalkedBlocks`, which `Iterate` lists as an `IncompleteReasonLimit` defect;
  and when it reaches a block over `MaxBlockLen`, also such a defect in `Iterate`.
  Other errors: `ctx`'s error, wrapped, checked before the header line and before each block; a `ReadAt` error, wrapped, as `Iterate` returns it;
  a write error of `w`, wrapped, `io.ErrShortWrite` for a short write. On an error the `Result` holds what was found so far, and the bytes written stay written for the caller to discard.
  It writes each line in pieces of at most 64 KiB, so a line may take several `Write` calls (G5-172);
  beyond the reader's decoded block and the `Result`'s diagnostics, its memory does not grow with the length of a payload, a value or an entry list.
- `ExportJSONLFiltered(ctx, r *Reader, f Filter, w io.Writer) (Result, error)`: writes the filtered export of one pack ([JSONL §10], G5-309):
  `ExportJSONL`'s header line, unchanged, then the line `ExportJSONL` writes for each record `r.Iterate(ctx, Query{Filter: f}, …)` yields, in the same order.
  Its `Result` is that call's, under `ExportJSONL`'s budget rule, so no `IncompleteReasonLimit` defect is listed;
  a block `f` excludes by F-2 and F-3 is not read, neither reported as failed nor over `MaxBlockLen`.
  A `TimeFrom` after `TimeTo` fails it with `ErrInvalidQuery` before anything is read or written; its other errors, memory and pieces are `ExportJSONL`'s.
  The zero `Filter` gives `ExportJSONL`'s bytes and `Result`, and `ExportJSONL` is `ExportJSONLFiltered` with it.
  Nothing in the output marks it filtered; the caller does, and a read over several packs is not exported.
- Documentation (G5-155): the `tracepack` package, `tracepack/bus` and `tracepack/redact`; `tracepack/README.md` and the package documentation open with the API by audience:
  recorders (`CaptureDescriptor`, `SegmentWriter`, `SegmentSink`), producers over a durable bus (the bus codec of `tracepack/bus`, the descriptor codec),
  the log service (`bus.DeriveRecord`, `redact`, the `Writer`'s masked-at-write path, `WriteClose`, `Merge`),
  readers (`Open`, `MergeIterate`, `FindTransaction`, `FindTransactions`, `NewReaderSource`, `ExportJSONL`, `Verify`, with `Item.Redaction` and `PackHeader.RedactionDefects`)
  and the storage service (`Merge`, the key builders),
  with runnable examples: `ExampleSegmentWriter`, `ExampleOpen`, `ExampleFindTransaction` and `ExampleFindTransactions` over `NewReaderSource`, `ExampleMergeIterate`, `ExampleExportJSONL`
  and the `redact` package's `Example`.
  Both have a Compatibility section, the v1 compatibility promise (G5-280):
  guaranteed are the exported identifiers and signatures, which sentinel an error wraps (`ErrRefused` included), outcomes, orders, determinism and the byte-identity promises (`WriteClose`, `ExportJSONL`, `Mask`),
  reading every format 1.x pack, the JSONL schema values, and the CLI's flags, exit codes, stdout/stderr split and `dump --jsonl` bytes (§7);
  not guaranteed are error text, ctx-check cadence, read-ahead depth, goroutine and `ReadAt` counts, write piece sizes, buffer-reuse ratios, default budget values,
  zstd output bytes across library versions, and the text of the `verify` and `find` reports.
  The Godoc states such implementation numbers as what the implementation currently does.
  Every enum may gain values in a format minor, so a `switch` needs a default.

## 4. Classifier: go-secs → decode_status

The Go classifier writes `classifier = go-secs/<version>`:
`classify.New(maxFrameLen)` takes the version from the module's build info:
`go-secs/(devel)` in a Go workspace build, `go-secs/unknown` when the build info does not name go-secs,
and the required version when go-secs is replaced by a local path.
`classify.NewNamed(name, maxFrameLen)` writes the name given,
as a consumer of a durable bus does, whose classifier configuration is fixed per capture (G5-250).

| decode_status | go-secs source |
|---|---|
| `length-mismatch` | length-field checks in `DecodeHSMSMessage` (`hsms/decode.go`) |
| `bad-ptype` | `ErrInvalidPType` in `DecodeHSMSMessage` |
| `control-with-body` | the control-frame length check in `DecodeHSMSMessage` |
| `bad-stype` | `ErrInvalidControlMsgSType` in `DecodeHSMSMessage` |
| control `ok` | `DecodeHSMSMessage` returns a `*ControlMessage` directly |
| `item-decode-error` | `(*DataMessage).DecodeErr() ≠ nil` (`hsms/data_msg.go`); the body is decoded lazily, so the writer must call `DecodeErr` explicitly |
| `ok-with-trailing`, `trailing_bytes` | `(*DataMessage).TrailingBytes()` |

For well-formed frames the data/control payload equals `(*DataMessage).ToBytes()`
and is what `DecodeHSMSMessage` consumes.
Where go-secs's strictness differs from the spec's item-validity rules, [SEM §3] decides, the Go tests check it, and the classifier is adjusted (G5-210).

## 5. Observer events: go-secs → transport events and records

### 5.1 Cause mapping

| go-secs `TransitionCause` (`hsms/lifecycle.go`) | spec `cause` | `timer` |
|---|---|---|
| `CauseUnknown` | unknown | — |
| `CauseLocalOpen` | local-open | — |
| `CauseLocalClose` | local-close | — |
| `CauseSelectAccepted` (also SECS-I line-up) | select-accepted | — |
| `CauseSelectRejected` | select-rejected | — |
| `CausePeerSeparate` | peer-separate | — |
| `CausePeerDeselect` | peer-deselect | — |
| `CauseT6Timeout` | timer-expiry | 6 |
| `CauseT7Timeout` | timer-expiry | 7 |
| `CauseLinktestFail` | linktest-failure | — |
| `CauseIOError` | transport-error | — |
| `CauseHandlerExit` | implementation-fault | — |
| `SocketRefused` (a `SocketEventKind`, `hsms/socket_observer.go`), which sources a refused socket's `not-connected` → `not-connected` record (§5.3) | select-rejected | — |

`cause_raw` is always written as `go-secs:<ConstantName>`.
go-secs folds an unannounced peer close into `CauseIOError`, so the Go recorder never writes `peer-close` from a lifecycle event;
only a `socket-close` record can, from `SocketEvent.Err` (§5.3).
T8 also surfaces as `CauseIOError`; T5 has no go-secs source.
go-secs emits no local-deselect or local-separate cause.

### 5.2 Lifecycle epochs and times ([SEM §5])

`hsms.LifecycleEvent` (`hsms/lifecycle.go`) carries `Socket`, `Generation` and `At`,
all taken when the supervisor fires the transition, never when the notifier delivers the event.
A notification delivered late, behind a slow state-change handler or subscriber or after a reopen (handler-concurrency note in `hsms/state.go`),
still names the socket of its own generation and the time its transition fired,
so the recorder writes the `epoch` it maps from `Socket` (§2) and takes `ts_utc_ns` and `mono_ns` from `At`, as for a wire record (§5.5).
`Socket` is 0 for a transition of a generation that never acquired a socket and when the connection has no generation at all;
it names no socket, so such a record is written with `epoch = 0` under the [SEM §5] rule.
Delivery stays best-effort:
the supervisor's state-notification buffer drops the oldest entry when full (`supervisor.emit`, `hsms/supervisor.go`),
so a coalesced bring-up can surface as one transition with `CauseSelectAccepted` rather than `CauseLocalOpen`,
and a dropped notification leaves no record, which [SEM §5] allows.
A coalesced notification carries the `At` of the transition it reports.
States `NotConnectedState` / `NotSelectedState` / `SelectedState` (`hsms/state.go`) map to the spec's `state` enum.

### 5.3 Socket events

A lifecycle cause never establishes a socket event ([SEM §5]):
`CauseLocalClose` means a local Close initiated the transition,
`CauseIOError` covers read/write failure and unannounced peer close (both documented in `hsms/lifecycle.go`),
and the transition into NotConnected is committed before the supervisor's `react` step starts teardown (`hsms/supervisor.go`).
Socket events come from `hsms.WithSocketObserver` (`hsms/socket_observer.go`), which only the HSMS-SS transport reports.
`SocketConnected`, `SocketAccepted` and `SocketClosed` become `socket-connect`, `socket-accept` and `socket-close`, timed by `SocketEvent.At`,
with `socket_role` `active` for a dialed socket and `passive` for an accepted one;
a `SocketClosed` delivered late still carries the time the socket was closed.
`SocketRefused` sources the refused socket's `state-transition` record (§5.1),
so a refused socket yields, in its own epoch, `socket-accept`, whichever of its two frames were observed (none, one or both), that transition record, and `socket-close`.

`socket-close` takes its `cause` from `SocketEvent.Cause`, with `cause_raw` `go-secs:<ConstantName>` as in §5.1:

| `SocketClosed` | spec `cause` |
|---|---|
| `CauseIOError` with `errors.Is(Err, io.EOF)`, or, on a socket reported `SocketRefused`, also with `errors.Is(Err, io.ErrUnexpectedEOF)` | peer-close |
| any other `CauseIOError` | transport-error |
| `CauseLocalClose` | local-close |
| `CauseUnknown` | unknown |
| any other cause | as in §5.1 |

`Err` and `Cause` are one close reason, taken from whichever path closed the socket first,
so a `socket-close` cause can differ from the cause of the `state-transition` that ended the same generation:
a write error recorded just before a concurrent Close wins the transition gives `transport-error` on the socket and `local-close` on the transition.
Both are recorded as reported;
the socket record says what closed the socket first, and the transition record what drove the state machine.

### 5.4 Transactions

T3 comes from `TxEvent{Outcome: TxT3Timeout}` (`hsms/transaction_observer.go`),
which carries S/F, System Bytes, `SessionID`, and the `Socket` and `Generation` the send was bound to, even when it completes after a reconnect;
a send that found no open connection reports both as 0.
It does not carry the direction: the primary is always one this connection sent, so the recorder supplies it from its role.
`TxEvent` has no time of its own;
the transaction observer runs synchronously when the outcome is known, so the recorder takes the time when it receives the event.
Outcomes mirror `TxRejected` / `TxT3Timeout` vs `TxReplied`.
The same-stream F0 rule of [SEM §7.2] matches the SxF0 note in `hsms/data_msg.go` and the mismatch rule of `replyRegistry` (`hsms/reply_registry.go`).

### 5.5 Wire records

`hsms.WithWireObserver` (`hsms/wire_observer.go`) reports every frame the HSMS-SS transport reads or writes,
control frames, frames go-secs rejects after reading them, and a refused socket's frames included.
One `WireEvent` becomes one data or control record:
`payload` = `Frame`, copied during the call; `epoch` from `Socket` (§2);
`dir` from `Direction` and the application's role; `fidelity` = `wire-exact`;
`field_validity` from the frame's length and `decode_status` from the classifier (§4);
`ts_utc_ns` = `At.UnixNano()` and `mono_ns` = `At.Sub(origin)`.
An inbound frame's `At` is the time the frame was fully read.
An outbound frame's `At` is taken immediately before its write is issued,
which is when [SEM §4] observes a frame the vantage sends itself complete: when it is handed to the socket.
The observer is still called only after the write succeeded,
so a frame whose write failed is not recorded, and the `socket-close` that follows carries the error.

go-secs makes the times causal, not the delivery:
the hooks run on different goroutines, an outbound report follows its write,
and the courtesy Separate and a refused socket's frames are reported from goroutines of their own,
so an event can reach the recorder after events that happened later, with no bound on the delay.
A recorder that sorts by `At` within a window before it assigns `seq` gets causal order for every event that arrives within the window;
one that arrives later is recorded where it arrives (§8 question 3),
and a reply recorded before its primary is reported by transaction matching as an anomaly ([SEM §7.2]).

## 6. EAP converter (`veq/cmd/eapconv`)

- `sml.Parse` (`sml/parser.go`) returns nil on the first failure and may return zero or several messages without error,
  hence one entry per call and the exactly-one rule ([STO §7]).
- `sml.Parse` builds each message with SessionID 0 and zero System Bytes;
  the converter sets both through `msg.Derive().WithSessionID(…).WithSystemBytes(…).WithWaitBit(…).Build()`
  (`DataMessageBuilder`, `hsms/data_msg.go`).
  `Build` rejects W on an even function, which the converter records as `build-rejected`.
- `source_dialect` records the EAP dialect and the parser mode, `sml.Parse` or `sml.ParseStrict`.
- Input assumptions and the dialect are confirmed against the pilot's EAP sample (G3-20, R3-6).
- An EAP log holds the traffic of several recording series: the converter writes one capture per series, by source where the log interleaves several, by `equipment_id`, and by `device` where it attributes entries to devices,
  and one more for the lines of no piece of equipment, such as the EAP's own, whose `equipment_id` is the EAP's identity as configured in the converter ([STO §7] items 7 and 8).

## 7. Reference CLI (`tracepack/cmd/tracepack`)

Subcommands `dump --jsonl`, `verify` and `find`, after phase 8 (G5-206), on local paths only.
`list`, `stats`, `dump --sml` and `merge` are not in the minimal CLI; whether any of them returns is open (G5-206).
`s3://` URLs are deferred until the query service or another design decides where the object-store dependency lives,
since the CLI shares the library's `go.mod` (G5-170).
Every command reports `incomplete` explicitly, through its exit code and its report (G5-263):
- exit 2 when the command could not run: a usage error or an error the library or the file system returns,
  a pack rejected at bootstrap, a reader budget returned as an error, a write error and an interrupt included;
- else exit 1 when its report is not clean: an export whose read is incomplete, a `verify` outcome other than `finalized-consistent`, a lookup with an incomplete reason;
  a reason inside a report that wraps a reader budget is 1, never 2;
- else exit 0.
A footer error alone does not make `dump --jsonl` or `find` exit 1.
stdout carries the command's data and only it; stderr carries the diagnostics and every error.
The flags, the exit codes, the stdout/stderr split and the bytes of `dump --jsonl` are contract;
the text of the `verify` and `find` reports is not, and may change in any release (G5-280).

`dump --jsonl <pack>` emits the spec's canonical export ([FMT §15]) on stdout, and the read's `incomplete` reasons, its footer errors and the pack's redaction defects on stderr;
`dump` needs `--jsonl`, its only format.
With `-o <file>` the export is written to a temporary file beside `<file>`, synced, and renamed over it only when the export succeeds, an incomplete export included,
the directory synced after the rename on a Unix system,
and removed on an error, an existing `<file>` left as it was, the error joining a failed close or removal that names the temporary file;
exit 2 after a published `<file>` means only the diagnostics or the directory's sync failed (G5-296);
without `-o`, an error exits 2 with a line on stderr that says the output is not an export (G5-264).
`verify <pack>...` reports each pack's outcome and evidence ([FMT §13]) and a `complete` line,
true exactly when no block failed and no validated block disagrees with the index;
coverage entries and stop-unclean boundaries, which make a read incomplete, are not part of it.
It exits by outcome, 0 only for `finalized-consistent`, with the largest code over several packs (G5-265).
`find --capture <uuid> --seq <n> (--hour <n> | --at <time>) <path>...` prints the lookup's outcome, its `incomplete` reasons and every kept version with its roles;
`--hour` is the primary's UTC hour since 1970-01-01T00:00Z and `--at` its RFC 3339 timestamp;
a path is a pack or a directory searched for regular `*.tpk` files without following symbolic links, skipping the hidden directories below it,
such as a directory sink's `.partial/`,
and every pack is held open for the lookup, of one piece of equipment and each inside one UTC hour (`NewReaderSource`).
No flag sets a reader budget or a lookup limit (G5-266).
Deferred with `dump --sml`, and not part of the CLI of G5-206:
`dump --sml` renders data records through `sml.Encoder` and falls back to hex for control, event, annotation and malformed records;
in it, a masked subtree is shown at its path with its domain and a digest prefix, its leaves with their item type and length but no value;
a whole-text mask is shown as masked text of its length, without inventing item types; the exact syntax is deferred with the other output formats.

## 8. Open questions

1. Answered by go-secs v2.6.0: the equipment gateway can be given a socket-level observer.
   `hsms.WithWireObserver` reports every frame's wire bytes, in both directions, on the connection the gateway's HSMS device holds,
   so a recorder device there writes `raw-stream` / `wire-exact` records instead of `decoded-message` / `re-encoded` (§5.5).
   The gateway still has to move to v2.6.0 and build that device.
2. Answered: go-secs v2.6.0 exposes the socket and generation on every observer event,
   and the wall and monotonic time in one `time.Time` on wire, socket and lifecycle events (§5),
   which the equipment gateway's path needs for `epoch` and `mono_ns` (§2).
3. How a record that reached the recorder after its ordering window is marked (§5.5):
   its `seq` follows records of events that happened after it, so a reply can be recorded before its primary.
   Whether `ordering-uncertain` ([SEM §6]) covers such a record, or it needs a marker of its own, is open.
