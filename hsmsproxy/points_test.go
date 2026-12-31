package hsmsproxy

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stopWhileHeld stops the proxy, which has to wait for the goroutine that is held.
func stopWhileHeld(t *testing.T, h *harness, target string, held *gate) {
	t.Helper()

	stopped := make(chan error, 1)
	go func() { stopped <- h.Close() }()

	h.eventually("stop has begun", func() bool {
		begun := false
		h.read(target, func(l *link) { begun = l.stopped })

		return begun
	})

	select {
	case <-stopped:
		require.Fail(t, "Close returned while a goroutine was held")
	default:
	}

	held.open()
	require.NoError(t, receive(t, stopped, "end of the stop"))
}

// A goroutine is held at each point where it crosses others, and meanwhile the client leaves, the equipment drops, or the proxy stops.
// Afterwards the next client must work, and the event that was under way must have gone where it belongs.
func TestLegs_HeldAtEachPoint(t *testing.T) {
	t.Parallel()

	const underWay, later = 77, 78

	points := []struct {
		point  string
		client bool
	}{
		{atStart, true},
		{atChecked, true},
		{atAnswered, true},
		{atPicked, true},
		{atWritten, true},
		{atRead, true},
		{atDeliver, true},
		{atClosing, true},
		{atStart, false},
		{atChecked, false},
		{atPicked, false},
		{atWritten, false},
		{atRead, false},
		{atDeliver, false},
		{atClosing, false},
	}

	run := func(t *testing.T, point string, client bool, action string, resend bool) {
		t.Helper()

		equipment := newScripted(t, answering)
		h := newHarness(t, func(cfg *Config) { cfg.ResendUnanswered = resend })
		held := h.hold(point, client)
		first := h.play(equipment.addr, 1001)

		var peer *testpeer.Raw
		if early := point == atStart || point == atChecked; client || !early { // else the equipment has had no Select.req yet
			peer = receive(t, equipment.up, "connection to the equipment")
			require.NoError(t, peer.Send(event(underWay)))
		}

		if point == atClosing {
			first.await(t, 1001)
			h.endLeg(equipment.addr, client)
		}

		held.wait()

		switch action {
		case "client leaves":
			require.NoError(t, first.raw.Close())
			h.endLeg(equipment.addr, true)
		case "equipment drops":
			if peer != nil {
				require.NoError(t, peer.Close())
			}
			h.endLeg(equipment.addr, false)
		default:
			stopWhileHeld(t, h, equipment.addr, held)

			return
		}
		held.open()

		replies := map[*testpeer.Raw]int{} // to the event under way, by the connection on which they arrived

		// until reads what the equipment receives up to the message id, and returns the connection that it came on.
		until := func(id uint32) *testpeer.Raw {
			for {
				m := receive(t, equipment.data, "message to the equipment")
				if m.ID() == id {
					return m.from
				}

				if m.ID() == underWay {
					replies[m.from]++
				}
			}
		}

		next := h.enter(equipment.addr, 1002)
		present := until(1002)
		next.await(t, 1002)
		require.NoError(t, present.Send(event(later)))
		require.True(t, present == until(later), "the equipment's link was replaced")

		assert.Equal(t, 1, next.count(later))

		sameLeg := peer != nil && action == "client leaves" && (point != atClosing || client)
		require.Equal(t, sameLeg, present == peer, "the equipment's link was replaced")

		switch {
		case !sameLeg:
			assert.Zero(t, replies[present], "a reply went to another link than its event came from")
			assert.Zero(t, next.count(underWay), "an event of an earlier link reached the next client")
		case resend:
			assert.Equal(t, 1, replies[present], "replies to the event")
		default:
			assert.LessOrEqual(t, replies[present], 1, "replies to the event")
			assert.LessOrEqual(t, first.count(underWay)+next.count(underWay), 1, "the event arrived twice")
		}
	}

	for _, p := range points {
		for _, action := range []string{"client leaves", "equipment drops", "stop"} {
			for _, resend := range []bool{true, false} {
				leg := "equipment"
				if p.client {
					leg = "client"
				}

				t.Run(fmt.Sprintf("%s leg/%s/%s/resend %v", leg, p.point, action, resend), func(t *testing.T) {
					t.Parallel()
					run(t, p.point, p.client, action, resend)
				})
			}
		}
	}
}

// The equipment drops, or the proxy stops, just before the client would get its 200.
// The client can still be told why it does not get in.
func TestLegs_EndedBeforeThe200(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		do     func(h *harness, target string)
		status int
		reason string
	}{
		{"equipment drops", func(h *harness, target string) { h.endLeg(target, false) }, http.StatusBadGateway, endedByEquipment},
		{"stop", func(h *harness, target string) { h.link(target).stop() }, http.StatusServiceUnavailable, endedByStop},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			equipment := newScripted(t, nil)
			h := newHarness(t)
			held := h.hold(atStart, true)
			client := testpeer.Connect(t, h.addr, equipment.addr)
			held.wait()
			tt.do(h, equipment.addr)
			held.open()

			status, reason := client.Answer(t)
			require.Equal(t, tt.status, status)
			require.Equal(t, tt.reason+"\n", reason)
		})
	}
}

// A write has reached the client but is not booked when the client leaves.
// The next client has to wait, or it would get the message a second time.
func TestLegs_LastWriteNotBooked(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		w, resend, again bool
	}{
		{false, true, false},
		{false, false, false},
		{true, true, true},
		{true, false, false},
	} {
		t.Run(fmt.Sprintf("W %v, resend %v", tt.w, tt.resend), func(t *testing.T) {
			t.Parallel()

			equipment := newScripted(t, answering)
			h := newHarness(t, func(cfg *Config) { cfg.ResendUnanswered = tt.resend })
			first := h.connect(equipment.addr)
			first.Select(t)
			peer := receive(t, equipment.up, "connection to the equipment")
			held := h.hold(atWritten, true)

			m := notice(77)
			if tt.w {
				m = event(77)
			}
			require.NoError(t, peer.Send(m))
			require.Equal(t, m, first.Next(t, testpeer.Data))
			held.wait()
			require.NoError(t, first.Close())
			h.eventually("client leg ended", func() bool { return !h.live(equipment.addr)() })

			next := h.play(equipment.addr, 1002)
			require.Never(t, func() bool {
				started := false
				next.board.Read(func() { started = next.status >= 0 })

				return started
			}, 100*time.Millisecond, 10*time.Millisecond, "the next client started before the last write was booked")
			held.open()

			require.NoError(t, peer.Send(event(78)))
			next.await(t, 78)
			if tt.again {
				require.Equal(t, 1, next.count(77))
			} else {
				require.Zero(t, next.count(77))
			}
		})
	}
}

// go-secs can deliver a reply after the clean-up of its leg, because a Close waits only so long.
// By then the message belongs to the next client, so the late reply must not count.
func TestLegs_CallbackOutlivesClose(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t, func(cfg *Config) { cfg.CloseTimeout = 100 * time.Millisecond })
	first := h.connect(equipment.addr)
	first.Select(t)
	peer := receive(t, equipment.up, "connection to the equipment")
	require.NoError(t, peer.Send(event(77)))
	held := h.hold(atDeliver, true, function(6, 12))
	require.NoError(t, first.Send(first.Next(t, testpeer.Data).Reply(1)))
	held.wait()
	require.NoError(t, first.Close())
	h.endLeg(equipment.addr, true)

	next := h.connect(equipment.addr)
	next.Select(t)
	again := next.Next(t, testpeer.Data)
	require.Equal(t, event(77), again)
	held.open()

	// The late reply is dropped before this one passes, because the leg of the next client is the only one that can answer.
	h.eventually("late reply dropped", func() bool {
		dropped := 0
		h.read(equipment.addr, func(l *link) { dropped = l.equipment.dropped })

		return dropped == 1
	})
	require.NoError(t, next.Send(again.Reply(2)))
	require.Equal(t, event(77).Reply(2), receive(t, equipment.data, "reply").Frame)
	require.Empty(t, equipment.data)
	require.Len(t, h.log.Lines("closing the connection took too long", "leg", "client"), 1)
}

// The same when the equipment was replaced too and uses the same number again.
func TestLegs_LateReplyAfterTheEquipmentWasReplaced(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t, func(cfg *Config) { cfg.CloseTimeout = 100 * time.Millisecond })
	first := h.connect(equipment.addr)
	first.Select(t)
	peer := receive(t, equipment.up, "connection to the equipment")
	require.NoError(t, peer.Send(event(77)))
	held := h.hold(atDeliver, true, function(6, 12))
	require.NoError(t, first.Send(first.Next(t, testpeer.Data).Reply(1)))
	held.wait()
	require.NoError(t, peer.Close())
	first.Closed(t)

	next := h.connect(equipment.addr)
	next.Select(t)
	peer = receive(t, equipment.up, "next connection to the equipment")
	require.NoError(t, peer.Send(event(77)))
	second := next.Next(t, testpeer.Data)
	held.open()
	require.NoError(t, next.Send(second.Reply(2)))
	require.Equal(t, event(77).Reply(2), receive(t, equipment.data, "reply").Frame)

	// Everything the old leg could do is done once this passes.
	require.NoError(t, next.Send(request(5)))
	require.Equal(t, request(5), receive(t, equipment.data, "request").Frame)
	require.Empty(t, equipment.data)
}
