package hsmsss

// transport_control_test.go — pin tests for the two control-message deviations reclassified in
// docs/specs/e37-1-hsms-ss-conformance-audit.md's "Deviations reviewed and accepted" section:
// answering an inbound Deselect.req despite E37.1 §7.3's "Deselect shall not be used", and the
// Select responder accepting (and echoing) a non-conformant inbound control SessionID.
//
// The file lives in package hsmsss (not hsmsss_test) because the Deselect test drives the
// unexported *transport / recRT doubles shared with transport_procedures_test.go; the SessionID
// test reuses the loopback-TCP helpers from integration_control_session_id_test.go, which live in
// the same package for the identical reason.

import (
	"context"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/arloliu/go-secs/v2/hsms"
	"github.com/stretchr/testify/require"
)

// TestDeselect_AnsweredDespiteE371Prohibition pins the deviation named in
// docs/specs/e37-1-hsms-ss-conformance-audit.md, "Deviations reviewed and accepted", §7.3:
// E37.1 §7.3 states "Deselect shall not be used" for HSMS-SS, yet handleDeselectReq answers an
// inbound Deselect.req received while Selected with status 0 (success) and transitions
// Selected -> NotSelected, rather than refusing it.
//
// This is the deviation's named pin — see the rationale comment at handleDeselectReq for why it
// is kept, and TestDeselect_WhileSelectedRepliesSuccessAndTransitions /
// TestDeselect_WhileNotSelectedRepliesFailureNoTransition (transport_procedures_test.go) for the
// mechanical coverage of both status branches and the auto-linktest stop.
func TestDeselect_AnsweredDespiteE371Prohibition(t *testing.T) {
	t.Parallel()

	rt := newRecRT()
	rt.setState(hsms.SelectedState)

	tr := newLinktestTransport(t, rt, t.Context())

	req := hsms.NewDeselectReq(0xFFFF, rt.NextSystemBytes())
	tr.handleDeselectReq(tr.wg, req)

	got := rt.lastSent()
	require.NotNil(t, got, "an inbound Deselect.req while Selected must be answered, not refused")
	require.Equal(t, hsms.DeselectRspType, got.Type(), "the answer must be a Deselect.rsp")
	require.Equal(t, byte(hsms.DeselectStatusSuccess), got.HeaderBytes()[3],
		"status must be 0 (success) despite E37.1 §7.3's prohibition on Deselect")
	require.Equal(t, hsms.NotSelectedState, rt.State(),
		"answering must still transition Selected -> NotSelected (rt.SelectLost)")
}

// TestSelectRsp_EchoesNonConformantSessionID pins BOTH halves of the "§8.1 echo" deviation named
// in docs/specs/e37-1-hsms-ss-conformance-audit.md, "Deviations reviewed and accepted":
//
// E37 §8.3.7.1 requires a Select.rsp to echo the Select.req's SessionID.
// E37.1 §8.1 requires every HSMS-SS control message — Select.req included — to carry 0xFFFF.
// The two cannot both be satisfied once a peer sends a non-0xFFFF Select.req: E37.1 says the
// request itself should never have carried anything else, while E37 says the response must carry
// back whatever the request carried.
// We follow E37, which binds the response to the request, rather than second-guessing the
// request's own conformance.
//
// TestPassive_SelectRspMirrorsRequestSessionID (integration_control_session_id_test.go) already
// pins the echo.
// This test pins the SAME resolution from the other side, with the acceptance half
// asserted directly (status 0, not merely an eventual state) rather than incidentally:
// the Select responder does not refuse a non-conformant SessionID either — it commits
// NotSelected -> Selected exactly as it would for a conformant 0xFFFF request.
func TestSelectRsp_EchoesNonConformantSessionID(t *testing.T) {
	t.Parallel()

	const probeSessionID uint16 = 0x1234 // non-conformant: neither 0xFFFF nor testDeviceID

	port := freeLoopbackPort(t)
	conn := newPassiveConn(t, port, hsms.WithSessionID(testDeviceID), hsms.WithLinktestInterval(0))
	require.NoError(t, conn.Open(t.Context(), hsms.OpenBackground))
	t.Cleanup(func() { _ = conn.Close() })

	peer := dialPassive(t, port)
	t.Cleanup(func() { _ = peer.Close() })

	_, err := peer.Write(selectReqFrameWithSessionID(probeSessionID, [4]byte{0x11, 0x22, 0x33, 0x44}))
	require.NoError(t, err)

	rspPayload, err := peerReadFrame(peer, 5*time.Second)
	require.NoError(t, err, "peer must read our Select.rsp")
	require.Equal(t, byte(hsms.SelectRspType), rspPayload[5])

	// Half 1: ACCEPT — status 0 (Communication Established), not refused for the bad SessionID.
	require.Equal(t, byte(hsms.SelectStatusSuccess), rspPayload[3],
		"a non-conformant SessionID must not cause the Select to be refused")
	require.Eventually(t, func() bool { return conn.State() == hsms.SelectedState },
		5*time.Second, 5*time.Millisecond,
		"the responder must commit Selected despite the non-conformant SessionID")

	// Half 2: ECHO — the response mirrors the request's SessionID (E37 §8.3.7.1) instead of
	// substituting 0xFFFF (E37.1 §8.1) or the configured device ID.
	require.Equal(t, probeSessionID, frameSessionID(t, rspPayload),
		"Select.rsp must echo the Select.req SessionID even though the request itself violates E37.1 §8.1")
}

// genRecRT is a recRT that also offers the generation-naming capability, recording the generation
// each disconnect is reported under.
// It is how a test observes WHICH generation this package speaks for, without reaching into hsms.
type genRecRT struct {
	*recRT

	mu          sync.Mutex
	liveGen     uint64
	reportedGen []uint64
	// refuseTCPUp, when true, makes TCPUpFromGeneration report a refusal
	// (as the real core does for a generation that has already ended) instead of recording the socket —
	// the refused-TCP-up teeth tests use it to drive startActive/acceptLoop's refusal branch deterministically,
	// without needing a real generation-gate race.
	refuseTCPUp bool
	// refuseSelectLost is the SelectLost counterpart of refuseTCPUp:
	// the core refuses a Select-lost commit from a generation that has ended (connection.commitGate),
	// and this drives that refusal deterministically,
	// so the stale-Deselect test can observe what the handler does — and must not do — afterwards.
	refuseSelectLost bool
	// droppedSends counts sends this mock refused because the naming generation was not the live one,
	// mirroring what the core does with a straggler's response.
	droppedSends int
	// owedRsps lists what CommitSelectedOwingFromGeneration was called with.
	owedRsps []hsms.Message
	// commits makes CommitSelectedOwingFromGeneration succeed.
	commits bool
}

func newGenRecRT(liveGen uint64) *genRecRT {
	return &genRecRT{recRT: newRecRT(), liveGen: liveGen}
}

func (m *genRecRT) CurrentGeneration() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.liveGen
}

func (m *genRecRT) setLiveGeneration(gen uint64) {
	m.mu.Lock()
	m.liveGen = gen
	m.mu.Unlock()
}

func (m *genRecRT) setRefuseTCPUp(refuse bool) {
	m.mu.Lock()
	m.refuseTCPUp = refuse
	m.mu.Unlock()
}

func (m *genRecRT) setRefuseSelectLost(refuse bool) {
	m.mu.Lock()
	m.refuseSelectLost = refuse
	m.mu.Unlock()
}

func (m *genRecRT) TCPDownFromGeneration(gen uint64, cause error, _ hsms.TransitionCause) {
	m.mu.Lock()
	m.reportedGen = append(m.reportedGen, gen)
	m.mu.Unlock()

	m.TCPDown(cause)
}

func (m *genRecRT) T7ExpiredFromGeneration(gen uint64) {
	m.mu.Lock()
	m.reportedGen = append(m.reportedGen, gen)
	m.mu.Unlock()

	m.T7Expired()
}

func (m *genRecRT) TCPUpFromGeneration(gen uint64, conn net.Conn) bool {
	m.mu.Lock()
	m.reportedGen = append(m.reportedGen, gen)
	refuse := m.refuseTCPUp
	m.mu.Unlock()

	if refuse {
		return false
	}

	m.TCPUp(conn)

	return true
}

func (m *genRecRT) CommitSelectedFromGeneration(gen uint64) bool {
	m.mu.Lock()
	m.reportedGen = append(m.reportedGen, gen)
	m.mu.Unlock()

	return m.CommitSelected()
}

// CommitSelectedOwingFromGeneration records the response the commit takes along.
func (m *genRecRT) CommitSelectedOwingFromGeneration(gen uint64, rsp hsms.Message) bool {
	m.mu.Lock()
	m.owedRsps = append(m.owedRsps, rsp)
	m.mu.Unlock()

	return m.CommitSelectedFromGeneration(gen) || m.commits
}

func (m *genRecRT) SelectLostFromGeneration(gen uint64) bool {
	m.mu.Lock()
	m.reportedGen = append(m.reportedGen, gen)
	refuse := m.refuseSelectLost
	m.mu.Unlock()

	if refuse {
		return false
	}

	m.SelectLost()

	return true
}

// SendAsyncFromGeneration mirrors the core's rule rather than merely recording the call:
// a send named for a generation that is no longer live is DROPPED and counted, never redirected onto the live one.
// Recording it as an ordinary send instead would hide exactly the behavior the stale-response tests exist to prove.
func (m *genRecRT) SendAsyncFromGeneration(ctx context.Context, gen uint64, msg hsms.Message) error {
	m.mu.Lock()
	stale := gen != 0 && gen != m.liveGen
	if stale {
		m.droppedSends++
	}
	m.mu.Unlock()

	if stale {
		return hsms.ErrConnClosed
	}

	return m.SendAsync(ctx, msg)
}

// WriteMessageFromGeneration mirrors SendAsyncFromGeneration's rule on the synchronous path:
// a request named for a generation that is no longer live opens no transaction and writes nothing.
func (m *genRecRT) WriteMessageFromGeneration(ctx context.Context, gen uint64, msg hsms.Message) (hsms.Message, error) {
	m.mu.Lock()
	stale := gen != 0 && gen != m.liveGen
	if stale {
		m.droppedSends++
	}
	m.mu.Unlock()

	if stale {
		return nil, hsms.ErrConnClosed
	}

	return m.WriteMessage(ctx, msg)
}

// DeliverOwnedFrameFromGeneration mirrors the inbound generation fence's contract:
// a frame named for a generation that is no longer live is DROPPED (nil, not an error —
// a stale admission is not a decode failure) rather than delivered through the plain path.
// This mock is here only to keep genRecRT satisfying the widened gencap.GenerationRuntime (genRuntime);
// none of this package's own unit tests exercise it through genRecRT today —
// they drive the wrapper's fallback via recRT (which does NOT satisfy genRuntime) instead.
func (m *genRecRT) DeliverOwnedFrameFromGeneration(gen uint64, frame []byte) error {
	m.mu.Lock()
	stale := gen != 0 && gen != m.liveGen
	m.mu.Unlock()

	if stale {
		return nil
	}

	return m.DeliverOwnedFrame(frame)
}

// RouteReplyFromGeneration mirrors DeliverOwnedFrameFromGeneration for the control-response branch:
// a stale generation's routed reply is reported as "consumed" (true) rather than routed.
// A status-0 Select.rsp routed true is then refused by the commit gate;
// a status-0 Select.rsp routed false would instead trigger a pointless Reject attempt.
func (m *genRecRT) RouteReplyFromGeneration(gen uint64, msg hsms.Message) bool {
	m.mu.Lock()
	stale := gen != 0 && gen != m.liveGen
	m.mu.Unlock()

	if stale {
		return true
	}

	return m.RouteReply(msg)
}

func (m *genRecRT) droppedSendCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.droppedSends
}

// A genRecRT that stops satisfying genRuntime would not fail to compile.
// The transport reaches the capability by type assertion,
// so it would silently fall back to the generation-unaware path,
// and every generation assertion below would keep passing while testing nothing.
// This assertion is what turns that into a build failure.
var _ genRuntime = (*genRecRT)(nil)

func (m *genRecRT) reportedGenerations() []uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]uint64(nil), m.reportedGen...)
}

// TestSeparate_ReportsItsOwnGeneration is the hsmsss half of the stale-disconnect barrier: a peer
// Separate must be reported under the generation of the recv goroutine that READ it, never under
// whichever generation happens to be live when the report lands.
//
// The generation here has already been superseded (the runtime's live generation moved on while the
// recv goroutine was descheduled) — exactly the state an abandoned straggler resumes in. The
// transport must still name its own bundle's generation, which is what lets the core discard the
// report instead of dropping the successor's link.
//
// Teeth: report the runtime's current generation (or 0) instead of g.gen → the reported value
// follows the live generation and the core can no longer tell the two apart.
func TestSeparate_ReportsItsOwnGeneration(t *testing.T) {
	t.Parallel()

	rt := newGenRecRT(1)
	rt.setState(hsms.NotSelectedState)

	ctx := t.Context()
	tr := newLinktestTransport(t, rt.recRT, ctx)
	tr.rt = rt // re-bind to the capability-offering runtime

	rt.setLiveGeneration(2) // a successor generation is live; this recv goroutine belongs to gen 1

	keepReading := tr.handleSeparateReq(ctx, &genWG{gen: 1})

	require.False(t, keepReading, "Separate always ends the recv loop")
	require.Equal(t, []uint64{1}, rt.reportedGenerations(),
		"the Separate must be reported under the generation that read it, not the live one")
}

// TestSelectCommits_ReportTheirOwnGeneration is the hsmsss half of the synchronous-commit barrier,
// and the mirror of TestSeparate_ReportsItsOwnGeneration for the two commits that change the FSM
// without going through the disconnect path.
//
// Both run on the recv goroutine, which a bounded Stop can abandon, so each must name the
// generation of the bundle it was spawned for — never whichever generation the runtime reports as
// live when the frame is finally processed. Here the runtime's live generation has already moved on
// to 2, exactly as it has for a straggler, while the bundle still says 1.
//
// Teeth: pass t.currentGeneration() (or 0) instead of g.gen at either call site → the reported
// value follows the live generation and the core loses the only thing it can discriminate on.
//
// Both subtests deliberately assert on the reported GENERATION only.
// Because the bundle is stale in this setup, each handler's response is dropped rather than queued
// (sendResponse binds the enqueue to the same generation — see
// TestDeselect_StaleGenerationResponseNeverReachesSuccessorPeer),
// so there is nothing recorded on the mock's send list here and nothing to assert about one.
func TestSelectCommits_ReportTheirOwnGeneration(t *testing.T) {
	t.Parallel()

	t.Run("select responder", func(t *testing.T) {
		t.Parallel()

		rt := newGenRecRT(1)
		rt.setState(hsms.NotSelectedState)

		tr := newLinktestTransport(t, rt.recRT, t.Context())
		tr.rt = rt // re-bind to the capability-offering runtime

		rt.setLiveGeneration(2)

		tr.handleSelectReq(&genWG{gen: 1}, hsms.NewSelectReq(hsms.ControlSessionID, rt.NextSystemBytes()))

		require.Equal(t, []uint64{1}, rt.reportedGenerations(),
			"the Select commit must be made on behalf of the generation that read the request")
	})

	t.Run("deselect responder", func(t *testing.T) {
		t.Parallel()

		rt := newGenRecRT(1)
		rt.setState(hsms.SelectedState)

		tr := newLinktestTransport(t, rt.recRT, t.Context())
		tr.rt = rt

		rt.setLiveGeneration(2)

		// ctx is set (unlike the select-responder subtest above) because this mock's
		// SelectLostFromGeneration reports true unconditionally (refuseSelectLost defaults false),
		// so handleDeselectReq's post-commit block runs armT7(g), which derives a child ctx from
		// g.ctx — a nil g.ctx would panic context.WithCancel under the default (positive) T7.
		tr.handleDeselectReq(&genWG{gen: 1, ctx: t.Context()}, hsms.NewDeselectReq(hsms.ControlSessionID, rt.NextSystemBytes()))

		require.Equal(t, []uint64{1}, rt.reportedGenerations(),
			"the Select-lost commit must be made on behalf of the generation that read the request")
	})
}

// TestSelect_CommitTakesItsResponse proves the responder hands the core the very status-0 Select.rsp it then sends,
// which is how the core recognizes it in the send queue,
// and that a refused commit is answered with another message, of status 1.
func TestSelect_CommitTakesItsResponse(t *testing.T) {
	t.Parallel()

	for _, commits := range []bool{true, false} {
		t.Run(strconv.FormatBool(commits), func(t *testing.T) {
			t.Parallel()

			rt := newGenRecRT(1)
			rt.commits = commits
			tr := newLinktestTransport(t, rt.recRT, t.Context())
			tr.rt = rt
			tr.handleSelectReq(&genWG{gen: 1}, hsms.NewSelectReq(hsms.ControlSessionID, rt.NextSystemBytes()))

			rt.mu.Lock()
			defer rt.mu.Unlock()
			require.Len(t, rt.owedRsps, 1)
			require.Len(t, rt.sent, 1)
			require.Equal(t, byte(hsms.SelectStatusSuccess), rt.owedRsps[0].HeaderBytes()[3])

			if commits {
				require.Same(t, rt.owedRsps[0], rt.sent[0])
			} else {
				require.Equal(t, byte(hsms.SelectStatusAlreadyActive), rt.sent[0].HeaderBytes()[3])
			}
		})
	}
}

// TestDeselect_StaleGenerationLeavesSuccessorLinktestArmed covers what handleDeselectReq does AFTER its commit,
// which naming the generation alone does not protect.
//
// The core refuses a Select-lost commit from a generation that has ended
// (hsms's TestReconnect_AbandonedGenerationSelectLostCannotDeselectSuccessor pins that half).
// Per-generation timer ownership means stopLinktest/armT7 also touch only the bundle g they are called with,
// so even an UNconditional call from a straggler (stale below) could no longer reach the LIVE successor's (live's) own timers —
// this closes the hazard this test was written against at a different layer than the selectLost() guard does.
// This test still drives the refusal deterministically (setRefuseSelectLost, the SelectLost twin of setRefuseTCPUp)
// and asserts the successor's session behaviorally,
// since the guard remains real production behavior worth pinning on its own (see handleDeselectReq's doc comment).
//
// stale carries a live ctx so a dropped selectLost() guard installs a real handle on stale instead of panicking
// in context.WithCancel(nil) —
// the assertion on stale.t7Cancel below is what gives the guard its own teeth,
// independent of the g-scoping of the timer handles.
//
// Teeth: drop the selectLost() guard in handleDeselectReq —
// stale.t7Cancel then goes non-nil (the straggler's own armT7 ran), which the assertion on stale below catches.
// The g-scoping of the timer handles in transport_procedures.go is what then confines that damage to stale's own (throwaway) handles instead of live's —
// TestGenTimers_StragglerCannotTouchSuccessorT7/Linktest (transport_generation_binding_test.go) pin that half on its own.
func TestDeselect_StaleGenerationLeavesSuccessorLinktestArmed(t *testing.T) {
	t.Parallel()

	rt := newGenRecRT(2) // gen 2 is live; the Deselect below is answered by gen 1's abandoned recv goroutine
	rt.setState(hsms.SelectedState)
	rt.setLinktest(10*time.Millisecond, 3)
	// T7 must be POSITIVE here: armT7 returns early on a non-positive dwell,
	// which would make the t7Cancel assertion below pass without the handler having skipped anything.
	rt.setTimers(hsms.TimerConfig{T6: time.Second, T7: 10 * time.Second})
	rt.setWriteMsgFn(func(_ context.Context, msg hsms.Message) (hsms.Message, error) {
		return msg, nil // every linktest probe succeeds
	})

	tr := newLinktestTransport(t, rt.recRT, t.Context())
	tr.rt = rt // re-bind to the capability-offering runtime

	// gen 2's own Selected session — the auto-linktest the stale Deselect must leave alone.
	live := tr.wg
	live.gen = 2
	tr.startLinktest(live)

	require.Eventually(t, func() bool { return rt.writtenCount() >= 1 }, 15*time.Second, 5*time.Millisecond,
		"the live generation's auto-linktest must be probing before the stale Deselect arrives")

	rt.setRefuseSelectLost(true) // the core refuses a commit from a generation that has ended

	// stale.ctx is set so that IF the selectLost() guard below were dropped, stale's own armT7 call
	// would install a real handle instead of panicking — see the doc comment above.
	stale := &genWG{gen: 1, ctx: t.Context()}
	t.Cleanup(func() { tr.cancelT7(stale); stale.t7.Wait() }) // in case the guard-dropped mutation is ever reintroduced and leaves a live dwell

	tr.handleDeselectReq(stale, hsms.NewDeselectReq(hsms.ControlSessionID, rt.NextSystemBytes()))

	require.Equal(t, []uint64{1}, rt.reportedGenerations(),
		"the commit must still be attempted, on behalf of the generation that read the request")
	require.Zero(t, rt.selectLostCalls(), "the refused commit must not have deselected anything")

	// The response is bound to gen 1 as well, so it is dropped rather than queued on the live generation.
	// TestDeselect_StaleGenerationResponseNeverReachesSuccessorPeer proves the same thing on a real socket.
	require.Zero(t, rt.sentCount(), "a stale generation's Deselect.rsp must never be enqueued")
	require.Equal(t, 1, rt.droppedSendCount(), "the refused response must be counted as dropped")

	stale.timerMu.Lock()
	staleArmed := stale.t7Cancel != nil
	stale.timerMu.Unlock()
	require.False(t, staleArmed,
		"the selectLost() guard must have skipped armT7 entirely for the refused commit — a dropped guard would arm even stale's own T7")

	live.timerMu.Lock()
	linktestArmed := live.linktestCancel != nil
	t7Armed := live.t7Cancel != nil
	live.timerMu.Unlock()

	require.True(t, linktestArmed, "a refused Deselect must not cancel the successor's auto-linktest")
	require.False(t, t7Armed, "a refused Deselect must not arm a T7 dwell over the successor's Selected link")

	probes := rt.writtenCount()
	require.Eventually(t, func() bool { return rt.writtenCount() > probes }, 15*time.Second, 5*time.Millisecond,
		"the successor's auto-linktest must still be firing after the stale Deselect")

	tr.stopLinktest(tr.wg)
	waitLinktestExit(t, tr)
}

// stateEvents is a subscription to a connection's state changes, registered before the action that
// triggers them.
// The FSM emits an event per transition, so a test that fences on state SUBSCRIBES rather than polling
// State() (300-testing.md): polling can miss a transition entirely when two land back to back, and it
// reads the FSM at an arbitrary later instant rather than at the moment it moved.
type stateEvents struct {
	ch chan hsms.ConnState
}

// watchStates registers the observer. It is non-blocking and drop-on-full so it can never stall the
// supervisor's notifier goroutine; the buffer is far larger than any bring-up/teardown cycle emits.
func watchStates(conn hsms.Connection) *stateEvents {
	ev := &stateEvents{ch: make(chan hsms.ConnState, 64)}

	conn.AddConnStateChangeHandler(func(_, next hsms.ConnState) {
		select {
		case ev.ch <- next:
		default:
		}
	})

	return ev
}

// await consumes events until want is observed, failing after a bounded wait.
// Intermediate states are skipped rather than asserted, because a bring-up legitimately reports either
// NotConnected -> NotSelected -> Selected or a single collapsed edge (see the supervisor's dedup).
func (ev *stateEvents) await(t *testing.T, want hsms.ConnState) {
	t.Helper()

	deadline := time.After(10 * time.Second)

	for {
		select {
		case got := <-ev.ch:
			if got == want {
				return
			}
		case <-deadline:
			t.Fatalf("timeout waiting for the %s state event", want)
		}
	}
}

// requireNoFurtherState asserts no state event has arrived since the last await —
// the event-sourced form of "the successor's link was not disturbed".
func (ev *stateEvents) requireNoFurtherState(t *testing.T) {
	t.Helper()

	select {
	case got := <-ev.ch:
		t.Fatalf("a straggler must not change the successor's state, but it moved to %s", got)
	default:
	}
}

// supersededGeneration is the fixture supersededPassiveGeneration builds: a live, Selected SUCCESSOR
// generation plus everything a test needs to drive a straggler from the generation it replaced.
type supersededGeneration struct {
	conn   hsms.Connection
	tr     *transport
	genN   uint64   // the generation that has ended — the identity a straggler still carries
	peer   net.Conn // the SUCCESSOR's peer socket, the one nothing stale may reach
	events *stateEvents
}

// supersededPassiveGeneration drives a real passive connection through one full generation cycle and
// leaves the SUCCESSOR live and Selected: generation N connects and selects, drops, and generation N+1
// connects and selects on the same port with a different peer socket.
//
// The state subscription is registered before Open, so no fence here has to poll.
func supersededPassiveGeneration(t *testing.T) *supersededGeneration {
	t.Helper()

	port := freeLoopbackPort(t)

	conn, tr := newPassiveConnTr(t, port, hsms.WithT6(2*time.Second), hsms.WithT5(50*time.Millisecond))
	events := watchStates(conn)

	require.NoError(t, conn.Open(t.Context(), hsms.OpenBackground))
	t.Cleanup(func() { _ = conn.Close() })

	// Generation N: a peer connects and selects.
	client1 := dialPassive(t, port)

	_, err := client1.Write(selectReqFrame([4]byte{0x11, 0x11, 0x11, 0x11}))
	require.NoError(t, err)
	expectSelectRsp(t, client1)
	events.await(t, hsms.SelectedState)

	genN := tr.currentGeneration()
	require.NotZero(t, genN, "a live generation must have an identity")

	// Generation N ends, and the reconnect loop publishes its successor.
	require.NoError(t, client1.Close())
	events.await(t, hsms.NotConnectedState)
	waitNextGeneration(t, tr.currentGeneration, genN)

	// Generation N+1: a different peer connects and selects on the same port.
	client2 := dialPassive(t, port)
	t.Cleanup(func() { _ = client2.Close() })

	_, err = client2.Write(selectReqFrame([4]byte{0x22, 0x22, 0x22, 0x22}))
	require.NoError(t, err)
	expectSelectRsp(t, client2)
	events.await(t, hsms.SelectedState)

	require.NotEqual(t, genN, tr.currentGeneration(), "generation N+1 must carry a distinct identity")

	return &supersededGeneration{conn: conn, tr: tr, genN: genN, peer: client2, events: events}
}

// requireSuccessorUndisturbed asserts the straggler left no trace on the successor: not one byte on its
// socket, and not one state change.
//
// Auto-linktest is off by default (hsms.DefaultConnectionConfig), so this generation sends nothing of its
// own — any frame here crossed from the generation that has ended.
// The bounded read is a no-frame assertion, not a synchronisation sleep: it must end in a deadline
// error, never in an arbitrary read failure.
func (sg *supersededGeneration) requireSuccessorUndisturbed(t *testing.T) {
	t.Helper()

	frame, rerr := peerReadFrame(sg.peer, 500*time.Millisecond)
	require.Error(t, rerr, "no frame may reach the successor's peer, got % x", frame)
	require.ErrorIs(t, rerr, os.ErrDeadlineExceeded,
		"the successor's socket must simply stay silent, not fail for another reason")

	sg.events.requireNoFurtherState(t)
	require.Equal(t, hsms.SelectedState, sg.conn.State(),
		"the successor's link must still be Selected after the straggler resumed")
}

// TestDeselect_StaleGenerationResponseNeverReachesSuccessorPeer is the WIRE half of the stale-Deselect barrier,
// and the only test in the suite that watches a real successor socket while a straggler answers an old request.
//
// Refusing the FSM commit protects local state, but it cannot retract a frame:
// the responder writes its answer through the core's async send path,
// and an unqualified send resolves the live generation at call time.
// A recv goroutine abandoned by the bounded teardown join would therefore hand the SUCCESSOR's peer
// a Deselect.rsp carrying the OLD request's System Bytes —
// a response to a transaction that peer never opened, on an association it never sent a Deselect on.
//
// The straggler is driven the same way the core's own generation tests drive theirs:
// by calling the handler with the dead generation's bundle,
// which is exactly what an abandoned recv goroutine does once its socket-read has already produced the frame.
// Everything else here is real — a real core, a real listener, a real reconnect, and two real peer sockets.
//
// Teeth: send the response through the unqualified rt.SendAsync again (drop the generation binding in sendResponse) →
// the Deselect.rsp arrives on client2 and the read below succeeds instead of timing out.
func TestDeselect_StaleGenerationResponseNeverReachesSuccessorPeer(t *testing.T) {
	t.Parallel()

	sg := supersededPassiveGeneration(t)

	// Generation N's abandoned recv goroutine finally answers the Deselect.req it read from client1's socket.
	staleSysBytes := [4]byte{0xDE, 0xAD, 0xBE, 0xEF}
	sg.tr.handleDeselectReq(&genWG{gen: sg.genN}, hsms.NewDeselectReq(hsms.ControlSessionID, staleSysBytes))

	// Nothing at all may appear on the successor's socket.
	// Auto-linktest is off by default, so this generation sends nothing of its own —
	// any frame here is the straggler's answer having crossed generations.
	sg.requireSuccessorUndisturbed(t)
}

// TestStaleGeneration_RequestsNeverReachSuccessorPeer covers the two synchronous REQUESTS this package
// initiates, which the response binding does not touch: the active Select.req and the auto-linktest probe.
//
// A request is worse than a response when it goes astray, because it opens a TRANSACTION.
// The unqualified WriteMessage resolves the live generation at call time, so a procedure goroutine that
// outlived its own generation would register its reply channel in the SUCCESSOR's registry and write the
// request through the successor's socket. Two things follow, and both are real damage:
// an answer that beats the caller's cancellation routes back through that registration, and a status-0
// Select.rsp then commits Selected on a link that ran no handshake;
// and a Linktest.req can land on a successor that is still NotSelected, which E37.1 §7.4 makes a
// communications failure the peer is entitled to answer by dropping a link that did nothing wrong.
//
// Both procedures are therefore bound to their own generation, and a refused send reports
// hsms.ErrConnClosed — which each already reads as its own generation's death: exit quietly, count
// nothing, drop nothing.
//
// Teeth: restore the unqualified t.rt.WriteMessage in either procedure → that procedure's request
// arrives on client2 and the silence assertion fails, naming the frame it saw.
func TestStaleGeneration_RequestsNeverReachSuccessorPeer(t *testing.T) {
	t.Parallel()

	t.Run("active select procedure", func(t *testing.T) {
		t.Parallel()

		sg := supersededPassiveGeneration(t)

		// Generation N's Select procedure resumes at its WriteMessage, after the reconnect.
		// It must return quietly: no Select.req on the wire, and no TCPDown reported for a send that
		// never happened (a TCPDown would show up as a state event below).
		sg.tr.runSelectProcedure(t.Context(), &genWG{gen: sg.genN})

		sg.requireSuccessorUndisturbed(t)
	})

	t.Run("auto-linktest probe", func(t *testing.T) {
		t.Parallel()

		sg := supersededPassiveGeneration(t)

		// Generation N's auto-linktest goroutine resumes and fires one probe.
		// The successor IS Selected, so runLinktest's own state check does not save us here —
		// only the generation binding does.
		g := &genWG{gen: sg.genN}
		g.linktest.Add(1)

		done := make(chan struct{})
		go func() {
			sg.tr.runLinktest(t.Context(), g, 10*time.Millisecond, nil)
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("a probe refused for a dead generation must end the linktest loop")
		}

		sg.requireSuccessorUndisturbed(t)

		require.Zero(t, sg.tr.metrics.LinktestErrCount(),
			"a probe the core refused is not a linktest failure and must not be counted as one")
	})
}

// TestStaleGeneration_RefusedResponsesAreNotCounted pins the two PUBLIC counters whose contracts the
// response binding could otherwise quietly falsify.
//
// RejectSentCount is documented as Rejects emitted and LinktestReqRecvCount as probes answered.
// Both used to increment before the send, which was accurate while every send was attempted on the live
// generation — and stopped being accurate the moment a stale generation's response became an expected
// drop. A counter that counts frames the fix deliberately did not send is worse than no counter: it
// reports link activity that never happened.
//
// Teeth: move either increment back above its sendResponse call → the stale half below counts.
func TestStaleGeneration_RefusedResponsesAreNotCounted(t *testing.T) {
	t.Parallel()

	rt := newGenRecRT(2) // gen 2 is live; gen 1 is the abandoned recv goroutine's bundle
	rt.setState(hsms.SelectedState)

	tr := newLinktestTransport(t, rt.recRT, t.Context())
	tr.rt = rt

	stale := &genWG{gen: 1}
	frame := dataFrame(hsms.ControlSessionID, 1, 1, [4]byte{0x0A, 0x0B, 0x0C, 0x0D}, nil)

	tr.handleLinktestReq(stale, hsms.NewLinktestReq(rt.NextSystemBytes()))
	tr.sendReject(stale, frame, 0, 0x63)
	tr.sendRejectNotSelected(stale, frame)
	tr.sendRejectTransactionNotOpen(stale, frame)

	require.Equal(t, 4, rt.droppedSendCount(), "every response from the ended generation must be refused")
	require.Zero(t, tr.metrics.LinktestReqRecvCount(), "a probe whose answer was never sent was not answered")
	require.Zero(t, tr.metrics.RejectSentCount(), "a Reject whose frame was never sent was not emitted")

	// The live generation still counts exactly as it always did.
	live := &genWG{gen: 2}

	tr.handleLinktestReq(live, hsms.NewLinktestReq(rt.NextSystemBytes()))
	tr.sendReject(live, frame, 0, 0x63)

	require.Equal(t, uint64(1), tr.metrics.LinktestReqRecvCount(), "a probe answered on the live generation counts")
	require.Equal(t, uint64(1), tr.metrics.RejectSentCount(), "a Reject emitted on the live generation counts")
}

// TestGenRuntime_IsSatisfiedByTheRealCore checks the generation barrier end to end through the real core,
// and the whole barrier — the disconnect half as much as the commit half — rests on what it checks.
//
// Method-set drift is a compile error, not this test's job:
// genRuntime and hsms's genCapability are the same gencap.GenerationRuntime instantiation,
// and hsms asserts at compile time that *connection satisfies it.
// What the type system cannot see is whether the value New actually binds to t.rt is that core,
// and whether a live generation reports a non-zero identity through it.
// A zero identity would make every producer in this package report gen 0,
// the core would skip every match, and the mock-driven tests above would stay green,
// because they assert against genRecRT.
//
// So this drives the REAL core, built exactly as New builds it, and checks both halves:
// that the core satisfies the interface through the runtime assertion,
// and that a live generation reports a non-zero identity through it
// (which additionally covers t.rt being bound and cur being published before Start reads it).
//
// Teeth: have New bind t.rt to anything other than the core, or have CurrentGeneration report 0,
// and this fails while everything else stays green.
func TestGenRuntime_IsSatisfiedByTheRealCore(t *testing.T) {
	t.Parallel()

	conn, tr := newPassiveConnTr(t, freeLoopbackPort(t))

	_, ok := conn.(genRuntime)
	require.True(t, ok, "the real hsms core must satisfy genRuntime, or every generation guard silently turns off")

	require.NoError(t, conn.Open(t.Context(), hsms.OpenBackground))
	t.Cleanup(func() { _ = conn.Close() })

	require.NotZero(t, tr.currentGeneration(),
		"a live generation must report a non-zero identity through the capability")

	// t.wg is read and written ONLY under startGate (ArmStart installs, Start captures, Stop captures),
	// so read it the same way rather than reaching straight for the field:
	// unsynchronized it is safe only by accident of the current spawn order,
	// and one behavior change away from a race report.
	tr.startGate.RLock()
	stamped := tr.wg.gen
	tr.startGate.RUnlock()

	require.Equal(t, tr.currentGeneration(), stamped,
		"Start must stamp that identity on the bundle every goroutine of this generation carries")
}
