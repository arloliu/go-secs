package redact

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"hash"
	"slices"

	"github.com/tink-crypto/tink-go/v2/daead/subtle"

	"github.com/arloliu/go-secs/tracepack"
	"github.com/arloliu/go-secs/tracepack/internal/secsitem"
	"github.com/arloliu/go-secs/tracepack/internal/siv"
)

// This file keeps Mask as tracepack v0.15.1 wrote it, sealing through Tink directly,
// so that a test can check that a faster Mask gives the same records, entries and errors (masking output is byte-fixed).
// It selects items with the live walker, which the secsitem package checks against its own frozen copy,
// and finds an annotation's value with the live annotationMatches, which no change of masking's cost touches.
// Change it only to follow a change of what Mask is specified to return.

// FrozenMask is Compiled.Mask as tracepack v0.15.1 wrote it.
var FrozenMask = (*Compiled).frozenMask

func (c *Compiled) frozenMask(
	ctx context.Context, capture tracepack.UUID, r *tracepack.Record, unobserved bool, keys Keys,
) (tracepack.Record, []tracepack.RedactionEntry, error) {
	fail := func(err error) (tracepack.Record, []tracepack.RedactionEntry, error) {
		return tracepack.Record{}, nil, err
	}
	switch {
	case unobserved && !r.Quality.HasAny(tracepack.QualityUnobserved):
		return fail(wrapf("redact: seq %d: %w", r.Seq, ErrNotUnobserved))
	case unobserved:
		return *r, nil, nil
	case r.Quality.HasAny(tracepack.QualityRedacted):
		return fail(wrapf("redact: seq %d: %w", r.Seq, ErrRedacted))
	default:
	}

	var ms []match
	var err error
	if r.Kind == tracepack.KindData {
		ms, err = c.frozenDataMatches(r.Payload)
	}
	if r.Kind == tracepack.KindAnnotation {
		ms, err = c.annotationMatches(r.Payload)
	}
	switch {
	case err != nil:
		return fail(wrapf("redact: seq %d: %w", r.Seq, err))
	case len(ms) == 0:
		return *r, nil, nil
	default:
	}

	digestKey, encKey, err := c.frozenKeys(ctx, capture, r.Seq, ms, keys)
	if err != nil {
		return fail(err)
	}
	masked, entries, err := frozenApply(capture, r, ms, digestKey, encKey)
	if err != nil {
		return fail(wrapf("redact: seq %d: %w", r.Seq, err))
	}

	return masked, entries, nil
}

// frozenKeys asks keys for the digest key, then for the encryption key when a match of ms is encrypted, as Mask did.
func (c *Compiled) frozenKeys(ctx context.Context, capture tracepack.UUID, seq uint64, ms []match, keys Keys) ([]byte, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	pol := &c.policy
	digestKey, err := keys.DigestKey(ctx, pol.DigestKeyID)
	if err != nil {
		return nil, nil, wrapf("redact: seq %d: digest key %q: %w", seq, pol.DigestKeyID, err)
	}

	encrypted := false
	for i := range ms {
		encrypted = encrypted || ms[i].encrypt
	}
	if !encrypted {
		return digestKey, nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	encKey, err := keys.EncryptionKey(ctx, capture, pol.Encryption.KeyID)
	switch {
	case err != nil:
		return nil, nil, wrapf("redact: seq %d: encryption key %q: %w", seq, pol.Encryption.KeyID, err)
	case len(encKey) != KeySize:
		return nil, nil, wrapf("redact: seq %d: %w: key %q holds %d bytes", seq, ErrKeySize, pol.Encryption.KeyID, len(encKey))
	default:
		return digestKey, encKey, nil
	}
}

// frozenDataMatches finds the masks of a data record as dataMatches did, one rule after another,
// falling back to the whole text when the text is not one item or a rule's path does not resolve.
func (c *Compiled) frozenDataMatches(payload []byte) ([]match, error) {
	if len(payload) <= framePrefixLen {
		return nil, nil
	}
	rules := c.items[sf{payload[streamOff] & streamMask, payload[functionOff]}]
	if len(rules) == 0 {
		return nil, nil
	}

	text, err := secsitem.Screen(payload[framePrefixLen:])
	switch {
	case err != nil:
		return nil, wrapf("%w: %w", ErrCannotScreen, err)
	case !text.OneItem():
		return c.frozenWholeText(payload), nil
	case !text.HasContent():
		return nil, nil
	default:
	}

	encrypt := c.policy.Encryption != nil
	var ms []match
	for _, rule := range rules {
		sels, ok := text.Select(rule.pattern)
		if !ok {
			return c.frozenWholeText(payload), nil
		}
		for _, sel := range sels {
			var ranges []tracepack.MaskedRange
			for _, cr := range text.Content(sel.Item, nil) {
				ranges = append(ranges, tracepack.MaskedRange{Offset: uint64(framePrefixLen + cr.Start), Length: uint64(cr.End - cr.Start)})
			}
			if ranges == nil {
				continue
			}
			path := sel.Path
			item := secsitem.Range{Start: framePrefixLen + sel.Item.Start, End: framePrefixLen + sel.Item.End}
			ms = append(ms, match{path: &path, ranges: slices.Clip(ranges), domain: rule.domain, digest: item, encrypt: encrypt})
		}
	}
	slices.SortStableFunc(ms, func(a, b match) int { return cmp.Compare(a.ranges[0].Offset, b.ranges[0].Offset) })

	return ms, nil
}

func (c *Compiled) frozenWholeText(payload []byte) []match {
	return []match{{
		ranges:  []tracepack.MaskedRange{{Offset: framePrefixLen, Length: uint64(len(payload) - framePrefixLen)}},
		domain:  DomainMessageText,
		digest:  secsitem.Range{Start: framePrefixLen, End: len(payload)},
		encrypt: c.policy.Encryption != nil,
	}}
}

func frozenApply(
	capture tracepack.UUID, r *tracepack.Record, ms []match, digestKey, encKey []byte,
) (tracepack.Record, []tracepack.RedactionEntry, error) {
	mac := hmac.New(sha256.New, digestKey)
	entries := make([]tracepack.RedactionEntry, len(ms))
	for i := range ms {
		m := &ms[i]
		entries[i] = tracepack.RedactionEntry{
			Seq: r.Seq, ItemPath: m.path, MaskedRanges: m.ranges, Domain: m.domain,
			Digest: frozenDigestWith(mac, m.domain, r.Payload[m.digest.Start:m.digest.End]),
		}
	}

	out := *r
	out.Payload = slices.Clone(r.Payload)
	out.Quality |= tracepack.QualityRedacted
	for i := range ms {
		m := &ms[i]
		if !m.encrypt {
			for _, mr := range m.ranges {
				clear(out.Payload[mr.Offset : mr.Offset+mr.Length])
			}

			continue
		}
		ad := siv.AssociatedData(capture, r.Seq, m.ranges[0].Offset)
		iv, ct, err := frozenSeal(encKey, ad[:], frozenGather(r.Payload, m.ranges))
		if err != nil {
			return tracepack.Record{}, nil, wrapf("redact: encrypt: %w", err)
		}
		frozenScatter(out.Payload, m.ranges, ct)
		entries[i].SIV, entries[i].HasSIV = iv[:], true
	}

	return out, entries, nil
}

func frozenSeal(key, ad, plaintext []byte) ([siv.SIVSize]byte, []byte, error) {
	var iv [siv.SIVSize]byte
	if len(key) != siv.KeySize {
		return iv, nil, siv.ErrKeySize
	}
	cipher, err := subtle.NewAESSIV(slices.Clone(key))
	if err != nil {
		return iv, nil, siv.ErrKeySize
	}
	out, err := cipher.EncryptDeterministically(plaintext, ad)
	if err != nil {
		return iv, nil, err
	}
	copy(iv[:], out)

	return iv, out[siv.SIVSize:], nil
}

func frozenDigestWith(mac hash.Hash, domain string, original []byte) []byte {
	mac.Reset()
	n := []byte{byte(len(domain)), byte(len(domain) >> 8)}
	mac.Write(n)
	mac.Write([]byte(domain))
	mac.Write(original)

	return mac.Sum(nil)
}

func frozenGather(payload []byte, ranges []tracepack.MaskedRange) []byte {
	var n uint64
	for _, mr := range ranges {
		n += mr.Length
	}
	b := make([]byte, 0, n)
	for _, mr := range ranges {
		b = append(b, payload[mr.Offset:mr.Offset+mr.Length]...)
	}

	return b
}

func frozenScatter(payload []byte, ranges []tracepack.MaskedRange, b []byte) {
	for _, mr := range ranges {
		b = b[copy(payload[mr.Offset:mr.Offset+mr.Length], b):]
	}
}
