// Package testpeer has the equipments and clients that the tests of the proxy talk to:
// go-secs connections that record what they receive, and scripted sockets that send what go-secs would not.
package testpeer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/hsmsss"
	"github.com/arloliu/go-secs/v2/logger"
	"github.com/arloliu/go-secs/v2/secs2"
	"github.com/stretchr/testify/require"
)

// Timeout is how long a test waits for something that has to happen.
const Timeout = 15 * time.Second

// Board is a state that a test can wait for.
type Board struct {
	mu      sync.Mutex
	changed chan struct{}
}

// Options change how an [Endpoint] behaves.
type Options struct {
	Silent bool          // it never answers
	Delay  time.Duration // it waits this long before each answer
	Conn   []hsms.ConnOption
	SS     []hsmsss.Option
}

// Endpoint is a go-secs connection that records what it receives, and answers each W message with the same body.
type Endpoint struct {
	hsmsss.Connection
	Addr string // where an equipment listens

	board Board
	got   []string
	ups   int
	downs int
}

// Log records the lines of a logger.
type Log struct {
	board  Board
	lines  []map[string]any
	raw    []byte
	parsed int // the bytes of raw that are in lines
}

// Update changes the state with f and wakes those who wait for it.
func (b *Board) Update(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()

	f()

	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
}

// Read calls f while the state cannot change.
func (b *Board) Read(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()

	f()
}

// Await waits until ok returns true.
func (b *Board) Await(t testing.TB, what string, ok func() bool) {
	t.Helper()

	deadline := time.After(Timeout)

	for {
		b.mu.Lock()
		if ok() {
			b.mu.Unlock()

			return
		}

		if b.changed == nil {
			b.changed = make(chan struct{})
		}
		changed := b.changed
		b.mu.Unlock()

		select {
		case <-changed:
		case <-deadline:
			require.FailNow(t, "it did not happen: "+what)
		}
	}
}

// Equipment starts a passive connection on a free port, and listens there again when its link drops.
func Equipment(t testing.TB, o Options) *Endpoint {
	t.Helper()

	first, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	t.Cleanup(func() { _ = first.Close() })

	var used atomic.Bool

	listen := func(ctx context.Context, network, addr string) (net.Listener, error) {
		if !used.Swap(true) {
			return first, nil
		}

		return new(net.ListenConfig).Listen(ctx, network, addr)
	}

	e := open(t, first.Addr().String(), o, hsmsss.WithPassive(), hsmsss.WithListener(listen))
	e.Addr = first.Addr().String()

	return e
}

// Client connects to the equipment at addr through proxy.
// It returns when the proxy has answered, and a refused client goes on trying.
func Client(t testing.TB, proxy, addr string, settings hsmsss.ProxySettings, o Options) *Endpoint {
	t.Helper()

	return open(t, addr, o, hsmsss.WithProxy(proxy, settings))
}

// ConnectClient is Client with the result of an Open that waits until the connection is Selected.
func ConnectClient(t testing.TB, proxy, addr string, settings hsmsss.ProxySettings, o Options) (*Endpoint, error) {
	t.Helper()

	e := endpoint(t, addr, o, hsmsss.WithProxy(proxy, settings))

	return e, e.Open(t.Context(), hsms.OpenWaitSelected)
}

func open(t testing.TB, addr string, o Options, ss ...hsmsss.Option) *Endpoint {
	t.Helper()

	e := endpoint(t, addr, o, ss...)
	require.NoError(t, e.Open(t.Context(), hsms.OpenBackground))

	return e
}

func endpoint(t testing.TB, addr string, o Options, ss ...hsmsss.Option) *Endpoint {
	t.Helper()

	host, portText, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)

	for _, c := range append([]hsms.ConnOption{hsms.WithSessionID(1), hsms.WithLogger(quiet{})}, o.Conn...) {
		ss = append(ss, hsmsss.WithConnectionOption(c))
	}

	cfg, err := hsmsss.NewConfig(host, port, append(ss, o.SS...)...)
	require.NoError(t, err)

	e := &Endpoint{}
	e.Connection, err = hsmsss.New(cfg)
	require.NoError(t, err)

	e.AddConnStateChangeHandler(func(prev, next hsms.ConnState) {
		e.board.Update(func() {
			if next == hsms.SelectedState {
				e.ups++
			}
			if prev == hsms.SelectedState {
				e.downs++
			}
		})
	})
	e.AddDataMessageHandler(func(m *hsms.DataMessage, ep hsms.SECS2Endpoint) {
		e.board.Update(func() { e.got = append(e.got, Text(m)) })

		if !m.WaitBit() || o.Silent {
			return
		}

		answer := func() { _ = ep.ReplyDataMessage(context.Background(), m, secs2.A(Text(m))) }
		if o.Delay > 0 {
			time.AfterFunc(o.Delay, answer)
		} else {
			answer()
		}
	})
	t.Cleanup(func() { _ = e.Close() })

	return e
}

// Text returns the text in the body of m, or "" if there is none.
func Text(m *hsms.DataMessage) string {
	item, err := m.Item()
	if err != nil {
		return ""
	}

	text, _ := item.ToASCII()

	return text
}

// Event sends an S6F11 with text as its body, waits for the reply if w is set, and returns the text of the reply.
func (e *Endpoint) Event(w bool, text string) (string, error) {
	reply, err := e.SendDataMessage(context.Background(), 6, 11, w, secs2.A(text))
	if err != nil || reply == nil {
		return "", err
	}

	return Text(reply), nil
}

// AsyncEvent is Event on another goroutine; the channel gets its error.
func (e *Endpoint) AsyncEvent(w bool, text string) <-chan error {
	done := make(chan error, 1)

	go func() {
		reply, err := e.Event(w, text)
		if err == nil && w && reply != text {
			err = fmt.Errorf("the reply to %q is %q", text, reply)
		}
		done <- err
	}()

	return done
}

// Got returns the texts received so far.
func (e *Endpoint) Got() []string {
	var got []string

	e.board.Read(func() { got = slices.Clone(e.got) })

	return got
}

// Count returns how often text was received.
func (e *Endpoint) Count(text string) int {
	n := 0

	for _, got := range e.Got() {
		if got == text {
			n++
		}
	}

	return n
}

// Downs returns how often the connection stopped being Selected.
func (e *Endpoint) Downs() int {
	n := 0

	e.board.Read(func() { n = e.downs })

	return n
}

// AwaitUp waits until the connection has been Selected n times in all, and is.
func (e *Endpoint) AwaitUp(t testing.TB, n int) {
	t.Helper()
	e.board.Await(t, fmt.Sprintf("connection selected, time %d", n), func() bool { return e.ups >= n && e.ups > e.downs })
}

// AwaitDown waits until the connection has stopped being Selected n times in all.
func (e *Endpoint) AwaitDown(t testing.TB, n int) {
	t.Helper()
	e.board.Await(t, fmt.Sprintf("connection down, time %d", n), func() bool { return e.downs >= n })
}

// AwaitText waits until text was received n times.
func (e *Endpoint) AwaitText(t testing.TB, text string, n int) {
	t.Helper()
	e.board.Await(t, fmt.Sprintf("%.40q received %d times", text, n), func() bool {
		c := 0
		for _, got := range e.got {
			if got == text {
				c++
			}
		}

		return c >= n
	})
}

// Logger returns a logger whose lines the log records, at every level.
func (l *Log) Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// Write records the output of a JSON handler, which may come in pieces of any size.
func (l *Log) Write(p []byte) (int, error) {
	var err error

	l.board.Update(func() {
		l.raw = append(l.raw, p...)

		for {
			end := bytes.IndexByte(l.raw[l.parsed:], '\n')
			if end < 0 {
				return
			}

			line := map[string]any{}
			err = errors.Join(err, json.Unmarshal(l.raw[l.parsed:l.parsed+end], &line))
			l.lines = append(l.lines, line)
			l.parsed += end + 1
		}
	})

	return len(p), err
}

// Lines returns the lines with the message msg and the given attributes, a list of names and values.
func (l *Log) Lines(msg string, attrs ...string) []map[string]any {
	var found []map[string]any

	l.board.Read(func() { found = l.find(msg, attrs) })

	return found
}

// Await waits until there are n such lines, and returns them.
func (l *Log) Await(t testing.TB, n int, msg string, attrs ...string) []map[string]any {
	t.Helper()

	var found []map[string]any

	l.board.Await(t, fmt.Sprintf("log line %q %v, time %d", msg, attrs, n), func() bool {
		found = l.find(msg, attrs)

		return len(found) >= n
	})

	return found
}

// Raw returns everything that was logged.
func (l *Log) Raw() string {
	var raw string

	l.board.Read(func() { raw = string(l.raw) })

	return raw
}

func (l *Log) find(msg string, attrs []string) []map[string]any {
	var found []map[string]any

	for _, line := range l.lines {
		match := line["msg"] == msg
		for i := 0; i+1 < len(attrs); i += 2 {
			match = match && fmt.Sprint(line[attrs[i]]) == attrs[i+1]
		}

		if match {
			found = append(found, line)
		}
	}

	return found
}

// quiet is a logger that drops everything.
type quiet struct{}

func (quiet) Debug(string, ...any)        {}
func (quiet) Info(string, ...any)         {}
func (quiet) Warn(string, ...any)         {}
func (quiet) Error(string, ...any)        {}
func (quiet) Fatal(string, ...any)        {}
func (quiet) Level() logger.LogLevel      { return logger.ErrorLevel }
func (quiet) SetLevel(logger.LogLevel)    {}
func (q quiet) With(...any) logger.Logger { return q }

// ConfigFile writes the settings of a proxy to a file that the end of the test removes, and returns its path.
func ConfigFile(t testing.TB, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "proxy.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}
