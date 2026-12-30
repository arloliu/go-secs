package hsms

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arloliu/go-secs/v2/internal/throttle"
)

// Compile-time assertions that *connection satisfies BOTH the app-facing Connection
// interface and the transport->core TransportRuntime back-channel (spec §5.4). A single
// concrete engine plays both roles; the circular pointer (session.rt == the connection)
// is wired in NewConnection.
var (
	_ Connection       = (*connection)(nil)
	_ TransportRuntime = (*connection)(nil)
	_ originSender     = (*connection)(nil)
)

// closedDoneChan is a pre-closed channel returned by Done() when there is no live epoch
// (before the first Open or after teardown). Callers use Done() SELECT-ONLY; an
// already-closed channel makes such a select fire immediately rather than nil-block.
var closedDoneChan = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)

	return ch
}()

// connIdentity is a unique, non-zero-size identity token for one *connection.
//
// A *DataMessage stores a pointer to its admitting connection's token instead of a pointer to the
// connection itself, so retaining one received message never retains the connection, its
// handler/channel registrations, or its current epoch.
// The byte field is load-bearing:
// a zero-size struct's allocations can share one address (runtime.zerobase),
// which would make two DIFFERENT connections' tokens compare equal by pointer;
// giving the struct a field guarantees each connection's token its own address.
// The token is compared by pointer identity only, via [connection.originIdentity];
// it is never dereferenced.
type connIdentity struct{ _ byte }

// connection is the unexported concrete HSMS engine (spec §5.1). It satisfies both the
// app-held Connection interface and the TransportRuntime back-channel, and embeds the
// session so the SECS2Endpoint send/reply/registration surface is promoted onto the
// Connection value.
//
// Lifecycle fields follow the spec §5.1 contract:
//   - cur holds the current per-generation epoch (nil only before the first Open; NOT
//     cleared on Close so idempotent re-Close can return the retained closeErr).
//   - sup holds the E37 logical FSM supervisor, recreated FRESH per Open (no channel reuse).
//   - handlers holds the user StateChangeHandler slice HERE (not on the supervisor) so it
//     persists across Open/Close cycles while the supervisor is recreated.
//   - connectLoopWg joins a dying reconnect loop separately from epoch.wg (§7.C).
//   - The per-Open supervisor's run()+notifier() are joined through that supervisor's own runDone/notifierDone (joinSupervisor),
//     never a connection-scoped WaitGroup:
//     an abandoned notifier from one cycle must not be counted by the next cycle's join.
//
// The full send/lifecycle logic is fleshed by later tasks; this type currently provides
// honest stubs for Open/Close/WriteMessage/SendAsync and the transport-driven callbacks
// that later tasks own (see the per-method TODOs).
type connection struct {
	lifeMu sync.Mutex // serializes Open/Close ENTRY (replaces the v1 ToOpening CAS, H6)

	// publishMu linearizes the reconnect loop's successor publish against a voluntary Close (I1).
	// The reconnect loop holds it across {re-check shutdown/reconnectGen + ArmStart + cur.Store},
	// and Close holds it across {set shutdown + reconnectGen++ + re-pin cur.Load}. This makes Close
	// pin ANY successor the loop just published (so Close tears it down — no orphaned generation) OR
	// forces the loop to observe shutdown first and abandon before publishing. It is NOT lifeMu
	// (Open/Close hold lifeMu across connectLoopWg.Wait(), and the loop must never take lifeMu at its
	// fence — that would deadlock) and is held ONLY for the atomic pin/publish: never across a dial,
	// a Wait, or connectLoopWg.Wait.
	publishMu sync.Mutex

	cur      atomic.Pointer[epoch]                // current generation; nil ONLY before first Open
	sup      atomic.Pointer[supervisor]           // the E37 logical FSM; recreated fresh per Open
	handlers atomic.Pointer[[]StateChangeHandler] // user state-change handlers; persist across Open/Close

	// lifecycleSubs holds the CANCELLABLE subscriptions registered through SubscribeLifecycle,
	// kept separate from handlers so the legacy append-only path is never rebuilt by a cancel.
	// Like handlers it lives here, not on the supervisor, so subscriptions survive Open/Close cycles.
	// lifecycleSeq mints the ids a cancel closure removes by.
	lifecycleSubs atomic.Pointer[[]lifecycleSub]
	lifecycleSeq  atomic.Uint64

	shutdown     atomic.Bool   // set by Close; re-checked by the reconnect fence (shutdown flag + reconnectGen)
	reconnectGen atomic.Uint64 // bumped by Close/Open; the reconnect fence compares against it

	// genSeq mints epoch.id, the generation identity a transport carries,
	// so a disconnect it reports is matched against the live generation when the supervisor processes it.
	// It is CONNECTION-scoped and never reset — not per Open cycle —
	// so an id can never repeat across Open/Close cycles and let a straggler from an earlier cycle match a later generation.
	genSeq atomic.Uint64

	// staleSend counts async sends dropped because the generation that asked for them had already ended.
	// It is the send-path counterpart of supervisor.staleGen, kept here because a send never reaches the supervisor.
	staleSend atomic.Uint64

	// staleRecv counts inbound frames/replies dropped because the generation that admitted them had already ended.
	// It is the recv-path counterpart of staleSend:
	// staleSend counts a generation-bound OUTBOUND send refused by liveEpoch;
	// staleRecv counts a generation-bound INBOUND delivery refused the same way
	// (DeliverOwnedFrameFromGeneration / RouteReplyFromGeneration).
	staleRecv atomic.Uint64

	// genGate fences a generation-guarded SYNCHRONOUS commit against the end of the generation that asked for it.
	// The three synchronous commits (TCP-up, Select-accepted, Select-lost) are CAS operations on the FSM state,
	// not events on the supervisor queue, so step's generation match cannot cover them
	// and a plain check-then-CAS would leave a window a straggler could fall through.
	// A commit takes RLock across {resolve the generation, verify it is live, CAS};
	// epoch.markEnded takes Lock to latch epoch.ended, at the top of every teardown at the latest.
	// Because teardown latches ended BEFORE the join whose completion the reconnect loop waits for,
	// a commit that observes its own generation un-ended is ordered strictly before any successor exists.
	// The invariant that keeps it out of every cycle is that NOTHING under RLock may block,
	// and neither may anything holding a lock acquired under RLock.
	// The write side runs on the FSM goroutine:
	// supervisor.loadState calls markEndedIf for an evClose,
	// and epoch.teardown calls it from react and from step's evClose branch,
	// and the bounded teardown join can be waiting behind that goroutine,
	// so an RLock holder that blocked would stall a generation's end for as long as it blocked.
	// Concretely: no log call, no channel send, and no Wait under RLock,
	// and only two nested locks are permitted, both leaves that are never held across a blocking call:
	// epoch.connMu (publishSocket's adoptConn), held only across a field assignment,
	// and the mutex of epoch.owed (a Select commit that owes its answer), held only across a list operation and the CAS itself.
	genGate sync.RWMutex

	connectLoopWg sync.WaitGroup // SEPARATE reconnect-loop join (§7.C) — NOT epoch.wg

	// reconnectCancel is closed to promptly interrupt a reconnect loop parked in its T5 backoff or its startReturned barrier wait,
	// so neither Close nor a failed Open's own rollback has to wait either one out.
	// It is created fresh per Open (a closed channel cannot be reused) and closed exactly once per Open cycle —
	// by Close, or by a failed Open's own rollback, whichever gets there first
	// (a later Close then finds runDone already closed and returns early instead of closing this same channel again).
	// It is deliberately SEPARATE from the supervisor stopCh, which a failed Open's rollback stops on its own, through evClose:
	// the two together interrupt every place a reconnect loop can be waiting.
	reconnectCancel atomic.Pointer[chan struct{}]

	// reconnectDelay is the next reconnect wait (a time.Duration, stored as nanoseconds),
	// kept across separate connectLoop invocations so the backoff keeps growing across generations
	// that drop without ever reaching Selected.
	// Open reseeds it before tr.Start;
	// connectLoop reseeds it when the joined predecessor reached Selected (epoch.reachedSelected),
	// or defensively when the stored value is not yet valid (<= 0),
	// and stores the advanced value after every sleep.
	// Normally one loop runs at a time per Open cycle;
	// a transport whose Start fails after already driving TCP-up can overlap two (a known residual),
	// and the atomic keeps that race-free, merely non-monotone.
	reconnectDelay atomic.Int64

	// abortMu guards pendingCloses and openAbort.
	// It is never held across a blocking call, and is nested with lifeMu in one direction only — lifeMu then abortMu —
	// so Close, which takes it BEFORE lifeMu too, releases it before acquiring lifeMu and never holds both at once.
	abortMu sync.Mutex

	// pendingCloses counts Close calls that have registered (abortMu held) and are about to acquire lifeMu.
	// Observed under lifeMu, pendingCloses > 0 means a Close is blocked on lifeMu right now,
	// so a fresh Open publishing its abort token while this count is positive
	// knows that Close is waiting behind it and pre-fires the token itself.
	pendingCloses int

	// openAbort is the current Open's one-shot interrupt signal, nil when no Open is in progress.
	// Close fires it (if non-nil) before acquiring lifeMu;
	// Open publishes a fresh token after the double-open guard
	// and clears it back to nil on every return path, before lifeMu releases.
	openAbort *abortToken

	// firstDial publishes the state gencap.DialBounder.BoundDial reads to bound the FIRST dial of one Open cycle:
	// the original Start ctx (the identity BoundDial matches against), the caller's Open ctx, the current Open's
	// abort channel, and a flag BoundDial sets when the caller's ctx is what actually cut the dial.
	// Open stores it immediately before c.tr.Start and clears it immediately after,
	// so it is live only for the duration of that one synchronous call —
	// a reconnect generation's Start never observes a match, because its own ctx is a different value.
	firstDial atomic.Pointer[firstDialState]

	// testHookOpenBeforePublish is called by Open, under lifeMu,
	// between the double-open guard and publishing this Open's abort token.
	// It is nil in production (zero cost).
	// A test uses it to pause a fresh Open there so it can register a Close first,
	// exercising the registration-ordering races between a publishing Open and a racing Close.
	testHookOpenBeforePublish func()

	// testHookCloseAfterUnlock is called by Close immediately after lifeMu actually releases, before Close returns to its caller.
	// It is nil in production (zero cost).
	// A test uses it to inspect a queued Open's freshly published token before this Close call returns,
	// verifying that the pendingCloses bookkeeping is decremented before lifeMu actually releases.
	testHookCloseAfterUnlock func()

	// cfg is an atomic.Pointer so readers (Timers/SessionID and Open's cfg reads) are
	// lock-free and race-free against a concurrent UpdateConfigOptions, which builds a fresh
	// scratch config and atomically Stores it (never mutates the live struct in place). cfgMu
	// serializes the write side so a read-modify-write cannot lose a concurrent update.
	cfg     atomic.Pointer[ConnectionConfig] // shared-core configuration (timers, session ID, close timeout, ...)
	cfgMu   sync.Mutex                       // serializes UpdateConfigOptions callers (the config write side)
	tr      transport                        // the concrete per-transport seam (HSMS-SS / SECS-I)
	metrics ConnectionMetrics                // live lock-free counters

	sysGen sysBytesGen // per-connection System Bytes generator

	// ident is this connection's unique identity token (see [connIdentity]).
	// Allocated once in NewConnection and never mutated afterward.
	ident *connIdentity

	// mhead is how an S9 error message's MHEAD body is compared against a waiting send's header (WithS9Correlation).
	// It depends only on the transport, so NewConnection chooses it once (see transportMHEADPolicy) and it never changes.
	mhead mheadPolicy

	// dropWarn rate-limits the B1 not-selected-drop Warn (B3); the metric counter is the
	// authoritative chokepoint and is incremented on every drop regardless.
	dropWarn *throttle.Throttle

	// testHookAfterWriteLock is called by writeFrame immediately after acquiring writeMu
	// but before the B2 write-boundary re-check and the transport Write. It is nil in
	// production (zero cost). The B2 teeth-test sets it to simulate a Selected→NotSelected
	// transition that races past the B1 pre-register gate.
	testHookAfterWriteLock func()

	// testHookConnectLoop is called by the reconnect loop between the T5 backoff and the reconnect fence,
	// once per dial attempt.
	// It is nil in production (zero cost).
	// The gen-fence and no-deadlock teeth tests set it to pause the loop at the fence deterministically.
	testHookConnectLoop func()

	// testHookConnectLoopBarrier is called by connectLoop immediately before it blocks on its predecessor's startReturned barrier.
	// It is nil in production (zero cost).
	// A test uses it to learn that a successor invocation is now parked at the barrier,
	// so a gauge sample taken right after receiving this signal cannot race the increment that only happens once the barrier releases.
	testHookConnectLoopBarrier func()

	// testHookLoopSpawned is called by startConnectLoop immediately after it has launched the reconnect loop goroutine (connectLoopWg counted).
	// It is nil in production (zero cost).
	// A test uses it to learn that the reaction's own loop is now running before it releases a held predecessor Start,
	// so both orderings of "drop processed" vs. "Start returns" can be driven deterministically.
	testHookLoopSpawned func()

	// testHookBeforeHandoffInject is called by connectLoop's Start-failure handoff branch immediately after it releases the startReturned barrier
	// and before it reports the drop via injectDisconnect.
	// It is nil in production (zero cost).
	// A test uses it to let an already-unblocked successor run to publication before the handoff's own report is delivered,
	// exercising that report's stale-generation no-op path.
	testHookBeforeHandoffInject func()

	// testHookConnectLoopBeforeFailureTeardown is called by connectLoop's Start-failure branch immediately on observing the failure,
	// before it tears the failed generation down and reads e.tcpUpCommitted.
	// It is nil in production (zero cost).
	// A test uses it as an acknowledgement that the failing Start has already returned,
	// at a point where an early-read mutant (one that samples e.tcpUpCommitted here instead of after the teardown that follows)
	// would already have sampled false for a commit still parked in tcpUpCommitGate's RLock section —
	// proving the real read is correctly ordered after that teardown, not merely usually so.
	testHookConnectLoopBeforeFailureTeardown func()

	// testHookLoopExit is called by connectLoop as the very last step before it returns,
	// on EVERY return path — including a barrier wait interrupted by Close before the gauge was ever claimed.
	// It runs BEFORE the deferred releaseGauge call that follows it,
	// so on a path that released the gauge inline (success, hand-off) the gauge is already gone by the time this fires,
	// but on a path that abandons without an inline release (the shutdown fence, a barrier wait interrupted by stop)
	// it fires while the gauge is STILL claimed.
	// It is nil in production (zero cost) and MAY BLOCK:
	// the failed-Open rollback join test holds it to keep a reconnect loop alive
	// while asserting that connectLoopWg.Wait() (in Open's own rollback) has not yet returned.
	testHookLoopExit func()

	// testHookBackoff is called by the reconnect loop with the delay it is about to sleep for, immediately before reconnectSleep.
	// It is nil in production (zero cost).
	// The reconnect-backoff persistence tests set it to record the exact delay sequence the loop computes, one call per dial attempt.
	testHookBackoff func(d time.Duration)

	// testHookBeforeFanout is called by deliverOwnedFrameOn immediately after checkSessionID,
	// before the inbound message is routed (S9 correlation, reply correlation, session fan-out) on the RESOLVED epoch.
	// It is nil in production (zero cost).
	// A test uses it to pause delivery between admission and fan-out,
	// so it can advance the generation (publish a successor, end the admitting generation) in that window before releasing.
	testHookBeforeFanout func()

	// testHookBeforeS9F1Enqueue is called by checkSessionID in the equipment role
	// immediately before the S9F1 rejection notification is enqueued via enqueueAsync on the RESOLVED epoch.
	// It is nil in production (zero cost).
	// A test uses it to pause the S9F1 send between admission and enqueue,
	// so it can advance the generation in that window before releasing.
	testHookBeforeS9F1Enqueue func()

	// testHookBeforeReplyWait is called by sendWaitReplyOn immediately before the reply-wait select
	// (the timer is already armed by this point).
	// It is nil in production (zero cost).
	// A test uses it to make the teardown outcome ready BEFORE the select runs,
	// so the select has only one live arm to pick (teardown) and cannot land on the timer arm instead.
	// The select itself still picks at random among whichever of its channels are ready at once;
	// determinism for the reply/teardown/protocol-timer (T3/T6) priority comes from each arm's own post-pick re-check (tryReply, and — timer arm only — e.ctx.Err()),
	// which testHookWaitPicked observes.
	testHookBeforeReplyWait func()

	// testHookWaitPicked is called by the timer and teardown arms of sendWaitReplyOn's reply-wait select
	// immediately after Go's select has picked one of them,
	// before that arm's own re-check runs.
	// It is nil in production (zero cost).
	// A test uses it to inject the higher-priority outcome —
	// route a reply, or cancel the epoch — deterministically AFTER the select already committed to the lower-priority arm,
	// so a single run exercises the re-check's own correction, not Go's random ready-case selection.
	testHookWaitPicked func(replyWaitArm)

	// testHookAutoS9F9 is called by sendAutoS9F9 immediately before it builds and sends the S9F9
	// (Transaction Timeout) notification.
	// It is nil in production (zero cost).
	// A test uses it to observe that a T3 timeout was actually treated as a timeout,
	// rather than a teardown that beat it.
	// This does not depend on whether the notification's own best-effort SendAsync happened to enqueue.
	testHookAutoS9F9 func()

	// testHookReactBeforeCurLoad is called by react immediately before it resolves the generation the drop applies to (c.cur.Load()).
	// It is nil in production (zero cost).
	// A test uses it to hold react in the window between the FSM's own state store and this resolution,
	// confirming the reaction still targets the generation that actually dropped — never a successor — however long that window is stretched.
	testHookReactBeforeCurLoad func()

	// testHookTCPUpCommitBeforeMarker is called by tcpUpCommitGate immediately after an admitted commit's CAS succeeds,
	// before it stores epoch.tcpUpCommitted, while still holding genGate.RLock.
	// It is nil in production (zero cost) and MAY BLOCK:
	// a test uses it to park a concurrent transport goroutine's TCP-up commit there,
	// proving a racing Start failure's own teardown (which needs genGate's write lock) cannot proceed —
	// and so cannot read a stale, not-yet-set marker — until this section releases it.
	testHookTCPUpCommitBeforeMarker func()

	*session // embedded: promotes the SECS2Endpoint surface onto the Connection value
}

// NewConnection builds the shared HSMS engine and wires it to tr. It is the in-module wiring seam
// that hsmsss.New / secs1.New call with their concrete transport value; it is NOT a documented app-level extension API. cfg must be non-nil.
//
// The returned engine implements TransportRuntime, so it is handed to the session as its back-channel (the circular pointer is intentional
// and safe).
// The session's persistent state-change handler pointer is wired to the connection's handlers field
// so AddConnStateChangeHandler reaches storage that survives Open/Close cycles.
func NewConnection(cfg *ConnectionConfig, tr transport) (Connection, error) {
	if cfg == nil {
		return nil, errors.New("hsms: NewConnection requires a non-nil ConnectionConfig")
	}

	c := &connection{
		lifeMu:        sync.Mutex{},
		cfgMu:         sync.Mutex{},
		tr:            tr,
		shutdown:      atomic.Bool{},
		reconnectGen:  atomic.Uint64{},
		connectLoopWg: sync.WaitGroup{},
		dropWarn:      throttle.New(dropNotSelectedWarnInterval),
		ident:         &connIdentity{},
		mhead:         transportMHEADPolicy(tr),
	}
	c.cfg.Store(cfg) // atomic publish; UpdateConfigOptions swaps a fresh pointer, never mutates in place

	// The session's back-channel IS this connection (it implements TransportRuntime); the
	// circular pointer is intentional. sysGen lives on the connection and is shared by value
	// address so every generation draws from one monotonic System Bytes space.
	c.session = newSession(cfg.sessionID, c, &c.sysGen)

	// Wire T10's deferred AddConnStateChangeHandler storage to the connection's persistent
	// handler slice (spec §5.1); registration now reaches storage that survives Open/Close.
	// connHandlers is promoted from the embedded session.
	c.connHandlers = &c.handlers

	return c, nil
}

// secs1MHEADTransport is implemented by a transport whose peer sends a SECS-I block header,
// not an HSMS message header,
// as the MHEAD body of an S9 error message.
// secs1's transport implements it; the method lives on an unexported type, so it is not public API.
type secs1MHEADTransport interface {
	UsesSECS1MHEAD() bool
}

// transportMHEADPolicy chooses the MHEAD comparison for tr:
// mheadBlock when tr reports SECS-I block headers,
// and mheadExact otherwise, including when tr does not implement secs1MHEADTransport.
func transportMHEADPolicy(tr transport) mheadPolicy {
	if t, ok := tr.(secs1MHEADTransport); ok && t.UsesSECS1MHEAD() {
		return mheadBlock
	}

	return mheadExact
}

// State returns the current logical E37 state.
//
// It nil-guards the supervisor: before the first Open (and after Close, when sup is stopped
// but still set) it reports NotConnectedState and never nil-derefs.
func (c *connection) State() ConnState {
	if s := c.sup.Load(); s != nil {
		return s.State()
	}

	return NotConnectedState
}

// Metrics returns the live connection metrics (lock-free atomic counters).
func (c *connection) Metrics() *ConnectionMetrics {
	return &c.metrics
}

// UpdateConfigOptions applies functional options to the live configuration transactionally (validate-all, then commit atomically —
// T4 apply).
//
// It copies the current config into a scratch, applies the options to the SCRATCH (validate-all-or-nothing),
// and on success atomically Stores the fresh pointer — it never mutates the live struct in place,
// so concurrent lock-free readers (Timers/SessionID/Open) can never observe a torn or half-applied config.
// The cfgMu lock serializes concurrent writers so a read-modify-write cannot lose a competing update.
func (c *connection) UpdateConfigOptions(opts ...ConnOption) error {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()

	scratch := *c.cfg.Load() // copy the current live config (value copy)
	if err := scratch.apply(opts...); err != nil {
		return err // validation failed — the live config is untouched (never Stored)
	}
	c.cfg.Store(&scratch) // atomic all-or-nothing commit of the fresh pointer

	return nil
}

// Timers returns the configured protocol timer set (TransportRuntime).
//
// Lock-free atomic read.
func (c *connection) Timers() TimerConfig {
	return c.cfg.Load().timers
}

// SessionID returns the configured HSMS session ID — the device ID stamped into outbound DATA messages (TransportRuntime).
//
// It is NOT the session ID of control frames:
// HSMS-SS control messages always carry [ControlSessionID] (0xFFFF) regardless of this setting (SEMI E37.1 §8.1).
//
// Lock-free atomic read.
func (c *connection) SessionID() uint16 {
	return c.cfg.Load().sessionID
}

// LinktestInterval returns the live auto-linktest interval (0 = disabled, TransportRuntime).
//
// Lock-free atomic read: the transport reads it once per entry to Selected, so a reconfig applies on the NEXT Selected-entry (D5a-5), never mid-session.
func (c *connection) LinktestInterval() time.Duration {
	return c.cfg.Load().linktestInterval
}

// LinktestFailThreshold returns the live consecutive-timeout count that triggers a linktest-failure disconnect (TransportRuntime).
//
// Lock-free atomic read.
func (c *connection) LinktestFailThreshold() int {
	return c.cfg.Load().linktestFailThreshold
}

// LinktestSuppression reports whether activity-based linktest suppression is enabled (see WithLinktestSuppression).
//
// Lock-free atomic read: the transport reads it once per entry to Selected, so a reconfig applies on the NEXT Selected-entry, never mid-session.
// Reached by the hsmsss transport through a package-local capability interface, deliberately NOT via TransportRuntime (widening
// that exported interface would break external implementers).
func (c *connection) LinktestSuppression() bool {
	return c.cfg.Load().linktestSuppression
}

// DataMsgInflight returns the current number of sent data messages still awaiting a reply —
// the same gauge as ConnectionMetrics.DataMsgInflightCount.
//
// Reached by the hsmsss transport through the same capability interface as LinktestSuppression, for the linktest inflight-skip
// and liveness-credit rules.
func (c *connection) DataMsgInflight() int64 {
	return c.metrics.DataMsgInflightCount()
}

// NextSystemBytes returns the next System Bytes value from the connection's per-connection generator (TransportRuntime).
//
// It is the single source of unique System Bytes for outbound control requests the transport initiates (Select.req, Linktest.req, Separate.req),
// so those draw from the SAME monotonic space as data-message sends (§5.5 / §8.2.6.8).
// Concurrency-safe.
func (c *connection) NextSystemBytes() [4]byte {
	return c.sysGen.next()
}

// Done returns the current generation's teardown-START signal (TransportRuntime, SELECT-ONLY): e.ctx.Done(),
// which closes the instant teardown begins (epoch.cancel), NOT when the bounded join completes (e.done).
// Returning e.done here would be a CIRCULAR wait: e.done closes only after the join,
// and the join waits (via tr.Stop → recvWg) for this very fan-out to return (C1).
// When no live epoch exists it returns a pre-closed channel so a select never nil-blocks.
//
// Done is kept for the TransportRuntime contract;
// no fan-out inside this package selects on it any more.
// The generation-bound inbound path —
// deliverOwnedFrameOn / routeDataOn / routeReplyOn, reached through DeliverOwnedFrameFromGeneration and RouteReplyFromGeneration —
// never calls Done(): it binds each fan-out to the SPECIFIC epoch it resolved (epochDone(e)) instead,
// rather than to whatever generation happens to be current when Done() is read.
func (c *connection) Done() <-chan struct{} {
	return epochDone(c.cur.Load())
}

// originIdentity returns c's own identity token, compared by pointer identity in
// the same-connection check that session.ReplyDataMessage and session.ReplyAbort share (see [connIdentity]).
//
// It never returns nil: ident is allocated once in NewConnection and never mutated afterward.
func (c *connection) originIdentity() *connIdentity {
	return c.ident
}

// epochDone returns e's teardown-start signal, or a pre-closed channel when e is nil (no live epoch — before the first Open, or after a full Close),
// so a select against it never nil-blocks.
//
// It is the shared body behind [connection.Done] and the epoch-bound inbound entry points
// (routeDataOn, deliverOwnedFrameOn's fan-out),
// which pass an ALREADY-RESOLVED epoch rather than re-reading c.cur.
func epochDone(e *epoch) <-chan struct{} {
	if e != nil {
		return e.ctx.Done()
	}

	return closedDoneChan
}
