package hsmsproxy

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/secs2"
	"github.com/stretchr/testify/require"
)

// plainQueue does what queues does, in the most direct way: every step looks at every message.
type plainQueue struct {
	held []*plainMessage
	out  []*hsms.DataMessage
}

type plainMessage struct {
	data     *hsms.DataMessage
	received time.Time
	to       *leg
	given    bool // to the present client
	written  bool
}

func (q *plainQueue) remove(keep func(*plainMessage) bool) int {
	var kept []*plainMessage
	for _, m := range q.held {
		if keep(m) {
			kept = append(kept, m)
		}
	}

	n := len(q.held) - len(kept)
	q.held = kept

	return n
}

func (q *plainQueue) give(g *leg) *plainMessage {
	for _, m := range q.held {
		if !m.given {
			m.given, m.to = true, g

			return m
		}
	}

	return nil
}

func (q *plainQueue) answered(g *leg, reply *hsms.DataMessage) bool {
	for i := len(q.held) - 1; i >= 0; i-- {
		m := q.held[i]
		if m.to == g && m.data.WaitBit() && m.data.ID() == reply.ID() && m.data.Stream() == reply.Stream() {
			q.held = append(q.held[:i:i], q.held[i+1:]...)

			return true
		}
	}

	return false
}

func (q *plainQueue) bytes() int {
	n := 0
	for _, m := range q.held {
		n += messageOverhead + m.data.BodyLen()
	}

	for _, m := range q.out {
		n += messageOverhead + m.BodyLen()
	}

	return n
}

func newMessage(t *testing.T, stream, function byte, w bool, id uint32, size int) *hsms.DataMessage {
	t.Helper()

	m, err := hsms.NewDataMessage(stream, function, w, 1, hsms.ToSystemBytes(id), secs2.B(make([]byte, size)))
	require.NoError(t, err)

	return m
}

// comparison does the same with both kinds of queue and compares what they say.
type comparison struct {
	t      *testing.T
	random *rand.Rand
	real   queues
	plain  plainQueue
	client *leg
	former *leg                // the client before
	given  []*hsms.DataMessage // what the clients received, some of it answered already
}

// few returns a small number, so that messages often share it.
func (c *comparison) few() uint32 { return c.random.Uint32N(6) }

func (c *comparison) stream() byte { return byte(1 + c.random.IntN(2)) }

// arrive queues a message from the equipment, now and then a reply.
func (c *comparison) arrive() {
	m := newMessage(c.t, c.stream(), byte(1+2*c.random.IntN(2)), c.random.IntN(3) > 0, c.few(), c.random.IntN(9))
	if c.random.IntN(6) == 0 {
		m = newMessage(c.t, 1, 2, false, c.few(), 0)
	}

	c.real.hold(m)
	c.plain.held = append(c.plain.held, &plainMessage{data: m, received: time.Now()})
}

// write gives the client a message; the write can fail, and the reply can come before it returns.
func (c *comparison) write() {
	m, p := c.real.give(c.client), c.plain.give(c.client)
	require.Equal(c.t, p == nil, m == nil)

	if m == nil {
		return
	}

	require.Same(c.t, p.data, m.DataMessage)
	c.given = append(c.given, p.data)

	if c.random.IntN(4) == 0 {
		c.reply(c.client, newMessage(c.t, p.data.Stream(), 2, false, p.data.ID(), 0))
	}

	if c.random.IntN(6) == 0 {
		c.real.given(m, errors.New("the write failed"))
		p.given, p.to = false, nil
		c.restart() // the leg is over

		return
	}

	c.real.given(m, nil)
	p.written = true
	c.plain.remove(func(other *plainMessage) bool { return other != p || p.data.WaitBit() })
}

func (c *comparison) reply(from *leg, m *hsms.DataMessage) {
	require.Equal(c.t, c.plain.answered(from, m), c.real.answered(from, m))
}

// answer sends a reply from the present client or the one before, mostly to a message that a client received.
func (c *comparison) answer() {
	from := c.client
	if c.random.IntN(4) == 0 {
		from = c.former
	}

	m := newMessage(c.t, c.stream(), 2, false, c.few(), 0)
	if n := len(c.given); n > 0 && c.random.IntN(4) > 0 {
		m = newMessage(c.t, c.given[c.random.IntN(n)].Stream(), 2, false, c.given[c.random.IntN(n)].ID(), 0)
	}

	c.reply(from, m)
}

func (c *comparison) expire(limit time.Duration) {
	expired := c.plain.remove(func(m *plainMessage) bool {
		return !m.written || !m.data.WaitBit() || time.Since(m.received) <= limit
	})
	require.Equal(c.t, expired, c.real.expire(limit))
}

func (c *comparison) restart() {
	resend := c.random.IntN(3) > 0
	again, dropped := c.real.release(c.client, resend)

	plainAgain := 0
	plainDropped := c.plain.remove(func(m *plainMessage) bool {
		if m.given && m.data.IsPrimary() && resend {
			plainAgain++
		}

		return m.data.IsPrimary() && (!m.given || resend)
	})
	for _, m := range c.plain.held {
		m.given = false
	}

	require.Equal(c.t, plainDropped, dropped)
	require.Equal(c.t, plainAgain, again)

	c.former, c.client = c.client, &leg{}
}

// send queues a message for the equipment, or writes the first one.
func (c *comparison) send() {
	if len(c.plain.out) == 0 || c.random.IntN(2) == 0 {
		m := newMessage(c.t, 1, 1, true, 1, c.random.IntN(9))
		c.real.send(m)
		c.plain.out = append(c.plain.out, m)

		return
	}

	m := messageAt(c.real.out.Front())
	require.Same(c.t, c.plain.out[0], m.DataMessage)
	c.real.sent(m)
	c.plain.out = c.plain.out[1:]
}

// The queue must behave like the plain one through any sequence of messages, writes, replies, restarts and expiry.
func TestQueues_LikeThePlainOne(t *testing.T) {
	t.Parallel()

	const limit = 50 * time.Millisecond

	run := func(t *testing.T, seed uint64) {
		t.Helper()

		c := &comparison{t: t, random: rand.New(rand.NewPCG(seed, 0)), client: &leg{}, former: &leg{}} //nolint:gosec // a test wants to repeat itself

		for range 400 {
			time.Sleep(time.Duration(c.random.IntN(5)) * time.Millisecond)

			switch action := c.random.IntN(20); {
			case action < 7:
				c.arrive()
			case action < 13:
				c.write()
			case action < 16:
				c.answer()
			case action < 17:
				c.expire(limit)
			case action < 18:
				c.restart()
			default:
				c.send()
			}

			require.EqualValues(t, c.plain.bytes(), c.real.bytes)
			require.Equal(t, len(c.plain.held)+len(c.plain.out), c.real.len())
		}

		// Nothing is left behind once every message has gone.
		c.real.release(c.client, false)
		for m := c.real.give(c.client); m != nil; m = c.real.give(c.client) {
			c.real.given(m, nil)
		}
		c.real.release(c.client, false)
		require.Zero(t, c.real.held.Len())
		require.Empty(t, c.real.waiting)
	}

	for seed := range uint64(300) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { run(t, seed) }) // its clock makes the pauses free
		})
	}
}

// Messages take no more memory than queueSize counts for them, small ones neither, and once they are gone they take none.
func TestQueues_Memory(t *testing.T) { // not parallel, because it measures the heap
	const count = 50_000

	for _, size := range []int{0, 100, 1000} {
		frame := testpeer.NewData(1, 0x80|6, 11, 0, make([]byte, size)...)
		wire := append(binary.BigEndian.AppendUint32(nil, uint32(len(frame))), frame...) //nolint:gosec // it is short

		var q queues

		before := liveHeap()

		for i := range uint32(count) {
			binary.BigEndian.PutUint32(wire[10:], i)

			m, err := hsms.DecodeHSMSMessage(wire)
			require.NoError(t, err)

			data, ok := m.(*hsms.DataMessage)
			require.True(t, ok)
			q.hold(data)
		}

		used := liveHeap() - before
		t.Logf("body of %d bytes: %d bytes of heap for each message, counted as %d", size, used/count, q.bytes/count)
		require.LessOrEqual(t, used, q.bytes)
		require.Equal(t, count, q.len()) // which also keeps them alive until here

		client := &leg{}
		for m := q.give(client); m != nil; m = q.give(client) {
			q.given(m, nil)
			require.True(t, q.answered(client, m.DataMessage))
		}

		require.Less(t, liveHeap()-before, int64(100_000))
		require.Zero(t, q.len()) // which keeps the empty queue alive until here
	}
}

// A long queue must not slow down: a client that comes back answers message after message.
func BenchmarkQueues_Backlog(b *testing.B) {
	const backlog = 100_000

	messages := make([]*hsms.DataMessage, backlog)
	for i := range messages {
		m, err := hsms.NewDataMessage(6, 11, true, 1, hsms.ToSystemBytes(uint32(i)), nil)
		require.NoError(b, err)
		messages[i] = m
	}

	client := &leg{}

	for b.Loop() {
		var q queues
		for _, m := range messages {
			q.expire(time.Minute)
			q.hold(m)
		}

		for m := q.give(client); m != nil; m = q.give(client) {
			q.given(m, nil)
		}

		for _, m := range messages {
			if !q.answered(client, m) {
				b.Fatal("not found")
			}
		}
	}
}
