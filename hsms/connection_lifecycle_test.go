package hsms

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newLifeConn builds a connection engine wired to a scripted mockTransport for the lifecycle
// tests, and registers a cleanup Close so no generation / supervisor goroutine leaks across a
// -count run. It returns the concrete engine and the mock so tests can drive and inspect it.
func newLifeConn(t *testing.T, script mockScript) (*connection, *mockTransport) {
	t.Helper()

	mt := &mockTransport{startFn: script}
	conn, err := NewConnection(DefaultConnectionConfig(), mt)
	require.NoError(t, err)

	c, ok := conn.(*connection)
	require.True(t, ok, "NewConnection must return the concrete *connection")

	t.Cleanup(func() { _ = c.Close() }) // idempotent; ErrNotOpen if never opened

	return c, mt
}

// currentEpochForTest is the in-package accessor the reaction test uses to lock the REAL
// epoch write lock (spec §7.E teeth-check).
func (c *connection) currentEpochForTest() *epoch { return c.cur.Load() }

// requireSelected waits (subscription-free bounded poll) for the FSM to reach Selected.
func requireSelected(t *testing.T, c *connection) {
	t.Helper()
	require.Eventually(t, func() bool { return c.State() == SelectedState }, time.Second, time.Millisecond)
}

// ── Open ──────────────────────────────────────────────────────────────────────

// TestOpen_DoubleOpenNoOpNoHang: a second Open on a LIVE generation returns ErrAlreadyOpen as a
// no-op — it must NEVER <-e.done on a live generation (H6). Teeth: an unconditional <-e.done on
// the live gen hangs and this times out.
func TestOpen_DoubleOpenNoOpNoHang(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))

	done := make(chan error, 1)
	go func() { done <- c.Open(t.Context(), OpenBackground) }()

	select {
	case err := <-done:
		require.ErrorIs(t, err, ErrAlreadyOpen)
	case <-time.After(time.Second):
		t.Fatal("double Open hung — must no-op, never <-done on a live generation (H6)")
	}
}

// TestOpen_WaitSelectedHonorsCtx: OpenWaitSelected returns the caller ctx error when selection
// never completes within the deadline.
func TestOpen_WaitSelectedHonorsCtx(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransportNeverSelects())
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	require.ErrorIs(t, c.Open(ctx, OpenWaitSelected), context.DeadlineExceeded)
}

// TestOpen_BackgroundReturns: OpenBackground returns promptly after kickoff (before selection).
func TestOpen_BackgroundReturns(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())

	done := make(chan error, 1)
	go func() { done <- c.Open(t.Context(), OpenBackground) }()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("OpenBackground must return promptly after kickoff")
	}

	requireSelected(t, c) // and selection still completes in the background
}

// TestOpen_TrNilError: Open on a connection built without a transport returns an error.
func TestOpen_TrNilError(t *testing.T) {
	conn, err := NewConnection(DefaultConnectionConfig(), nil)
	require.NoError(t, err)

	c, ok := conn.(*connection)
	require.True(t, ok)
	require.Error(t, c.Open(context.Background(), OpenBackground))
}

// TestOpenCloseReopenRestartsSupervisorNoClosedChannelPanic: Open after Close must create a FRESH supervisor
// (no send-on-closed panic from reusing stopped channels), and handlers registered once persist across cycles.
// Runs under -race -count to expose the closed-channel race (the reopen race).
func TestOpenCloseReopenRestartsSupervisorNoClosedChannelPanic(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())

	var count atomic.Int64
	c.AddConnStateChangeHandler(func(_, _ ConnState) { count.Add(1) }) // registered ONCE

	for range 3 {
		require.NoError(t, c.Open(t.Context(), OpenBackground))
		requireSelected(t, c)
		require.NoError(t, c.Close())
	}

	require.Positive(t, count.Load(), "handler persists across Open/Close cycles; no closed-channel panic on reopen")
}

// TestOpenCloseReopen_DataMessageChanPersists verifies that a channel registered via
// AddDataMessageChan before the first Open (edge case 8: registration is permanent for the
// connection's lifetime) still receives inbound messages after a Close/Open cycle, exactly like
// a registered DataMessageHandler.
func TestOpenCloseReopen_DataMessageChanPersists(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())

	ch := make(chan *DataMessage, 1)
	c.AddDataMessageChan(ch) // registered ONCE, before any Open

	for range 3 {
		require.NoError(t, c.Open(t.Context(), OpenBackground))
		requireSelected(t, c)

		msg := mustDataMsg(t)
		c.recvDataMsgOn(0, c.Done(), msg) // promoted from the embedded session; exercises the live epoch's Done()

		select {
		case got := <-ch:
			require.Same(t, msg, got, "the channel registered before the first Open must keep receiving after reopen")
		case <-time.After(time.Second):
			t.Fatal("channel registered before Open did not receive after reopen")
		}

		require.NoError(t, c.Close())
	}
}

// TestOpen_WhileReconnectingReturnsErrAlreadyOpen (H6 guard fix): a second Open in the
// reconnect inter-generation window — supervisor alive (shutdown==false) but cur points at
// a done-closed epoch — must return ErrAlreadyOpen, NOT build a second supervisor.
//
// Teeth: with the old cur-done-based H6 guard, this Open would pass the guard (done closed)
// and store a second supervisor over the first, whose goroutines nobody would ever stop.
// Verify by temporarily reverting Open's guard to the cur.done select: the ErrAlreadyOpen
// assertion fails.
func TestOpen_WhileReconnectingReturnsErrAlreadyOpen(t *testing.T) {
	// A long T5 keeps the reconnect loop parked in its backoff throughout the test window.
	// Close interrupts it via reconnectCancel so the test still finishes promptly.
	c, mt := newLifeConn(t, withMockTransport())
	require.NoError(t, c.UpdateConfigOptions(WithT5(500*time.Millisecond)))

	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	prevEpoch := c.cur.Load()
	mt.simulateReadError(io.EOF) // involuntary drop → reconnect loop starts, T5 backoff begins

	// Wait for the prior epoch to be fully torn down (prevEpoch.done closes). At this point:
	//   cur  → done-closed epoch (just torn down)
	//   supervisor → alive, shutdown==false
	// This is the exact window where the old cur-done H6 guard incorrectly allowed a reopen.
	select {
	case <-prevEpoch.done:
	case <-time.After(3 * time.Second):
		t.Fatal("prior epoch must tear down (done must close) within 3s")
	}

	// Second Open must be rejected as ErrAlreadyOpen (supervisor alive, shutdown==false).
	// It must NOT build a second supervisor.
	openDone := make(chan error, 1)
	go func() { openDone <- c.Open(t.Context(), OpenBackground) }()
	select {
	case err := <-openDone:
		require.ErrorIs(t, err, ErrAlreadyOpen,
			"Open in reconnect window (cur done-closed, supervisor alive) must return ErrAlreadyOpen (H6)")
	case <-time.After(time.Second):
		t.Fatal("second Open in reconnect window must return promptly")
	}

	// Close must complete promptly and cleanly after the rejected second Open.
	closeDone := make(chan error, 1)
	go func() { closeDone <- c.Close() }()
	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Close hung after a no-op second Open (H6 fix)")
	}
}

// ── Close ─────────────────────────────────────────────────────────────────────

// TestClose_ReturnsBoundedAndClean: Close after a Selected open returns promptly (bounded) and
// cleanly, leaves the FSM NotConnected, and is idempotent.
func TestClose_ReturnsBoundedAndClean(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	start := time.Now()
	require.NoError(t, c.Close())
	require.Less(t, time.Since(start), 2*time.Second, "Close must be bounded")
	require.Equal(t, NotConnectedState, c.State())
	require.NoError(t, c.Close()) // idempotent
}

// TestClose_BeforeOpenReturnsErrNotOpen: Close before any Open returns ErrNotOpen (no nil-deref).
func TestClose_BeforeOpenReturnsErrNotOpen(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())
	require.ErrorIs(t, c.Close(), ErrNotOpen)
}

// TestClose_IdempotentReCloseDoesNotHang: a second Close (after the first ran sup.stop(), so
// run() exited and events has no reader) short-circuits to the prior result — it must NOT block
// on a blocking inject(evClose) onto the now-unread events channel.
func TestClose_IdempotentReCloseDoesNotHang(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)
	require.NoError(t, c.Close()) // first close: drives teardown + sup.stop()

	// Fill the supervisor's now-unread events buffer so a second requestClose's inject would
	// block forever WITHOUT the already-stopped short-circuit AND the runDone backstop.
	// run() has exited, so these direct sends fill the buffer to capacity.
	s := c.sup.Load()
	for range cap(s.events) {
		select {
		case s.events <- fsmCommand{ev: evTCPUp}:
		default:
		}
	}

	done := make(chan error, 1)
	go func() { done <- c.Close() }() // second close: must short-circuit
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("re-Close hung — Close must short-circuit when the supervisor already stopped")
	}
}

// TestClose_WhileNotSelectedDoesNotHang: OpenBackground returns before selection; Close while
// the FSM is still NotSelected (TCP up, not selected) must tear down and return — NOT block on
// e.done because no transition-to-NotConnected fired.
func TestClose_WhileNotSelectedDoesNotHang(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransportThatConnectsButNeverSelects())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	require.Eventually(t, func() bool { return c.State() == NotSelectedState }, time.Second, time.Millisecond)

	done := make(chan error, 1)
	go func() { done <- c.Close() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close while NotSelected hung")
	}
}

// TestClose_WhileDialingNotConnectedDoesNotHang: Close while the FSM is still NotConnected
// (dial in progress, no TCPUp) must ensure-teardown of the pinned epoch from NotConnected —
// where no transition fires — and return.
func TestClose_WhileDialingNotConnectedDoesNotHang(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransportThatNeverConnects())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	require.Equal(t, NotConnectedState, c.State())

	done := make(chan error, 1)
	go func() { done <- c.Close() }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close while dialing (NotConnected) hung — evClose must ensure teardown from NotConnected")
	}
}

// TestClose_RefusesLinkThatComesUpWhileClosing drives a link that comes up for the first time
// after the FSM goroutine has read NotConnected for the Close and before it tears the generation down.
// The generation must already be over at that point:
// a link admitted there would leave State() at NotSelected or Selected on a closed connection,
// because the Close found nothing to undo and nothing is processed after it.
func TestClose_RefusesLinkThatComesUpWhileClosing(t *testing.T) {
	cases := map[string]func(t *testing.T, c *connection){
		"TCP-up": func(_ *testing.T, c *connection) {
			c.TCPUp(fakeConn{})
		},
		"TCP-up and Select": func(t *testing.T, c *connection) {
			c.TCPUp(fakeConn{})
			assert.False(t, c.CommitSelected())
		},
		"TCP-up naming its generation": func(t *testing.T, c *connection) {
			assert.False(t, c.TCPUpFromGeneration(c.CurrentGeneration(), fakeConn{}), "the transport must be told to close the socket itself")
			assert.Nil(t, c.currentEpochForTest().liveConn(), "a refused socket must not be adopted")
		},
	}

	for name, comeUp := range cases {
		t.Run(name, func(t *testing.T) {
			c, _ := newLifeConn(t, func(context.Context, TransportRuntime) error { return nil }) // the link is not up yet
			require.NoError(t, c.Open(t.Context(), OpenBackground))

			ran := false
			c.sup.Load().testHookAfterStateLoad = func(ev fsmEvent) {
				if ev == evClose {
					ran = true
					comeUp(t, c)
				}
			}

			require.NoError(t, c.Close())
			require.True(t, ran, "the link must have come up inside the Close")
			require.Equal(t, NotConnectedState, c.State())
		})
	}
}

// TestClose_DropsLinkThatComesUpJustBeforeClosing is the other side of that cutoff:
// the link is already being admitted when the Close reaches the generation, so the Close has to wait for it and then drop it.
// Reading the state before that wait would miss the link and leave State() at NotSelected.
// The generation must still be live when the drop is handled, as for any Close that finds a link:
// a reply that arrives before the teardown is delivered.
func TestClose_DropsLinkThatComesUpJustBeforeClosing(t *testing.T) {
	c, _ := newLifeConn(t, func(context.Context, TransportRuntime) error { return nil }) // the link is not up yet

	var events []LifecycleEvent // written by the notifier, which Close joins
	cancel := c.SubscribeLifecycle(func(ev LifecycleEvent) { events = append(events, ev) })
	defer cancel()

	live := false // written by the FSM goroutine, which Close joins
	c.testHookReactBeforeCurLoad = func() { live = c.liveEpoch(c.CurrentGeneration()) != nil }

	require.NoError(t, c.Open(t.Context(), OpenBackground))

	sup := c.sup.Load()
	admitting, release := make(chan struct{}), make(chan struct{})
	committed := make(chan bool, 1)

	go func() {
		committed <- sup.commitWith(0, func() bool {
			close(admitting)
			<-release

			return sup.state.CompareAndSwap(uint32(NotConnectedState), uint32(NotSelectedState))
		}, evTCPUp, CauseLocalOpen)
	}()
	<-admitting

	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()

	// A waiting writer makes TryRLock fail: the Close has reached the generation.
	waiting := func() bool {
		if c.genGate.TryRLock() {
			c.genGate.RUnlock()

			return false
		}

		return true
	}
	assert.Eventually(t, waiting, 2*time.Second, time.Millisecond)
	close(release)

	require.True(t, <-committed)
	require.NoError(t, <-closed)
	require.Equal(t, NotConnectedState, c.State())
	require.Len(t, events, 1, "the drop must be reported, and nothing after it")
	require.True(t, live)
	require.Equal(t, NotSelectedState, events[0].Previous)
	require.Equal(t, NotConnectedState, events[0].Current)
	require.Equal(t, CauseLocalClose, events[0].Cause)
}

// TestClose_UnblocksStalledDataMessageChanConsumer verifies AddDataMessageChan's Close
// interaction (Item 1 of the v2.4 final review): a consumer that never drains its channel does
// NOT make Close burn the full close timeout. teardown cancels the generation ctx (e.cancel, the
// first statement in epoch.teardown, run when the supervisor reacts to evClose) well before
// Close's e.wait() can return anything else, so the delivery select in recvDataMsg
// (case <-s.rt.Done()) unblocks immediately — Close returns nil well inside the close timeout,
// and the in-flight message delivery is simply dropped (at-most-once), UNLIKE a func handler
// that blocks forever, which nothing here can preempt.
//
// Close's OWN timing is made to depend on this, not just the delivery goroutine's.
// The delivery goroutine below is joined by mockTransport.Stop (armHeldRouteData), the mock's stand-in for epoch.stopTransport —
// the SAME hook a real transport's Stop is bound to (connection_lifecycle.go: e.stopTransport = c.tr.Stop).
// epoch.join calls that hook bounded by the close-timeout deadline.
// If the delivery never unblocks, Stop blocks until that deadline, epoch.join reports ErrCloseTimeout,
// and Close itself times out.
//
// Teeth-check: remove `case <-s.rt.Done()` from the channel-delivery select in session.go (recvDataMsg).
// This test then observes Close ITSELF taking the full close timeout and returning ErrCloseTimeout,
// reproducing the exact (false) behavior the old godoc described.
func TestClose_UnblocksStalledDataMessageChanConsumer(t *testing.T) {
	c, mt := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	// A close timeout generous enough that, if the documented "burns the full timeout" claim were true, Close would take the whole duration —
	// the elapsed-time assertion below then catches a regression instead of merely being consistent with either outcome.
	require.NoError(t, c.UpdateConfigOptions(WithCloseTimeout(3*time.Second)))

	ch := make(chan *DataMessage) // unbuffered, never drained: delivery blocks with no reader
	c.AddDataMessageChan(ch)

	// Signals that the delivery goroutine below has run past the func-handler stage and is
	// about to enter the channel-delivery select — the point at which it blocks on the full
	// channel. A channel-close signal, not a sleep (300-testing.md async rules).
	handlerRan := make(chan struct{})
	c.AddDataMessageHandler(func(*DataMessage, SECS2Endpoint) { close(handlerRan) })

	// Drives delivery through the real receive path:
	// rt.RouteData is exactly what a real recv loop calls per inbound frame (connection_runtime.go).
	// mockTransport.Stop below joins this goroutine the way epoch teardown joins a real recv loop.
	msg := mustDataMsg(t)
	mt.armHeldRouteData(mt.runtime(), msg)
	<-handlerRan // the delivery goroutine is now parked in the channel-delivery select

	start := time.Now()
	closeErr := make(chan error, 1)
	go func() { closeErr <- c.Close() }()

	select {
	case err := <-closeErr:
		require.NoError(t, err, "Close must unblock the stalled delivery promptly, not report ErrCloseTimeout")
		require.Less(t, time.Since(start), 2*time.Second, "Close must return well inside the 3s close timeout, not burn it")
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return — a stalled channel consumer must not wedge Close")
	}
}

// TestClose_BlockedFuncHandlerBurnsCloseTimeout is the other half of the Item 1 contrast in
// AddDataMessageChan's godoc.
// Unlike a stalled channel consumer (TestClose_UnblocksStalledDataMessageChanConsumer above),
// a func handler that blocks forever is NOT preemptible by teardown's ctx cancellation:
// recvDataMsg's handler loop (for _, h := range handlers { h(msg, s) }) calls each handler
// directly, with no select on rt.Done() to escape through.
// Close must therefore burn the full close timeout and report ErrCloseTimeout.
func TestClose_BlockedFuncHandlerBurnsCloseTimeout(t *testing.T) {
	c, mt := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	require.NoError(t, c.UpdateConfigOptions(WithCloseTimeout(200*time.Millisecond)))

	handlerRunning := make(chan struct{})
	block := make(chan struct{}) // released after the assertion, so the handler goroutine does not leak past this test
	c.AddDataMessageHandler(func(*DataMessage, SECS2Endpoint) {
		close(handlerRunning)
		<-block // nothing in Close's teardown can unblock this
	})

	msg := mustDataMsg(t)
	mt.armHeldRouteData(mt.runtime(), msg)
	<-handlerRunning // the handler is now blocked, mid-delivery

	start := time.Now()
	closeErr := make(chan error, 1)
	go func() { closeErr <- c.Close() }()

	select {
	case err := <-closeErr:
		require.ErrorIs(t, err, ErrCloseTimeout, "a blocked func handler must burn the full close timeout")
		require.GreaterOrEqual(t, time.Since(start), 200*time.Millisecond, "Close must not return before the close timeout elapses")
	case <-time.After(2 * time.Second):
		close(block)
		t.Fatal("Close did not return at all — even the burn-the-timeout path must be bounded")
	}

	close(block)
}

// ── NotConnected reaction (farewell Separate) ───────────────────────────────────

// TestReaction_GracefulSendsFarewellSeparate: a graceful Close from Selected writes exactly one
// courtesy Separate.req (§7.E).
func TestReaction_GracefulSendsFarewellSeparate(t *testing.T) {
	c, mt := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)
	require.NoError(t, c.Close())

	require.Equal(t, 1, mt.separateWrites(), "graceful teardown from Selected writes one farewell Separate")
}

// TestReaction_ReplyDuringFarewellReachesItsSender: a reply that arrives while a Close writes its Separate.req
// still completes the request that waits for it.
// Dropping it would let the request time out, and a linktest that times out counts as a failure of the link.
func TestReaction_ReplyDuringFarewellReachesItsSender(t *testing.T) {
	c, mt := newLifeConn(t, withMockTransport())
	req := NewLinktestReq([4]byte{0, 0, 0, 9})
	rsp, err := NewLinktestRsp(req)
	require.NoError(t, err)

	waiting, answered := make(chan struct{}), make(chan error, 1)
	c.testHookBeforeReplyWait = func() { close(waiting) } // the request is written and has released the write lock
	mt.writeFn = func(_ context.Context, conn net.Conn, bufs net.Buffers) error {
		require.NoError(t, mt.captureWrite(conn, bufs))

		if mt.separateWrites() == 0 {
			return nil // the request
		}

		assert.True(t, c.RouteReplyFromGeneration(c.CurrentGeneration(), rsp))

		select {
		case err := <-answered:
			assert.NoError(t, err)
		case <-time.After(2 * time.Second):
			assert.Fail(t, "the request must be answered before the farewell ends")
		}

		return nil
	}

	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	go func() {
		_, err := c.WriteMessageFromGeneration(context.Background(), c.CurrentGeneration(), req)
		answered <- err
	}()
	<-waiting

	require.NoError(t, c.Close())
	require.Equal(t, 1, mt.separateWrites())
}

// TestReaction_CommsFailureSendsNoSeparate: a comms-failure teardown (read error → TCPDown)
// sends NO Separate — the link is already gone (§9.1.1).
func TestReaction_CommsFailureSendsNoSeparate(t *testing.T) {
	c, mt := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	mt.simulateReadError(io.EOF) // drives TCPDown(comms-failure)
	require.Eventually(t, func() bool { return c.State() == NotConnectedState }, time.Second, time.Millisecond)

	require.Equal(t, 0, mt.separateWrites(), "comms-failure teardown sends NO Separate (§9.1.1)")
}

// TestReaction_FarewellNeverBlocksTeardown: holding the REAL epoch write lock (as a wedged
// W-bit writer would) must not make the farewell block teardown — the farewell TryLock fails,
// it is skipped, and the unconditional closeSocket() still runs so Close is bounded (§7.E).
// Teeth: a blocking Lock() in the farewell hangs this test.
func TestReaction_FarewellNeverBlocksTeardown(t *testing.T) {
	c, _ := newLifeConn(t, withMockTransport())
	require.NoError(t, c.Open(t.Context(), OpenBackground))
	requireSelected(t, c)

	e := c.currentEpochForTest()
	e.writeMu.Lock()
	defer e.writeMu.Unlock()

	start := time.Now()
	require.NoError(t, c.Close())
	require.Less(t, time.Since(start), 2*time.Second, "farewell must not block teardown behind a held writeMu (§7.E)")
}

// ── cfg atomic-swap race ────────────────────────────────────────────────────────

// TestUpdateConfigOptions_ConcurrentWithReads: concurrent UpdateConfigOptions writers vs
// Timers/SessionID readers must be -race clean (the atomic.Pointer swap never mutates the live
// config in place). Teeth: reverting UpdateConfigOptions to an in-place *c=scratch makes -race
// fail here.
func TestUpdateConfigOptions_ConcurrentWithReads(t *testing.T) {
	_, c := newTestConn(t)

	var wg sync.WaitGroup
	for i := range 8 {
		d := time.Duration(i+1) * time.Second
		wg.Go(func() {
			for range 200 {
				_ = c.UpdateConfigOptions(WithT3(d), WithSessionID(uint16(i))) //nolint:gosec // small test index
			}
		})
	}
	for range 8 {
		wg.Go(func() {
			for range 200 {
				_ = c.Timers()
				_ = c.SessionID()
			}
		})
	}
	wg.Wait()
}
