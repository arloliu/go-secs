package hsmsproxy

import (
	"context"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// established reports whether neither side has closed the connection.
// It asks the kernel, because the goroutine that reads the connection may not have come to its end yet.
func established(t *testing.T, conn net.Conn) bool {
	t.Helper()

	const tcpEstablished = 1

	tcp, ok := conn.(*net.TCPConn)
	require.True(t, ok)
	raw, err := tcp.SyscallConn()
	require.NoError(t, err)

	state := 0
	if raw.Control(func(fd uintptr) {
		// The state is the first byte of the answer, which is cut to the size of an int32.
		state, err = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_INFO) //nolint:gosec // a file descriptor is small
		state &= 0xff
	}) != nil {
		return false // this side has closed it
	}
	require.NoError(t, err)

	return state == tcpEstablished
}

// unreachable returns an address on this machine at which a TCP connect hangs:
// a listener that accepts nothing, and whose queue of new connections is full.
func unreachable(t *testing.T) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	tcp, ok := ln.(*net.TCPListener)
	require.True(t, ok)
	raw, err := tcp.SyscallConn()
	require.NoError(t, err)
	require.NoError(t, raw.Control(func(fd uintptr) { err = syscall.Listen(int(fd), 0) })) //nolint:gosec // a file descriptor is small
	require.NoError(t, err)

	for range 10 {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		conn, err := new(net.Dialer).DialContext(ctx, "tcp", ln.Addr().String())
		cancel()
		if err != nil {
			return ln.Addr().String()
		}
		t.Cleanup(func() { _ = conn.Close() })
	}

	require.FailNow(t, "the queue does not fill up")

	return ""
}
