package hsmsss

// proxy_test.go covers WithProxy: the request on the wire, every kind of answer, and a real connection
// that reaches a real passive endpoint through a net/http server that tunnels CONNECT requests.
// net/http is used by the tests only; proxy.go speaks the few lines of HTTP itself.

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/secs2"
	"github.com/stretchr/testify/require"
)

const (
	proxyTestTimeout = 10 * time.Second
	proxyTestAddr    = "proxy.example:7000"
	proxyTestRefusal = "another client is live on this target"
)

// readConnect returns the bytes of a CONNECT request, up to and including its empty line.
func readConnect(conn net.Conn) string {
	var request []byte
	b := make([]byte, 1)
	for !strings.HasSuffix(string(request), "\r\n\r\n") {
		if _, err := conn.Read(b); err != nil {
			break
		}
		request = append(request, b...)
	}

	return string(request)
}

// scriptedProxy is a dialer whose peer reads the CONNECT and then runs script.
// The peer is closed when script returns.
func scriptedProxy(script func(peer net.Conn, request string)) DialFunc {
	return func(context.Context, string, string) (net.Conn, error) {
		client, peer := net.Pipe()
		go func() {
			defer func() { _ = peer.Close() }()
			script(peer, readConnect(peer))
		}()

		return client, nil
	}
}

// awaitSignal fails the test unless ch is closed or delivers in time.
func awaitSignal[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(proxyTestTimeout):
		require.FailNow(t, "timeout waiting for "+what)
		panic("unreachable")
	}
}

func TestWithProxy_Request(t *testing.T) {
	t.Parallel()

	const line = "CONNECT 10.0.0.1:5000 HTTP/1.1\r\nHost: 10.0.0.1:5000\r\n"

	tests := []struct {
		name     string
		host     string
		settings ProxySettings
		want     string
	}{
		{"no settings", "10.0.0.1", ProxySettings{}, line + "\r\n"},
		{
			"all settings", "10.0.0.1",
			ProxySettings{
				T6:                    new(6 * time.Second),
				T8:                    new(1500 * time.Millisecond),
				LinktestInterval:      new(time.Minute),
				LinktestFailThreshold: new(2),
				MaxClientAway:         new(40 * time.Second),
				ResendUnanswered:      new(true),
			},
			line + "Hsms-T6: 6s\r\nHsms-T8: 1.5s\r\nHsms-Linktest-Interval: 1m0s\r\nHsms-Max-Client-Away: 40s\r\n" +
				"Hsms-Linktest-Fail-Threshold: 2\r\nHsms-Resend-Unanswered: true\r\n\r\n",
		},
		{
			// A zero value that was set is a wish of the client, not a missing setting.
			"zero values", "10.0.0.1",
			ProxySettings{LinktestInterval: new(time.Duration(0)), ResendUnanswered: new(false)},
			line + "Hsms-Linktest-Interval: 0s\r\nHsms-Resend-Unanswered: false\r\n\r\n",
		},
		{"IPv6", "[2001:db8::1]", ProxySettings{}, "CONNECT [2001:db8::1]:5000 HTTP/1.1\r\nHost: [2001:db8::1]:5000\r\n\r\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			requests := make(chan string, 1)
			cfg, err := NewConfig(tt.host, 5000,
				WithProxy(proxyTestAddr, tt.settings),
				WithDialer(scriptedProxy(func(peer net.Conn, request string) {
					requests <- request
					_, _ = io.WriteString(peer, "HTTP/1.1 200 OK\r\n\r\n")
				})),
			)
			require.NoError(t, err)

			// Start dials with the same address as without a proxy, so the test goes through it.
			tr := newTransport(cfg)
			require.NoError(t, tr.Start(t.Context(), newMockRT()))
			t.Cleanup(func() { _ = tr.Stop(context.Background()) })

			require.Equal(t, tt.want, awaitSignal(t, requests, "the CONNECT"))
		})
	}
}

func TestWithProxy_Answers(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", maxProxyAnswer)

	tests := []struct {
		name   string
		answer string
		want   []string // parts of the error; none means the socket is handed over
	}{
		{"accepted", "HTTP/1.1 200 OK\r\n\r\n", nil},
		{"accepted, no phrase", "HTTP/1.1 200\r\n\r\n", nil},
		{"accepted, with headers, HTTP/1.0", "HTTP/1.0 200 Connection established\r\nVia: x\r\n\r\n", nil},
		{
			"refused with a reason", "HTTP/1.1 409 Conflict\r\nContent-Length: 38\r\n\r\n" + proxyTestRefusal + "\n",
			[]string{"409 Conflict", proxyTestRefusal},
		},
		{
			"refused with several lines", "HTTP/1.1 403 Forbidden\r\nContent-Length: 14\r\n\r\nfirst\nsecond\r\n",
			[]string{"403 Forbidden", `"first"`},
		},
		{
			// The socket stays open, so a wait for the rest of the body would never end.
			"refused with an unfinished reason", "HTTP/1.1 403 Forbidden\r\nContent-Length: 5\r\n\r\nshort",
			[]string{"403 Forbidden", `"short"`},
		},
		{
			"refused without a body", "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n",
			[]string{"503 Service Unavailable"},
		},
		{
			"refused with a body of unknown length", "HTTP/1.1 502 Bad Gateway\r\n\r\nthe dial failed\nmore",
			[]string{"502 Bad Gateway", `"the dial failed"`},
		},
		{
			"refused with a chunked body", "HTTP/1.1 405 Method Not Allowed\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nwhy\r\n",
			[]string{`refused with "405 Method Not Allowed"`},
		},
		{"redirect", "HTTP/1.1 302 Found\r\nLocation: x\r\n\r\n", []string{"302 Found"}},
		{"another success status", "HTTP/1.1 204 No Content\r\n\r\n", []string{"204 No Content"}},
		{"status of four digits", "HTTP/1.1 2000 OK\r\n\r\n", []string{"2000 OK"}},
		{"no status", "HTTP/1.1\r\n\r\n", []string{"refused"}},
		{"another protocol", "SSH-2.0-OpenSSH_9.6\r\n", []string{"not HTTP/1", "SSH-2.0"}},
		{"another HTTP version", "HTTP/2 200 OK\r\n\r\n", []string{"not HTTP/1"}},
		{"malformed header", "HTTP/1.1 200 OK\r\nno colon\r\n\r\n", []string{"read the answer", "malformed"}},
		{"long status line", "HTTP/1.1 200 " + long, []string{"longer than 8192 bytes"}},
		{"long header", "HTTP/1.1 200 OK\r\nX: " + long, []string{"longer than 8192 bytes"}},
		{"data behind the 200", "HTTP/1.1 200 OK\r\n\r\nxyz", []string{"3 unexpected bytes"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// The peer keeps its side open, so only the client can end the socket.
			closed := make(chan struct{})
			cfg, err := NewConfig("10.0.0.1", 5000,
				WithProxy(proxyTestAddr, ProxySettings{}),
				WithDialer(scriptedProxy(func(peer net.Conn, _ string) {
					_, _ = io.WriteString(peer, tt.answer)
					_, _ = io.Copy(io.Discard, peer)
					close(closed)
				})),
			)
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(t.Context(), proxyTestTimeout)
			defer cancel()

			conn, err := cfg.dialPeer(ctx, "10.0.0.1:5000")
			if tt.want == nil {
				require.NoError(t, err)
				require.NoError(t, conn.Close())

				return
			}

			require.Nil(t, conn)
			for _, part := range append(tt.want, "proxy "+proxyTestAddr) {
				require.ErrorContains(t, err, part)
			}
			require.NotErrorIs(t, err, context.DeadlineExceeded, "the answer must be judged without waiting for more")
			require.NotContains(t, err.Error(), `: "3"`, "the size of a chunk is not a reason")
			awaitSignal(t, closed, "the client to close the refused socket")
		})
	}
}

// TestWithProxy_AnswerCutOff covers a proxy that closes the socket before its answer is complete.
func TestWithProxy_AnswerCutOff(t *testing.T) {
	t.Parallel()

	for _, answer := range []string{"", "HTTP/1.1 20", "HTTP/1.1 200 OK\r\n", "HTTP/1.1 200 OK\r\nVia: x\r\n"} {
		cfg, err := NewConfig("10.0.0.1", 5000,
			WithProxy(proxyTestAddr, ProxySettings{}),
			WithDialer(scriptedProxy(func(peer net.Conn, _ string) { _, _ = io.WriteString(peer, answer) })),
		)
		require.NoError(t, err)

		_, err = cfg.dialPeer(t.Context(), "10.0.0.1:5000")
		require.Error(t, err, "answer %q", answer)
	}
}

// TestWithProxy_RefusedByServer covers an answer that net/http gives by itself, before any handler runs.
// It has no Content-Length and no line end, so the reason ends with the socket.
func TestWithProxy_RefusedByServer(t *testing.T) {
	t.Parallel()

	p := newTunnelProxy(t)
	cfg, err := NewConfig("10.0.0.1", 5000, WithProxy(p.addr, ProxySettings{}))
	require.NoError(t, err)

	_, err = cfg.dialPeer(t.Context(), "[10.0.0.1:5000")
	require.ErrorContains(t, err, `refused with "400 Bad Request": "400 Bad Request`)
	require.Empty(t, p.requests)
}

// TestWithProxy_SlowAnswer covers an answer that arrives byte by byte.
func TestWithProxy_SlowAnswer(t *testing.T) {
	t.Parallel()

	cfg, err := NewConfig("10.0.0.1", 5000,
		WithProxy(proxyTestAddr, ProxySettings{}),
		WithDialer(scriptedProxy(func(peer net.Conn, _ string) {
			for _, b := range []byte("HTTP/1.1 200 OK\r\nVia: x\r\n\r\nHSMS") {
				_, _ = peer.Write([]byte{b})
			}
		})),
	)
	require.NoError(t, err)

	conn, err := cfg.dialPeer(t.Context(), "10.0.0.1:5000")
	require.NoError(t, err)

	// What comes after the empty line belongs to the connection.
	rest, err := io.ReadAll(conn)
	require.NoError(t, err)
	require.Equal(t, "HSMS", string(rest))
	require.NoError(t, conn.Close())
}

func TestWithProxy_InvalidConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		addr     string
		settings ProxySettings
		want     string
	}{
		{"empty address", "", ProxySettings{}, "host:port"},
		{"address without a port", "proxy.example", ProxySettings{}, "host:port"},
		{"address with an empty port", "proxy.example:", ProxySettings{}, "host:port"},
		{"IPv6 address without brackets", "2001:db8::1:7000", ProxySettings{}, "host:port"},
		{"T6 of zero", proxyTestAddr, ProxySettings{T6: new(time.Duration(0))}, "T6"},
		{"negative T8", proxyTestAddr, ProxySettings{T8: new(-time.Second)}, "T8"},
		{"negative linktest interval", proxyTestAddr, ProxySettings{LinktestInterval: new(-time.Second)}, "LinktestInterval"},
		{"linktest threshold of zero", proxyTestAddr, ProxySettings{LinktestFailThreshold: new(0)}, "LinktestFailThreshold"},
		{"no time for an absent client", proxyTestAddr, ProxySettings{MaxClientAway: new(time.Duration(0))}, "MaxClientAway"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := NewConfig("10.0.0.1", 5000, WithProxy(tt.addr, tt.settings))
			require.ErrorContains(t, err, "WithProxy: ")
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// TestWithProxy_InvalidHost checks that the host of the equipment cannot add header lines to the request.
func TestWithProxy_InvalidHost(t *testing.T) {
	t.Parallel()

	for _, host := range []string{"", "10.0.0.1 HTTP/1.1\r\nHsms-T6: 1s\r\n", "10.0.0.1 ", "\t", "10.0.0.1\x7f"} {
		_, err := NewConfig(host, 5000, WithProxy(proxyTestAddr, ProxySettings{}))
		require.ErrorContains(t, err, "WithProxy: invalid host")

		_, err = NewConfig(host, 5000)
		require.NoError(t, err, "without a proxy the host is the dialer's matter")
	}

	for _, host := range []string{"10.0.0.1", "tool-1.example", "2001:db8::1", "fe80::1%eth0"} {
		_, err := NewConfig(host, 5000, WithProxy(proxyTestAddr, ProxySettings{}))
		require.NoError(t, err)
	}
}

func TestWithProxy_OptionOrder(t *testing.T) {
	t.Parallel()

	var dialed atomic.Pointer[string]
	dialer := WithDialer(func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed.Store(&addr)

		return nil, errors.New("not dialed")
	})
	proxy := WithProxy(proxyTestAddr, ProxySettings{})

	for _, opts := range [][]Option{{dialer, proxy}, {proxy, dialer}} {
		cfg, err := NewConfig("10.0.0.1", 5000, opts...)
		require.NoError(t, err)

		dialed.Store(nil)
		_, err = cfg.dialPeer(t.Context(), "10.0.0.1:5000")
		require.ErrorContains(t, err, "not dialed")
		require.Equal(t, proxyTestAddr, *dialed.Load())
	}

	for _, opts := range [][]Option{{proxy, WithPassive()}, {WithPassive(), proxy}, {WithActive(), proxy, WithPassive()}} {
		_, err := NewConfig("10.0.0.1", 5000, opts...)
		require.ErrorContains(t, err, "only an active connection can use a proxy")
	}

	for _, opts := range [][]Option{{proxy, WithActive()}, {WithActive(), proxy}, {WithPassive(), proxy, WithActive()}} {
		cfg, err := NewConfig("10.0.0.1", 5000, opts...)
		require.NoError(t, err)

		require.Error(t, cfg.ApplyOptions(WithPassive()), "a later change of the role is checked too")
		require.True(t, cfg.Active())
	}
}

// tunnelProxy is a net/http server that tunnels each CONNECT to its target, or handles it with instead when that is set.
type tunnelProxy struct {
	addr     string
	requests chan *http.Request // every CONNECT, before it is handled
	left     chan struct{}      // one value for each client that left while hang kept it waiting
	instead  atomic.Pointer[http.HandlerFunc]

	mu    sync.Mutex
	conns []net.Conn // the sockets of the open tunnels
}

func newTunnelProxy(t *testing.T) *tunnelProxy {
	t.Helper()

	p := &tunnelProxy{requests: make(chan *http.Request, 1024), left: make(chan struct{}, 1024)}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p.addr = ln.Addr().String()

	srv := &http.Server{Handler: p, ReadHeaderTimeout: proxyTestTimeout}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		p.cut()
	})

	return p
}

func (p *tunnelProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.requests <- r

	if h := p.instead.Load(); h != nil {
		(*h)(w, r)

		return
	}

	equipment, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	client, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = equipment.Close()

		return
	}

	p.mu.Lock()
	p.conns = append(p.conns, client, equipment)
	p.mu.Unlock()

	_, _ = io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")

	go tunnel(client, equipment)
	go tunnel(equipment, client)
}

// answer makes the proxy handle later requests with h; nil makes it tunnel again.
func (p *tunnelProxy) answer(h http.HandlerFunc) {
	if h == nil {
		p.instead.Store(nil)

		return
	}

	p.instead.Store(&h)
}

// hang keeps a client waiting until it leaves, as a proxy does whose equipment does not answer.
func (p *tunnelProxy) hang(_ http.ResponseWriter, r *http.Request) {
	<-r.Context().Done()
	p.left <- struct{}{}
}

// cut closes both sockets of every tunnel.
func (p *tunnelProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()

	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

func tunnel(to, from net.Conn) {
	_, _ = io.Copy(to, from)
	_ = to.Close()
	_ = from.Close()
}

func refuse(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, proxyTestRefusal, http.StatusConflict)
}

// newProxiedPair returns an open passive endpoint, and an active one that reaches it through p and is not open yet.
func newProxiedPair(t *testing.T, p *tunnelProxy, opts ...Option) (passive, active *endpoint) {
	t.Helper()

	port := freeLoopbackPort(t)
	passive = newEndpoint(t, port, false, nil, echoHandler)
	active = newEndpoint(t, port, true, append([]Option{WithProxy(p.addr, ProxySettings{T6: new(4 * time.Second)})}, opts...))

	t.Cleanup(func() {
		_ = active.conn.Close()
		_ = passive.conn.Close()
	})

	require.NoError(t, passive.conn.Open(t.Context(), hsms.OpenBackground))

	return passive, active
}

// requireEcho sends a message through the connection and checks its reply.
func requireEcho(t *testing.T, ep *endpoint, text string) {
	t.Helper()

	reply, err := ep.conn.SendDataMessage(t.Context(), 1, 1, true, secs2.A(text))
	require.NoError(t, err)

	item, err := reply.Item()
	require.NoError(t, err)

	got, err := item.ToASCII()
	require.NoError(t, err)
	require.Equal(t, text, got)
}

// TestWithProxy_Reconnect checks that a connection works through a proxy,
// and that a reconnect sends the CONNECT with its settings again.
func TestWithProxy_Reconnect(t *testing.T) {
	t.Parallel()

	remotes := make(chan string, 1024)
	p := newTunnelProxy(t)
	passive, active := newProxiedPair(t, p, WithConnectionOption(hsms.WithSocketObserver(func(ev hsms.SocketEvent) {
		if ev.Kind == hsms.SocketConnected {
			remotes <- ev.Remote.String()
		}
	})))

	require.NoError(t, active.conn.Open(t.Context(), hsms.OpenWaitSelected))
	waitSelected(t, passive)
	requireEcho(t, active, "first")

	for i := range 2 {
		r := awaitSignal(t, p.requests, "a CONNECT")
		require.Equal(t, http.MethodConnect, r.Method)
		require.Regexp(t, `^127\.0\.0\.1:\d+$`, r.Host)
		require.NotEqual(t, p.addr, r.Host)
		require.Equal(t, "4s", r.Header.Get("Hsms-T6"))
		require.Equal(t, p.addr, awaitSignal(t, remotes, "a socket"))

		if i == 0 {
			p.cut()
		}
	}

	require.Eventually(t, func() bool {
		reply, err := active.conn.SendDataMessage(t.Context(), 1, 1, true, secs2.A("second"))

		return err == nil && reply != nil
	}, proxyTestTimeout, 10*time.Millisecond, "the connection must work again after the reconnect")
}

// redirectTo returns the answer of a proxy that sends the client to the proxy at addr.
func redirectTo(addr string) string {
	return "HTTP/1.1 307 Temporary Redirect\r\nHsms-Proxy: " + addr + "\r\nContent-Length: 0\r\n\r\n"
}

// scriptedProxies is a dialer for several proxies that each have one answer.
// It is used by one goroutine at a time, except for open.
type scriptedProxies struct {
	answers   map[string]string // by address; a proxy without one cannot be reached
	dialed    []string
	deadlines []time.Time
	requests  chan string
	open      atomic.Int32 // sockets that the client has not closed
}

// countedConn counts its Close once.
type countedConn struct {
	net.Conn
	closed func()
}

func (c *countedConn) Close() error {
	c.closed()

	return c.Conn.Close()
}

func (p *scriptedProxies) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	p.dialed = append(p.dialed, addr)
	deadline, _ := ctx.Deadline()
	p.deadlines = append(p.deadlines, deadline)

	if p.open.Load() > 0 {
		return nil, errors.New("the socket to the last proxy is still open")
	}

	answer, ok := p.answers[addr]
	if !ok {
		return nil, errors.New("no such proxy")
	}

	conn, err := scriptedProxy(func(peer net.Conn, request string) {
		p.requests <- request
		_, _ = io.WriteString(peer, answer)
		_, _ = io.Copy(io.Discard, peer) // only the client ends the socket
	})(ctx, network, addr)
	p.open.Add(1)

	return &countedConn{conn, sync.OnceFunc(func() { p.open.Add(-1) })}, err
}

func TestWithProxy_Redirect(t *testing.T) {
	t.Parallel()

	const (
		first    = proxyTestAddr
		accepted = "HTTP/1.1 200 OK\r\n\r\n"
		refused  = "HTTP/1.1 409 Conflict\r\nContent-Length: 38\r\n\r\n" + proxyTestRefusal + "\n"
	)

	// malformed is a redirect that must not be followed.
	malformed := func(addr string) map[string]string { return map[string]string{first: redirectTo(addr)} }

	tests := []struct {
		name    string
		answers map[string]string
		dialed  []string
		want    []string // parts of the error; none means the socket is handed over
	}{
		{"one", map[string]string{first: redirectTo("b:1"), "b:1": accepted}, []string{first, "b:1"}, nil},
		{
			"to an IPv6 address", map[string]string{first: redirectTo("[2001:db8::1]:7000"), "[2001:db8::1]:7000": accepted},
			[]string{first, "[2001:db8::1]:7000"}, nil,
		},
		{
			"three", map[string]string{first: redirectTo("b:1"), "b:1": redirectTo("c:1"), "c:1": redirectTo("d:1"), "d:1": accepted},
			[]string{first, "b:1", "c:1", "d:1"}, nil,
		},
		{
			"four", map[string]string{first: redirectTo("b:1"), "b:1": redirectTo("c:1"), "c:1": redirectTo("d:1"), "d:1": redirectTo("e:1")},
			[]string{first, "b:1", "c:1", "d:1"}, []string{"redirected to e:1", "after 3 redirects"},
		},
		{"to itself", malformed(first), []string{first, first, first, first}, []string{"after 3 redirects"}},
		{
			"to each other", map[string]string{first: redirectTo("b:1"), "b:1": redirectTo(first)},
			[]string{first, "b:1", first, "b:1"}, []string{"after 3 redirects"},
		},
		{
			"to a proxy that cannot be reached", map[string]string{first: redirectTo("b:1")},
			[]string{first, "b:1"}, []string{"redirected to b:1", "no such proxy"},
		},
		{
			"to a proxy that refuses", map[string]string{first: redirectTo("b:1"), "b:1": refused},
			[]string{first, "b:1"}, []string{"redirected to b:1", "409 Conflict", proxyTestRefusal},
		},
		{
			"without an address", map[string]string{first: "HTTP/1.1 307 Temporary Redirect\r\nLocation: http://b:1/\r\n\r\n"},
			[]string{first}, []string{`refused with "307 Temporary Redirect"`},
		},
		{"empty address", malformed(""), []string{first}, []string{"does not name host:port"}},
		{"no port", malformed("b"), []string{first}, []string{`redirect to "b" does not name host:port`}},
		{"no host", malformed(":7000"), []string{first}, []string{"does not name host:port"}},
		{"port 0", malformed("b:0"), []string{first}, []string{"does not name host:port"}},
		{"port too high", malformed("b:65536"), []string{first}, []string{"does not name host:port"}},
		{"space in the host", malformed("b c:1"), []string{first}, []string{"does not name host:port"}},
		{"two addresses", malformed("b:1\r\nHsms-Proxy: c:1"), []string{first}, []string{"more than one proxy"}},
		{
			"another redirect status", map[string]string{first: strings.Replace(redirectTo("b:1"), "307", "302", 1)},
			[]string{first}, []string{`refused with "302`},
		},
		{
			"status of four digits", map[string]string{first: strings.Replace(redirectTo("b:1"), "307", "3070", 1)},
			[]string{first}, []string{`refused with "3070`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := &scriptedProxies{answers: tt.answers, requests: make(chan string, 8)}
			cfg, err := NewConfig("10.0.0.1", 5000,
				WithProxy(first, ProxySettings{T6: new(6 * time.Second), ResendUnanswered: new(false)}), WithDialer(p.dial))
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(t.Context(), proxyTestTimeout)
			defer cancel()

			conn, err := cfg.dialPeer(ctx, "10.0.0.1:5000")
			require.Equal(t, tt.dialed, p.dialed)

			close(p.requests)
			for request := range p.requests {
				require.Equal(t, "CONNECT 10.0.0.1:5000 HTTP/1.1\r\nHost: 10.0.0.1:5000\r\n"+
					"Hsms-T6: 6s\r\nHsms-Resend-Unanswered: false\r\n\r\n", request)
			}

			if tt.want == nil {
				require.NoError(t, err)
				require.EqualValues(t, 1, p.open.Load())
				require.NoError(t, conn.Close())

				return
			}

			require.Nil(t, conn)
			require.Zero(t, p.open.Load(), "a socket is left")
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			for _, part := range append(tt.want, "proxy "+first) {
				require.ErrorContains(t, err, part)
			}
		})
	}
}

// TestWithProxy_RedirectOneTimeout checks that a redirect does not start the connect timeout again.
func TestWithProxy_RedirectOneTimeout(t *testing.T) {
	t.Parallel()

	p := &scriptedProxies{
		answers:  map[string]string{proxyTestAddr: redirectTo("b:1"), "b:1": redirectTo("c:1"), "c:1": "HTTP/1.1 200 OK\r\n\r\n"},
		requests: make(chan string, 8),
	}
	cfg, err := NewConfig("10.0.0.1", 5000,
		WithProxy(proxyTestAddr, ProxySettings{}), WithDialer(p.dial), WithConnectTimeout(proxyTestTimeout))
	require.NoError(t, err)

	tr := newTransport(cfg)
	require.NoError(t, tr.Start(t.Context(), newMockRT()))
	t.Cleanup(func() { _ = tr.Stop(context.Background()) })

	require.Len(t, p.deadlines, 3)
	require.False(t, p.deadlines[0].IsZero())
	require.Equal(t, p.deadlines[0], p.deadlines[1])
	require.Equal(t, p.deadlines[0], p.deadlines[2])
}

// redirect makes the proxy send later clients to the one at addr.
func (p *tunnelProxy) redirect(addr string) {
	p.answer(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Hsms-Proxy", addr)
		w.WriteHeader(http.StatusTemporaryRedirect)
	})
}

// TestWithProxy_ReconnectAfterRedirect checks that a redirect counts for one dial only.
func TestWithProxy_ReconnectAfterRedirect(t *testing.T) {
	t.Parallel()

	first, second := newTunnelProxy(t), newTunnelProxy(t)
	first.redirect(second.addr)
	_, active := newProxiedPair(t, first)

	require.NoError(t, active.conn.Open(t.Context(), hsms.OpenWaitSelected))
	requireEcho(t, active, "through the second proxy")
	awaitSignal(t, first.requests, "the CONNECT to the first proxy")
	awaitSignal(t, second.requests, "the CONNECT to the second proxy")

	first.answer(nil)
	second.cut()
	awaitSignal(t, first.requests, "the CONNECT of the reconnect")

	require.Eventually(t, func() bool {
		reply, err := active.conn.SendDataMessage(t.Context(), 1, 1, true, secs2.A("through the first proxy"))

		return err == nil && reply != nil
	}, proxyTestTimeout, 10*time.Millisecond, "the connection must work again after the reconnect")
	require.Empty(t, second.requests)
}

// TestWithProxy_RedirectCutShort ends a dial after its redirect: while it connects, and while it waits for the answer.
func TestWithProxy_RedirectCutShort(t *testing.T) {
	t.Parallel()

	for name, connects := range map[string]bool{"connect": false, "answer": true} {
		// pair returns an active endpoint whose first proxy redirects it to one where the dial hangs, and a signal that it does.
		pair := func(t *testing.T, opts ...Option) (active *endpoint, hangs <-chan struct{}, addrs [2]string, left <-chan struct{}) {
			t.Helper()

			first, second := newTunnelProxy(t), newTunnelProxy(t)
			first.redirect(second.addr)

			reached := make(chan struct{}, 1024)
			second.answer(func(w http.ResponseWriter, r *http.Request) {
				reached <- struct{}{}
				second.hang(w, r)
			})

			dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr == second.addr && !connects {
					reached <- struct{}{}
					<-ctx.Done()
					second.left <- struct{}{}

					return nil, ctx.Err()
				}

				return new(net.Dialer).DialContext(ctx, network, addr)
			}
			_, active = newProxiedPair(t, first, append(opts, WithDialer(dial))...)

			return active, reached, [2]string{first.addr, second.addr}, second.left
		}

		t.Run(name+", timeout", func(t *testing.T) {
			t.Parallel()

			active, hangs, addrs, left := pair(t, WithConnectTimeout(200*time.Millisecond))

			err := active.conn.Open(t.Context(), hsms.OpenWaitSelected)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.ErrorContains(t, err, "proxy "+addrs[0]+": redirected to "+addrs[1])
			awaitSignal(t, hangs, "the second proxy")
			awaitSignal(t, left, "the client to leave")
		})

		t.Run(name+", Close", func(t *testing.T) {
			t.Parallel()

			active, hangs, _, left := pair(t)

			opened := runConnOpen(active.conn, t.Context(), hsms.OpenBackground)
			awaitSignal(t, hangs, "the second proxy")

			closed := runConnClose(active.conn)
			require.ErrorIs(t, awaitSignal(t, opened, "Open"), hsms.ErrConnClosed)
			require.NoError(t, awaitSignal(t, closed, "Close"))
			awaitSignal(t, left, "the client to leave")
			assertCleanShutdown(t, active.conn)
		})
	}
}

func TestWithProxy_OpenRefused(t *testing.T) {
	t.Parallel()

	t.Run("wait selected", func(t *testing.T) {
		t.Parallel()

		p := newTunnelProxy(t)
		p.answer(refuse)
		_, active := newProxiedPair(t, p)

		err := active.conn.Open(t.Context(), hsms.OpenWaitSelected)
		require.ErrorContains(t, err, "409 Conflict")
		require.ErrorContains(t, err, proxyTestRefusal)
		require.Equal(t, hsms.NotConnectedState, active.conn.State())

		// The failed dial left nothing behind, so the application can repeat the Open.
		p.answer(nil)
		require.NoError(t, active.conn.Open(t.Context(), hsms.OpenWaitSelected))
	})

	t.Run("background", func(t *testing.T) {
		t.Parallel()

		p := newTunnelProxy(t)
		p.answer(refuse)
		_, active := newProxiedPair(t, p)

		require.NoError(t, active.conn.Open(t.Context(), hsms.OpenBackground))
		for range 2 {
			awaitSignal(t, p.requests, "a CONNECT")
		}

		p.answer(nil)
		waitSelected(t, active)
	})
}

func TestWithProxy_ConnectTimeout(t *testing.T) {
	t.Parallel()

	const timeout = 200 * time.Millisecond

	t.Run("wait selected", func(t *testing.T) {
		t.Parallel()

		p := newTunnelProxy(t)
		p.answer(p.hang)
		_, active := newProxiedPair(t, p, WithConnectTimeout(timeout))

		err := active.conn.Open(t.Context(), hsms.OpenWaitSelected)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "proxy "+p.addr)
		awaitSignal(t, p.left, "the client to leave")
	})

	t.Run("background", func(t *testing.T) {
		t.Parallel()

		p := newTunnelProxy(t)
		p.answer(p.hang)
		_, active := newProxiedPair(t, p, WithConnectTimeout(timeout))

		require.NoError(t, active.conn.Open(t.Context(), hsms.OpenBackground))
		awaitSignal(t, p.left, "the client to leave")

		p.answer(nil)
		waitSelected(t, active)

		requireEcho(t, active, "after the timeout")
	})
}

// TestWithProxy_OpenContextEnds checks that the caller's own ctx ends the wait for the proxy, in both modes for good.
func TestWithProxy_OpenContextEnds(t *testing.T) {
	t.Parallel()

	for name, mode := range map[string]hsms.OpenMode{"wait selected": hsms.OpenWaitSelected, "background": hsms.OpenBackground} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newTunnelProxy(t)
			p.answer(p.hang)
			_, active := newProxiedPair(t, p)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			opened := runConnOpen(active.conn, ctx, mode)
			awaitSignal(t, p.requests, "the CONNECT")
			cancel()

			// Bare, because the core only then took the dial's error for the caller's cancellation.
			require.Equal(t, context.Canceled, awaitSignal(t, opened, "Open"))
			awaitSignal(t, p.left, "the client to leave")
			require.Equal(t, hsms.NotConnectedState, active.conn.State())
		})
	}
}

func TestWithProxy_CloseDuringWait(t *testing.T) {
	t.Parallel()

	t.Run("first dial", func(t *testing.T) {
		t.Parallel()

		p := newTunnelProxy(t)
		p.answer(p.hang)
		_, active := newProxiedPair(t, p)

		opened := runConnOpen(active.conn, t.Context(), hsms.OpenBackground)
		awaitSignal(t, p.requests, "the CONNECT")

		closed := runConnClose(active.conn)
		require.ErrorIs(t, awaitSignal(t, opened, "Open"), hsms.ErrConnClosed)
		require.NoError(t, awaitSignal(t, closed, "Close"))
		awaitSignal(t, p.left, "the client to leave")
		assertCleanShutdown(t, active.conn)
	})

	t.Run("reconnect", func(t *testing.T) {
		t.Parallel()

		p := newTunnelProxy(t)
		_, active := newProxiedPair(t, p)
		require.NoError(t, active.conn.Open(t.Context(), hsms.OpenWaitSelected))
		awaitSignal(t, p.requests, "the first CONNECT")

		p.answer(p.hang)
		p.cut()
		awaitSignal(t, p.requests, "the second CONNECT")

		require.NoError(t, awaitSignal(t, runConnClose(active.conn), "Close"))
		awaitSignal(t, p.left, "the client to leave")
		assertCleanShutdown(t, active.conn)
	})
}

// TestWithProxy_SocketAfterDial checks what the transport relies on:
// a plain TCP socket, which keep-alive needs, and one that the end of the dial's ctx no longer touches.
func TestWithProxy_SocketAfterDial(t *testing.T) {
	t.Parallel()

	p := newTunnelProxy(t)
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		if c, err := echo.Accept(); err == nil {
			_, _ = io.Copy(c, c)
			_ = c.Close()
		}
	}()

	cfg, err := NewConfig("10.0.0.1", 5000, WithProxy(p.addr, ProxySettings{}))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	conn, err := cfg.dialPeer(ctx, echo.Addr().String())
	require.NoError(t, err)
	cancel()
	t.Cleanup(func() { _ = conn.Close() })
	require.IsType(t, &net.TCPConn{}, conn)

	b := make([]byte, 1)
	for range 20 {
		_, err = conn.Write([]byte("x"))
		require.NoError(t, err)
		_, err = io.ReadFull(conn, b)
		require.NoError(t, err)
	}
}

// answerConn is a connection that has only an answer to give.
type answerConn struct {
	io.Reader
	io.Writer
}

// FuzzProxyAnswer checks that no answer makes the parser panic,
// that it accepts only a complete 200 with nothing behind it, and that it follows only a 307.
func FuzzProxyAnswer(f *testing.F) {
	for _, s := range []string{
		"HTTP/1.1 200 OK\r\n\r\n",
		"HTTP/1.1 200 OK\r\nVia: x\r\n\r\n",
		"HTTP/1.1 200 OK\r\n\r\nx",
		"HTTP/1.1 2000 OK\r\n\r\n",
		"HTTP/1.1 409 Conflict\r\nContent-Length: 4\r\n\r\nwhy\n",
		"HTTP/1.1 409 Conflict\r\nContent-Length: -1\r\n\r\n",
		"HTTP/1.1 307 Temporary Redirect\r\nHsms-Proxy: 10.1.2.3:7000\r\n\r\n",
		"HTTP/1.1 3070\r\nhsms-proxy: [::1]:7000\r\n\r\n",
		"\x00\x00\x00\x0a\xff\xff\x00\x00\x00\x01\x00\x00\x00\x01",
	} {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, answer string) {
		// Longer answers do not fit into one read, so bytes behind the 200 are the connection's to judge.
		if len(answer) > 4096 {
			t.Skip()
		}

		other, err := proxyConnect(answerConn{strings.NewReader(answer), io.Discard}, "10.0.0.1:5000", "")
		if err != nil {
			return
		}

		if other != "" {
			require.Regexp(t, `^HTTP/1\.[01] 307[ \r\n]`, answer)
			require.Contains(t, answer, other)

			host, port, err := net.SplitHostPort(other)
			require.NoError(t, err)
			require.NotEmpty(t, host)
			require.NotEmpty(t, port)

			return
		}

		require.Regexp(t, `^HTTP/1\.[01] 200[ \r\n]`, answer)
		require.True(t, strings.HasSuffix(strings.TrimRight(answer, " \t\r"), "\n"), "accepted %q", answer)
	})
}
