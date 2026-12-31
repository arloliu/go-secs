package hsmsproxy_test

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy"
	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/arloliu/go-secs/v2/hsmsss"
	"github.com/arloliu/go-secs/v2/secs2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newConfig returns the settings of a proxy for equipments on this machine.
func newConfig() hsmsproxy.Config {
	cfg := hsmsproxy.DefaultConfig()
	cfg.AllowedTargets = []string{"127.0.0.1/32"}
	cfg.Memory.Guard = false

	return cfg
}

// startProxy runs a proxy on a free port and returns its address and its log.
func startProxy(t *testing.T, cfg hsmsproxy.Config) (string, *testpeer.Log) {
	t.Helper()

	log := &testpeer.Log{}
	p, err := hsmsproxy.New(cfg, log.Logger())
	require.NoError(t, err)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	served := make(chan error, 1)
	go func() { served <- p.Serve(ln) }()

	t.Cleanup(func() {
		assert.NoError(t, p.Close())
		assert.NoError(t, <-served)
	})

	return ln.Addr().String(), log
}

// The purpose of the proxy: the client restarts, and the equipment sees one link that never dropped.
func TestClientRestarts(t *testing.T) {
	t.Parallel()

	equipment := testpeer.Equipment(t, testpeer.Options{})
	proxy, log := startProxy(t, newConfig())

	client := testpeer.Client(t, proxy, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{})
	client.AwaitUp(t, 1)
	equipment.AwaitUp(t, 1)

	for i := range 5 {
		// Both directions work.
		reply, err := client.SendDataMessage(t.Context(), 1, 1, true, secs2.A(fmt.Sprint("request ", i)))
		require.NoError(t, err)
		require.Equal(t, fmt.Sprint("request ", i), testpeer.Text(reply))

		event := fmt.Sprint("event ", i)
		require.NoError(t, <-equipment.AsyncEvent(true, event))
		require.Equal(t, 1, client.Count(event))

		require.NoError(t, client.Close())
		log.Await(t, i+1, "leg ended", "leg", "client")

		// These wait for the next client.
		away := fmt.Sprint("while away ", i)
		withoutW := fmt.Sprint("while away, no reply ", i)
		answered := equipment.AsyncEvent(true, away)
		require.NoError(t, <-equipment.AsyncEvent(false, withoutW))

		client = testpeer.Client(t, proxy, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{})
		client.AwaitText(t, away, 1)
		client.AwaitText(t, withoutW, 1)
		require.NoError(t, <-answered, "the equipment gets the reply of the next client")
	}

	assert.Zero(t, equipment.Downs(), "the equipment's link dropped")
	assert.Len(t, log.Lines("leg up", "leg", "equipment"), 1)
	assert.Empty(t, log.Lines("leg ended", "leg", "equipment"))
}

// Each setting of the client has its effect on the equipment's side, where the configuration of the proxy says otherwise.
func TestClientSettings(t *testing.T) {
	t.Parallel()

	t.Run("T6", func(t *testing.T) {
		t.Parallel()

		target := testpeer.RawEquipment(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
			return f.SType() == testpeer.SelectReq // no answer
		})
		cfg := newConfig()
		cfg.Equipment.T6 = time.Minute
		proxy, _ := startProxy(t, cfg)

		_, err := testpeer.ConnectClient(t, proxy, target, hsmsss.ProxySettings{T6: new(200 * time.Millisecond)}, testpeer.Options{})
		require.ErrorContains(t, err, "502 Bad Gateway")
		require.ErrorContains(t, err, "the equipment did not accept the Select")
		require.ErrorContains(t, err, "T6")
	})

	t.Run("T8", func(t *testing.T) {
		t.Parallel()

		target := testpeer.RawEquipment(t, func(r *testpeer.Raw, f testpeer.Frame) bool {
			if f.SType() != testpeer.SelectReq {
				return false
			}

			assert.NoError(t, r.Send(f.Response()))
			_, err := r.Write([]byte{0, 0, 0, 10, 0}) // and the rest of this message never comes
			assert.NoError(t, err)

			return true
		})
		cfg := newConfig()
		cfg.Equipment.T8 = time.Minute
		proxy, log := startProxy(t, cfg)

		testpeer.Client(t, proxy, target, hsmsss.ProxySettings{T8: new(200 * time.Millisecond)}, testpeer.Options{})
		log.Await(t, 1, "leg ended", "leg", "equipment")
	})

	t.Run("linktest", func(t *testing.T) {
		t.Parallel()

		var probes atomic.Int64

		target := testpeer.RawEquipment(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
			if f.SType() != testpeer.LinktestReq {
				return false
			}
			probes.Add(1)

			return true // no answer
		})
		cfg := newConfig()
		cfg.Equipment.Linktest.Interval = 0
		cfg.Equipment.Linktest.FailThreshold = 100
		proxy, log := startProxy(t, cfg)

		// Its long reconnect delay keeps the equipment from being dialed again.
		client := testpeer.Client(t, proxy, target, hsmsss.ProxySettings{
			T6:                    new(100 * time.Millisecond),
			LinktestInterval:      new(100 * time.Millisecond),
			LinktestFailThreshold: new(2),
		}, testpeer.Options{Conn: []hsms.ConnOption{hsms.WithReconnectBackoff(time.Minute, 1), hsms.WithT5(time.Minute)}})
		client.AwaitDown(t, 1)

		ended := log.Await(t, 1, "leg ended", "leg", "equipment")
		require.Contains(t, ended[0]["cause"], "linktest")
		require.EqualValues(t, 2, probes.Load())
	})

	t.Run("no linktest", func(t *testing.T) {
		t.Parallel()

		var probes atomic.Int64

		target := testpeer.RawEquipment(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
			if f.SType() == testpeer.LinktestReq {
				probes.Add(1)
			}

			return false
		})
		cfg := newConfig()
		cfg.Equipment.Linktest.Interval = 20 * time.Millisecond
		cfg.Client.Linktest.Interval = 50 * time.Millisecond
		proxy, _ := startProxy(t, cfg)

		client := testpeer.Client(t, proxy, target, hsmsss.ProxySettings{LinktestInterval: new(time.Duration(0))}, testpeer.Options{})
		client.AwaitUp(t, 1)
		// The proxy's linktests to the client show that much more time than the 20 ms has passed.
		require.Eventually(t, func() bool { return client.ControlMetrics().LinktestReqRecvCount() >= 5 }, testpeer.Timeout, time.Millisecond)
		require.Zero(t, probes.Load())
	})

	t.Run("max client away", func(t *testing.T) {
		t.Parallel()

		equipment := testpeer.Equipment(t, testpeer.Options{})
		proxy, log := startProxy(t, newConfig())

		client := testpeer.Client(t, proxy, equipment.Addr, hsmsss.ProxySettings{MaxClientAway: new(300 * time.Millisecond)}, testpeer.Options{})
		client.AwaitUp(t, 1)
		_, err := client.SendDataMessage(t.Context(), 1, 1, true, secs2.A("the proxy knows by now that the client is ready"))
		require.NoError(t, err)

		start := time.Now()
		require.NoError(t, client.Close())
		equipment.AwaitDown(t, 1)

		assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
		assert.Less(t, time.Since(start), 5*time.Second, "the proxy's own limit is 40 seconds")
		log.Await(t, 1, "leg ended", "leg", "equipment", "cause", "the client stayed away")
	})

	t.Run("resend unanswered", func(t *testing.T) {
		t.Parallel()

		for _, resend := range []bool{true, false} {
			equipment := testpeer.Equipment(t, testpeer.Options{Conn: []hsms.ConnOption{hsms.WithT3(2 * time.Second)}})
			cfg := newConfig()
			cfg.ResendUnanswered = !resend
			proxy, _ := startProxy(t, cfg)
			settings := hsmsss.ProxySettings{ResendUnanswered: &resend}

			client := testpeer.Client(t, proxy, equipment.Addr, settings, testpeer.Options{Silent: true})
			client.AwaitUp(t, 1)
			answered := equipment.AsyncEvent(true, "event")
			client.AwaitText(t, "event", 1)
			require.NoError(t, client.Close())

			next := testpeer.Client(t, proxy, equipment.Addr, settings, testpeer.Options{})
			next.AwaitUp(t, 1)

			if resend {
				require.NoError(t, <-answered)
			} else {
				require.ErrorIs(t, <-answered, hsms.ErrT3Timeout)
				require.Zero(t, next.Count("event"))
			}
		}
	})

	// Go prints a minute as "1m0s", which is what the client sends.
	t.Run("all together", func(t *testing.T) {
		t.Parallel()

		equipment := testpeer.Equipment(t, testpeer.Options{})
		proxy, _ := startProxy(t, newConfig())

		_, err := testpeer.ConnectClient(t, proxy, equipment.Addr, hsmsss.ProxySettings{
			T6:                    new(time.Minute),
			T8:                    new(90 * time.Second),
			LinktestInterval:      new(2 * time.Hour),
			LinktestFailThreshold: new(4),
			MaxClientAway:         new(1500 * time.Millisecond),
			ResendUnanswered:      new(false),
		}, testpeer.Options{})
		require.NoError(t, err)
	})
}

// A client that is refused learns the status and the reason from the error of its Open.
func TestClientRefused(t *testing.T) {
	t.Parallel()

	free, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	closedPort := free.Addr().String()
	require.NoError(t, free.Close())

	equipment := testpeer.Equipment(t, testpeer.Options{})
	refusing := testpeer.RawEquipment(t, func(r *testpeer.Raw, f testpeer.Frame) bool {
		if f.SType() != testpeer.SelectReq {
			return false
		}

		rsp := f.Response()
		rsp[3] = hsms.SelectStatusAlreadyUsed
		assert.NoError(t, r.Send(rsp))

		return true
	})

	proxy, log := startProxy(t, newConfig())
	live := testpeer.Client(t, proxy, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{})
	live.AwaitUp(t, 1)
	t.Cleanup(func() {
		assert.Zero(t, live.Downs(), "the live client was disturbed")
		assert.Zero(t, equipment.Downs())
	})

	for _, tt := range []struct {
		name, target, status, reason string
	}{
		{"outside allowedTargets", "127.0.0.2:5000", "403 Forbidden", "outside allowedTargets"},
		{"another client is live", equipment.Addr, "409 Conflict", "another client is connected"},
		{"equipment is off", closedPort, "502 Bad Gateway", "refused"},
		{"equipment refuses the Select", refusing, "502 Bad Gateway", "the equipment did not accept the Select"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := testpeer.ConnectClient(t, proxy, tt.target, hsmsss.ProxySettings{}, testpeer.Options{})
			require.ErrorContains(t, err, tt.status)
			require.ErrorContains(t, err, tt.reason)
			assert.NotEmpty(t, log.Lines("client refused", "target", tt.target, "status", tt.status[:3]))
		})
	}
}

// Clients of one proxy restart together, and each gets the messages of its own equipment only.
func TestManyTargets(t *testing.T) {
	t.Parallel()

	const targets, rounds, events = 10, 4, 40

	proxy, log := startProxy(t, newConfig())

	var wg sync.WaitGroup

	for i := range targets {
		equipment := testpeer.Equipment(t, testpeer.Options{})
		client := testpeer.Client(t, proxy, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{})
		client.AwaitUp(t, 1)

		wg.Go(func() {
			clients := []*testpeer.Endpoint{client}

			for round := range rounds {
				results := make([]<-chan error, 0, events)
				for n := range events {
					results = append(results, equipment.AsyncEvent(true, fmt.Sprintf("%d/%d/%d", i, round, n)))

					if n == events/2 {
						assert.NoError(t, clients[round].Close())
						clients = append(clients, testpeer.Client(t, proxy, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{}))
					}
				}

				for _, result := range results {
					assert.NoError(t, <-result)
				}
			}

			for _, c := range clients {
				for _, text := range c.Got() {
					assert.Regexp(t, fmt.Sprintf("^%d/", i), text)
				}
			}
			assert.Zero(t, equipment.Downs())
		})
	}

	wg.Wait()
	assert.Len(t, log.Lines("leg up", "leg", "equipment"), targets)
}

// A client that waits while the proxy stops learns that from the error of its Open.
func TestClientRefused_ProxyStops(t *testing.T) {
	t.Parallel()

	selected := make(chan struct{}, 10)
	target := testpeer.RawEquipment(t, func(_ *testpeer.Raw, f testpeer.Frame) bool {
		if f.SType() == testpeer.SelectReq {
			selected <- struct{}{}
		}

		return f.SType() == testpeer.SelectReq // no answer
	})
	p, addr := start(t, newConfig(), "127.0.0.1:0")

	opened := make(chan error, 1)
	go func() {
		_, err := testpeer.ConnectClient(t, addr, target, hsmsss.ProxySettings{}, testpeer.Options{})
		opened <- err
	}()

	<-selected
	require.NoError(t, p.Close())
	require.Error(t, <-opened) // the stop closes the sockets, so the answer may not get there
}

// start runs a proxy at addr and returns it with its real address.
func start(t *testing.T, cfg hsmsproxy.Config, addr string) (*hsmsproxy.Proxy, string) {
	t.Helper()

	p, err := hsmsproxy.New(cfg, (&testpeer.Log{}).Logger())
	require.NoError(t, err)

	ln, err := net.Listen("tcp", addr)
	require.NoError(t, err)

	served := make(chan error, 1)
	go func() { served <- p.Serve(ln) }()

	t.Cleanup(func() {
		assert.NoError(t, p.Close())
		assert.NoError(t, <-served)
	})

	return p, ln.Addr().String()
}

// A test of a client program can run several proxies, and restart one on its port while the client goes on.
func TestProxy_Embedded(t *testing.T) {
	t.Parallel()

	first, firstAddr := start(t, newConfig(), "127.0.0.1:0")
	_, secondAddr := start(t, newConfig(), "127.0.0.1:0")

	equipments := []*testpeer.Endpoint{testpeer.Equipment(t, testpeer.Options{}), testpeer.Equipment(t, testpeer.Options{})}
	one := testpeer.Client(t, firstAddr, equipments[0].Addr, hsmsss.ProxySettings{}, testpeer.Options{})
	other := testpeer.Client(t, secondAddr, equipments[1].Addr, hsmsss.ProxySettings{}, testpeer.Options{})
	one.AwaitUp(t, 1)
	other.AwaitUp(t, 1)

	require.NoError(t, first.Close())
	one.AwaitDown(t, 1)
	equipments[0].AwaitDown(t, 1)

	start(t, newConfig(), firstAddr)
	one.AwaitUp(t, 2)
	require.NoError(t, <-equipments[0].AsyncEvent(true, "after the restart"))
	require.NoError(t, <-equipments[1].AsyncEvent(true, "all the time"))
	assert.Zero(t, other.Downs())
	assert.Zero(t, equipments[1].Downs())
}

func TestProxy_Close(t *testing.T) {
	t.Parallel()

	t.Run("without a Serve, and twice", func(t *testing.T) {
		t.Parallel()

		p, err := hsmsproxy.New(newConfig(), nil)
		require.NoError(t, err)
		require.NoError(t, p.Close())
		require.NoError(t, p.Close())
	})

	t.Run("before Serve", func(t *testing.T) {
		t.Parallel()

		p, err := hsmsproxy.New(newConfig(), nil)
		require.NoError(t, err)
		require.NoError(t, p.Close())

		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		require.NoError(t, p.Serve(ln))
		_, err = ln.Accept()
		require.ErrorIs(t, err, net.ErrClosed, "Serve has to close its listener")
	})

	t.Run("from many goroutines", func(t *testing.T) {
		t.Parallel()

		p, addr := start(t, newConfig(), "127.0.0.1:0")
		equipment := testpeer.Equipment(t, testpeer.Options{})
		client := testpeer.Client(t, addr, equipment.Addr, hsmsss.ProxySettings{}, testpeer.Options{})
		client.AwaitUp(t, 1)

		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				assert.NoError(t, p.Close())
				_, err := net.Dial("tcp", addr)
				assert.Error(t, err, "Close returned before the proxy had stopped")
			})
		}
		wg.Wait()
		equipment.AwaitDown(t, 1)
	})
}
