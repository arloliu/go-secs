package hsmsproxy

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pipeListener hands out in-memory connections, which have no buffer: a write waits until the other side reads.
type pipeListener struct {
	conns  chan net.Conn
	once   sync.Once
	closed chan struct{}
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })

	return nil
}

func (*pipeListener) Addr() net.Addr { return &net.IPAddr{} }

// connect sends a request and reads nothing.
func (l *pipeListener) connect(t *testing.T, request string) {
	t.Helper()

	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	l.conns <- server
	_, err := io.WriteString(client, request)
	require.NoError(t, err)
}

// resources returns the number of goroutines and of open files.
func resources() (goroutines, files int) {
	if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
		files = len(entries)
	}

	return runtime.NumGoroutine(), files
}

// A stop at any moment ends quickly and leaves no goroutine and no socket.
// These tests count the ones of the whole process, so they do not run beside others.
//
//nolint:paralleltest // see above
func TestStop_LeavesNothing(t *testing.T) {
	big := make([]byte, 15<<20) // more than the buffers of both sockets take

	for _, tt := range []struct {
		name string
		do   func(t *testing.T, h *harness)
	}{
		{"nothing happened", func(*testing.T, *harness) {}},
		{"half a request", func(t *testing.T, h *harness) {
			testpeer.Request(t, h.addr, "CONNECT ")
		}},
		{"after refusals", func(t *testing.T, h *harness) {
			for range 20 {
				status, _ := testpeer.Connect(t, h.addr, "127.0.0.2:5000").Answer(t)
				require.Equal(t, http.StatusForbidden, status)
			}
		}},
		{"during a Select", func(t *testing.T, h *harness) {
			equipment, _ := silent(t)
			client := testpeer.Connect(t, h.addr, equipment.addr)
			receive(t, equipment.conns, "connection to the equipment")
			t.Cleanup(func() {
				status, reason := client.Answer(t)
				assert.Contains(t, []int{0, http.StatusServiceUnavailable}, status, reason) // the stop may close the socket first
			})
		}},
		{"both legs up", func(t *testing.T, h *harness) {
			h.pair(newScripted(t, nil))
		}},
		{"client away", func(t *testing.T, h *harness) {
			equipment := newScripted(t, nil)
			client, _ := h.pair(equipment)
			h.disconnect(equipment.addr, client)
		}},
		{"write to the client blocked", func(t *testing.T, h *harness) {
			equipment := newScripted(t, nil)
			_, peer := h.pair(equipment)
			held := h.hold(atPicked, true)
			require.NoError(t, peer.Send(event(1, big...)))
			held.wait()
			held.open()
		}},
		{"write to the equipment blocked", func(t *testing.T, h *harness) {
			block := make(chan struct{})
			equipment := newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
				if f.SType() == testpeer.Data {
					<-block
				}

				return false
			})
			t.Cleanup(func() { close(block) })
			client, _ := h.pair(equipment)
			require.NoError(t, client.Send(event(1), event(2, big...)))
			h.eventually("second message written", func() bool {
				n := 0
				h.read(equipment.addr, func(l *link) { n = l.equipment.out.Len() })

				return n == 1
			})
		}},
		{"equipment leg ended between the check and the open", func(t *testing.T, h *harness) {
			equipment := newScripted(t, nil)
			held := h.hold(atChecked, false)
			client := testpeer.Connect(t, h.addr, equipment.addr)
			held.wait()
			h.endLeg(equipment.addr, false)
			<-time.After(20 * time.Millisecond) // a close that did not wait for the open would come now
			held.open()
			status, _ := client.Answer(t)
			require.Equal(t, http.StatusBadGateway, status)
		}},
		{"client leg ended between the check and the open", func(t *testing.T, h *harness) {
			equipment := newScripted(t, nil)
			held := h.hold(atAnswered, true)
			client := h.connect(equipment.addr)
			held.wait()
			h.endLeg(equipment.addr, true)
			<-time.After(20 * time.Millisecond) // as above
			held.open()
			client.Closed(t)
		}},
		{"100 restarts", func(t *testing.T, h *harness) {
			equipment := newScripted(t, answering)
			for i := range uint32(100) {
				p := h.enter(equipment.addr, i)
				p.await(t, i)
				h.disconnect(equipment.addr, p.raw)
			}
			require.Len(t, equipment.conns, 1)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			goroutines, files := resources()

			t.Run("run", func(t *testing.T) {
				h := newHarness(t)
				tt.do(t, h)
				start := time.Now()
				require.NoError(t, h.Close())
				require.Less(t, time.Since(start), 3*time.Second)

				// Every leg has its line when the stop returns.
				for _, line := range h.log.Lines("leg ended") {
					require.NotEmpty(t, line["cause"])
				}
				require.LessOrEqual(t, len(h.log.Lines("leg up")), len(h.log.Lines("leg ended")))
			})

			// Not with Eventually, which runs a goroutine of its own.
			g, f := resources()
			for start := time.Now(); (g > goroutines || f > files) && time.Since(start) < 5*time.Second; g, f = resources() {
				<-time.After(10 * time.Millisecond)
			}
			require.LessOrEqual(t, g, goroutines, "goroutines are left")
			require.LessOrEqual(t, f, files, "sockets are left")
		})
	}
}

// A client that does not take its 200 holds up a stop, and the end of its leg, for requestTimeout at most.
func TestStop_WhileThe200IsBlocked(t *testing.T) {
	t.Parallel()

	const requestTimeout = 500 * time.Millisecond

	run := func(t *testing.T) (*harness, *scripted) {
		t.Helper()

		equipment := newScripted(t, nil)
		ln := newPipeListener()
		h := newHarnessOn(t, ln, func(cfg *Config) { cfg.RequestTimeout = requestTimeout })
		checked := h.hold(atChecked, true)
		answered := h.hold(atAnswered, true)
		ln.connect(t, "CONNECT "+equipment.addr+" HTTP/1.1\r\nHost: x\r\n\r\n")
		checked.wait()
		checked.open()
		answered.open() // it is not reached, because the write fails

		return h, equipment
	}

	t.Run("the proxy stops", func(t *testing.T) {
		t.Parallel()

		h, _ := run(t)
		start := time.Now()
		require.NoError(t, h.Close())
		require.Less(t, time.Since(start), requestTimeout+time.Second)
	})

	t.Run("the equipment drops", func(t *testing.T) {
		t.Parallel()

		h, equipment := run(t)
		start := time.Now()
		require.NoError(t, receive(t, equipment.up, "connection to the equipment").Close())
		h.log.Await(t, 1, "leg ended", "leg", "client", "cause", "the connection to the equipment has ended")
		require.Less(t, time.Since(start), requestTimeout+time.Second)
	})

	t.Run("nothing else happens", func(t *testing.T) {
		t.Parallel()

		h, equipment := run(t)
		h.log.Await(t, 1, "leg ended", "leg", "client")
		require.Empty(t, h.log.Lines("leg ended", "leg", "equipment"))
		h.read(equipment.addr, func(l *link) { require.True(t, l.equipment.ready) })
	})
}

// A client that waits is told about the stop, if its socket stays open long enough.
func TestStop_WhileAClientWaits(t *testing.T) {
	t.Parallel()

	equipment, _ := silent(t)
	h := newHarness(t)
	client := testpeer.Connect(t, h.addr, equipment.addr)
	receive(t, equipment.conns, "connection to the equipment")
	h.link(equipment.addr).stop() // what Close does first, without closing the sockets of the server
	status, reason := client.Answer(t)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Equal(t, "the proxy stops\n", reason)
}

// A refusal that nobody reads holds up a stop for requestTimeout at most, and usually not at all.
func TestStop_DuringARefusal(t *testing.T) {
	t.Parallel()

	ln := newPipeListener()
	h := newHarnessOn(t, ln, func(cfg *Config) { cfg.RequestTimeout = 5 * time.Second })
	ln.connect(t, "CONNECT nowhere HTTP/1.1\r\nHost: x\r\n\r\n")
	h.log.Await(t, 1, "client refused", "status", "400")
	start := time.Now()
	require.NoError(t, h.Close())
	require.Less(t, time.Since(start), 2*time.Second)
}

// A dial that hangs ends with the stop, not with its timeout.
func TestStop_DuringADial(t *testing.T) {
	t.Parallel()

	target := unreachable(t)
	h := newHarness(t, func(cfg *Config) { cfg.Equipment.ConnectTimeout = time.Minute })
	client := testpeer.Connect(t, h.addr, target)
	h.eventually("dial under way", func() bool {
		dialing := false
		if h.link(target) != nil {
			h.read(target, func(l *link) { dialing = l.dialing })
		}

		return dialing
	})
	start := time.Now()
	require.NoError(t, h.Close())
	require.Less(t, time.Since(start), 5*time.Second)

	status, _ := client.Answer(t)
	require.Contains(t, []int{0, http.StatusServiceUnavailable}, status)
}

// A dial that hangs ends with connectTimeout, and the client learns why it is refused.
func TestDial_Timeout(t *testing.T) {
	t.Parallel()

	target := unreachable(t)
	h := newHarness(t, func(cfg *Config) { cfg.Equipment.ConnectTimeout = 200 * time.Millisecond })
	start := time.Now()
	status, reason := testpeer.Connect(t, h.addr, target).Answer(t)
	require.Equal(t, http.StatusBadGateway, status)
	require.Contains(t, reason, "timeout")
	require.Less(t, time.Since(start), 5*time.Second)
	h.eventually("link forgotten", func() bool { return h.link(target) == nil })
}

// The last line of a leg says why it ended, whoever ended it.
func TestLog_Cause(t *testing.T) {
	t.Parallel()

	const secret = "never in the log"

	// Each case ends a leg of a link that is up, and returns the leg and the cause that its line must have.
	for _, tt := range []struct {
		name, leg, cause, also string // also: the cause of the client's leg if the equipment's has ended
		do                     func(t *testing.T, h *harness, client, peer *testpeer.Raw)
	}{
		{"client sends a Separate", "client", hsms.CausePeerSeparate.String(), "", func(t *testing.T, _ *harness, client, _ *testpeer.Raw) {
			t.Helper()
			require.NoError(t, client.Send(testpeer.NewFrame(testpeer.SeparateReq, 9)))
		}},
		{"client closes its socket", "client", hsms.CauseIOError.String(), "", func(t *testing.T, _ *harness, client, _ *testpeer.Raw) {
			t.Helper()
			require.NoError(t, client.Close())
		}},
		{"equipment sends a Separate", "equipment", hsms.CausePeerSeparate.String(), endedByEquipment, func(t *testing.T, _ *harness, _, peer *testpeer.Raw) {
			t.Helper()
			require.NoError(t, peer.Send(testpeer.NewFrame(testpeer.SeparateReq, 9)))
		}},
		{"equipment closes its socket", "equipment", hsms.CauseIOError.String(), endedByEquipment, func(t *testing.T, _ *harness, _, peer *testpeer.Raw) {
			t.Helper()
			require.NoError(t, peer.Close())
		}},
		{"stop", "equipment", endedByStop, endedByStop, func(t *testing.T, h *harness, _, _ *testpeer.Raw) {
			t.Helper()
			require.NoError(t, h.Close())
			require.Len(t, h.log.Lines("leg ended"), 2, "both lines are there when the stop returns")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			equipment := newScripted(t, nil)
			h := newHarness(t)
			client, peer := h.pair(equipment)
			reject := testpeer.NewFrame(testpeer.RejectReq, 1)
			reject[3] = 4
			require.NoError(t, peer.Send(reject, event(1, []byte(secret)...)))
			require.Equal(t, event(1, []byte(secret)...), client.Next(t, testpeer.Data))
			h.log.Await(t, 2, "leg up")
			tt.do(t, h, client, peer)

			line := h.log.Await(t, 1, "leg ended", "leg", tt.leg)[0]
			require.Contains(t, line["cause"], tt.cause)
			require.Equal(t, equipment.addr, line["target"])
			require.Regexp(t, `^[0-9.]+m?s$`, line["duration"])

			if tt.leg == "client" {
				require.Equal(t, "INFO", line["level"])
			} else {
				require.Equal(t, "WARN", line["level"], "the event that has no answer is lost")
				require.EqualValues(t, 1, line["rejects_received"])
				require.EqualValues(t, 0, line["rejects_sent"])
				h.log.Await(t, 1, "leg ended", "leg", "client", "cause", tt.also)
			}

			require.Len(t, h.log.Lines("leg up", "leg", "client", "target", equipment.addr), 1)
			require.Len(t, h.log.Lines("leg up", "leg", "equipment", "target", equipment.addr), 1)
			require.NotContains(t, h.log.Raw(), secret)
		})
	}

	// The equipment never accepts the Select; the client is told, and so is the log.
	for _, tt := range []struct {
		name, cause string
		on          func(r *testpeer.Raw, f testpeer.Frame) bool
	}{
		{"Select refused", hsms.CauseSelectRejected.String(), func(r *testpeer.Raw, f testpeer.Frame) bool {
			rsp := f.Response()
			rsp[3] = 1
			_ = r.Send(rsp)

			return true
		}},
		{"Select not answered", hsms.CauseT6Timeout.String(), func(*testpeer.Raw, testpeer.Frame) bool { return true }},
		{"closed instead of an answer", hsms.CauseIOError.String(), func(r *testpeer.Raw, _ testpeer.Frame) bool {
			_ = r.Close()

			return true
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			equipment := newScripted(t, tt.on)
			h := newHarness(t, func(cfg *Config) { cfg.Equipment.T6 = 100 * time.Millisecond })
			status, reason := testpeer.Connect(t, h.addr, equipment.addr).Answer(t)
			require.Equal(t, http.StatusBadGateway, status)
			require.Contains(t, reason, tt.cause)
			require.Contains(t, h.log.Await(t, 1, "leg ended", "leg", "equipment")[0]["cause"], tt.cause)
			refused := h.log.Lines("client refused", "target", equipment.addr, "status", "502")
			require.Len(t, refused, 1)
			require.Contains(t, refused[0]["reason"], tt.cause)
			require.NotEmpty(t, refused[0]["client"])
		})
	}
}

// A leg that ended before its connection was opened has nothing to close, which is no fault.
func TestLog_EndedBeforeTheOpen(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)
	held := h.hold(atStart, false)
	client := testpeer.Connect(t, h.addr, equipment.addr)
	held.wait()
	h.endLeg(equipment.addr, false)
	held.open()
	status, _ := client.Answer(t)
	require.Equal(t, http.StatusBadGateway, status)
	h.log.Await(t, 1, "leg ended", "leg", "equipment")
	require.Empty(t, h.log.Lines("closing the connection failed"))
	require.Empty(t, h.log.Lines("closing the connection took too long"))
}

// A dial that fails has a line of its own.
func TestLog_DialFailed(t *testing.T) {
	t.Parallel()

	const target = "127.0.0.1:1" // nothing listens there

	h := newHarness(t)
	status, _ := testpeer.Connect(t, h.addr, target).Answer(t)
	require.Equal(t, http.StatusBadGateway, status)
	h.log.Await(t, 1, "dial failed", "target", target)
	h.eventually("link forgotten", func() bool { return h.link(target) == nil })
}

var errListener = errors.New("no more connections")

// brokenListener fails after its first connection.
type brokenListener struct {
	net.Listener
	accepted bool
}

func (l *brokenListener) Accept() (net.Conn, error) {
	if l.accepted {
		return nil, errListener
	}
	l.accepted = true

	return l.Listener.Accept()
}

// If the listener fails, Serve says so, and the connections stay up until Close.
func TestServe_ListenerFails(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	p, err := New(testConfig(), (&testpeer.Log{}).Logger())
	require.NoError(t, err)

	served := make(chan error, 1)
	go func() { served <- p.Serve(&brokenListener{Listener: ln}) }()

	equipment := newScripted(t, answering)
	client := testpeer.Connect(t, ln.Addr().String(), equipment.addr)
	require.ErrorIs(t, receive(t, served, "end of Serve"), errListener)
	_, err = ln.Accept()
	require.ErrorIs(t, err, net.ErrClosed, "Serve has to close its listener")

	status, _ := client.Answer(t)
	require.Equal(t, http.StatusOK, status)
	client.Select(t)
	require.NoError(t, client.Send(request(5)))
	require.EqualValues(t, 5, client.Next(t, testpeer.Data).ID())

	require.NoError(t, p.Close())
	client.Closed(t)
}
