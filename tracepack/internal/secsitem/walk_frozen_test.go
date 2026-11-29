package secsitem

import (
	"strconv"
	"strings"
)

// This file keeps the selection walker as tracepack v0.15.1 wrote it, its path built another way,
// so that a test can check that a faster Select and Content give the same paths, bounds and ranges.
// Change it only to follow a change of what Select and Content are specified to return.

// FrozenSelect is Text.Select as tracepack v0.15.1 wrote it.
func FrozenSelect(t *Text, p Pattern) ([]Selection, bool) {
	if !t.one {
		return nil, false
	}

	var out []Selection
	ok := t.frozenSelectAt(0, p, nil, &out)

	return out, ok
}

// FrozenContent is Text.Content as tracepack v0.15.1 wrote it, with a nil dst.
func FrozenContent(t *Text, r Range) []Range {
	var dst []Range
	t.frozenAppendContent(r.Start, &dst)

	return dst
}

// frozenSelectAt selects as selectAt did, keeping the path as its indices, joined only for a selected item.
func (t *Text) frozenSelectAt(off int, p Pattern, at []int, out *[]Selection) bool {
	if len(p) == 0 {
		parts := make([]string, len(at))
		for i, k := range at {
			parts[i] = strconv.Itoa(k)
		}
		*out = append(*out, Selection{Path: strings.Join(parts, "/"), Item: Range{Start: off, End: t.end(off)}})

		return true
	}

	h := t.readHeader(off)
	if h.code != listCode || p[0].Index > h.length {
		return false
	}
	for k, child := 1, h.body; k <= h.length; k, child = k+1, t.end(child) {
		switch p[0].Index {
		case 0:
			if !t.frozenSelectAt(child, p[1:], append(at, k), out) {
				return false
			}
		case k:
			return t.frozenSelectAt(child, p[1:], append(at, k), out)
		default:
		}
	}

	return true
}

func (t *Text) frozenAppendContent(off int, dst *[]Range) {
	h := t.readHeader(off)
	if h.code == listCode {
		child := h.body
		for range h.length {
			t.frozenAppendContent(child, dst)
			child = t.end(child)
		}

		return
	}

	start := h.body
	if h.code == localizedCode && h.length > 0 {
		start += localizedHeaderLen
	}
	end := h.body + h.length
	if start >= end {
		return
	}
	if n := len(*dst); n > 0 && (*dst)[n-1].End == start {
		(*dst)[n-1].End = end
		return
	}
	*dst = append(*dst, Range{Start: start, End: end})
}
