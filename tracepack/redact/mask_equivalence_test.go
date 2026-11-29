package redact_test

import (
	"bytes"
	"math/rand/v2"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/arloliu/go-secs/tracepack"
	"github.com/arloliu/go-secs/tracepack/redact"
)

// longList returns a SECS-II list of the elements with the fewest length bytes that hold their count.
func longList(elements [][]byte) []byte {
	n := len(elements)
	var b []byte
	switch {
	case n < 1<<8:
		b = []byte{1, byte(n)}
	case n < 1<<16:
		b = []byte{2, byte(n >> 8), byte(n)}
	default:
		b = []byte{3, byte(n >> 16), byte(n >> 8), byte(n)}
	}
	for _, e := range elements {
		b = append(b, e...)
	}

	return b
}

// attrText returns an S15F13-shaped text whose fourth item lists one attribute per value,
// each a list of an ASCII id and the value, so that the pattern 4/*/2 selects the values.
func attrText(values ...[]byte) []byte {
	attrs := make([][]byte, len(values))
	for k, v := range values {
		attrs[k] = list(ascii("ATTR"+strconv.Itoa(k)), v)
	}

	return list(item(0o54, 0, 0, 0, 1), item(0o11, 1), ascii("RCP"), longList(attrs), item(0o10, 1, 2, 3))
}

// attrValue returns a random attribute value: an ASCII or binary item, a localized string,
// an empty item, or a list of several leaves, whose content ranges are not contiguous.
func attrValue(rng *rand.Rand) []byte {
	body := make([]byte, rng.IntN(40))
	for i := range body {
		body[i] = byte(rng.IntN(256))
	}
	switch rng.IntN(5) {
	case 0:
		return item(0o20, body...)
	case 1:
		return item(0o10, body...)
	case 2:
		return item(0o22, append([]byte{0, 1}, body...)...)
	case 3:
		return item(0o20)
	default:
		return list(ascii("u"), item(0o51, 5), list(), item(0o10, body...))
	}
}

// equivalencePolicies returns the compiled policies the equivalence tests mask under:
// the baseline with encryption and an attribute rule, and a policy without encryption whose rules overlap.
func equivalencePolicies(t testing.TB) []*redact.Compiled {
	t.Helper()

	enc := baselinePolicy(true)
	enc.ItemRules = append(enc.ItemRules, redact.ItemRule{Stream: 15, Function: 13, Path: "4/*/2", Domain: "rcpattrdata"})
	zero := baselinePolicy(false)
	zero.ItemRules = append(zero.ItemRules,
		redact.ItemRule{Stream: 15, Function: 13, Path: "4/*/2", Domain: "rcpattrdata"},
		redact.ItemRule{Stream: 15, Function: 13, Path: "4", Domain: "attributes"},
		redact.ItemRule{Stream: 15, Function: 13, Path: "", Domain: "root"},
	)

	return []*redact.Compiled{mustCompile(t, enc), mustCompile(t, zero)}
}

// requireSameMask requires that Mask gives for r what the frozen Mask gives, record, entries and error,
// leaves r unchanged, and returns values that share no memory with r or with each other.
func requireSameMask(t *testing.T, c *redact.Compiled, r *tracepack.Record, unobserved bool) {
	t.Helper()

	orig := bytes.Clone(r.Payload)
	masked, entries, err := c.Mask(t.Context(), captureA, r, unobserved, &testKeys{})
	wantMasked, wantEntries, wantErr := redact.FrozenMask(c, t.Context(), captureA, r, unobserved, &testKeys{})
	require.Equal(t, orig, r.Payload, "Mask changed the record it was given")
	require.Equal(t, wantMasked, masked)
	require.Equal(t, wantEntries, entries)
	if wantErr != nil {
		require.EqualError(t, err, wantErr.Error())
		return
	}
	require.NoError(t, err)
	if len(entries) == 0 {
		return
	}

	for k := range masked.Payload {
		masked.Payload[k] ^= 0xFF
	}
	require.Equal(t, orig, r.Payload, "the masked payload shares memory with the record")
	require.Equal(t, wantEntries, entries, "an entry shares memory with the masked payload")
	for i := range entries {
		e := &entries[i]
		e.MaskedRanges = append(e.MaskedRanges, tracepack.MaskedRange{Offset: 1 << 62})
		e.Digest = append(e.Digest, 0xFF)
		e.SIV = append(e.SIV, 0xFF)
		for j := i + 1; j < len(entries); j++ {
			require.Equal(t, wantEntries[j], entries[j], "growing entry %d changed entry %d", i, j)
		}
	}
}

// FuzzMaskMatchesFrozen checks that Mask agrees with the frozen Mask on fuzzed records under every equivalence policy
// and under the fuzz targets' own policies.
func FuzzMaskMatchesFrozen(f *testing.F) {
	addFuzzSeeds(f)
	f.Add(uint8(0), uint8(0), uint64(16), attrText(ascii("a"), item(0o22, 0, 1, 'w'), list(ascii("x"), item(0o51, 1))))
	cs := equivalencePolicies(f)
	encFuzz := baselinePolicy(true)
	encFuzz.ItemRules = encryptedFuzzRules
	zeroFuzz := baselinePolicy(false)
	zeroFuzz.ItemRules = zeroFuzzRules
	cs = append(cs, mustCompile(f, encFuzz), mustCompile(f, zeroFuzz))

	f.Fuzz(func(t *testing.T, flags, sfSel uint8, seq uint64, text []byte) {
		r := fuzzRecord(t, flags, sfSel, seq, text)
		for _, c := range cs {
			requireSameMask(t, c, r, r.Quality.HasAny(tracepack.QualityUnobserved))
			r15 := *r
			if len(r15.Payload) >= 14 && r15.Kind == tracepack.KindData {
				r15.Payload = bytes.Clone(r.Payload)
				r15.Payload[6], r15.Payload[7] = 0x80|15, 13
				requireSameMask(t, c, &r15, false)
			}
		}
	})
}

// TestMaskMatchesFrozen checks that Mask agrees with the frozen Mask on generated records of many masked fields.
func TestMaskMatchesFrozen(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(1, 2))
	cs := equivalencePolicies(t)
	for _, n := range []int{0, 1, 2, 16, 257, 1000} {
		values := make([][]byte, n)
		for k := range values {
			values[k] = attrValue(rng)
		}
		r := dataRecord(uint64(n)+1, frame(15, 13, attrText(values...)))
		for i, c := range cs {
			t.Run(strconv.Itoa(n)+"/"+strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()

				requireSameMask(t, c, r, false)
			})
		}
	}
}

// TestMaskResultsOutliveLaterCalls checks that what one Mask call returns is unchanged by later calls,
// sequential or concurrent on one Compiled, each of which gives the frozen Mask's results.
func TestMaskResultsOutliveLaterCalls(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(3, 4))
	recs := make([]*tracepack.Record, 64)
	for k := range recs {
		values := make([][]byte, 1+rng.IntN(40))
		for i := range values {
			values[i] = attrValue(rng)
		}
		recs[k] = dataRecord(uint64(k)+1, frame(15, 13, attrText(values...)))
	}
	for i, c := range equivalencePolicies(t) {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()

			type result struct {
				masked  tracepack.Record
				entries []tracepack.RedactionEntry
			}
			want := make([]result, len(recs))
			for k, r := range recs {
				m, e, err := redact.FrozenMask(c, t.Context(), captureA, r, false, &testKeys{})
				require.NoError(t, err)
				want[k] = result{m, e}
			}

			got := make([]result, len(recs))
			for k, r := range recs {
				m, e, err := c.Mask(t.Context(), captureA, r, false, &testKeys{})
				require.NoError(t, err)
				got[k] = result{m, e}
			}
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					for k, r := range recs {
						m, e, err := c.Mask(t.Context(), captureA, r, false, &testKeys{})
						assert.NoError(t, err)
						assert.Equal(t, want[k], result{m, e}, "record %d", k)
					}
				})
			}
			wg.Wait()
			require.Equal(t, want, got, "a later call changed an earlier call's results")
		})
	}
}
