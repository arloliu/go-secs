package hsmsproxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/hsmsss"
	"github.com/arloliu/go-secs/v2/logger"
)

// Why the proxy ended a leg.
// Every other leg was ended by its peer or by go-secs, which then names the cause.
const (
	endedByDeselect  = "the peer sent a Deselect.req"
	endedByQueue     = "more than queueSize is queued"
	endedByMemory    = "memory is short"
	endedByAbsence   = "the client stayed away"
	endedByEquipment = "the connection to the equipment has ended"
	endedByStop      = "the proxy stops"
)

// selectMargin is how much longer T7 is than T6 on an equipment leg.
// go-secs runs T7 on an active connection too.
// A T7 up to T6 would end the link while the equipment may still answer the Select.
const selectMargin = 5 * time.Second

// The points that a test can hold; see [Proxy.at].
const (
	atStart    = "start"    // the worker has not looked yet whether the leg has ended
	atChecked  = "checked"  // it has, and the leg had not
	atAnswered = "answered" // the client has its 200, and go-secs does not have the socket yet
	atPicked   = "picked"   // a message is about to be written
	atWritten  = "written"  // its write has returned and is not booked yet
	atRead     = "read"     // go-secs has read a data message and not delivered it yet
	atDeliver  = "deliver"  // go-secs has delivered it, and the proxy has not taken it yet
	atAway     = "away"     // the client was away too long, and the proxy has not acted on it yet
	atClosing  = "closing"  // the leg has ended, and its connection is not closed yet

	// These have no leg.
	atRequest = "request" // a request has come, and Close does not wait for it yet
	atLooked  = "looked"  // the proxy knows whether it has the target, and has not acted on it yet
	atAsked   = "asked"   // no peer has the target, and the client is not admitted yet
	atRefuse  = "refuse"  // a request is about to be refused
	atSweep   = "sweep"   // a link may have come out of use
	atShed    = "shed"    // the longest queue is chosen, and its leg has not ended yet
)

// leg is one HSMS connection over one socket: to the equipment, or to a client.
// It is never used again after it has ended.
//
// Each leg has one worker, the goroutine in [leg.run].
// The mutex of the link guards the fields from ready on.
type leg struct {
	link      *link
	log       *slog.Logger
	conn      hsmsss.Connection
	socket    *socket // of a client leg: set by the worker before it opens the connection
	equipment *leg    // of a client leg: the equipment leg it belongs to, for all its life; nil for an equipment leg
	started   time.Time
	opened    chan struct{} // closed once the worker has opened the connection, or decided not to
	closed    chan struct{} // closed once the connection is closed

	wake  *sync.Cond // the worker waits here
	ready bool       // messages may be written
	ended bool       // set once; nothing makes the leg ready again
	why   string     // why the proxy ended it; empty if the peer or go-secs did
	cause hsms.TransitionCause
	err   error

	// settings are those of the client the leg was started for.
	// The ones of an equipment leg follow the clients, except for T6, T8 and the linktest.
	settings settings

	// Of an equipment leg only.
	queues
	away    *time.Timer // runs while no client is ready
	dropped int         // messages that nobody gets, since the last log line that said so
}

// socket is a net.Conn that tells its leg each time it is closed.
type socket struct {
	net.Conn
	onClose func()
}

// tcpSocket is a socket that still writes the parts of a frame with one system call.
// net.Buffers does that only for a type that has the unexported method of *net.TCPConn for it.
type tcpSocket struct {
	*net.TCPConn
	socket *socket
}

// oneSocket is a listener that has one connection to accept.
type oneSocket struct {
	conn   chan net.Conn
	addr   net.Addr
	once   sync.Once
	closed chan struct{}
}

// connLogger passes the log lines of a go-secs connection to the proxy's logger.
type connLogger struct{ *slog.Logger }

var (
	_ net.Listener  = (*oneSocket)(nil)
	_ logger.Logger = connLogger{}
)

// newEquipmentLeg creates the leg for a socket that is connected to the equipment.
func newEquipmentLeg(l *link, conn net.Conn, s settings) (*leg, error) {
	g := &leg{link: l, log: l.log.With("leg", "equipment"), settings: s}
	g.socket = &socket{Conn: conn, onClose: g.lost}
	e := s.equipment

	return g, g.connect(hsmsss.WithActive(),
		hsms.WithT6(e.T6),
		hsms.WithT7(max(e.T6, e.T6+selectMargin)), // the sum of a very long T6 would be negative
		hsms.WithT8(e.T8),
		hsms.WithWriteTimeout(e.WriteTimeout),
		hsms.WithLinktestInterval(e.Linktest.Interval),
		hsms.WithLinktestFailThreshold(e.Linktest.FailThreshold),
		hsms.WithLinktestSuppression(e.Linktest.Suppression),
	)
}

// newClientLeg creates the leg for a client; its worker gets the socket later.
func newClientLeg(l *link, equipment *leg, s settings) (*leg, error) {
	g := &leg{link: l, log: l.log.With("leg", "client"), equipment: equipment, settings: s}
	c := l.proxy.cfg.Client

	return g, g.connect(hsmsss.WithPassive(),
		hsms.WithT6(c.T6),
		hsms.WithT7(c.T7),
		hsms.WithT8(c.T8),
		hsms.WithWriteTimeout(c.WriteTimeout),
		hsms.WithLinktestInterval(c.Linktest.Interval),
		hsms.WithLinktestFailThreshold(c.Linktest.FailThreshold),
		hsms.WithLinktestSuppression(c.Linktest.Suppression),
	)
}

// connect creates the go-secs connection of the leg, and does not open it.
func (g *leg) connect(role hsmsss.Option, opts ...hsms.ConnOption) error {
	g.started = time.Now()
	g.opened = make(chan struct{})
	g.closed = make(chan struct{})
	g.wake = sync.NewCond(&g.link.mu)

	// go-secs dials or listens again when a link drops; a leg has only one socket, so the second time is refused.
	var used atomic.Bool

	options := make([]hsmsss.Option, 0, 16)
	options = append(options,
		role,
		hsmsss.WithDialer(func(context.Context, string, string) (net.Conn, error) {
			if used.Swap(true) {
				return nil, net.ErrClosed
			}

			return g.socket.netConn(), nil
		}),
		hsmsss.WithListener(func(context.Context, string, string) (net.Listener, error) {
			if used.Swap(true) {
				return nil, net.ErrClosed
			}

			ln := &oneSocket{conn: make(chan net.Conn, 1), addr: g.socket.LocalAddr(), closed: make(chan struct{})}
			ln.conn <- g.socket.netConn()

			return ln, nil
		}),
	)

	opts = append(opts,
		hsms.WithLogger(connLogger{g.log}),
		hsms.WithCloseTimeout(g.link.proxy.cfg.CloseTimeout),
		hsms.WithWireObserver(g.onFrame),
		// No frame is larger than MaxMessageSize and its length field, and a higher limit might not fit into an int.
		hsms.WithWireObserverBufferLimit(int(min(g.link.proxy.cfg.FrameBufferLimit.Int64(), hsms.MaxMessageSize+4))),
		hsms.WithSocketObserver(g.onSocket),
	)
	for _, opt := range opts {
		options = append(options, hsmsss.WithConnectionOption(opt))
	}

	cfg, err := hsmsss.NewConfig("127.0.0.1", 1, options...) // the address is not used, because the socket is there already
	if err != nil {
		return fmt.Errorf("settings of the connection: %w", err)
	}

	if g.conn, err = hsmsss.New(cfg); err != nil {
		return fmt.Errorf("create the connection: %w", err)
	}

	g.conn.AddConnStateChangeHandler(g.onState)
	g.conn.AddDataMessageHandler(g.onData)

	return nil
}

// onFrame sees every frame that crosses the socket.
//
// HSMS-SS does not allow a Deselect.req at all, so any ends the leg, a malformed one included.
// The state handler alone could miss it, because a new Select right behind it can hide the change.
func (g *leg) onFrame(ev hsms.WireEvent) {
	// Behind the length field come 10 bytes of header; go-secs answers a PType other than 0 with a Reject.
	if pType := ev.Frame[8]; ev.Direction != hsms.WireInbound || pType != 0 {
		return
	}

	if sType := hsms.MsgType(ev.Frame[9]); sType == hsms.DeselectReqType {
		g.end(endedByDeselect)
	} else if sType == hsms.DataMsgType {
		g.link.proxy.at(atRead, g, nil)
	}
}

// onSocket keeps the reason why go-secs closed the socket, for the log.
func (g *leg) onSocket(ev hsms.SocketEvent) {
	if ev.Kind != hsms.SocketClosed {
		return
	}

	g.link.mu.Lock()
	defer g.link.mu.Unlock()

	g.cause, g.err = ev.Cause, ev.Err
}

func (g *leg) onState(prev, next hsms.ConnState) {
	if next == hsms.SelectedState {
		g.link.selected(g)
	} else if prev == hsms.SelectedState || next == hsms.NotConnectedState {
		g.lost()
	}
}

func (g *leg) onData(m *hsms.DataMessage, _ hsms.SECS2Endpoint) {
	g.link.proxy.at(atDeliver, g, m)

	if g.equipment == nil {
		g.link.fromEquipment(g, m)
	} else {
		g.link.fromClient(g, m)
	}
}

// lost ends the leg after its peer or go-secs ended the connection.
func (g *leg) lost() { g.end("") }

func (g *leg) end(why string) {
	g.link.mu.Lock()
	defer g.link.mu.Unlock()

	g.link.end(g, why)
}

// hasEnded reports whether the leg has ended.
func (g *leg) hasEnded() bool {
	g.link.mu.Lock()
	defer g.link.mu.Unlock()

	return g.ended
}

// run is the worker of the leg.
// It opens the connection, writes the queued messages one at a time, and cleans up once the leg has ended.
//
// takeOver gets the socket of a client leg and answers the client.
// It is nil for an equipment leg, and not called for a leg that ended before its worker started.
func (g *leg) run(takeOver func() (net.Conn, error)) {
	g.link.proxy.at(atStart, g, nil)

	if !g.hasEnded() {
		g.link.proxy.at(atChecked, g, nil)

		if err := g.open(takeOver); err != nil {
			g.end(err.Error())
		}
	}

	// Closing the leg waits for this.
	// A Close before the Open would do nothing, and the connection would then stay open.
	close(g.opened)

	g.write()
	<-g.closed
	g.link.finish(g)
}

func (g *leg) open(takeOver func() (net.Conn, error)) error {
	if takeOver != nil {
		conn, err := takeOver()
		if conn != nil {
			g.socket = &socket{Conn: conn, onClose: g.lost}
		}

		if err != nil {
			return fmt.Errorf("the client left before its connection was opened: %w", err)
		}

		g.link.proxy.at(atAnswered, g, nil)
	}

	if err := g.conn.Open(context.Background(), hsms.OpenBackground); err != nil {
		return fmt.Errorf("open the connection: %w", err)
	}

	return nil
}

// write writes the queued messages until the leg ends.
func (g *leg) write() {
	l := g.link

	l.mu.Lock()
	defer l.mu.Unlock()

	for !g.ready && !g.ended {
		g.wake.Wait()
	}

	if !g.ended {
		l.mu.Unlock()
		g.log.Info("leg up")
		l.mu.Lock()
	}

	for !g.ended {
		m := g.pick()
		if m == nil {
			g.wake.Wait()

			continue
		}

		l.mu.Unlock()
		l.proxy.at(atPicked, g, m.DataMessage)
		err := g.conn.ForwardDataMessage(context.Background(), m.DataMessage) // ending the leg unblocks it
		l.proxy.at(atWritten, g, m.DataMessage)
		l.mu.Lock()

		if g.equipment == nil {
			g.sent(m)
		} else {
			g.equipment.given(m, err)
		}

		if err != nil {
			l.end(g, "") // go-secs has closed the socket, and names the cause
		}
	}
}

// pick returns the next message to write, or nil if there is none.
func (g *leg) pick() *message {
	if g.equipment == nil {
		return messageAt(g.out.Front())
	}

	return g.equipment.give(g)
}

// close closes the connection of a leg that has ended, once its worker has opened it or decided not to.
func (g *leg) close() {
	defer close(g.closed)

	<-g.opened
	g.link.proxy.at(atClosing, g, nil)

	if err := g.conn.Close(); err != nil && !errors.Is(err, hsms.ErrNotOpen) {
		g.log.Warn("closing the connection took too long", "error", err)
	}

	if g.socket != nil {
		_ = g.socket.Close() // go-secs may never have taken it
	}
}

// reason says why the leg ended, for the log and for a client that is refused because of it.
// The mutex of the link is held.
func (g *leg) reason() string {
	switch {
	case g.why != "":
		return g.why
	case g.err != nil:
		return fmt.Sprintf("%v: %v", g.cause, g.err)
	default:
		return g.cause.String()
	}
}

// refusal is the answer to a client whose leg ended before the client had its 200.
func (g *leg) refusal() refusal {
	g.link.mu.Lock()
	defer g.link.mu.Unlock()

	if g.why == endedByStop {
		return refusal{http.StatusServiceUnavailable, endedByStop}
	}

	return refusal{http.StatusBadGateway, g.reason()}
}

// Close closes the socket and tells the leg, for which only the first time counts.
func (s *socket) Close() error {
	err := s.Conn.Close()
	s.onClose()

	return err
}

// netConn returns the connection to hand to go-secs.
func (s *socket) netConn() net.Conn {
	if tcp, ok := s.Conn.(*net.TCPConn); ok {
		return tcpSocket{tcp, s}
	}

	return s
}

// Close closes the socket as [socket.Close] does.
func (s tcpSocket) Close() error { return s.socket.Close() }

// Accept returns the connection the first time, and then waits until the listener is closed.
func (l *oneSocket) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conn:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// Close ends an Accept that waits; it does not close the connection.
func (l *oneSocket) Close() error {
	l.once.Do(func() { close(l.closed) })

	return nil
}

// Addr returns the local address of the connection.
func (l *oneSocket) Addr() net.Addr { return l.addr }

// Fatal logs an error; a connection must not end the process.
func (l connLogger) Fatal(msg string, keysAndValues ...any) { l.Error(msg, keysAndValues...) }

// With returns a logger that adds keyValues to each line.
func (l connLogger) With(keyValues ...any) logger.Logger {
	return connLogger{l.Logger.With(keyValues...)}
}

// Level lets every line through, because the proxy's logger decides.
func (connLogger) Level() logger.LogLevel { return logger.DebugLevel }

// SetLevel does nothing, because the proxy's logger decides.
func (connLogger) SetLevel(logger.LogLevel) {}
