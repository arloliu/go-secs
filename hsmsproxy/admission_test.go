package hsmsproxy

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A request that names no usable target, or that the proxy does not understand, never reaches an equipment.
func TestRequest_Refused(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t, func(cfg *Config) { cfg.RequestTimeout = 300 * time.Millisecond })
	connect := "CONNECT " + equipment.addr + " HTTP/1.1\r\nHost: x\r\n"
	selectReq := "\x00\x00\x00\x0a\xff\xff\x00\x00\x00\x01\x00\x00\x00\x01"

	for _, tt := range []struct {
		name, request string
		status        int
		reason        string
	}{
		{"plain HSMS", selectReq + selectReq, 400, ""},
		{"another method", "GET / HTTP/1.1\r\nHost: x\r\n\r\n", 405, "only CONNECT"},
		{"another method for the target", "POST http://" + equipment.addr + "/ HTTP/1.1\r\nHost: x\r\n\r\n", 405, "only CONNECT"},
		{"another method with a body that never comes", "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n", 405, "only CONNECT"},
		{"OPTIONS for the server, and a CONNECT behind it", "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n" + connect + "\r\n", 405, "only CONNECT"},
		{"HTTP/1.0", "CONNECT " + equipment.addr + " HTTP/1.0\r\n\r\n", 400, "HTTP/1.1"},
		{"HTTP/1.0 with a chunked body that never comes", "CONNECT " + equipment.addr + " HTTP/1.0\r\nTransfer-Encoding: chunked\r\n\r\n", 400, "HTTP/1.1"},
		{"HTTP/1.2", "CONNECT " + equipment.addr + " HTTP/1.2\r\nHost: x\r\n\r\n", 400, "HTTP/1.1"},
		{"HTTP/1.9", "CONNECT " + equipment.addr + " HTTP/1.9\r\nHost: x\r\n\r\n", 400, "HTTP/1.1"},
		{"no port", "CONNECT 127.0.0.1 HTTP/1.1\r\nHost: x\r\n\r\n", 400, "not host:port"},
		{"no host", "CONNECT :5000 HTTP/1.1\r\nHost: 127.0.0.1:5000\r\n\r\n", 400, "not host:port"},
		{"port 0", "CONNECT 127.0.0.1:0 HTTP/1.1\r\nHost: x\r\n\r\n", 400, "no valid port"},
		{"port too large", "CONNECT 127.0.0.1:65536 HTTP/1.1\r\nHost: x\r\n\r\n", 400, "no valid port"},
		{"path", "CONNECT / HTTP/1.1\r\nHost: " + equipment.addr + "\r\n\r\n", 400, "not host:port"},
		{"body that never comes", connect + "Content-Length: 10\r\n\r\n", 400, "no body"},
		{"chunked body that never comes", connect + "Transfer-Encoding: chunked\r\n\r\n", 400, "no body"},
		{"body", connect + "Content-Length: 2\r\n\r\nab", 400, "no body"},
		{"unknown setting", connect + "Hsms-T9: 5s\r\n\r\n", 400, "Hsms-T9: the proxy does not know this setting"},
		{"setting sent twice", connect + "Hsms-T6: 5s\r\nHsms-T6: 6s\r\n\r\n", 400, "Hsms-T6: sent more than once"},
		{"no unit", connect + "Hsms-T6: 5\r\n\r\n", 400, "Hsms-T6: "},
		{"T6 of 0", connect + "Hsms-T6: 0s\r\n\r\n", 400, "Hsms-T6: must be positive"},
		{"negative T8", connect + "Hsms-T8: -1s\r\n\r\n", 400, "Hsms-T8: must be positive"},
		{"negative linktest interval", connect + "Hsms-Linktest-Interval: -1s\r\n\r\n", 400, "Hsms-Linktest-Interval: must not be negative"},
		{"threshold of 0", connect + "Hsms-Linktest-Fail-Threshold: 0\r\n\r\n", 400, "Hsms-Linktest-Fail-Threshold: must be at least 1"},
		{"threshold is no number", connect + "Hsms-Linktest-Fail-Threshold: x\r\n\r\n", 400, "Hsms-Linktest-Fail-Threshold: "},
		{"max client away of 0", connect + "Hsms-Max-Client-Away: 0s\r\n\r\n", 400, "Hsms-Max-Client-Away: must be positive"},
		{"resend is no bool", connect + "Hsms-Resend-Unanswered: maybe\r\n\r\n", 400, "Hsms-Resend-Unanswered: "},
		{"headers too long", connect + "X: " + strings.Repeat("a", 20_000) + "\r\n\r\n", 431, ""},
		{"no request", "", 0, ""},
		{"half a request", "CONNECT " + equipment.addr, 400, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			start := time.Now()
			status, reason := testpeer.Request(t, h.addr, tt.request).Answer(t) // reads until the socket is closed

			assert.Equal(t, tt.status, status, reason)
			assert.Contains(t, reason, tt.reason)
			assert.Less(t, time.Since(start), 5*time.Second)

			if tt.reason != "" {
				assert.Equal(t, 1, strings.Count(reason, "\n"), "the reason is one line")
			}
		})
	}

	t.Cleanup(func() {
		assert.Empty(t, equipment.conns, "a request reached the equipment")
	})
}

// The answer to a HEAD has no body, so only the log has the reason.
func TestRequest_Head(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	client := testpeer.Request(t, h.addr, "HEAD / HTTP/1.1\r\nHost: x\r\n\r\n")
	require.NoError(t, client.SetReadDeadline(time.Now().Add(testpeer.Timeout)))
	answer, err := io.ReadAll(client.Conn) // until the socket is closed
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(answer), "HTTP/1.1 405 "), "%s", answer)
	require.Contains(t, string(answer), "\r\nAllow: CONNECT\r\n")
	require.True(t, strings.HasSuffix(string(answer), "\r\n\r\n"), "%s", answer)
	h.log.Await(t, 1, "client refused", "status", "405")
}

// Port scans and health checks connect and say nothing.
func TestRequest_Probe(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)

	for range 3 {
		probe, err := net.Dial("tcp", h.addr)
		require.NoError(t, err)
		require.NoError(t, probe.Close())
	}

	client := h.connect(equipment.addr)
	client.Select(t)
	require.Len(t, equipment.conns, 1, "only the client's connection")
}

// Every value that a client can send counts before the configuration, and one that it leaves out is that of the configuration.
func TestSettings_With(t *testing.T) {
	t.Parallel()

	file := settings{equipment: DefaultConfig().Equipment, maxClientAway: time.Minute, resendUnanswered: true}

	for _, tt := range []struct {
		name, value string
		change      func(s *settings)
	}{
		{"Hsms-T6", "1m0s", func(s *settings) { s.equipment.T6 = time.Minute }},
		{"Hsms-T8", "1.5s", func(s *settings) { s.equipment.T8 = 1500 * time.Millisecond }},
		{"Hsms-Linktest-Interval", "0s", func(s *settings) { s.equipment.Linktest.Interval = 0 }},
		{"Hsms-Linktest-Fail-Threshold", "7", func(s *settings) { s.equipment.Linktest.FailThreshold = 7 }},
		{"Hsms-Max-Client-Away", "2h0m0s", func(s *settings) { s.maxClientAway = 2 * time.Hour }},
		{"Hsms-Resend-Unanswered", "false", func(s *settings) { s.resendUnanswered = false }},
	} {
		want := file
		tt.change(&want)

		got, err := file.with(http.Header{tt.name: {tt.value}, "User-Agent": {"x"}})
		require.NoError(t, err)
		require.Equal(t, want, got, tt.name)
	}

	got, err := file.with(nil)
	require.NoError(t, err)
	require.Equal(t, file, got)
}

// One equipment has one key, however its address is written.
func TestParseTarget(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"10.0.0.1:5000":          "10.0.0.1:5000",
		"10.0.0.1:05000":         "10.0.0.1:5000",
		"[::ffff:10.0.0.1]:5000": "10.0.0.1:5000",
		"[2001:DB8:0:0::1]:5000": "[2001:db8::1]:5000",
		"Tool-1.Fab.example:80":  "tool-1.fab.example:80",
	} {
		got, err := parseTarget(in)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
}

// The proxy connects only to the networks it is allowed to, and looks at the address that a name leads to.
func TestAllowedTargets(t *testing.T) {
	t.Parallel()

	cfg := testConfig()
	cfg.AllowedTargets = []string{"10.1.0.0/16", "192.168.1.7/32", "2001:db8::/32"}

	p, err := New(cfg, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, p.Close()) })

	for address, allowed := range map[string]bool{
		"10.1.255.255:1":         true,
		"10.2.0.0:1":             false,
		"192.168.1.7:1":          true,
		"192.168.1.8:1":          false,
		"[::ffff:10.1.2.3]:1":    true,
		"[::ffff:10.2.2.3]:1":    false,
		"[2001:db8:1::5]:1":      true,
		"[2001:db9::5]:1":        false,
		"[2001:db8:1::5%eth0]:1": false,
	} {
		err := p.control(t.Context(), "tcp", address, nil)
		if allowed {
			assert.NoError(t, err, address)
		} else {
			assert.ErrorIs(t, err, errNotAllowed, address)
		}
	}
}

func TestAllowedTargets_HostName(t *testing.T) {
	t.Parallel()

	addrs, err := net.DefaultResolver.LookupNetIP(t.Context(), "ip", "localhost")
	if err != nil || len(addrs) == 0 || !addrs[0].Unmap().IsLoopback() {
		t.Skip("localhost is not a loopback address here")
	}

	equipment := newScripted(t, nil)
	_, port, err := net.SplitHostPort(equipment.addr)
	require.NoError(t, err)

	inside := newHarness(t)
	inside.connect("LOCALHOST:" + port).Select(t)
	require.NotNil(t, inside.link("localhost:"+port))

	outside := newHarness(t, func(cfg *Config) { cfg.AllowedTargets = []string{"10.0.0.0/8"} })
	status, reason := testpeer.Connect(t, outside.addr, "localhost:"+port).Answer(t)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, reason, "outside allowedTargets")
	require.Len(t, equipment.conns, 1)
}

// silent starts an equipment that accepts the connection and answers the Select.req only once answer is closed.
func silent(t *testing.T) (equipment *scripted, answer func()) {
	t.Helper()

	gate := make(chan struct{})
	equipment = newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
		if f.SType() == testpeer.SelectReq {
			<-gate
		}

		return false
	})
	answer = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(answer) // before the equipment waits for its goroutines

	return equipment, answer
}

// A client may wait longer than requestTimeout, which is for sending the request and taking the answer.
func TestWaiting_LongerThanRequestTimeout(t *testing.T) {
	t.Parallel()

	const requestTimeout = 100 * time.Millisecond

	equipment, answer := silent(t)
	h := newHarness(t, func(cfg *Config) { cfg.RequestTimeout = requestTimeout })

	client := testpeer.Connect(t, h.addr, equipment.addr)
	receive(t, equipment.conns, "connection to the equipment")
	time.AfterFunc(5*requestTimeout, answer)

	status, reason := client.Answer(t)
	require.Equal(t, http.StatusOK, status, reason)
	client.Select(t)
}

// Only one client waits, the newest, and only one connection to the equipment is made for all of them.
func TestWaiting_NewerClientTakesThePlace(t *testing.T) {
	t.Parallel()

	equipment, answer := silent(t)
	h := newHarness(t)

	older := testpeer.Connect(t, h.addr, equipment.addr)
	receive(t, equipment.conns, "connection to the equipment")
	newer := testpeer.Connect(t, h.addr, equipment.addr)

	status, reason := older.Answer(t)
	require.Equal(t, http.StatusConflict, status)
	require.Contains(t, reason, "a newer client took the waiting place")

	answer()

	status, _ = newer.Answer(t)
	require.Equal(t, http.StatusOK, status)
	newer.Select(t)
	require.Empty(t, equipment.conns, "a second connection to the equipment")
}

// The equipment's Select goes on when the client has given up, and the next client finds the equipment connected.
func TestWaiting_ImpatientClient(t *testing.T) {
	t.Parallel()

	equipment, answer := silent(t)
	h := newHarness(t)

	client := testpeer.Connect(t, h.addr, equipment.addr)
	receive(t, equipment.conns, "connection to the equipment")
	require.NoError(t, client.Close())
	h.eventually("client gone", func() bool {
		gone := false
		h.read(equipment.addr, func(l *link) { gone = l.waiting == nil })

		return gone
	})

	answer()
	h.connect(equipment.addr).Select(t)
	require.Empty(t, equipment.conns, "a second connection to the equipment")
}

// T7 runs on the equipment's side too, and must not end a Select that T6 still allows.
func TestWaiting_SelectAfterDefaultT7(t *testing.T) {
	t.Parallel()

	equipment, answer := silent(t)
	h := newHarness(t)

	client := testpeer.Connect(t, h.addr, equipment.addr, "Hsms-T6: 13s")
	receive(t, equipment.conns, "connection to the equipment")
	time.AfterFunc(10500*time.Millisecond, answer) // the default T7 is 10 seconds

	status, reason := client.Answer(t)
	require.Equal(t, http.StatusOK, status, reason)
}

// A client that is of no use any more gets no message, because one without the W-bit would be lost.
func TestWaiting_UselessClientGetsNoMessage(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		send string // behind the request
		hold string // the point at which the client leaves
	}{
		{"sent something before its 200, and stays", "\x00\x00\x00\x0a\xff\xff\x00\x00\x00\x01\x00\x00\x00\x01", ""},
		{"sent something, and left", "x", atStart},
		{"left before the check of its leg", "", atStart},
		{"left just before its 200", "", atChecked},
		{"left just after its 200", "", atAnswered},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			equipment := newScripted(t, nil)
			h := newHarness(t)
			written := h.hold(atPicked, true)

			var held *gate
			if tt.hold != "" {
				held = h.hold(tt.hold, true)
			}

			client := testpeer.Request(t, h.addr, "CONNECT "+equipment.addr+" HTTP/1.1\r\nHost: x\r\n\r\n"+tt.send)
			peer := receive(t, equipment.conns, "connection to the equipment")

			if held != nil {
				held.wait()
				require.NoError(t, client.Close())
				require.NoError(t, peer.Send(testpeer.NewData(1, 6, 11, 77)))
				held.open()
			} else {
				status, reason := client.Answer(t)
				require.Zero(t, status, reason)
				require.NoError(t, peer.Send(testpeer.NewData(1, 6, 11, 77)))
			}

			h.log.Await(t, 1, "leg ended", "leg", "client")
			select {
			case <-written.reached:
				require.Fail(t, "a message was written to a client that is of no use")
			default:
			}

			next := h.connect(equipment.addr)
			next.Select(t)
			go written.open()
			require.EqualValues(t, 77, next.Next(t, testpeer.Data).ID())
			require.Empty(t, equipment.conns, "the equipment's link was replaced")
		})
	}
}

// The first frame a client reads is always the Select.rsp, although messages wait for it.
func TestReady_SelectRspComesFirst(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)

	client := h.connect(equipment.addr)
	peer := receive(t, equipment.conns, "connection to the equipment")
	client.Select(t)

	for i := range uint32(200) {
		h.disconnect(equipment.addr, client)
		require.NoError(t, peer.Send(testpeer.NewData(1, 6, 11, i)))

		client = h.connect(equipment.addr)
		client.Select(t) // fails if anything comes before the response
		require.Equal(t, i, client.Next(t, testpeer.Data).ID())
	}
}

// A client may send a request right behind its Select.req, before the proxy knows that it is Selected, and gets the reply.
func TestReady_RequestBehindTheSelect(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, func(r *testpeer.Raw, f testpeer.Frame) bool {
		if f.Is(1, 1) {
			_ = r.Send(f.Reply())
		}

		return false
	})
	h := newHarness(t)

	for i := range uint32(200) {
		client := h.connect(equipment.addr)
		require.NoError(t, client.Send(testpeer.NewFrame(testpeer.SelectReq, 1), testpeer.NewData(1, 0x81, 1, i)))
		require.Equal(t, i, client.Next(t, testpeer.Data).ID())
		h.disconnect(equipment.addr, client)
	}

	// The same without the race: this client never selects, so only the message can tell.
	h.connect(equipment.addr)

	var g *leg
	h.read(equipment.addr, func(l *link) {
		g = l.client
		require.False(t, g.ready)
	})
	g.onData(newMessage(t, 1, 3, false, 1000, 0), nil)
	h.read(equipment.addr, func(*link) { require.True(t, g.ready) })
}

// A client that comes while the proxy stops is told so, and touches nothing.
func TestRequest_WhileStopping(t *testing.T) {
	t.Parallel()

	p, err := New(testConfig(), (&testpeer.Log{}).Logger())
	require.NoError(t, err)
	require.NoError(t, p.Close())

	w := httptest.NewRecorder()
	p.handle(w, httptest.NewRequest(http.MethodConnect, "127.0.0.1:5000", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Equal(t, "the proxy stops\n", w.Body.String())
	require.Empty(t, p.links)

	// One that was counted just before the stop gets to the link only now.
	c := newCaller(p.defaults)
	l := p.admit("127.0.0.1:5000", c)
	<-c.done
	require.Equal(t, http.StatusServiceUnavailable, c.refusal.status)
	p.sweep(l)
	require.Empty(t, p.links)
}

// A request that Close does not know of yet finds the proxy stopped, and touches nothing.
func TestRequest_HeldBeforeItCounts(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)
	held := h.hold(atRequest, false)
	testpeer.Connect(t, h.addr, equipment.addr)
	held.wait()
	require.NoError(t, h.Close()) // it does not wait for the request
	refused := h.hold(atRefuse, false)
	held.open()
	refused.wait()
	require.Nil(t, h.link(equipment.addr), "a link was made after the stop")
	refused.open()
	h.log.Await(t, 1, "client refused", "status", "503", "reason", endedByStop)
	require.Empty(t, equipment.conns)
}

// Close waits for a request that it knows of, a refused one included.
func TestRequest_HeldInARefusal(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	held := h.hold(atRefuse, false)
	testpeer.Connect(t, h.addr, "nowhere")
	held.wait()

	stopped := make(chan error, 1)
	go func() { stopped <- h.Close() }()
	h.eventually("stop", h.stopping)
	require.Never(t, func() bool { return len(stopped) > 0 }, 100*time.Millisecond, 10*time.Millisecond, "Close did not wait")
	held.open()
	require.NoError(t, receive(t, stopped, "end of the stop"))
}

// A goroutine that finds a link out of use must not forget it when a client has come meanwhile, nor the link that followed it.
func TestSweep_ComesLate(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		stop bool
	}{{"the client stays", false}, {"the proxy stops", true}} {
		for _, replaced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, link replaced %v", tt.name, replaced), func(t *testing.T) {
				t.Parallel()

				equipment := newScripted(t, answering)
				h := newHarness(t)
				client, peer := h.pair(equipment)
				former := h.link(equipment.addr)

				// The goroutines of both legs come here when the equipment has dropped.
				sweeps := []*gate{h.hold(atSweep, false), h.hold(atSweep, false)}
				require.NoError(t, peer.Close())
				client.Closed(t)
				sweeps[0].wait()
				sweeps[1].wait()

				if replaced {
					sweeps[0].open()
					h.eventually("link forgotten", func() bool { return h.link(equipment.addr) == nil })
				}

				next := h.enter(equipment.addr, 5)
				next.await(t, 5)
				present := h.link(equipment.addr)
				require.Equal(t, replaced, present != former)

				if tt.stop {
					stopped := make(chan error, 1)
					go func() { stopped <- h.Close() }()
					h.eventually("stop", h.stopping)
					sweeps[0].open()
					sweeps[1].open()
					require.NoError(t, receive(t, stopped, "end of the stop"))

					return
				}

				h.sweep(former) // what the two held ones do, but over when it returns
				require.Same(t, present, h.link(equipment.addr), "a link in use was forgotten")
				sweeps[0].open()
				sweeps[1].open()
			})
		}
	}
}

// The live leg to the equipment keeps its settings, and the proxy says once that a client asked for others.
func TestSettings_OfALaterClient(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)

	first := h.connect(equipment.addr, "Hsms-T6: 7s")
	peer := receive(t, equipment.conns, "connection to the equipment")
	first.Select(t)

	inUse := func() (s settings) {
		h.read(equipment.addr, func(l *link) { s = l.equipment.settings })

		return s
	}
	require.Equal(t, 7*time.Second, inUse().equipment.T6)
	h.disconnect(equipment.addr, first)

	// The second client leaves T6 out, so it asks for the value of the configuration.
	second := h.connect(equipment.addr, "Hsms-Max-Client-Away: 1h", "Hsms-Resend-Unanswered: false")
	second.Select(t)
	h.eventually("client ready", h.live(equipment.addr))
	require.Equal(t, 7*time.Second, inUse().equipment.T6)
	require.Equal(t, time.Hour, inUse().maxClientAway)
	require.False(t, inUse().resendUnanswered)
	require.Len(t, h.log.Lines("the client asks for other equipment settings than those in use; they count from the next connection to the equipment on"), 1)

	// They count from the next connection on, and what the last client left out is that of the configuration again.
	require.NoError(t, peer.Close())
	second.Closed(t)
	third := h.connect(equipment.addr)
	third.Select(t)
	h.eventually("client ready", h.live(equipment.addr))
	require.Equal(t, h.defaults, inUse())
	require.Len(t, h.log.Lines("the client asks for other equipment settings than those in use; they count from the next connection to the equipment on"), 1)
}

func TestNetworks(t *testing.T) {
	t.Parallel()

	cfg := Config{AllowedTargets: []string{"10.1.2.3/8", "::/0"}}
	networks, err := cfg.networks()
	require.NoError(t, err)
	require.True(t, networks[0].Contains(netip.MustParseAddr("10.200.0.1")))

	for _, s := range []string{"10.0.0.1", "10.0.0.0/33", "fab.example", "", "::ffff:10.0.0.0/104"} {
		cfg.AllowedTargets = []string{s}
		_, err := cfg.networks()
		require.ErrorContains(t, err, "allowedTargets", s)
	}
}
