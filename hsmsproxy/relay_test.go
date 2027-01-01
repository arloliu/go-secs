package hsmsproxy

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/secs2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pair connects a raw client to a scripted equipment and returns both sockets.
func (h *harness) pair(equipment *scripted, header ...string) (client, peer *testpeer.Raw) {
	h.t.Helper()

	client = h.connect(equipment.addr, header...)
	client.Select(h.t)
	h.eventually("client ready", h.live(equipment.addr))

	return client, receive(h.t, equipment.up, "connection to the equipment")
}

// The header and the body of a message leave in one write, on both sides, so a peer that is reading gets them together.
func TestMessages_ArriveInOnePiece(t *testing.T) {
	t.Parallel()

	message := event(1, make([]byte, 1000)...)
	sizes := make(chan int, 1000)
	equipment := newScripted(t, func(r *testpeer.Raw, f testpeer.Frame) bool {
		for f.SType() == testpeer.Data { // the first message starts this, and the end of the socket stops it
			n, err := r.Read(make([]byte, 64<<10))
			if err != nil {
				break
			}
			sizes <- n
		}

		return false
	})
	h := newHarness(t)
	client, peer := h.pair(equipment)
	require.NoError(t, client.Send(message))
	receive(t, equipment.data, "first message")

	for range 100 {
		require.NoError(t, client.Send(message))
		require.Equal(t, 4+len(message), receive(t, sizes, "message at the equipment"))

		require.NoError(t, peer.Send(message))
		n, err := client.Read(make([]byte, 64<<10))
		require.NoError(t, err)
		require.Equal(t, 4+len(message), n)
	}
}

// Real connections on both sides, and a client that restarts again and again while events and requests are under way.
// With several proxies each client comes to another one than the last.
func TestRestarts_NothingIsLost(t *testing.T) {
	t.Parallel()

	const restarts = 8

	for _, tt := range []struct {
		name    string
		proxies int
		delay   time.Duration
		resend  bool
	}{
		{"client answers at once", 1, 0, true},
		{"client answers late", 1, 10 * time.Millisecond, true},
		{"client answers late, no resend", 1, 10 * time.Millisecond, false},
		{"two proxies", 2, 0, true},
		{"three proxies, client answers late", 3, 10 * time.Millisecond, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			t3 := 30 * time.Second
			if !tt.resend {
				t3 = time.Second
			}

			equipment := testpeer.Equipment(t, testpeer.Options{Conn: []hsms.ConnOption{hsms.WithT3(t3)}})
			change := func(cfg *Config) { cfg.ResendUnanswered = tt.resend }
			proxies := []*harness{}
			if tt.proxies == 1 {
				proxies = append(proxies, newHarness(t, change)) // it looks for no peers
			} else {
				proxies = newPeers(t, tt.proxies, change)
			}

			h := proxies[0] // it gets the first client, so it has the equipment
			client := h.client(h.addr, equipment.Addr, testpeer.Options{Delay: tt.delay})
			clients := append(make([]*testpeer.Endpoint, 0, 1+restarts), client)

			// The equipment sends all the time, one event in five without the W-bit.
			var (
				sends    sync.WaitGroup
				stop     = make(chan struct{})
				timeouts atomic.Int64
				sent     []string
			)

			sends.Go(func() {
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					case <-time.After(time.Millisecond):
					}

					w, text := i%5 != 0, fmt.Sprint("event ", i)
					if w {
						sent = append(sent, text)
					}

					sends.Go(func() {
						reply, err := equipment.Event(w, text)
						if err != nil {
							timeouts.Add(1)
						} else if w {
							assert.Equal(t, text, reply)
						}
					})
				}
			})

			for i := range restarts {
				for n := range 10 {
					text := fmt.Sprintf("request %d/%d", i, n)
					reply, err := client.SendDataMessage(t.Context(), 1, 1, true, secs2.A(text))
					require.NoError(t, err)
					require.Equal(t, text, testpeer.Text(reply))
				}

				require.NoError(t, client.Close())
				client = h.client(proxies[(i+1)%tt.proxies].addr, equipment.Addr, testpeer.Options{Delay: tt.delay})
				clients = append(clients, client)
			}

			close(stop)
			sends.Wait()

			times := map[string]int{}
			for _, c := range clients {
				for _, text := range c.Got() {
					times[text]++
				}
			}

			assert.Zero(t, equipment.Downs(), "the equipment's link dropped")

			for _, other := range proxies[1:] {
				assert.NotEmpty(t, other.log.Lines("client redirected", "target", equipment.Addr, "peer", h.addr))
				assert.Empty(t, other.log.Lines("leg up"))
			}

			if tt.resend {
				assert.Zero(t, timeouts.Load(), "events without a reply")
				for _, text := range sent {
					assert.NotZero(t, times[text], text)
				}
			} else {
				for text, n := range times {
					assert.Equal(t, 1, n, text)
				}
			}
		})
	}
}

// Whatever a message looks like, it leaves the proxy as it came.
func TestMessages_PassUnchanged(t *testing.T) {
	t.Parallel()

	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a test wants to repeat itself
	fill := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(random.UintN(256))
		}

		return b
	}

	equipment := newScripted(t, nil)
	h := newHarness(t)
	client, peer := h.pair(equipment)

	bodies := [][]byte{nil, {0x01, 0x00}, {0x41, 0x05, 'a'}, {0xff, 0xff, 0xff}, fill(1000), fill(8 << 20)}
	for i, body := range bodies {
		id := random.Uint32()
		session := uint16(random.UintN(1 << 16)) //nolint:gosec // it is below that
		primary := testpeer.NewData(session, 0x80|byte(1+random.UintN(127)), byte(1+2*random.UintN(120)), id, body...)
		answer := primary.Reply(bodies[len(bodies)-1-i]...)

		require.NoError(t, peer.Send(primary))
		require.True(t, bytes.Equal(primary, client.Next(t, testpeer.Data)), "from the equipment, body %d", i)
		require.NoError(t, client.Send(answer))
		require.True(t, bytes.Equal(answer, receive(t, equipment.data, "reply").Frame), "reply to the equipment, body %d", i)

		require.NoError(t, client.Send(primary))
		require.True(t, bytes.Equal(primary, receive(t, equipment.data, "request").Frame), "from the client, body %d", i)
		require.NoError(t, peer.Send(answer))
		require.True(t, bytes.Equal(answer, client.Next(t, testpeer.Data)), "reply to the client, body %d", i)
	}
}

// Messages keep their order in each direction, and what waited for the client comes first.
func TestMessages_KeepTheirOrder(t *testing.T) {
	t.Parallel()

	const n = 500

	equipment := newScripted(t, nil)
	h := newHarness(t)
	client, peer := h.pair(equipment)
	h.disconnect(equipment.addr, client)

	for i := range uint32(n) {
		if i%2 == 0 {
			require.NoError(t, peer.Send(event(i)))
		} else {
			require.NoError(t, peer.Send(notice(i)))
		}
	}

	client = h.connect(equipment.addr)
	client.Select(t)

	for i := range uint32(n) {
		require.NoError(t, client.Send(request(i)))
	}

	for i := range uint32(n) {
		require.Equal(t, i, client.Next(t, testpeer.Data).ID())
		require.Equal(t, i, receive(t, equipment.data, "request").ID())
	}
}

// The reply to a client that has gone reaches nobody, and in particular not the next client.
func TestReply_AfterItsClientHasGone(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)
	client, peer := h.pair(equipment)
	require.NoError(t, client.Send(request(5)))
	require.Equal(t, request(5), receive(t, equipment.data, "request").Frame)
	h.disconnect(equipment.addr, client)

	require.NoError(t, peer.Send(request(5).Reply(), event(6)))
	h.until(equipment.addr, "both messages taken", func(l *link) bool { return l.equipment.held.Len()+l.equipment.dropped == 2 })
	client = h.connect(equipment.addr)
	client.Select(t)
	require.Equal(t, event(6), client.Next(t, testpeer.Data))

	// The next line that ends a leg counts the lost reply, and a loss is a warning whatever the cause.
	require.NoError(t, client.Close())
	h.log.Await(t, 1, "leg ended", "leg", "client", "level", "WARN", "dropped", "1")
}

// What a client sent before it left still reaches the equipment.
func TestRequest_AfterItsClientHasGone(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)
	client, _ := h.pair(equipment)
	held := h.hold(atPicked, false)
	require.NoError(t, client.Send(request(5), request(6)))
	held.wait()
	h.until(equipment.addr, "both requests queued", func(l *link) bool { return l.equipment.out.Len() == 2 })
	h.disconnect(equipment.addr, client)
	held.open()

	require.Equal(t, request(5), receive(t, equipment.data, "request").Frame)
	require.Equal(t, request(6), receive(t, equipment.data, "request").Frame)
}

// go-secs drops a reply that it has read but not delivered when the connection closes.
// The proxy has not seen that reply, so the next client gets the message, and the equipment gets one reply in the end.
func TestReply_ReadButNotDelivered(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t, func(cfg *Config) { cfg.CloseTimeout = 100 * time.Millisecond })
	client, peer := h.pair(equipment)
	held := h.hold(atRead, true)
	require.NoError(t, peer.Send(event(77)))
	require.NoError(t, client.Send(client.Next(t, testpeer.Data).Reply(1)))
	held.wait()
	h.endLeg(equipment.addr, true)
	h.log.Await(t, 1, "leg ended", "leg", "client", "sent_again", "1") // the Close did not wait any longer
	held.open()

	next := h.connect(equipment.addr)
	next.Select(t)
	require.NoError(t, next.Send(next.Next(t, testpeer.Data).Reply(2), request(5)))
	require.Equal(t, event(77).Reply(2), receive(t, equipment.data, "reply").Frame)
	require.Equal(t, request(5), receive(t, equipment.data, "request").Frame)
}

// The equipment counts its messages by itself, and so does go-secs its linktests on each leg.
// When both arrive at the same number, neither may be taken for the other.
func TestSystemBytes_SharedWithALinktest(t *testing.T) {
	t.Parallel()

	reject := func(f testpeer.Frame) testpeer.Frame {
		r := testpeer.NewFrame(testpeer.RejectReq, f.ID())
		r[3] = 4 // entity not selected; byte 2 is 0, the SType of the rejected message

		return r
	}

	t.Run("equipment leg", func(t *testing.T) {
		t.Parallel()

		for _, rejected := range []bool{false, true} {
			probe := make(chan testpeer.Frame, 1000)
			equipment := newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
				if f.SType() != testpeer.LinktestReq {
					return false
				}
				probe <- f

				return true
			})
			h := newHarness(t, func(cfg *Config) {
				cfg.Equipment.Linktest = EquipmentLinktestConfig{Interval: 200 * time.Millisecond, FailThreshold: 1}
			})
			client, peer := h.pair(equipment)

			waiting := receive(t, probe, "linktest")
			require.NoError(t, client.Send(request(waiting.ID())))
			asked := receive(t, equipment.data, "request")

			if rejected {
				require.NoError(t, peer.Send(reject(asked.Frame), waiting.Response()))
			} else {
				require.NoError(t, peer.Send(asked.Reply(7), waiting.Response()))
				require.Equal(t, asked.Reply(7), client.Next(t, testpeer.Data))
			}

			require.NoError(t, peer.Send(receive(t, probe, "next linktest").Response()))
			require.Empty(t, h.log.Lines("leg ended"))
		}
	})

	t.Run("client leg", func(t *testing.T) {
		t.Parallel()

		for _, rejected := range []bool{false, true} {
			equipment := newScripted(t, nil)
			h := newHarness(t, func(cfg *Config) { cfg.Client.Linktest.Interval = 200 * time.Millisecond })
			client, peer := h.pair(equipment)

			next := func(sType byte) testpeer.Frame {
				for {
					f, err := client.Receive()
					require.NoError(t, err)
					if f.SType() == sType {
						return f
					}
				}
			}

			waiting := next(testpeer.LinktestReq)
			require.NoError(t, peer.Send(event(waiting.ID())))
			m := next(testpeer.Data)

			if rejected {
				require.NoError(t, client.Send(reject(m), waiting.Response()))
			} else {
				require.NoError(t, client.Send(m.Reply(7), waiting.Response()))
				require.Equal(t, m.Reply(7), receive(t, equipment.data, "reply").Frame)
			}

			require.NoError(t, client.Send(next(testpeer.LinktestReq).Response()))
			require.Empty(t, h.log.Lines("leg ended"))
		}
	})
}

// Control messages stay on their side: each peer's linktest is answered by the proxy at once,
// whether the other side is there, busy or gone, and the other side never sees it.
func TestLinktest_StaysOnItsSide(t *testing.T) {
	t.Parallel()

	var fromProxy atomic.Int64

	answers := make(chan testpeer.Frame, 1000)
	equipment := newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
		switch f.SType() {
		case testpeer.LinktestReq:
			fromProxy.Add(1)
		case testpeer.LinktestRsp:
			answers <- f
		default:
		}

		return false
	})
	h := newHarness(t, func(cfg *Config) {
		cfg.Client.Linktest.Interval = time.Hour
		cfg.Equipment.Linktest.Interval = 0
	})
	client, peer := h.pair(equipment)

	probe := func(id uint32) {
		require.NoError(t, peer.Send(testpeer.NewFrame(testpeer.LinktestReq, id)))
		require.Equal(t, id, receive(t, answers, "answer to the equipment's linktest").ID())
	}

	probe(1)
	require.NoError(t, client.Send(testpeer.NewFrame(testpeer.LinktestReq, 2)))
	f, err := client.Receive() // the first frame since the Select, so the equipment's linktest did not cross
	require.NoError(t, err)
	require.Equal(t, testpeer.NewFrame(testpeer.LinktestRsp, 2), f)

	// While a write to the other side is under way.
	held := h.hold(atPicked, true)
	require.NoError(t, peer.Send(event(77)))
	held.wait()
	probe(3)
	held.open()
	require.Equal(t, event(77), client.Next(t, testpeer.Data))

	h.disconnect(equipment.addr, client)
	probe(4)
	require.Zero(t, fromProxy.Load(), "a linktest crossed the proxy")
}

// Equipment that hangs has to be visible to the client: its link drops, and no client gets in until the equipment answers again.
func TestEquipment_Hangs(t *testing.T) {
	t.Parallel()

	var hangs atomic.Bool

	equipment := newScripted(t, func(_ *testpeer.Raw, _ testpeer.Frame) bool { return hangs.Load() })
	h := newHarness(t, func(cfg *Config) {
		cfg.Equipment.T6 = 100 * time.Millisecond
		cfg.Equipment.Linktest = EquipmentLinktestConfig{Interval: 50 * time.Millisecond, FailThreshold: 2}
	})
	client, _ := h.pair(equipment)
	hangs.Store(true)
	client.Closed(t)

	for range 3 {
		status, reason := testpeer.Connect(t, h.addr, equipment.addr).Answer(t)
		require.Equal(t, http.StatusBadGateway, status)
		require.Contains(t, reason, "the equipment did not accept the Select")
	}

	hangs.Store(false)
	h.connect(equipment.addr).Select(t)
}

// Equipment that stops reading must not stop the client's linktests; both links end when the write to the equipment times out.
func TestEquipment_StopsReading(t *testing.T) {
	t.Parallel()

	const writeTimeout = time.Second

	equipment, _ := blocksOn(t, testpeer.Data)
	h := newHarness(t, func(cfg *Config) {
		cfg.Equipment.WriteTimeout = writeTimeout
		cfg.QueueSize = 100 << 20
		cfg.Client.Linktest.Interval = time.Hour // the client below expects answers only
	})
	client, _ := h.pair(equipment)

	big := make([]byte, 15<<20)
	start := time.Now()
	require.NoError(t, client.Send(testpeer.NewData(1, 7, 3, 1, big...), testpeer.NewData(1, 7, 3, 2, big...), testpeer.NewData(1, 7, 3, 3, big...)))

	answered := 0
	for id := uint32(10); ; id++ {
		if client.Send(testpeer.NewFrame(testpeer.LinktestReq, id)) != nil {
			break
		}

		f, err := client.Receive()
		if err != nil || f.SType() == testpeer.SeparateReq {
			break
		}
		require.Equal(t, id, f.ID())
		answered++
	}

	require.GreaterOrEqual(t, time.Since(start), writeTimeout)
	require.Greater(t, answered, 10)
	ended := h.log.Await(t, 1, "leg ended", "leg", "equipment")
	require.Contains(t, ended[0]["cause"], "IOError")
	require.Contains(t, ended[0]["cause"], "write")
}

// A client that stops reading must not stop the equipment's linktests, and only the client's link ends.
func TestClient_StopsReading(t *testing.T) {
	t.Parallel()

	const writeTimeout = time.Second

	answers := make(chan testpeer.Frame, 1000)
	equipment := newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
		if f.SType() == testpeer.LinktestRsp {
			answers <- f
		}

		return false
	})
	h := newHarness(t, func(cfg *Config) {
		cfg.Client.WriteTimeout = writeTimeout
		cfg.MaxClientAway = time.Minute
		cfg.QueueSize = 100 << 20
	})
	_, peer := h.pair(equipment)

	big := make([]byte, 15<<20)
	start := time.Now()
	require.NoError(t, peer.Send(event(1, big...), event(2, big...), event(3, big...)))

	for id := uint32(10); h.live(equipment.addr)(); id++ {
		require.NoError(t, peer.Send(testpeer.NewFrame(testpeer.LinktestReq, id)))
		require.Equal(t, id, receive(t, answers, "answer to a linktest").ID())
	}
	require.GreaterOrEqual(t, time.Since(start), writeTimeout)
	require.Less(t, time.Since(start), 5*writeTimeout)

	// The next client gets all three.
	next := h.connect(equipment.addr)
	next.Select(t)
	for id := range uint32(3) {
		m := next.Next(t, testpeer.Data)
		require.Equal(t, id+1, m.ID())
		require.Len(t, m, 10+len(big))
	}
	require.Empty(t, h.log.Lines("leg ended", "leg", "equipment"))
}

// The machine of a client can vanish without closing its socket.
// The proxy's own linktest finds that out, although events for the client keep the line busy.
func TestClient_VanishesWithoutAClose(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t, func(cfg *Config) {
		cfg.Client.T6 = 200 * time.Millisecond
		cfg.Client.Linktest.Interval = 200 * time.Millisecond
	})
	_, peer := h.pair(equipment) // from here on the client neither reads nor closes

	start, sent := time.Now(), uint32(0)
	for h.live(equipment.addr)() {
		sent++
		require.NoError(t, peer.Send(event(sent)))
		require.Less(t, time.Since(start), 5*time.Second)
		<-time.After(10 * time.Millisecond) // the line has to look busy, not full
	}

	next := h.connect(equipment.addr)
	next.Select(t)
	for id := range sent {
		require.Equal(t, id+1, next.Next(t, testpeer.Data).ID())
	}
	ended := h.log.Lines("leg ended", "leg", "client")
	require.Len(t, ended, 1)
	require.Contains(t, ended[0]["cause"], "linktest")
	require.Positive(t, ended[0]["sent_again"])
	require.LessOrEqual(t, ended[0]["sent_again"], float64(sent)) // the last ones may have come after the end of the leg
}

// HSMS-SS has no Deselect, so any ends the leg, also when a new Select right behind it would hide it, or when it is malformed.
func TestDeselect_EndsTheLeg(t *testing.T) {
	t.Parallel()

	malformed := testpeer.NewFrame(testpeer.DeselectReq, 9)
	malformed[0], malformed[3] = 0, 5

	otherPType := testpeer.NewFrame(testpeer.DeselectReq, 9)
	otherPType[4] = 1

	for _, tt := range []struct {
		name  string
		frame testpeer.Frame
		ends  bool
	}{
		{"well formed", testpeer.NewFrame(testpeer.DeselectReq, 9), true},
		{"malformed", malformed, true},
		{"another PType", otherPType, false},
	} {
		for _, fromClient := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, from the client %v", tt.name, fromClient), func(t *testing.T) {
				t.Parallel()

				equipment := newScripted(t, answering)
				h := newHarness(t)
				client, peer := h.pair(equipment)

				from, leg := peer, "equipment"
				if fromClient {
					from, leg = client, "client"
				}

				if !tt.ends {
					require.NoError(t, from.Send(tt.frame))
					require.NoError(t, client.Send(request(5)))
					client.Next(t, testpeer.Data)
					require.Empty(t, h.log.Lines("leg ended"))

					return
				}

				require.NoError(t, from.Send(tt.frame, testpeer.NewFrame(testpeer.SelectReq, 10)))
				h.log.Await(t, 1, "leg ended", "leg", leg, "cause", "the peer sent a Deselect.req")

				if fromClient {
					require.Empty(t, h.log.Lines("leg ended", "leg", "equipment"))
				} else {
					h.log.Await(t, 1, "leg ended", "leg", "client", "cause", "the connection to the equipment has ended")
				}

				h.enter(equipment.addr, 5).await(t, 5)
			})
		}
	}
}

// A message whose first write failed was never delivered, so it must stay, however old it is.
func TestExpiry_KeepsWhatNobodyReceived(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t, func(cfg *Config) {
		cfg.MaxClientAway = 500 * time.Millisecond
		cfg.Client.WriteTimeout = time.Second
	})
	_, peer := h.pair(equipment)
	big := make([]byte, 15<<20) // more than the buffers of both sockets take
	require.NoError(t, peer.Send(event(1, big...)))

	next := h.play(equipment.addr, 5) // refused while the first client is live
	next.board.Await(t, "refusal", func() bool { return next.status == http.StatusConflict })
	h.eventually("write timeout", func() bool { return !h.live(equipment.addr)() })
	next = h.enter(equipment.addr, 5)
	next.await(t, 1)
	require.Empty(t, h.log.Lines("leg ended", "leg", "equipment"))
}

// A message that clients receive and never answer is forgotten after maxClientAway, counted from its arrival.
func TestExpiry_ForgetsWhatNobodyAnswers(t *testing.T) {
	t.Parallel()

	const limit = 700 * time.Millisecond

	equipment := newScripted(t, answering)
	h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = limit })
	client, peer := h.pair(equipment)
	start := time.Now()
	require.NoError(t, peer.Send(event(77)))
	client.Next(t, testpeer.Data)

	for again := 0; ; again++ {
		h.disconnect(equipment.addr, client)
		client = h.connect(equipment.addr)
		client.Select(t)
		require.NoError(t, client.Send(request(5)))

		// What waited in the proxy comes before the reply to the request.
		if client.Next(t, testpeer.Data).ID() == 5 {
			require.GreaterOrEqual(t, time.Since(start), limit)
			require.Positive(t, again)

			break
		}

		require.Less(t, time.Since(start), 10*limit)
		client.Next(t, testpeer.Data)
		<-time.After(limit / 10)
	}
	require.Empty(t, h.log.Lines("leg ended", "leg", "equipment"))
}

// queueSize counts both directions of one target together, and one target only.
func TestQueueSize(t *testing.T) {
	t.Parallel()

	const part = 9 << 20 // half of it fits, and all of it does not

	h := newHarness(t, func(cfg *Config) { cfg.QueueSize = 17 << 20 })
	one, other := newScripted(t, nil), newScripted(t, nil)
	client, peer := h.pair(one)
	_, otherPeer := h.pair(other)
	queued := func(target string, want int64) {
		h.until(target, "bytes in the queues", func(l *link) bool { return l.equipment.bytes == want })
	}

	require.NoError(t, otherPeer.Send(event(1, make([]byte, part)...)))
	queued(other.addr, messageOverhead+part)
	require.NoError(t, peer.Send(event(1, make([]byte, part)...)))
	client.Next(t, testpeer.Data) // it stays queued, because it is not answered
	queued(one.addr, messageOverhead+part)
	require.Empty(t, h.log.Lines("leg ended"))

	require.NoError(t, client.Send(testpeer.NewData(1, 7, 3, 2, make([]byte, part)...)))
	client.Closed(t)

	ended := h.log.Await(t, 1, "leg ended", "leg", "equipment")
	require.Equal(t, "more than queueSize is queued", ended[0]["cause"])
	require.Equal(t, "ERROR", ended[0]["level"])
	require.EqualValues(t, 2, ended[0]["dropped"])
	require.Equal(t, one.addr, ended[0]["target"])
	require.True(t, h.live(other.addr)())
}

// The time without a client counts from the end of the client's leg.
func TestAway(t *testing.T) {
	t.Parallel()

	const limit = 600 * time.Millisecond

	// gone waits for the end of the equipment leg and checks how long it took since start.
	gone := func(t *testing.T, h *harness, start time.Time, limit time.Duration) {
		t.Helper()
		ended := h.log.Await(t, 1, "leg ended", "leg", "equipment", "cause", "the client stayed away")
		assert.Equal(t, "WARN", ended[0]["level"])
		assert.GreaterOrEqual(t, time.Since(start), limit)
		assert.Less(t, time.Since(start), limit+400*time.Millisecond)
	}

	t.Run("the equipment gets a Separate", func(t *testing.T) {
		t.Parallel()

		separated := make(chan testpeer.Frame, 1)
		equipment := newScripted(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
			if f.SType() == testpeer.SeparateReq {
				separated <- f
			}

			return false
		})
		h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = limit })
		client, _ := h.pair(equipment)
		start := time.Now()
		require.NoError(t, client.Close())
		receive(t, separated, "Separate")
		gone(t, h, start, limit)
		h.eventually("link forgotten", func() bool { return h.link(equipment.addr) == nil })
	})

	t.Run("no client ever became ready", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = limit })
		start := time.Now()
		h.connect(equipment.addr) // and no Select
		gone(t, h, start, limit)
	})

	t.Run("a slow clean-up gives no extra time", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = limit })
		client, _ := h.pair(equipment)
		held := h.hold(atClosing, true)
		start := time.Now()
		require.NoError(t, client.Close())
		held.wait()
		gone(t, h, start, limit)
	})

	t.Run("attempts that fail neither extend nor shorten it", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = limit })
		client, _ := h.pair(equipment)
		start := time.Now()
		h.disconnect(equipment.addr, client)

		for i := 0; time.Since(start) < limit*9/10; i++ {
			client = h.connect(equipment.addr, "Hsms-Max-Client-Away: "+[]string{"1h", "1ms"}[i%2])
			h.disconnect(equipment.addr, client) // it had no Select
			<-time.After(limit / 20)
		}
		gone(t, h, start, limit)
	})

	t.Run("a client that comes back in time starts it anew", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = limit })
		client, _ := h.pair(equipment)

		// The timer of the first absence has run out, and its goroutine is held before it can act.
		held := h.hold(atAway, false)
		h.disconnect(equipment.addr, client)
		held.wait()
		client = h.connect(equipment.addr)
		client.Select(t)
		h.eventually("client ready", h.live(equipment.addr))
		start := time.Now()
		h.disconnect(equipment.addr, client)
		held.open()
		gone(t, h, start, limit)
		require.Len(t, equipment.conns, 1)
	})
}

// The settings of a client count from the moment it is ready; until then those of the previous client do.
func TestSettings_CountOnceTheClientIsReady(t *testing.T) {
	t.Parallel()

	const limit = 700 * time.Millisecond

	for _, away := range []string{"1h", "1ms"} {
		t.Run(away, func(t *testing.T) {
			t.Parallel()

			equipment := newScripted(t, answering)
			h := newHarness(t)
			client, peer := h.pair(equipment, "Hsms-Max-Client-Away: "+limit.String(), "Hsms-Resend-Unanswered: true")
			require.NoError(t, peer.Send(event(77)))
			client.Next(t, testpeer.Data)

			// The clean-up is held while another client asks for something else, and leaves.
			held := h.hold(atClosing, true)
			start := time.Now()
			require.NoError(t, client.Close())
			held.wait()

			other := testpeer.Connect(t, h.addr, equipment.addr, "Hsms-Max-Client-Away: "+away, "Hsms-Resend-Unanswered: false")
			h.until(equipment.addr, "other client waits", func(l *link) bool { return l.waiting != nil })
			require.NoError(t, other.Close())
			h.until(equipment.addr, "other client gone", func(l *link) bool { return l.waiting == nil })
			held.open()

			// The event was kept for the next client, and the absence ends when the first client had asked for.
			ended := h.log.Await(t, 1, "leg ended", "leg", "client")
			assert.EqualValues(t, 1, ended[0]["sent_again"])
			h.log.Await(t, 1, "leg ended", "leg", "equipment", "cause", "the client stayed away")
			assert.GreaterOrEqual(t, time.Since(start), limit)
			assert.Less(t, time.Since(start), limit+400*time.Millisecond)
		})
	}
}

// Each target is served by itself: a stuck one does not hold up the others.
func TestTargets_AreIndependent(t *testing.T) {
	t.Parallel()

	stuck, _ := silent(t)
	good := newScripted(t, answering)
	h := newHarness(t)

	h.play(stuck.addr, 1)
	receive(t, stuck.conns, "connection to the stuck equipment")
	h.enter(good.addr, 2).await(t, 2)
}

// A client that comes while the connection to the equipment is still closing waits; the next one is made only then.
func TestEquipment_OneConnectionAtATime(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newHarness(t)
	h.pair(equipment)
	held := h.hold(atClosing, false)
	h.endLeg(equipment.addr, false)
	held.wait()
	next := testpeer.Connect(t, h.addr, equipment.addr)
	h.until(equipment.addr, "client waits", func(l *link) bool { return l.waiting != nil })
	require.Never(t, func() bool { return len(equipment.conns) > 1 }, 100*time.Millisecond, 5*time.Millisecond, "a second connection")
	held.open()
	status, reason := next.Answer(t)
	require.Equal(t, http.StatusOK, status, reason)
	require.Len(t, equipment.conns, 2)
}

// Clients race for a target whose link lives only moments without one.
// The equipment must never see two connections at once, and nothing may be left in the end.
func TestLinks_MadeAndForgotten(t *testing.T) {
	t.Parallel()

	var (
		former  *leg
		overlap int
	)

	equipment := newScripted(t, answering).addr
	h := newHarness(t, func(cfg *Config) { cfg.MaxClientAway = 2 * time.Millisecond })
	h.onStart(func(g *leg) {
		// Only the proxy's side can tell: the equipment hears of the close later if a packet is lost.
		if g.equipment == nil {
			if former != nil && former.socket.SetDeadline(time.Time{}) == nil {
				overlap++
			}
			former = g
		}
	})

	// The pauses are about as long as a link lives, so clients come before, at and after its end.
	made := func() int { return len(h.log.Lines("leg ended", "leg", "equipment")) }

	var wg sync.WaitGroup
	for i := range uint32(4) {
		wg.Go(func() {
			for n, start := i, time.Now(); made() < 50 && time.Since(start) < testpeer.Timeout; n++ {
				conn, err := net.Dial("tcp", h.addr)
				if !assert.NoError(t, err) {
					return
				}

				client := &testpeer.Raw{Conn: conn}
				_, _ = fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nHost: x\r\n\r\n", equipment)

				if status, _, _ := client.ReadAnswer(); status == http.StatusOK && n%2 == 0 {
					_ = client.Send(testpeer.NewFrame(testpeer.SelectReq, 1), request(n))
					_, _ = client.Receive()
				}
				_ = client.Close()

				<-time.After(time.Duration(rand.Int64N(int64(8 * time.Millisecond)))) //nolint:gosec // any numbers do
			}
		})
	}
	wg.Wait()

	h.eventually("links forgotten", func() bool { return h.link(equipment) == nil })
	h.onStart(nil)
	require.Zero(t, overlap, "a connection to the equipment was made while the former was open")
	require.GreaterOrEqual(t, made(), 50, "links made")
}
