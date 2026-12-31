//go:build !linux

package hsmsproxy

import "testing"

func unreachable(t *testing.T) string {
	t.Helper()
	t.Skip("no address at which a connect is sure to hang")

	return ""
}
