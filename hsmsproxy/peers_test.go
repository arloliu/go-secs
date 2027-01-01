package hsmsproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arloliu/go-secs/hsmsproxy/internal/testpeer"
	"github.com/arloliu/go-secs/v2/hsmsss"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newPeers runs n proxies that find each other.
func newPeers(t *testing.T, n int, changes ...func(*Config)) []*harness {
	t.Helper()

	listeners := make([]net.Listener, 0, n)
	addrs := make([]string, 0, n)

	for range n {
		ln := listen(t)
		listeners = append(listeners, ln)
		addrs = append(addrs, ln.Addr().String())
	}

	proxies := make([]*harness, 0, n)
	for _, ln := range listeners {
		proxies = append(proxies, newPeer(t, ln, peersAt(addrs...), changes...))
	}

	return proxies
}

func listen(t *testing.T) net.Listener {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	return ln
}

// peersAt returns a lookup that finds addrs.
func peersAt(addrs ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return slices.Clone(addrs), nil }
}

// fakePeer accepts connections, answers the first bytes on each with the same text, and keeps it open until the other side closes it.
type fakePeer struct {
	addr  string
	asked chan struct{} // one value for each connection on which something came
	left  chan struct{} // one for each that the other side has closed
}

func newFakePeer(t *testing.T, answer string) *fakePeer {
	t.Helper()

	ln := listen(t)
	p := &fakePeer{addr: ln.Addr().String(), asked: make(chan struct{}, 1000), left: make(chan struct{}, 1000)}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go func() {
				_, _ = conn.Read(make([]byte, 1024))
				p.asked <- struct{}{}
				_, _ = io.WriteString(conn, answer)
				_, _ = io.Copy(io.Discard, conn)
				_ = conn.Close()
				p.left <- struct{}{}
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })

	return p
}

// newExclusive starts an equipment that keeps its first connection, and refuses the Select of any other one meanwhile.
// drop ends the connection that it keeps.
func newExclusive(t *testing.T) (equipment *scripted, drop func()) {
	t.Helper()

	var kept atomic.Pointer[testpeer.Raw]

	equipment = newScripted(t, func(r *testpeer.Raw, f testpeer.Frame) bool {
		if f.SType() != testpeer.SelectReq || kept.CompareAndSwap(nil, r) {
			return answering(r, f)
		}

		refused := f.Response()
		refused[3] = 1 // communication already active
		_ = r.Send(refused)

		return true
	})

	return equipment, func() { _ = kept.Swap(nil).Close() }
}

// knock sends a CONNECT and returns the status of the answer, and the proxy that a redirect names.
func (h *harness) knock(target string) (client *testpeer.Raw, status int, peer string) {
	h.t.Helper()

	client = testpeer.Connect(h.t, h.addr, target)
	status, peer = answerOf(h.t, client)

	return client, status, peer
}

func answerOf(t *testing.T, client *testpeer.Raw) (status int, peer string) {
	t.Helper()
	require.NoError(t, client.SetReadDeadline(time.Now().Add(testpeer.Timeout)))

	answer, err := http.ReadResponse(bufio.NewReader(client), &http.Request{Method: http.MethodConnect})
	require.NoError(t, err)
	require.NoError(t, answer.Body.Close())
	require.True(t, answer.Close || answer.StatusCode == http.StatusOK, "the answer does not say that the socket ends")

	return answer.StatusCode, answer.Header.Get(peerHeader)
}

// requireRedirect checks that a client of target is sent to the proxy to.
func (h *harness) requireRedirect(target string, to *harness) {
	h.t.Helper()

	client, status, peer := h.knock(target)
	require.Equal(h.t, http.StatusTemporaryRedirect, status)
	require.Equal(h.t, to.addr, peer)
	client.Closed(h.t)
}

// requireWorks checks that messages pass between a client and its equipment.
func requireWorks(t *testing.T, client *testpeer.Raw) {
	t.Helper()
	require.NoError(t, client.Send(request(7)))
	require.EqualValues(t, 7, client.Next(t, testpeer.Data).ID())
}

func (h *harness) warnings() int {
	return len(h.log.Lines("peers did not answer")) + len(h.log.Lines("peers not found"))
}

// A peer learns whether this proxy has a target, and the question leaves no trace.
func TestPeers_Question(t *testing.T) {
	t.Parallel()

	question := func(h *harness, target string) int {
		h.t.Helper()
		status, _ := testpeer.Request(h.t, h.addr,
			"GET /link?target="+url.QueryEscape(target)+" HTTP/1.1\r\nHost: x\r\n\r\n").Answer(h.t)

		return status
	}

	t.Run("link up, and then cleaned up", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, nil)
		h := newPeers(t, 1)[0]
		require.Equal(t, http.StatusNotFound, question(h, equipment.addr))
		require.Nil(t, h.link(equipment.addr), "the question made a link")

		_, peer := h.pair(equipment)
		require.Equal(t, http.StatusOK, question(h, equipment.addr))

		closing := h.hold(atClosing, false)
		require.NoError(t, peer.Close())
		closing.wait()
		require.Equal(t, http.StatusOK, question(h, equipment.addr), "the clean-up is not finished")
		closing.open()
		h.eventually("link forgotten", func() bool { return h.link(equipment.addr) == nil })
		require.Equal(t, http.StatusNotFound, question(h, equipment.addr))
		require.Empty(t, h.log.Lines("client refused"))
	})

	t.Run("dial under way", func(t *testing.T) {
		t.Parallel()

		target := unreachable(t)
		h := newPeers(t, 1, func(cfg *Config) { cfg.Equipment.ConnectTimeout = time.Minute })[0]
		testpeer.Connect(t, h.addr, target)
		h.eventually("link made", func() bool { return h.link(target) != nil })
		require.Equal(t, http.StatusOK, question(h, target))
	})

	t.Run("spelling of the target", func(t *testing.T) {
		t.Parallel()

		h := newPeers(t, 1)[0]
		links := func(change func(links map[string]*link)) {
			h.Proxy.mu.Lock()
			defer h.Proxy.mu.Unlock()
			change(h.links)
		}
		links(func(links map[string]*link) {
			links["tool-1:5000"], links["[2001:db8::1]:5000"], links["[fe80::1%eth0]:5000"] = &link{}, &link{}, &link{}
		})

		for _, target := range []string{"tool-1:5000", "TOOL-1:05000", "[2001:db8::1]:5000", "[2001:DB8:0::1]:5000", "[fe80::1%eth0]:5000"} {
			require.Equal(t, http.StatusOK, question(h, target), target)

			has, err := ask(t.Context(), h.addr, target)
			require.NoError(t, err)
			require.True(t, has, target)
		}

		for _, target := range []string{"", "tool-1", "tool-1:0", ":5000"} {
			require.Equal(t, http.StatusBadRequest, question(h, target), target)
		}

		links(func(links map[string]*link) { clear(links) })
	})

	t.Run("other requests", func(t *testing.T) {
		t.Parallel()

		h := newPeers(t, 1)[0]
		for i, line := range []string{"GET /", "GET /link/", "POST /link?target=x:1", "PUT /link"} {
			status, reason := testpeer.Request(t, h.addr, line+" HTTP/1.1\r\nHost: x\r\n\r\n").Answer(t)
			require.Equal(t, http.StatusMethodNotAllowed, status, line)
			require.Contains(t, reason, "only CONNECT")
			h.log.Await(t, i+1, "client refused", "status", "405")
		}
	})

	t.Run("the proxy stops", func(t *testing.T) {
		t.Parallel()

		h := newPeers(t, 1)[0]
		require.NoError(t, h.Close())

		w := httptest.NewRecorder()
		h.handle(w, httptest.NewRequest(http.MethodGet, "/link?target=x:1", nil))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
	})
}

// A proxy without peers.address looks nothing up.
func TestPeers_Off(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	h := newPeer(t, listen(t), func(context.Context) ([]string, error) {
		t.Error("the proxy looks for peers")

		return nil, errors.New("no peers")
	}, func(cfg *Config) { cfg.Peers.Address = "" })
	h.pair(equipment)
}

// The lookup returns an address for each proxy, with the port of the setting.
func TestPeers_Lookup(t *testing.T) {
	t.Parallel()

	for address, want := range map[string]string{
		"127.0.0.1:7000": "127.0.0.1:7000", "[2001:db8::1]:7000": "[2001:db8::1]:7000", "localhost:7000": "127.0.0.1:7000",
	} {
		cfg := testConfig()
		cfg.Peers.Address = address
		p, err := New(cfg, nil)
		require.NoError(t, err)

		addrs, err := p.lookup(t.Context())
		require.NoError(t, err)
		require.Contains(t, addrs, want)
		require.NoError(t, p.Close())
	}
}

// One proxy that looks for peers finds only itself, and behaves like one that is alone.
func TestPeers_OnlyThisOne(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, answering)
	h := newPeers(t, 1)[0]

	for i := range uint32(5) {
		client := h.enter(equipment.addr, i)
		client.await(t, i)
		h.disconnect(equipment.addr, client.raw)
	}

	require.Len(t, equipment.conns, 1)
	require.Empty(t, h.log.Lines("client redirected"))
	require.Zero(t, h.warnings())
}

// A peer that gives no usable answer counts as one that does not have the target, so the client gets in here.
func TestPeers_NoAnswer(t *testing.T) {
	t.Parallel()

	const timeout = 300 * time.Millisecond

	web := func(t *testing.T, h http.HandlerFunc) string {
		t.Helper()

		s := httptest.NewServer(h)
		t.Cleanup(s.Close)

		return s.Listener.Addr().String()
	}

	for _, tt := range []struct {
		name string
		peer func(t *testing.T) string // none means that the lookup fails
		warn string
		why  string
		wait time.Duration
	}{
		{"the lookup fails", nil, "peers not found", "no such host", 0},
		{"connection refused", func(t *testing.T) string {
			t.Helper()

			ln := listen(t)
			require.NoError(t, ln.Close())

			return ln.Addr().String()
		}, "peers did not answer", "connection refused", 0},
		{"silence", func(t *testing.T) string {
			t.Helper()

			return newFakePeer(t, "").addr
		}, "peers did not answer", "i/o timeout", timeout},
		{"another protocol", func(t *testing.T) string {
			t.Helper()

			return newFakePeer(t, "SSH-2.0-OpenSSH_9.6\r\n").addr
		}, "peers did not answer", "malformed HTTP", 0},
		{"a yes behind a header that is too long", func(t *testing.T) string {
			t.Helper()

			return newFakePeer(t, "HTTP/1.1 200 OK\r\nX: "+strings.Repeat("x", maxHeaderBytes)+"\r\nContent-Length: 0\r\n\r\n").addr
		}, "peers did not answer", "unexpected EOF", 0},
		{"a proxy that knows no peers", func(t *testing.T) string {
			t.Helper()

			return newHarness(t).addr
		}, "peers did not answer", "405 Method Not Allowed", 0},
		{"a redirect to one that would say yes", func(t *testing.T) string {
			t.Helper()
			yes := web(t, func(http.ResponseWriter, *http.Request) {})

			return web(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://"+yes+"/link", http.StatusFound)
			})
		}, "peers did not answer", "302 Found", 0},
		{"a proxy that stops", func(t *testing.T) string {
			t.Helper()

			return web(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
		}, "", "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ln := listen(t)
			lookup := func(context.Context) ([]string, error) { return nil, errors.New("no such host") }

			if tt.peer != nil {
				lookup = peersAt(tt.peer(t), ln.Addr().String())
			}

			equipment := newScripted(t, nil)
			h := newPeer(t, ln, lookup, func(cfg *Config) { cfg.Peers.Timeout = timeout })

			// The client waits longer than its proxy does.
			start := time.Now()
			_, err := testpeer.ConnectClient(t, h.addr, equipment.addr, hsmsss.ProxySettings{},
				testpeer.Options{SS: []hsmsss.Option{hsmsss.WithConnectTimeout(testpeer.Timeout)}})
			require.NoError(t, err)
			require.GreaterOrEqual(t, time.Since(start), tt.wait)
			require.Len(t, equipment.conns, 1)

			if tt.warn == "" {
				require.Zero(t, h.warnings())

				return
			}

			require.Equal(t, 1, h.warnings())
			line := h.log.Lines(tt.warn, "level", "WARN", "target", equipment.addr)
			require.Len(t, line, 1)

			if tt.peer == nil {
				require.Equal(t, tt.why, line[0]["error"])

				return
			}

			require.Len(t, line[0]["peers"], 1, "this proxy has answered")
			require.Contains(t, fmt.Sprint(line[0]["peers"]), tt.why)
		})
	}
}

// The first yes counts at once, and ends the questions that have no answer yet.
func TestPeers_FirstYesCounts(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	owner := newPeers(t, 1)[0]
	owner.pair(equipment)

	silent := newFakePeer(t, "")
	ln := listen(t)
	h := newPeer(t, ln, peersAt(silent.addr, owner.addr, ln.Addr().String()), func(cfg *Config) { cfg.Peers.Timeout = time.Hour })
	h.requireRedirect(equipment.addr, owner)
	require.Zero(t, h.warnings())
	h.log.Await(t, 1, "client redirected", "level", "INFO", "target", equipment.addr, "peer", owner.addr)
	require.Empty(t, h.log.Lines("client refused"))
	require.Nil(t, h.link(equipment.addr))
}

// A yes counts as soon as its headers are there, whatever happens to the body.
func TestPeers_YesWithAnUnfinishedBody(t *testing.T) {
	t.Parallel()

	for _, header := range []string{"Content-Length: 1", "Transfer-Encoding: chunked"} {
		yes := newFakePeer(t, "HTTP/1.1 200 OK\r\n"+header+"\r\n\r\n")
		h := newPeer(t, listen(t), peersAt(yes.addr), func(cfg *Config) { cfg.Peers.Timeout = time.Hour })
		_, status, peer := h.knock("127.0.0.1:1")
		require.Equal(t, http.StatusTemporaryRedirect, status)
		require.Equal(t, yes.addr, peer)
		receive(t, yes.left, "end of the question")
	}
}

// The questions end when the client leaves, and nothing is dialed for it.
func TestPeers_ClientLeavesDuringTheQuestions(t *testing.T) {
	t.Parallel()

	equipment := newScripted(t, nil)
	silent := newFakePeer(t, "")
	h := newPeer(t, listen(t), peersAt(silent.addr), func(cfg *Config) { cfg.Peers.Timeout = time.Hour })
	asked := h.hold(atAsked, false)

	client := testpeer.Connect(t, h.addr, equipment.addr)
	receive(t, silent.asked, "question")
	require.NoError(t, client.Close())
	receive(t, silent.left, "end of the question")
	asked.wait()
	asked.open()
	require.NoError(t, h.Close()) // it waits for the request
	require.Empty(t, equipment.conns)
	require.Zero(t, h.warnings())
}

// A client that left after the last answer takes nothing from a newer one that waits.
func TestPeers_ClientLeavesAfterTheQuestions(t *testing.T) {
	t.Parallel()

	equipment, answer := silent(t)
	h := newPeers(t, 1)[0]
	asked := h.hold(atAsked, false)

	ctx, leave := context.WithCancel(t.Context())
	r := httptest.NewRequestWithContext(ctx, http.MethodConnect, equipment.addr, nil)
	r.Header.Set("Hsms-T6", "3s")

	over := make(chan struct{})
	go func() {
		h.handle(httptest.NewRecorder(), r)
		close(over)
	}()
	asked.wait()

	newer := testpeer.Connect(t, h.addr, equipment.addr, "Hsms-T6: 7s")
	receive(t, equipment.conns, "connection to the equipment")
	leave()
	asked.open()
	receive(t, over, "end of the first request")

	h.read(equipment.addr, func(l *link) {
		require.NotNil(t, l.waiting, "the newer client lost its place")
		require.Equal(t, 7*time.Second, l.asked.equipment.T6)
	})
	answer()

	status, _ := newer.Answer(t)
	require.Equal(t, http.StatusOK, status)
	require.Empty(t, equipment.conns, "a second connection to the equipment")
}

// Two proxies that dial the same equipment leave it with the connection that it accepted first.
func TestPeers_BothDial(t *testing.T) {
	t.Parallel()

	// Both clients come before any proxy has the target.
	held := func(t *testing.T) (equipment *scripted, proxies []*harness, clients []*testpeer.Raw, asked []*gate) {
		t.Helper()

		equipment, _ = newExclusive(t)
		proxies = newPeers(t, 2)

		for _, h := range proxies {
			asked = append(asked, h.hold(atAsked, false))
			clients = append(clients, testpeer.Connect(t, h.addr, equipment.addr))
		}

		asked[0].wait()
		asked[1].wait()

		return equipment, proxies, clients, asked
	}

	t.Run("two clients", func(t *testing.T) {
		t.Parallel()

		equipment, proxies, clients, asked := held(t)
		asked[0].open()
		status, _ := answerOf(t, clients[0])
		require.Equal(t, http.StatusOK, status)
		clients[0].Select(t)

		asked[1].open()
		status, _ = answerOf(t, clients[1])
		require.Equal(t, http.StatusBadGateway, status)
		require.Len(t, equipment.conns, 2, "both proxies have dialed")

		proxies[1].eventually("link forgotten", func() bool { return proxies[1].link(equipment.addr) == nil })
		proxies[1].requireRedirect(equipment.addr, proxies[0])
		requireWorks(t, clients[0])
	})

	// The client gives up at the first proxy and tries the second; one of the two dials is slower than the other.
	for name, slow := range map[string]int{"one client, the first dial is slower": 0, "one client, the second dial is slower": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			equipment, proxies, clients, asked := held(t)
			fast := 1 - slow
			started := proxies[slow].hold(atStart, false)

			asked[slow].open()
			started.wait() // connected, and nothing sent yet
			asked[fast].open()
			receive(t, equipment.up, "connection of the faster proxy")
			require.NoError(t, clients[0].Close())

			// A third proxy that hears of the slower one first sends a client there.
			third := newPeer(t, listen(t), peersAt(proxies[slow].addr))
			third.requireRedirect(equipment.addr, proxies[slow])
			redirected := testpeer.Connect(t, proxies[slow].addr, equipment.addr, "Hsms-Max-Client-Away: 1h")
			proxies[slow].until(equipment.addr, "redirected client waits", func(l *link) bool {
				return l.waiting != nil && l.waiting.settings.maxClientAway == time.Hour
			})
			started.open()
			status, _ := answerOf(t, redirected)
			require.Equal(t, http.StatusBadGateway, status)
			proxies[slow].eventually("link forgotten", func() bool { return proxies[slow].link(equipment.addr) == nil })

			if fast == 1 {
				status, _ := answerOf(t, clients[1])
				require.Equal(t, http.StatusOK, status)
				clients[1].Select(t)
				requireWorks(t, clients[1])
			} else {
				client, status, _ := proxies[fast].knock(equipment.addr)
				require.Equal(t, http.StatusOK, status)
				client.Select(t)
				requireWorks(t, client)
			}

			proxies[slow].requireRedirect(equipment.addr, proxies[fast])
			require.Empty(t, proxies[fast].log.Lines("leg ended", "leg", "equipment"))
			require.Empty(t, equipment.up, "the equipment accepted another connection")
		})
	}
}

// What the proxy knows about its own targets can change before it asks or dials.
func TestPeers_TargetMovesMeanwhile(t *testing.T) {
	t.Parallel()

	t.Run("from here to a peer", func(t *testing.T) {
		t.Parallel()

		equipment, drop := newExclusive(t)
		proxies := newPeers(t, 2)
		former, _ := proxies[0].pair(equipment)
		proxies[0].disconnect(equipment.addr, former)

		looked := proxies[0].hold(atLooked, false)
		late := testpeer.Connect(t, proxies[0].addr, equipment.addr)
		looked.wait()
		drop()
		proxies[0].eventually("link forgotten", func() bool { return proxies[0].link(equipment.addr) == nil })
		client, _ := proxies[1].pair(equipment)

		looked.open()
		status, _ := answerOf(t, late)
		require.Equal(t, http.StatusBadGateway, status)
		proxies[0].eventually("link forgotten", func() bool { return proxies[0].link(equipment.addr) == nil })
		proxies[0].requireRedirect(equipment.addr, proxies[1])
		requireWorks(t, client)
	})

	// The proxy then finds itself among those it asks.
	t.Run("from nobody to here", func(t *testing.T) {
		t.Parallel()

		equipment := newScripted(t, answering)
		h := newPeers(t, 2)[0]
		looked := h.hold(atLooked, false)
		late := testpeer.Connect(t, h.addr, equipment.addr)
		looked.wait()
		other, _ := h.pair(equipment)
		h.disconnect(equipment.addr, other)

		looked.open()
		status, peer := answerOf(t, late)
		require.Equal(t, http.StatusTemporaryRedirect, status)
		require.Equal(t, h.addr, peer)

		client := h.connect(equipment.addr)
		client.Select(t)
		requireWorks(t, client)
		require.Len(t, equipment.conns, 1)
	})
}

// A proxy that its peers cannot reach keeps the link to its equipment until maxClientAway, whatever the others do.
func TestPeers_OwnerOutOfReach(t *testing.T) {
	t.Parallel()

	equipment, _ := newExclusive(t)
	owner := newPeers(t, 1, func(cfg *Config) { cfg.MaxClientAway = 100 * time.Millisecond })[0]
	away := owner.hold(atAway, false)
	client, _ := owner.pair(equipment)
	owner.disconnect(equipment.addr, client)

	h := newPeer(t, listen(t), peersAt(newFakePeer(t, "").addr), func(cfg *Config) { cfg.Peers.Timeout = 50 * time.Millisecond })

	for range 3 {
		_, status, _ := h.knock(equipment.addr)
		require.Equal(t, http.StatusBadGateway, status)
	}

	away.wait()
	owner.read(equipment.addr, func(l *link) { require.False(t, l.equipment.ended) })
	away.open()
	owner.log.Await(t, 1, "leg ended", "leg", "equipment", "cause", endedByAbsence)
}

// A stop ends the questions, however long they may take, and leaves nothing behind.
//
//nolint:paralleltest // see TestStop_LeavesNothing
func TestPeers_StopLeavesNothing(t *testing.T) {
	patient := func(cfg *Config) { cfg.Peers.Timeout = time.Hour }

	leavesNothing(t, "during the lookup", func(t *testing.T) *harness {
		t.Helper()

		begun := make(chan struct{})
		h := newPeer(t, listen(t), func(ctx context.Context) ([]string, error) {
			close(begun)
			<-ctx.Done()

			return nil, ctx.Err()
		}, patient)
		testpeer.Connect(t, h.addr, "127.0.0.1:1")
		receive(t, begun, "lookup")
		t.Cleanup(func() { assert.Zero(t, h.warnings()) })

		return h
	})

	leavesNothing(t, "during a question", func(t *testing.T) *harness {
		t.Helper()

		silent := newFakePeer(t, "")
		h := newPeer(t, listen(t), peersAt(silent.addr), patient)
		client := testpeer.Connect(t, h.addr, "127.0.0.1:1")
		receive(t, silent.asked, "question")

		// After a byte that comes now net/http no longer watches the socket, so only the stop itself can end the question.
		_, err := client.Write([]byte("x"))
		require.NoError(t, err)
		<-time.After(20 * time.Millisecond) // for net/http to read it
		t.Cleanup(func() { assert.Zero(t, h.warnings()) })

		return h
	})

	peer := unreachable(t) // longer than the stop, or its end would end the connect
	leavesNothing(t, "while a peer does not accept the connection", func(t *testing.T) *harness {
		t.Helper()

		asked := make(chan struct{})
		h := newPeer(t, listen(t), func(context.Context) ([]string, error) {
			close(asked)

			return []string{peer}, nil
		}, patient)
		testpeer.Connect(t, h.addr, "127.0.0.1:1")
		receive(t, asked, "lookup")
		<-time.After(20 * time.Millisecond) // for the connect to begin

		return h
	})

	leavesNothing(t, "between the last answer and the dial", func(t *testing.T) *harness {
		t.Helper()

		equipment := newScripted(t, nil)
		h := newPeers(t, 1)[0]
		asked := h.hold(atAsked, false)
		testpeer.Connect(t, h.addr, equipment.addr)
		asked.wait()

		go func() {
			for !h.stopping() {
				<-time.After(time.Millisecond)
			}
			asked.open()
		}()
		t.Cleanup(func() { assert.Empty(t, equipment.conns) })

		return h
	})

	leavesNothing(t, "during a redirect that nobody reads", func(t *testing.T) *harness {
		t.Helper()

		equipment := newScripted(t, nil)
		owner := newPeers(t, 1)[0]
		owner.pair(equipment)

		ln := newPipeListener()
		h := newPeer(t, ln, peersAt(owner.addr), patient)
		connectPipe(t, ln, "CONNECT "+equipment.addr+" HTTP/1.1\r\nHost: x\r\n\r\n")
		h.log.Await(t, 1, "client redirected")

		return h
	})
}
