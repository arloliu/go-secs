package secsitem_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/arloliu/go-secs/tracepack/internal/secsitem"
)

// attrText returns an S15F13-shaped text whose fourth item lists n attributes, each a list of an ASCII id and an ASCII value,
// so that the pattern 4/*/2 selects n values.
func attrText(n int) []byte {
	text := slices.Concat(list(5), item(0o54, 0, 0, 0, 1), item(0o11, 1), item(0o20, 'R', 'C', 'P'))
	if n < 256 {
		text = append(text, list(byte(n))...)
	} else {
		text = append(text, 0o00<<2|2, byte(n>>8), byte(n))
	}
	for k := range n {
		id := "ATTR" + strconv.Itoa(k)
		text = slices.Concat(text, list(2), item(0o20, []byte(id)...), item(0o20, 'v', 'a', 'l', byte('0'+k%10)))
	}

	return append(text, item(0o10, 1, 2, 3)...)
}

// requireSameSelection requires that Select and Content give over text what the frozen walker gives,
// Content with a nil dst and with one holding earlier ranges.
func requireSameSelection(t *testing.T, text []byte, pattern string) {
	t.Helper()

	scr, err := secsitem.Screen(text)
	if err != nil {
		return
	}
	p, err := secsitem.ParsePattern(pattern)
	if err != nil {
		return
	}
	got, ok := scr.Select(p)
	want, wantOK := secsitem.FrozenSelect(&scr, p)
	require.Equal(t, wantOK, ok)
	require.Equal(t, want, got)

	held := []secsitem.Range{{Start: -2, End: -1}}
	for _, sel := range got {
		wantContent := secsitem.FrozenContent(&scr, sel.Item)
		require.Equal(t, wantContent, scr.Content(sel.Item, nil), sel.Path)
		require.Equal(t, append(slices.Clone(held), wantContent...), scr.Content(sel.Item, slices.Clone(held)), sel.Path)
	}
}

// FuzzSelectMatchesFrozen checks that Select and Content agree with the frozen walker on fuzzed texts and patterns.
func FuzzSelectMatchesFrozen(f *testing.F) {
	for _, s := range []struct {
		text    []byte
		pattern string
	}{
		{attrText(3), "4/*/2"},
		{attrText(300), "4/*/2"},
		{attrText(2), ""},
		{attrText(2), "*"},
		{attrText(2), "*/*"},
		{attrText(1), "4/1"},
		{slices.Concat(list(2), item(0o22, 0, 1, 'x'), item(0o22, 0, 1)), "*"},
		{slices.Concat(list(2), list(1), item(0o20, 'a'), list(0)), "*/*"},
		{nested(10), "1/1/1"},
		{nested(25), strings.Repeat("1/", 24) + "1"},
		{attrText(300), "4/299/2"},
		{[]byte{0x41}, ""},
	} {
		f.Add(s.text, s.pattern)
	}

	f.Fuzz(func(t *testing.T, text []byte, pattern string) {
		requireSameSelection(t, text, pattern)
	})
}

// BenchmarkScreenSelect screens an S15F13-shaped text and selects the values at 4/*/2 with their content, the walker alone.
func BenchmarkScreenSelect(b *testing.B) {
	p, err := secsitem.ParsePattern("4/*/2")
	require.NoError(b, err)
	for _, n := range []int{16, 256, 4096} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			text := attrText(n)
			b.SetBytes(int64(len(text)))
			b.ReportAllocs()
			for b.Loop() {
				scr, err := secsitem.Screen(text)
				if err != nil {
					b.Fatal(err)
				}
				sels, ok := scr.Select(p)
				if !ok || len(sels) != n {
					b.Fatalf("selected %d of %d", len(sels), n)
				}
				var content []secsitem.Range
				for _, sel := range sels {
					content = scr.Content(sel.Item, content[:0])
				}
			}
		})
	}
}
