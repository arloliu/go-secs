package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsmsss"
	"github.com/stretchr/testify/require"
)

// runMain makes the test binary run main instead of the tests.
const runMain = "HSMSPROXY_TEST_RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) != "" {
		main()

		return
	}

	m.Run()
}

// command prepares the service with the given arguments, and returns what it writes.
func command(t *testing.T, args ...string) (cmd *exec.Cmd, stdout *bytes.Buffer, log *testpeer.Log) {
	t.Helper()

	stdout, log = &bytes.Buffer{}, &testpeer.Log{}
	cmd = exec.CommandContext(t.Context(), os.Args[0], args...) //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), runMain+"=1")
	cmd.Stdout, cmd.Stderr = stdout, log

	return cmd, stdout, log
}

func configFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "proxy.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func exitStatus(t *testing.T, err error) int {
	t.Helper()

	if err == nil {
		return 0
	}

	var exit *exec.ExitError
	require.True(t, errors.As(err, &exit), err)

	return exit.ExitCode()
}

// The service with its default settings, from the start to a signal.
func TestService(t *testing.T) {
	t.Parallel()

	const secret = "never in the log"

	for _, signal := range []os.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()

			cmd, stdout, log := command(t, "-config", configFile(t, "listen: 127.0.0.1:0\nallowedTargets: [127.0.0.1/32]\n"))
			require.NoError(t, cmd.Start())

			address := fmt.Sprint(log.Await(t, 1, "listening")[0]["address"])
			equipment := testpeer.Equipment(t, testpeer.Options{})
			client := testpeer.Client(t, address, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{})
			client.AwaitUp(t, 1)
			require.NoError(t, <-equipment.AsyncEvent(true, secret))

			require.NoError(t, cmd.Process.Signal(signal))
			require.Zero(t, exitStatus(t, cmd.Wait()))
			equipment.AwaitDown(t, 1)

			require.Empty(t, stdout.String())
			require.Len(t, log.Lines("leg ended", "cause", "the proxy stops"), 2)
			require.NotContains(t, log.Raw(), secret)
		})
	}
}

func TestService_DoesNotStart(t *testing.T) {
	t.Parallel()

	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = taken.Close() })

	for name, tt := range map[string]struct{ config, want string }{
		"bad file":     {"allowedTarget: [127.0.0.1/32]\n", "allowedTarget"},
		"port in use":  {"listen: " + taken.Addr().String() + "\nallowedTargets: [127.0.0.1/32]\n", "address already in use"},
		"missing file": {"", "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "missing.yaml")
			if tt.config != "" {
				path = configFile(t, tt.config)
			}

			cmd, stdout, log := command(t, "-config", path)
			require.Equal(t, 1, exitStatus(t, cmd.Run()))
			require.Empty(t, stdout.String())
			require.Contains(t, fmt.Sprint(log.Await(t, 1, "the proxy failed")[0]["error"]), tt.want)
		})
	}

	for name, args := range map[string][]string{
		"no arguments":   nil,
		"extra argument": {"-config", "x", "y"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var stderr bytes.Buffer

			cmd, _, _ := command(t, args...)
			cmd.Stderr = &stderr
			require.Equal(t, 2, exitStatus(t, cmd.Run()))
			require.Contains(t, stderr.String(), "-config")
		})
	}
}
