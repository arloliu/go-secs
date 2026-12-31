//go:build !linux

package hsmsproxy

import (
	"net"
	"testing"
)

// established cannot tell here.
func established(*testing.T, net.Conn) bool { return false }

func unreachable(t *testing.T) string {
	t.Helper()
	t.Skip("no address at which a connect is sure to hang")

	return ""
}
