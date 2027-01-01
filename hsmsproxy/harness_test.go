package hsmsproxy

import (
	"context"
	"net"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/hsmsss"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// harness runs a proxy whose goroutines a test can hold at the points of a leg.
type harness struct {
	*Proxy
	t    *testing.T
	addr string
	log  *testpeer.Log

	mu      sync.Mutex
	gates   []*gate
	started func(l *leg) // see onStart
}

// gate holds the first goroutine that reaches a point, until the test opens it.
type gate struct {
	t       *testing.T
	point   string
	client  bool // the leg is a client's; false if the point has no leg
	match   func(m *hsms.DataMessage) bool
	reached chan struct{}
	opened  chan struct{}
	once    sync.Once
	taken   bool // a goroutine was held, so no other one is
}

func testConfig() Config {
	cfg := DefaultConfig()
	cfg.AllowedTargets = []string{"127.0.0.1/32"}
	cfg.Memory.Guard = false

	return cfg
}

// newHarness runs a proxy with the default settings, changed by the given functions.
func newHarness(t *testing.T, changes ...func(*Config)) *harness {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	return newHarnessOn(t, ln, changes...)
}

func newHarnessOn(t *testing.T, ln net.Listener, changes ...func(*Config)) *harness {
	t.Helper()

	return newPeer(t, ln, nil, changes...)
}

// newPeer runs a proxy that finds its peers with lookup; without one it is alone.
func newPeer(t *testing.T, ln net.Listener, lookup func(ctx context.Context) ([]string, error), changes ...func(*Config)) *harness {
	t.Helper()

	cfg := testConfig()
	if lookup != nil {
		cfg.Peers.Address = "peers.invalid:7000"
	}

	for _, change := range changes {
		change(&cfg)
	}

	h := &harness{t: t, addr: ln.Addr().String(), log: &testpeer.Log{}}

	p, err := New(cfg, h.log.Logger())
	require.NoError(t, err)

	h.Proxy = p
	p.hook = h.arrive

	if lookup != nil {
		p.lookup = lookup
	}

	served := make(chan error, 1)
	go func() { served <- p.Serve(ln) }()

	t.Cleanup(func() {
		h.mu.Lock()
		for _, g := range h.gates {
			g.open()
		}
		h.mu.Unlock()

		assert.NoError(t, p.Close())
		assert.NoError(t, <-served)
		assert.Empty(t, p.links, "a link is left after the stop")
	})

	return h
}

// hold makes a gate at point, for the first leg to a client or to an equipment that gets there.
// If match is given, only a message that it accepts is held.
func (h *harness) hold(point string, client bool, match ...func(m *hsms.DataMessage) bool) *gate {
	g := &gate{t: h.t, point: point, client: client, reached: make(chan struct{}), opened: make(chan struct{})}
	if len(match) > 0 {
		g.match = match[0]
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.gates = append(h.gates, g)

	return g
}

// onStart has f called for every leg whose worker starts, one at a time.
func (h *harness) onStart(f func(l *leg)) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.started = f
}

func (h *harness) arrive(point string, l *leg, m *hsms.DataMessage) {
	h.mu.Lock()

	if point == atStart && h.started != nil {
		h.started(l)
	}

	var found *gate

	for _, g := range h.gates {
		if !g.taken && g.point == point && g.client == (l != nil && l.equipment != nil) && (g.match == nil || g.match(m)) {
			g.taken = true
			found = g

			break
		}
	}
	h.mu.Unlock()

	if found != nil {
		close(found.reached)
		<-found.opened
	}
}

// wait waits until a goroutine is held.
func (g *gate) wait() {
	g.t.Helper()
	receive(g.t, g.reached, "a goroutine at "+g.point)
}

func (g *gate) open() { g.once.Do(func() { close(g.opened) }) }

// eventually waits for a state inside the proxy.
func (h *harness) eventually(what string, ok func() bool) {
	h.t.Helper()
	require.Eventually(h.t, ok, testpeer.Timeout, time.Millisecond, what)
}

// until waits for a state of the link of target.
func (h *harness) until(target, what string, ok func(l *link) bool) {
	h.t.Helper()
	h.eventually(what, func() (done bool) {
		h.read(target, func(l *link) { done = ok(l) })

		return done
	})
}

// stopping reports whether Close has begun.
func (h *harness) stopping() bool {
	h.Proxy.mu.Lock()
	defer h.Proxy.mu.Unlock()

	return h.stopped
}

// link returns the link of target, or nil.
func (h *harness) link(target string) *link {
	h.Proxy.mu.Lock()
	defer h.Proxy.mu.Unlock()

	return h.links[target]
}

// read calls f with the link of target while its state cannot change.
func (h *harness) read(target string, f func(l *link)) {
	h.t.Helper()

	l := h.link(target)
	require.NotNil(h.t, l)

	l.mu.Lock()
	defer l.mu.Unlock()

	f(l)
}

// live reports whether a client leg of target is up.
func (h *harness) live(target string) func() bool {
	return func() bool {
		up := false

		if l := h.link(target); l != nil {
			l.mu.Lock()
			up = l.client != nil && l.client.ready && !l.client.ended
			l.mu.Unlock()
		}

		return up
	}
}

// client connects a go-secs client, which is Selected when this returns, through proxy to a target that h has or gets.
func (h *harness) client(proxy, target string, o testpeer.Options) *testpeer.Endpoint {
	h.t.Helper()

	c := testpeer.Client(h.t, proxy, target, hsmsss.ProxySettings{}, o)
	c.AwaitUp(h.t, 1)
	h.eventually("client leg ready", h.live(target))

	return c
}

// connect sends a CONNECT on a socket of its own and expects a 200.
func (h *harness) connect(target string, header ...string) *testpeer.Raw {
	h.t.Helper()

	c := testpeer.Connect(h.t, h.addr, target, header...)
	status, reason := c.Answer(h.t)
	require.Equal(h.t, 200, status, reason)

	return c
}

// disconnect closes the socket of the live client and waits until the proxy knows.
// Until then the proxy refuses the next client, and writes messages to a socket that nobody reads.
func (h *harness) disconnect(target string, client *testpeer.Raw) {
	h.t.Helper()
	require.NoError(h.t, client.Close())
	h.until(target, "client leg gone", func(l *link) bool { return l.client == nil })
}

// endLeg ends a leg as go-secs does when it finds the link dead.
func (h *harness) endLeg(target string, client bool) {
	h.t.Helper()
	h.read(target, func(l *link) {
		if g := l.leg(client); g != nil {
			l.end(g, "")
		}
	})
}

// leg returns the present leg to the client or to the equipment.
func (l *link) leg(client bool) *leg {
	if client {
		return l.client
	}

	return l.equipment
}

// scripted is an equipment that records its connections and the data messages it receives.
type scripted struct {
	addr  string
	conns chan *testpeer.Raw // one for each Select.req
	up    chan *testpeer.Raw // one for each Select.rsp that has been sent
	data  chan received      // every data message
}

type received struct {
	from *testpeer.Raw
	testpeer.Frame
}

// newScripted starts an equipment; on is called first for every frame, and returns true if it has dealt with it.
func newScripted(t *testing.T, on func(r *testpeer.Raw, f testpeer.Frame) bool) *scripted {
	t.Helper()

	e := &scripted{
		conns: make(chan *testpeer.Raw, 1000),
		up:    make(chan *testpeer.Raw, 1000),
		data:  make(chan received, 100_000),
	}
	e.addr = testpeer.RawEquipment(t, func(r *testpeer.Raw, f testpeer.Frame) bool {
		switch f.SType() {
		case testpeer.SelectReq:
			e.conns <- r
		case testpeer.Data:
			e.data <- received{r, f}
		default:
		}

		if on != nil && on(r, f) {
			return true
		}

		if f.SType() == testpeer.SelectReq {
			_ = r.Send(f.Response())
			e.up <- r

			return true
		}

		return false
	})

	return e
}

// answering is a function for [newScripted] that answers every request.
func answering(r *testpeer.Raw, f testpeer.Frame) bool {
	if f.Asks() {
		_ = r.Send(f.Reply())
	}

	return false
}

// player is a client on a socket of its own that does what a client should:
// it selects, sends one request, and answers every message and every linktest.
type player struct {
	raw    *testpeer.Raw
	board  testpeer.Board
	status int // of the answer to its CONNECT; -1 before
	data   []testpeer.Frame
}

// play starts a player whose request has the System Bytes id.
func (h *harness) play(target string, id uint32) *player {
	h.t.Helper()

	var wg sync.WaitGroup

	h.t.Cleanup(wg.Wait) // after the socket is closed

	p := &player{raw: testpeer.Connect(h.t, h.addr, target), status: -1}
	wg.Go(func() {
		status, _, _ := p.raw.ReadAnswer()
		p.board.Update(func() { p.status = status })

		if status != http.StatusOK || p.raw.Send(testpeer.NewFrame(testpeer.SelectReq, 1)) != nil {
			return
		}

		_ = p.raw.SetReadDeadline(time.Time{})

		for {
			f, err := p.raw.Receive()
			if err != nil {
				return
			}

			switch f.SType() {
			case testpeer.SelectRsp:
				_ = p.raw.Send(request(id))
			case testpeer.LinktestReq:
				_ = p.raw.Send(f.Response())
			case testpeer.Data:
				p.board.Update(func() { p.data = append(p.data, f) })

				if f.Asks() {
					_ = p.raw.Send(f.Reply())
				}
			default:
			}
		}
	})

	return p
}

// enter starts players until one gets in.
func (h *harness) enter(target string, id uint32) *player {
	h.t.Helper()

	for start := time.Now(); time.Since(start) < testpeer.Timeout; {
		p := h.play(target, id)
		p.board.Await(h.t, "answer to the CONNECT", func() bool { return p.status >= 0 })

		if p.status == http.StatusOK {
			return p
		}
	}

	require.FailNow(h.t, "no client gets in")

	return nil
}

// count returns how many data messages with the System Bytes id the client has received.
func (p *player) count(id uint32) int {
	n := 0

	p.board.Read(func() {
		for _, f := range p.data {
			if f.ID() == id {
				n++
			}
		}
	})

	return n
}

// await waits for the first data message with the System Bytes id.
func (p *player) await(t *testing.T, id uint32) {
	t.Helper()
	p.board.Await(t, "message to the client", func() bool {
		return slices.ContainsFunc(p.data, func(f testpeer.Frame) bool { return f.ID() == id })
	})
}

// event returns an S6F11 that asks for a reply.
func event(id uint32, body ...byte) testpeer.Frame {
	return testpeer.NewData(1, 0x80|6, 11, id, body...)
}

// notice returns an S6F11 that asks for none.
func notice(id uint32) testpeer.Frame { return testpeer.NewData(1, 6, 11, id) }

// request returns an S1F1.
func request(id uint32) testpeer.Frame { return testpeer.NewData(1, 0x80|1, 1, id) }

// liveHeap returns the memory in use after a collection.
func liveHeap() int64 {
	var stats runtime.MemStats

	runtime.GC() //nolint:revive // only live memory counts
	runtime.ReadMemStats(&stats)

	return int64(stats.HeapAlloc) //nolint:gosec // a heap is not that large
}

// receive waits for a value of ch.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(testpeer.Timeout):
		require.FailNow(t, "it did not come: "+what)
		panic("unreachable")
	}
}

// function returns a matcher for messages with the given stream and function.
func function(stream, function byte) func(m *hsms.DataMessage) bool {
	return func(m *hsms.DataMessage) bool { return m != nil && m.Stream() == stream && m.Function() == function }
}
