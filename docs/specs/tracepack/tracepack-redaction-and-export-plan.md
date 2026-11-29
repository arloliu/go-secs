# tracepack — plan: masking cost, a filtered JSONL export, and where redaction entries live

Status: draft (2026-11-29) — awaiting the owner; nothing is implemented.

Source: three asks of the log service (tracekeep), sent at the owner's instruction on 2026-11-29:
its `docs/ROADMAP.md` "Open items" and its decisions T-45 and T-48.
Each ask was checked against `main` at `2c1d2693` (tracepack v0.15.1, spec v2.44, format 1.2).
Branch: `feat/tracepack/redaction-and-export`.
Owner decisions are numbered D1–D10 (§6).
No phase starts before the owner approves this plan.
A phase also waits for the decisions it names, and each ruling is recorded as G5-306 onward.

## 1. Summary

| Ask | Finding | Format | Public API | Phase |
|---|---|---|---|---|
| 2. Masking's cost at ingest | all five hotspots are in the code; four are fixed inside the package, and reuse across records needs state go-secs does not keep today | none | one accessor; a cross-record cache only if D7 asks for it | 1, 2 |
| 3. Filtered JSONL export | small: the exporter already prunes blocks by a `Filter`, and only the per-record match is missing | none; an addition to the JSONL specification | one function | 3 |
| 1. Redaction entries outside the pack metadata | the owner already ruled on it: G5-279 keeps the entries in the pack metadata for format major 1; the one placement that bounds a read is inside each block, format 2.0 | major 2.0, if reopened | yes | 4 |

| Phase | Scope | Status | Blocked on |
|---|---|---|---|
| 1 | Ask 2 inside the packages: cipher, plaintext copy, walker allocations, benchmarks | pending | — |
| 2 | Ask 2's accessor, and cross-record reuse if ruled | pending | D6, D7 |
| 3 | Ask 3: `ExportJSONLFiltered` and its specification | pending | D8, D9, D10 |
| 4 | Ask 1: format 2.0, as proposal P12 with its own spec version | pending | D1, then D2–D5 |

Phases 1–3 can ship together as tracepack v0.16.0, with spec v2.45 for the JSONL addition.
Phase 4 is a later release.
It changes what phase 2's accessor and phase 3's header line carry (§5).

## 2. Ask 2 — masking's cost at ingest

### 2.1 What the code does

| Hotspot asked | Where | Confirmed | Fix |
|---|---|---|---|
| a. The metadata is decoded twice on a flush | tracekeep's `internal/ingest/flush.go` `write` reopens the working file with `Open`, which decodes the metadata and indexes every entry (`Reader.decodeMeta`, `reader.go:834`), then reads `r.Header().FormatMinor`; `Header` decodes the whole metadata again on every call (`reader.go:585`) | yes | an accessor that reads the file header only (§2.2) |
| b. The AES-SIV cipher is built once per masked field | `siv.Seal` builds a cipher (`newCipher`, `subtle.NewAESSIV` on a copy of the key, `internal/siv/siv.go:119`) for every entry `apply` seals (`redact/mask.go:272`) | yes | `internal/siv` gains a cipher value built once per key; `apply` builds it once per record |
| c. The plaintext is copied for one contiguous range | `gather` allocates and copies the target bytes whatever the range count (`redact/mask.go:311`) | yes | with one range, seal the payload slice itself; phase 1 first checks that Tink's `EncryptDeterministically` never writes its plaintext, with a test that `r.Payload` is unchanged |
| d. The HMAC is not reused across records | `apply` calls `hmac.New(sha256.New, digestKey)` once per `Mask` call (`redact/mask.go:275`); within a record it is already reset per entry | yes, per record | across records only by keeping state (D7) |
| e. The item walker allocates | per selected item: `childPath` builds a string at every list level (`internal/secsitem/walk.go:365`), `Content(sel.Item, nil)` a new slice, `dataMatches` a ranges slice and a heap copy of the path, `digestWith` a digest, `apply` a SIV slice | yes | build paths in one reused buffer and convert at the selected item; reuse one content scratch; take a record's ranges, digests and SIVs from one backing array each, capped with full slice expressions so an entry's slice never grows into its neighbour's |

`redact.Compiled` documents itself as safe for concurrent use (`redact/policy.go:85`),
and `siv.Seal` as keeping no reference to the key.
Fixes b–e keep both promises, since nothing outlives the `Mask` call.

### 2.2 The accessor

`func (r *Reader) FormatVersion() (major, minor uint16)`: the file header's version, with no decode.
It returns the major too, because phase 4 would add one.
tracekeep's reopen does two jobs: the readers' budget check (its `ingest.md` §6.1) and reading the minor.
The accessor keeps the check and removes the second decode.
The other shape lets tracekeep drop the reopen (D6).
It can, because `Open` fails on one budget only and the Writer knows every budgeted length:

| Budget | What `Open` or a read does over it | What the Writer knows at `Close` |
|---|---|---|
| `MaxPackMetadataLen` | `Open` fails, `ErrReadLimit` (`reader.go:767`) | the metadata's length |
| `MaxFooterLen` | `Open` succeeds without the footer, `PackHeader.FooterErr` wrapping `ErrReadLimit`, and reads walk the blocks (`reader.go:887`, `reader.go:924`) | the footer's on-disk and decoded lengths; its F-3 lists, laid end to end, total less than the footer |
| `MaxBlockLen` | a read reports that block incomplete (`reader_block.go:388`) | each block's on-disk and decoded body lengths |
| `MaxWalkedBlocks` | applies only to a pack read without a valid footer | not needed: a pack the Writer closes has a valid footer |

So tracekeep's reopen refuses on the metadata alone today;
it passes a footer over the budget unseen, and its blocks are never checked.
The shape: after a successful `Close`, `(*Writer).FormatVersion() (major, minor uint16)`,
and `(*Writer).CheckBudgets(opts ReaderOptions) error`, which returns an error wrapping `ErrReadLimit`
for the first of the metadata, the footer and the largest block that a reader with `opts` would find over its budget.
What dropping the reopen gives up is reading the working file back, a check of its storage rather than of a budget:
the Writer validates each block before writing it unless `SkipValidation` is set,
and tracekeep's reconciler verifies the stored object in full.
Phase 4 would also shrink this cost by itself, since a masked pack's metadata would no longer hold its entries.
G5-282 removed `Reader.Info` and the `PackInfo` cluster, which decoded the metadata as `Header` does;
`FormatVersion` reads only the file header, so it does not bring them back.

### 2.3 Reuse across records

Fixes b and d across records mean go-secs keeps key-derived state after `Mask` returns.
Three ways, for D7:

- (a) none: phase 1 builds the cipher and the HMAC once per record, and the benchmarks decide whether more is worth it;
- (b) a cache inside `Compiled`: a `sync.Pool` of per-key state, keys compared in constant time, no API change;
  the cipher and the HMAC's padded key then live as long as the pool keeps them,
  inside a value that is shared and long-lived;
- (c) an explicit value, `(*Compiled).NewMasker(keys Keys) *Masker` with the same `Mask` method, not for concurrent use:
  a new API, and the caller owns the lifetime of the state.

Recommendation: (a), then (c) if the numbers call for it.

### 2.4 Gate and benchmarks

Masking output stays byte-identical (G5-268):
the corpus redaction vectors and the `redact` tests pass unchanged.
A differential test compares `Mask` with a frozen copy of the current implementation,
over the fuzz corpus and generated many-field records, records and entries both, errors included.

The benchmarks run with `-benchmem -count=10` on `main` and on the branch.
`benchstat` compares them, and its table goes into the commit message.

- `BenchmarkMaskPPBODY` (exists, `redact/mask_test.go:718`): one masked field, 4 KiB and 1 MiB; it shows fix c.
  It has one field, so it cannot show b, d or e.
- `BenchmarkMaskManyFields` (new): an S15F13 whose RCPATTRDATA (`4/*/2`) has 16, 256 and 4,096 elements,
  under a policy with encryption; it shows b and e.
- `BenchmarkMaskRecords` (new): 1,000 small S7F3 records through one `Compiled`;
  it shows the fixed cost per record, which d and D7 are about.
- `BenchmarkScreenSelect` (new, `internal/secsitem`): `Select` and `Content` over the same text; the walker alone.
- `BenchmarkReopenFormat` (new): `Open` then `Header().FormatMinor`, against `Open` then `FormatVersion`,
  and against the Writer's `FormatVersion` and `CheckBudgets` alone,
  for a segment holding 100,000 entries; it shows a under either shape of D6.

tracekeep re-measures its flush and `Mask` profiles once the release is tagged.

## 3. Ask 3 — a filtered JSONL export

### 3.1 What the code does

`ExportJSONL` passes the zero `Filter` to `exportBlocks` (`jsonl.go:151`).
That function already skips the blocks a filter prunes by F-2 and F-3 (`Reader.prunes`),
but it writes every record of each block it reads.
The per-record match exists: `Filter.matchHeader` and `Filter.matchFields`,
which `Reader.yield` applies for `Iterate` (`iterate.go:227`).
tracekeep's bundle is one JSONL file per source pack,
and its manifest marks a filtered bundle non-canonical (tracekeep `api.md`, `StartExport`).
So a function over one pack is the shape it needs.

### 3.2 API

```go
func ExportJSONLFiltered(ctx context.Context, r *Reader, f Filter, w io.Writer) (Result, error)
```

- Selection: the records `r.Iterate(ctx, Query{Filter: f}, fn)` yields, in the same order;
  every predicate of `Filter` applies.
- Lines: the header line (D9), then the canonical record line of each selected record,
  byte for byte its line in `ExportJSONL`.
- Result: the one that `Iterate` call returns.
  So a block the filter prunes is not read, and a failed block outside the filter is not reported;
  this differs from `ExportJSONL`, which reads every validated block.
- Budgets: as `ExportJSONL`.
  It fails with `ErrReadLimit` before the header line,
  for a footer over `MaxFooterLen` or a walk stopped at `MaxWalkedBlocks`,
  and at a block over `MaxBlockLen`.
- Errors: `ErrInvalidQuery` for a `TimeFrom` after `TimeTo`, as `Iterate`;
  ctx, `ReadAt` and write errors as `ExportJSONL`.
- Memory: one block at a time and lines written in pieces, as `ExportJSONL`.

The zero `Filter` gives `ExportJSONL`'s bytes, so `ExportJSONL` becomes the filtered export with the zero filter.
One pack only: a merged stream over several packs (`MergeIterate`) has conflict versions and representatives,
which no JSONL schema expresses (D10).

### 3.3 Tests

- Oracle 1: the zero `Filter` gives `ExportJSONL`'s bytes for every corpus vector that has an export.
- Oracle 2: generated filters run over generated packs
  (time windows, kinds, directions, epochs, S/F, session ids, system bytes, `IncludeUnavailable`).
  The output is the header line followed by the canonical lines of exactly the seqs `Iterate` yields,
  and the `Result` equals `Iterate`'s.
- The budget, ctx, short-write and empty-range cases of `ExportJSONL`'s tests, repeated.
- A fuzz target over pack bytes and a filter seed that checks oracle 2.

## 4. Ask 1 — redaction entries outside the pack metadata

### 4.1 The standing ruling

G5-279 (2026-10-30): "Redaction entries stay in the pack metadata for format major 1".
It rejected entries inside each block (format 2.0), entries in F-3 lists or an F-4 table, and partitioned archives.
The reason: the policy covers the [SEM §8] baseline only,
recipe, process-program and data-set transfers, which are discrete events,
and the owner ruled that masking will not widen to high-rate fields.
The research behind it named the one fact that would flip it: masking that covers high-rate fields.
On 2026-11-29 nothing on that side has changed:
tracekeep's LS-8 stays at the baseline (its T-6 and `masking-keys.md`), and tracepack is still before v1.0.0.
So ask 1 is a request to reopen G5-279 (D1).
tracekeep confirmed on 2026-11-29 that nothing has changed:
its T-45 was decided the same day as G5-279, without it in view, and no production figure is measured.
Its only numbers are the research of 2026-10-30:
an encoded entry of about 142 bytes, so about 472,000 entries within 64 MiB,
or about 131 masked fields a second sustained for one capture's whole hour;
the only case that reached the ceiling was a synthetic benchmark of 3,000 records of 200 masked fields each.
No baseline workload, recipe transfers only, is known to approach it.

### 4.2 What the format allows, checked again

- **Footer homes** (a new F-3 tag or F-4; F-5 holds only aggregates of F-2 and F-3, [FMT §10])
  are minor changes on paper, but they move the ceiling instead of removing it.
  The footer is one codec frame decoded whole ([FMT §10]) within `MaxFooterLen`, 64 MiB by default like the metadata's;
  `MergeOptions.MaxFooterLen` admits an archive footer of only about a third of its size, so an hour's ceiling would fall.
  A reader of format 1.x ignores F-4 and unknown F-3 tags, so its masked records lose their entries:
  they are wholly masked, with originals it cannot restore.
  A pack cut short before its footer would also lose its entries, so its encrypted originals could not be restored.
- **Homes in the block region** cannot be minor.
  The decoded body is a header section and a payload section with no padding ([FMT §6]),
  and I-2 requires `uncompressed_len` = `record_count` × `record_header_len` + Σ `payload_len`,
  so a section inside the body makes every masked block `corrupt` for a reader of 1.x.
  Bytes between blocks break F-2's contiguity and stop the forward walk (I-1, [FMT §13]).
  A record-header extension is one length per block, at most 65,535 bytes, so about 440 entries a record, padded.
  A new record kind would take seqs the producer assigns.
- So the choice is the status quo, format 2.0 with the entries inside each block, or a layout change of format 1 in place.
  [FMT §14] closed the in-place exception in 2026-10 ("no later change uses it"),
  and G5-303's reset renamed tags without moving bytes.
  An in-place layout change therefore needs a new owner exception,
  and it makes every stored masked pack of the old layout unreadable.

### 4.3 Format 2.0, if D1 chooses it

- **Layout.** A block body becomes a header section, a payload section and a redaction section.
  The section holds the `redaction` entries of the block's records, in the nested registry of [FMT §5] unchanged,
  ordered by seq then first masked offset.
  Its length goes in envelope bytes 32–35 (reserved in 1.x) as `redaction_len`, and I-2 adds it to `uncompressed_len`.
  The pack metadata keeps `redaction_policy`; tag 0x0032 `redaction` is not written in major 2.
  F-3 gains `redaction_count`, and F-5 its sum, so bootstrap still checks `redaction-present` without reading a block.
- **Entry bytes** do not change: G5-268 is restated for major 2, with the same entries in the block.
- **Reader bounds.**
  Entries are decoded with the block that holds them, within `MaxBlockLen`.
  They count toward the writer's block threshold, so a block's entries share its 4 MiB.
  Open keeps no per-pack entry state, and its cost no longer grows with the entries.
  The bootstrap checks of [SEM §8] Marking move to the block read, except the flag check against F-5.
- **Writer.** The version is written before any record,
  so a writer picks the major from `Meta`, as `formatMinorOf` picks the minor today (`writer.go:516`).
  Entries enter as today, in `WriterOptions.Meta.Redaction`,
  and the writer files each into its record's block; the alternative is per record at `Append` (D4).
- **Merge.** A block copied verbatim carries its entries, and a byte-equal duplicate block is equal with them.
  Record resolution compares a record together with its entries,
  so the entry-conflict pass that runs before any block is read (`planEntries`, `redaction_check.go:442`) goes.
  Coalescing concatenates the sections in seq order.
  The archive's metadata stops growing with masked fields;
  the hour's remaining ceiling is `MaxFooterLen` over F-2 and F-3, as for an unmasked hour.
  Whether a merge of format 1.x masked segments writes a 2.0 archive is D3.
- **Read API.** `PackHeader.Meta.Redaction` is empty for a 2.x pack,
  and `PackHeader.RedactionDefects` holds only the flag's defect; `Item.Redaction` is unchanged.
  tracekeep's restore reads `PackHeader.Meta.Redaction` today, and its conflict listing compares two headers' metadata
  (its `internal/api/restore.go` and `internal/compact/conflicts.go`, checked 2026-11-29); both move to `Item.Redaction`.
- **JSONL.** `tracepack-jsonl/4` for major 2:
  the record line of a masked record carries its entries under a `redaction` key, and the header line has none.
  A filtered export (§3) then carries only the entries of the records it exports.
- **Compatibility.** Readers of tracepack v0.16.x and earlier reject a 2.x pack before any block ([FMT §14]).
  So veq and tracekeep upgrade their readers before any 2.x pack is written,
  a deployment precondition as format 1.1's was.
  A reader of 2.x keeps reading every 1.x pack, two entry paths, unless D5 rules that no masked 1.x pack is kept.
- **Specification.** [FMT] §3 (I-2), §5, §6, §10, §13, §14, §15, §16; [SEM] §8; [STO] §4 Masking and Merge;
  [JSONL] `/4`; [CORPUS] new vectors and schema `tracepack-corpus/6`; `tracepack-go.md` §3;
  decisions G5-306 onward, with G5-279 marked superseded; a changelog entry with its own spec version.
- **Effort.** About two to three weeks with the review pipeline, as the 2026-10-30 research estimated.

## 5. Order and interactions

Phase 1 needs no decision beyond the plan's approval, and goes first.
Phase 2's accessor returns the major, so that phase 4 does not change its signature.
Phase 3's header line (D9) is the one place where ask 3 meets ask 1:
with entries in the metadata, the header line carries every entry of the pack;
under format 2.0 they move to the record lines.
Phase 4 comes last, with its own spec version and release, and only if D1 reopens G5-279.

## 6. Owner decisions

1. **D1 — reopen G5-279?**
   (a) keep it: entries stay in the metadata, and T-45's `unmergeable` scopes stay tracekeep's answer;
   (b) reopen it for format 2.0 with the entries inside each block (§4.3);
   (c) reopen it for a layout change of format 1 in place, a new pre-v1 exception (§4.2).
   The plan proposes no default: G5-279 rests on the masking scope, which only the owner can widen.
2. **D2 — which packs are major 2:**
   only packs carrying `redaction_policy`, so unmasked captures stay 1.x and no unmasked reader changes;
   or every pack a 2.x writer writes.
   Recommendation: only packs carrying `redaction_policy`.
3. **D3 — format 1.x masked inputs in a 2.x merge:**
   convert them, re-encoding their blocks with the records byte-identical,
   so today's `unmergeable` hours merge after the upgrade;
   or refuse mixed majors, a capture keeping the major it started with.
4. **D4 — the writer's input of the entries:**
   `WriterOptions.Meta.Redaction` as today, tracekeep's flush unchanged (recommended);
   or per record at `Append`.
5. **D5 — stored masked 1.x packs:**
   tracekeep's pilot has stored no packs yet, since its eqp-hub integration has not started;
   once it runs, a masked pack is kept until retention evicts its hour,
   and no longer archive of masked 1.x packs is planned.
   So if format 2.0 lands before the pilot stores masked packs, format 2 can replace format 1 for masked packs,
   and the reader keeps one entry path, as the owner allowed before v1.0 on 2026-10-30;
   after that, the reader keeps both paths at least until the last masked 1.x hour is evicted.
6. **D6 — the accessor:**
   (a) `Reader.FormatVersion() (major, minor uint16)`, which removes `Header`'s second decode and keeps tracekeep's reopen;
   (b) the Writer's `FormatVersion` and `CheckBudgets` (§2.2), which let tracekeep drop the reopen,
   removing both decodes and adding the footer and block checks the reopen lacks.
   Recommendation: (b), since it removes the whole cost the ask measured; (a) is the smaller API.
7. **D7 — cipher and HMAC reuse across records:**
   (a) none until measured (recommended), (b) a cache inside `Compiled`, or (c) a `Masker` the caller owns (§2.3).
8. **D8 — where the filtered export is specified:**
   a section of `tracepack-jsonl.md`, since the bytes are tracepack's (recommended);
   or `tracepack-go.md` only.
9. **D9 — the filtered export's header line and marking:**
   (a) the canonical header line unchanged, the metadata whole with every redaction entry,
   with non-canonical marked only by the caller's manifest;
   (b) a new schema value, or a header key, that marks the export filtered in its own bytes,
   which G5-280 allows only as a new schema value;
   (c) a header line holding only the entries of exported records, which needs (b).
   Recommendation: (a), since a masked record is then never shown without its entries, and no schema value changes.
   Under (a) an empty selection is byte-identical to the canonical export of a pack without records,
   and a heavily masked 1.x pack's header line holds every entry even when one record is exported.
10. **D10 — scope of the filtered export:** one pack per call (recommended, the shape of tracekeep's bundle);
    or also a merged stream over several packs, which needs a schema for conflicts and representatives.

## 7. Gates and process

Each phase follows the review pipeline:
an outside review of this plan before phase 1, and a post-implementation review per phase.
Every phase passes `make lint`, `make test-tracepack`, the tracepack tests with `GOWORK=off`, and the 386 leg.
It also passes `go fix -diff`, `make docs-check`, and a short fuzz run of the targets it touches.
Phases 1 and 2 also need the `benchstat` tables of §2.4.

Not in this plan: a filter flag for the CLI's `dump --jsonl`, and a JSONL form of `MergeIterate`.
Compact entry decoding at `Open` is left out too, since the research of 2026-10-30 filed it as performance only.
