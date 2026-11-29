package tracepack

import (
	"math"

	"github.com/arloliu/go-secs/tracepack/internal/format"
)

// maxFirstRoundWindow bounds WholeReadThreshold, HeadWindow and TailWindow (ReaderOptions.withDefaults):
// half the int range, so that each window's buffer stays addressable where int is 32 bits,
// and so does a whole read, which needs the object within the threshold or within the two windows.
const maxFirstRoundWindow = math.MaxInt / 2

// The functions below are the reader budgets a pack's lengths are held to:
// each is a check Open or a block read makes, and Writer.CheckBudgets repeats it.
// A limit is capped where a length within it would not be addressable where int is 32 bits.

// metadataBudgetErr returns the error Open fails with for pack metadata of n bytes over budget, or nil within it.
func metadataBudgetErr(n uint32, budget int64) error {
	if limit := min(budget, int64(math.MaxInt-format.FileHeaderLen)); int64(n) > limit {
		return wrapf("tracepack: pack metadata at offset %d: %d bytes exceed MaxPackMetadataLen %d: %w",
			format.FileHeaderLen, n, budget, ErrReadLimit)
	}

	return nil
}

// footerLenBudgetErr returns the error a footer of n bytes on disk at offset over budget is reported with, or nil within it:
// Open then reads the pack without it.
func footerLenBudgetErr(offset, n uint64, budget int64) error {
	if n > min(uint64(budget), math.MaxInt) {
		return wrapf("tracepack: footer at offset %d: footer_len %d exceeds MaxFooterLen %d: %w", offset, n, budget, ErrReadLimit)
	}

	return nil
}

// footerDecodedBudgetErr returns the error a footer at offset that decodes to n bytes over budget is reported with,
// or nil within it.
func footerDecodedBudgetErr(offset, n uint64, budget int64) error {
	if n > min(uint64(budget), math.MaxInt) {
		return wrapf("tracepack: footer at offset %d: footer_uncompressed_len %d exceeds MaxFooterLen %d: %w",
			offset, n, budget, ErrReadLimit)
	}

	return nil
}

// blockBudgetErr returns the error a block whose envelope states onDiskLen and uncompressedLen is reported with
// when its body or its decoded body is over budget, or nil within it.
func blockBudgetErr(onDiskLen, uncompressedLen uint32, budget int64) error {
	limit := min(budget, int64(math.MaxInt-format.EnvelopeLen))
	if bodyLen := int64(onDiskLen) - format.EnvelopeLen; bodyLen > limit {
		return wrapf("body_len %d exceeds MaxBlockLen %d: %w", bodyLen, budget, ErrReadLimit)
	}
	if n := int64(uncompressedLen); n > limit {
		return wrapf("uncompressed_len %d exceeds MaxBlockLen %d: %w", n, budget, ErrReadLimit)
	}

	return nil
}
