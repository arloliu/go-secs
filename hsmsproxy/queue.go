package hsmsproxy

import (
	"container/list"
	"slices"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
)

// messageOverhead is about what a queued message takes in memory besides its body:
// the message as go-secs holds it, its place in the queue, and its entry in waiting.
const messageOverhead = 400

// message is a data message on its way through the proxy.
type message struct {
	*hsms.DataMessage
	received time.Time     // sending it again does not change it
	to       *leg          // the client leg it was last given to; nil if there was none, or if that write failed
	written  bool          // it was written to a client completely, at least once
	place    *list.Element // nil once it has left its queue
}

// queues holds the messages of one equipment leg, in both directions.
// The mutex of the link guards it.
type queues struct {
	// held are the messages for the client, in the order received.
	// Those given to a client always come first, because each client starts at the front.
	held list.List
	// next is the first message in held that the present client was not given yet.
	next *list.Element
	// waiting are the messages in held whose sender waits for a reply, by System Bytes.
	waiting map[uint32][]*message
	// out are the messages for the equipment.
	out list.List
	// bytes is about the memory that all queued messages take.
	bytes int64
}

// messageAt returns the message at e, or nil if there is none.
func messageAt(e *list.Element) *message {
	if e == nil {
		return nil
	}

	m, _ := e.Value.(*message)

	return m
}

func (m *message) size() int64 { return messageOverhead + int64(m.BodyLen()) }

// hold queues a message for the client.
func (q *queues) hold(data *hsms.DataMessage) {
	m := &message{DataMessage: data, received: time.Now()}
	m.place = q.held.PushBack(m)
	q.bytes += m.size()

	if q.next == nil {
		q.next = m.place
	}

	if m.WaitBit() {
		if q.waiting == nil {
			q.waiting = make(map[uint32][]*message)
		}

		q.waiting[m.ID()] = append(q.waiting[m.ID()], m)
	}
}

// drop takes a message out of held; it does nothing if the message has left already.
func (q *queues) drop(m *message) {
	if m.place == nil {
		return
	}

	if q.next == m.place {
		q.next = m.place.Next()
	}

	q.held.Remove(m.place)
	m.place = nil
	q.bytes -= m.size()

	if m.WaitBit() {
		others := slices.DeleteFunc(q.waiting[m.ID()], func(other *message) bool { return other == m })
		if len(others) == 0 {
			delete(q.waiting, m.ID())
		} else {
			q.waiting[m.ID()] = others
		}

		if len(q.waiting) == 0 {
			q.waiting = nil // a map never shrinks, and this one may have held a long queue
		}
	}
}

// give returns the next message for client leg g, or nil if there is none, and marks it as given to g.
// The mark comes before the write, because the reply can arrive before the write returns.
func (q *queues) give(g *leg) *message {
	m := messageAt(q.next)
	if m != nil {
		m.to = g
		q.next = q.next.Next()
	}

	return m
}

// given books the result of writing m to the client leg that give marked.
func (q *queues) given(m *message, err error) {
	switch {
	case err != nil:
		m.to = nil // the peer never had the whole message
	case m.WaitBit():
		m.written = true
	default:
		q.drop(m)
	}
}

// answered removes the message that reply answers, and reports whether there was one:
// the most recent one with the same System Bytes and stream that was last given to client leg g.
func (q *queues) answered(g *leg, reply *hsms.DataMessage) bool {
	for _, m := range slices.Backward(q.waiting[reply.ID()]) {
		if m.to == g && m.Stream() == reply.Stream() {
			q.drop(m)

			return true
		}
	}

	return false
}

// expire forgets the messages that a client had received and that are older than limit, and returns their number.
// Without this, a message no client ever answers would be sent again at every restart.
func (q *queues) expire(limit time.Duration) int {
	n := 0

	// Only the front needs a look: the messages are in the order received, and those written to a client come first.
	for m := messageAt(q.held.Front()); m != nil && m.written && time.Since(m.received) > limit; m = messageAt(q.held.Front()) {
		q.drop(m)
		n++
	}

	return n
}

// release prepares held for the next client once client leg g has done its last write.
//
// Replies go, because the client that asked is gone.
// The messages that g received and did not answer stay if resend is set, and go otherwise.
//
// Returns:
//   - again: the messages that the next client gets although g had received them
//   - dropped: the messages that nobody gets
func (q *queues) release(g *leg, resend bool) (again, dropped int) {
	for e := q.held.Front(); e != nil; {
		m := messageAt(e)
		e = e.Next()

		switch {
		case !m.IsPrimary(), m.to == g && !resend:
			q.drop(m)
			dropped++
		case m.to == g:
			again++
		default: // the next client is the first to get it
		}
	}

	q.next = q.held.Front()

	return again, dropped
}

// send queues a message for the equipment.
func (q *queues) send(data *hsms.DataMessage) {
	m := &message{DataMessage: data}
	m.place = q.out.PushBack(m)
	q.bytes += m.size()
}

// sent takes a message out of out after its write has returned.
func (q *queues) sent(m *message) {
	q.out.Remove(m.place)
	q.bytes -= m.size()
}

// len returns the number of all queued messages.
func (q *queues) len() int { return q.held.Len() + q.out.Len() }
