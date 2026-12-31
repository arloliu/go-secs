package hsmsproxy

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
)

// settings are the settings of one client's CONNECT, each with the value of the configuration if the client sent none.
type settings struct {
	equipment        EquipmentConfig
	maxClientAway    time.Duration
	resendUnanswered bool
}

// refusal is the answer to a client that does not get in.
type refusal struct {
	status int
	reason string
}

// caller is a client that has sent its CONNECT and waits for the answer.
type caller struct {
	settings settings
	done     chan struct{} // closed once leg or refusal is set
	leg      *leg
	refusal  refusal
}

// link is everything the proxy keeps for one target:
// at most one leg to the equipment, one leg to a client, and one client that waits.
//
// The slot of a leg becomes free only when its worker has finished,
// so the next leg never overlaps a write whose result is not known yet.
//
// go-secs calls into the link from goroutines of its own.
// Such a call only takes the mutex, changes the state and wakes a worker;
// nothing opens, closes, dials or waits while the mutex is held.
type link struct {
	proxy  *Proxy
	target string
	log    *slog.Logger

	mu        sync.Mutex
	equipment *leg
	client    *leg
	waiting   *caller
	asked     settings // of the newest client that waited
	dialing   bool
	stopped   bool
}

func newCaller(s settings) *caller {
	return &caller{settings: s, done: make(chan struct{})}
}

func (c *caller) refuse(status int, reason string) {
	c.refusal = refusal{status: status, reason: reason}
	close(c.done)
}

// unused reports whether nothing keeps the link any more.
func (l *link) unused() bool {
	return l.equipment == nil && l.client == nil && l.waiting == nil && !l.dialing
}

// admit refuses the client, or makes it the one that waits.
func (l *link) admit(c *caller) {
	l.mu.Lock()
	defer l.mu.Unlock()

	switch {
	case l.stopped:
		c.refuse(http.StatusServiceUnavailable, endedByStop)
	case l.client != nil && !l.client.ended:
		c.refuse(http.StatusConflict, "another client is connected to "+l.target)
	default:
		l.refuse(http.StatusConflict, "a newer client took the waiting place for "+l.target)
		l.waiting = c
		l.asked = c.settings
		l.next()
	}
}

// refuse refuses the client that waits, if there is one.
// The mutex is held.
func (l *link) refuse(status int, reason string) {
	if l.waiting != nil {
		l.waiting.refuse(status, reason)
		l.waiting = nil
	}
}

// leave forgets a client that has gone while it waited.
// It returns false if the client has its answer already.
func (l *link) leave(c *caller) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.waiting != c {
		return false
	}

	l.waiting = nil

	return true
}

// next moves the client that waits on: it dials the equipment, or starts the client's leg.
// It is called whenever the client, a leg or a dial has changed.
// The mutex is held.
func (l *link) next() {
	if l.waiting == nil || l.stopped {
		return
	}

	if l.equipment == nil {
		if !l.dialing {
			l.dialing = true
			l.proxy.work.Go(l.dial)
		}

		return
	}

	if !l.equipment.ready || l.equipment.ended || l.client != nil {
		return
	}

	g, err := newClientLeg(l, l.equipment, l.waiting.settings)
	if err != nil {
		l.refuse(http.StatusBadGateway, err.Error())

		return
	}

	l.client = g
	l.waiting.leg = g // the goroutine that serves the client's request becomes the worker
	close(l.waiting.done)
	l.waiting = nil
}

// dial connects to the equipment and then serves as the worker of its leg.
func (l *link) dial() {
	defer l.proxy.sweep(l)

	dialer := net.Dialer{Timeout: l.proxy.cfg.Equipment.ConnectTimeout, ControlContext: l.proxy.control}

	// go-secs would keep retrying a dial that failed, so the leg is created only for a connected socket.
	conn, err := dialer.DialContext(l.proxy.ctx, "tcp", l.target)

	g, err := l.dialed(conn, err)
	if err != nil {
		l.log.Warn("dial failed", "error", err)

		return
	}

	g.run(nil)
}

// dialed books the result of a dial.
// It returns the new equipment leg, or an error if the dial failed or the proxy stops.
func (l *link) dialed(conn net.Conn, err error) (*leg, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.dialing = false

	if l.stopped {
		if conn != nil {
			_ = conn.Close()
		}

		return nil, errors.New(endedByStop)
	}

	if err == nil {
		var g *leg

		if g, err = newEquipmentLeg(l, conn, l.asked); err == nil {
			l.equipment = g

			return g, nil
		}

		_ = conn.Close()
	}

	status := http.StatusBadGateway
	if errors.Is(err, errNotAllowed) {
		status = http.StatusForbidden
	}

	l.refuse(status, err.Error())

	return nil, err
}

// selected is called when go-secs reports a leg as Selected.
func (l *link) selected(g *leg) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if g.equipment != nil {
		l.clientReady(g)

		return
	}

	if !g.ended {
		g.ready = true
		g.wake.Signal()
		l.startAway(g)
		l.next()
	}
}

// clientReady makes a client leg ready; from here on the settings of that client count.
// The mutex is held.
func (l *link) clientReady(g *leg) {
	if g.ended || g.ready {
		return
	}

	e := g.equipment
	e.settings.maxClientAway = g.settings.maxClientAway
	e.settings.resendUnanswered = g.settings.resendUnanswered
	e.dropped += e.expire(e.settings.maxClientAway)
	l.stopAway(e)

	g.ready = true
	g.wake.Signal()
}

// fromEquipment queues a data message for the client.
//
// Without a client that is ready a primary waits for the next one.
// A reply is dropped then, because the client that asked is gone.
func (l *link) fromEquipment(e *leg, m *hsms.DataMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if e.ended {
		return
	}

	e.dropped += e.expire(e.settings.maxClientAway)

	live := l.client != nil && l.client.equipment == e && l.client.ready && !l.client.ended
	if !live && !m.IsPrimary() {
		e.dropped++

		return
	}

	e.hold(m)
	l.limit(e)

	if live {
		l.client.wake.Signal()
	}
}

// fromClient queues a data message for the equipment.
//
// A leg that has ended can still deliver a message that go-secs had read before.
// Only a reply that finds its message is used then: the client may be a new one already, and may have the message by now.
func (l *link) fromClient(g *leg, m *hsms.DataMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()

	e := g.equipment
	if e.ended {
		return
	}

	// The client can only send after it has read the Select.rsp, so it is ready,
	// and the state handler, which runs on another goroutine, may not have said so yet.
	l.clientReady(g)

	answers := !m.IsPrimary() && e.answered(g, m)
	if g.ended && !answers {
		e.dropped++

		return
	}

	e.send(m)
	l.limit(e)
	e.wake.Signal()
}

// limit ends an equipment leg that has too much queued.
// Dropping single messages instead would lose them without anyone noticing.
// The mutex is held.
func (l *link) limit(e *leg) {
	if e.bytes > l.proxy.cfg.QueueSize.Int64() {
		l.end(e, endedByQueue)
	}
}

// end marks a leg as ended and has another goroutine close it; the leg's worker then finishes.
// Every cause comes through here, from any goroutine and any number of times, and the first one counts.
// The mutex is held.
func (l *link) end(g *leg, why string) {
	if g.ended {
		return
	}

	g.ended, g.why = true, why
	g.wake.Signal()

	if e := g.equipment; e == nil {
		l.stopAway(g)

		if l.client != nil && l.client.equipment == g {
			l.end(l.client, endedByEquipment)
		}
	} else if g.ready && !e.ended {
		l.startAway(e) // from here on, however long it takes to close the leg
	}

	l.proxy.work.Go(g.close)
}

// finish frees the slot of a leg after its worker has done its last write and the connection is closed.
func (l *link) finish(g *leg) {
	l.mu.Lock()

	e := g.equipment
	again := 0

	if e == nil {
		e = g
		l.equipment = nil
		e.dropped += e.len()

		if !g.ready {
			l.refuse(http.StatusBadGateway, "the equipment did not accept the Select: "+g.reason())
		}
	} else {
		l.client = nil

		if !e.ended {
			var dropped int
			again, dropped = e.release(g, e.settings.resendUnanswered)
			e.dropped += dropped
		}
	}

	dropped := e.dropped
	e.dropped = 0
	reason := g.reason()

	l.next()
	l.mu.Unlock()

	var level slog.Level

	switch {
	case g.why == endedByQueue, g.why == endedByMemory:
		level = slog.LevelError
	case g.why == endedByAbsence, dropped > 0:
		level = slog.LevelWarn
	default:
		level = slog.LevelInfo
	}

	control := g.conn.ControlMetrics()
	g.log.Log(context.Background(), level, "leg ended",
		"cause", reason,
		"duration", time.Since(g.started).Round(time.Millisecond).String(), // slog's JSON has a time.Duration in nanoseconds
		"rejects_sent", control.RejectSentCount(),
		"rejects_received", control.RejectRecvCount(),
		"sent_again", again,
		"dropped", dropped,
	)
}

// startAway starts the time that the equipment leg may go on without a client.
// The mutex is held.
func (l *link) startAway(e *leg) {
	l.stopAway(e)

	var timer *time.Timer

	timer = time.AfterFunc(e.settings.maxClientAway, func() {
		l.proxy.at(atAway, e, nil)

		l.mu.Lock()
		defer l.mu.Unlock()

		if e.away == timer { // and not the timer of an earlier absence
			l.end(e, endedByAbsence)
		}
	})
	e.away = timer
}

// stopAway stops the time that startAway started.
// The mutex is held.
func (*link) stopAway(e *leg) {
	if e.away != nil {
		e.away.Stop()
		e.away = nil
	}
}

// stop refuses the client that waits and ends both legs; nothing new starts any more.
func (l *link) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.stopped = true
	l.refuse(http.StatusServiceUnavailable, endedByStop)

	for _, g := range []*leg{l.client, l.equipment} {
		if g != nil {
			l.end(g, endedByStop)
		}
	}
}
