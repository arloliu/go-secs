package hsms

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/arloliu/go-secs/v2/gem"
	"github.com/arloliu/go-secs/v2/internal/pool"
)

// dropNotSelectedWarnInterval bounds how often the B3 not-selected drop is logged. The
// DataMsgDropNotSelectedCount metric (the single chokepoint) counts every drop exactly once;
// the Warn is rate-limited so a NotSelected reconnect storm cannot flood the log.
const dropNotSelectedWarnInterval = 1 * time.Second

// sendRequest is one fire-and-forget frame queued on epoch.sendCh (spec §5.5). It carries the
// immutable message only; the async sender goroutine (drainSendCh) frames and writes it.
type sendRequest struct {
	msg Message
}

// IsSelected reports whether the logical E37 FSM is currently in the Selected state — the B1 data-send gate (spec §5.5).
//
// It reads the supervisor's lock-free atomic state via State(), so it is safe on the hot send path
// and nil-guards a not-yet-created supervisor.
func (c *connection) IsSelected() bool {
	return c.State() == SelectedState
}

// dropNotSelected records a B1 not-selected data-send refusal at the single B3 chokepoint: it
// increments DataMsgDropNotSelectedCount exactly once and emits a rate-limited Warn. Both send
// entry points (sendWaitReply and SendAsync) funnel every gated drop through here.
func (c *connection) dropNotSelected() {
	c.metrics.incDataMsgDropNotSelected()
	if c.dropWarn != nil && c.dropWarn.Allow() {
		c.cfg.Load().logger.Warn("hsms: data message dropped — connection not selected (B1 gate)",
			"drop_count", c.metrics.DataMsgDropNotSelectedCount())
	}
}

// buildFrameBuffers assembles the FRESH net.Buffers for one on-wire HSMS frame (spec §6.2): a
// 14-byte prefix (4-byte big-endian length = 10+bodyLen, then the 10-byte header) followed by
// the body's zero-copy sub-slices for a data message, or the single prefix slice for a control
// / empty-body message.
// A fresh slice is returned per call because writev consumes/advances it.
// On success the assembled bytes are byte-for-byte equal to msg.ToBytes().
//
// The body length is derived by summing the lengths of the body's Buffers (obtained once, which
// also memoizes the encoding) rather than calling Body.Len: for a list body Body.Len is a
// recursive EncodedLen walk that is NOT memoized, so summing the already-materialized buffers
// avoids re-walking the item tree (the prior code called Body.Len twice, then Buffers a third
// time).
//
// It returns ErrMessageTooLarge if a data message's frame (10-byte header + body) would exceed
// MaxMessageSize (SEMI E37 §10.1 item 4) — the send-side counterpart of the same cap decode.go
// enforces on receive.
// A control message can never trip this: its frame is always the fixed 14 bytes, so the check
// only ever runs for a data message's body.
func buildFrameBuffers(msg Message) (net.Buffers, error) {
	header := msg.HeaderBytes()

	// A fresh prefix per call (the Buffers slice is consumed/advanced by writev, §6.2).
	prefix := make([]byte, 14)
	copy(prefix[4:], header[:])

	if dm, ok := msg.(*DataMessage); ok {
		bodyBufs := dm.body.Buffers() // fresh per call — leaf slices alias the immutable body
		n := 0
		for _, b := range bodyBufs {
			n += len(b)
		}

		if n > 0 {
			if n > maxHSMSMsgLen-10 {
				return nil, fmt.Errorf("hsms: data message body is %d bytes, exceeds the %d-byte limit (MaxMessageSize=%d): %w",
					n, maxHSMSMsgLen-10, maxHSMSMsgLen, ErrMessageTooLarge)
			}

			binary.BigEndian.PutUint32(prefix[:4], uint32(10+n)) // bounded above: n <= maxHSMSMsgLen-10
			bufs := make(net.Buffers, 0, 1+len(bodyBufs))
			bufs = append(bufs, prefix)
			bufs = append(bufs, bodyBufs...)

			return bufs, nil
		}
	}

	// Control messages / empty-body data: header-only, length = 10, single-slice path.
	binary.BigEndian.PutUint32(prefix[:4], 10)

	return net.Buffers{prefix}, nil
}

// writeFrame performs the synchronous framed writev of msg over THIS epoch's socket (spec §6.2).
// It builds the frame buffers (buildFrameBuffers), then hands them to the transport byte sink
// under e.writeMu so concurrent senders never interleave frames on the wire.
// The write is bound to the epoch's own conn (the I1 stale-epoch guard below), so a sender
// pinned to a superseded generation can never writev onto a successor's socket.
// The bytes written equal msg.ToBytes().
//
// An oversized data message (ErrMessageTooLarge) is rejected here, before e.writeMu is even
// acquired: it is a caller-side construction error, never a link failure, so it never touches
// writeMu, never reaches the transport, and never triggers the write-error teardown path below.
//
// A data message first writes the control messages it must not overtake (see owedControls).
func (c *connection) writeFrame(ctx context.Context, e *epoch, msg Message) error {
	bufs, err := buildFrameBuffers(msg)
	if err != nil {
		return err
	}

	e.writeMu.Lock()
	defer e.writeMu.Unlock()

	if cm, ok := msg.(*ControlMessage); ok {
		if e.owed.remove(cm) {
			return nil
		}

		return c.writeFrameLocked(ctx, e, msg, bufs, true)
	}

	for {
		rsp, ready := e.owed.next(c.IsSelected)
		if rsp == nil {
			return c.writeFrameLocked(ctx, e, msg, bufs, ready)
		}

		if err := c.writeFrameLocked(e.ctx, e, rsp, net.Buffers{rsp.ToBytes()}, true); err != nil {
			return err
		}

		e.owed.wrote(rsp)
	}
}

// writeFrameLocked writes the frame bufs of msg, with e.writeMu held by the caller.
// ready is false for data that found the link not Selected:
// B2 drops it even if a Select commits in the meantime, because the answer to that Select is not on the wire yet.
func (c *connection) writeFrameLocked(ctx context.Context, e *epoch, msg Message, bufs net.Buffers, ready bool) error {
	// I1 stale-epoch guard (PRIMARY fix): bind the write to THIS epoch's socket, captured up front
	// under writeMu. A synchronous sender pinned to THIS epoch (sendWaitReply loaded c.cur once) may
	// have stalled across a full teardown + reconnect and only now acquired writeMu. Capturing the
	// generation's own conn means the write below targets exactly epoch N's socket — which teardown
	// closed, so it errors — and can NEVER resolve epoch N+1's live socket. This closes the residual
	// TOCTOU that the ctx-only guard left: a sender descheduled AFTER passing an e.ctx check but
	// before the write could, with the old dynamic transport t.conn, writev onto the successor's
	// socket outside its writeMu (relying only on the OS writev lock for byte integrity).
	conn := e.liveConn()

	// Test seam (nil in production): allows the B2 teeth-test to simulate a Selected→NotSelected
	// transition — and the I1 teeth-test a teardown+reconnect — that lands after writeMu is acquired
	// but before the write, the only window that cannot be exercised without a seam. It runs AFTER
	// the conn capture so an I1 test can prove the write still targets the captured (epoch N) conn.
	if c.testHookAfterWriteLock != nil {
		c.testHookAfterWriteLock()
	}

	if conn == nil {
		// Teardown niled this generation's socket before we captured it — fail closed rather than
		// write onto nothing. The stale sender never reaches the wire; the reply wait unwinds via
		// ErrConnClosed exactly as if the ctx guard below had fired.
		return ErrConnClosed
	}

	// Fast-fail belt-and-suspenders: an already-cancelled generation ctx (Done closes at teardown
	// start) skips arming a deadline and attempting a doomed write. The conn binding above is the
	// actual race fix; this is a cheap early-out on the common teardown case.
	select {
	case <-e.ctx.Done():
		return ErrConnClosed
	default:
	}

	_, isData := msg.(*DataMessage)

	// B2 write-boundary re-check (data only, spec §5.5): a data message that passed the
	// B1 pre-register gate but finds the link no longer Selected at the write boundary
	// yields a counted, non-fatal ErrNotSelectedState — NEVER a teardown.
	// This catches a state change that lands before this check, including one that lands
	// while this write was waiting for another writer to release writeMu.
	// It narrows the TOCTOU gap between the B1 gate and the actual transport Write, but does not close it:
	// state transitions do not acquire writeMu and can still land after this check and before the write.
	if isData && (!ready || !c.IsSelected()) {
		c.dropNotSelected()
		return ErrNotSelectedState
	}

	// Bounded write (I5/CRIT-1): arm a write deadline so a wedged / zero-window peer cannot stall
	// this writev — and thus this generation's sole writer (and the auto-linktest that shares the
	// send path) — indefinitely. A non-positive writeTimeout disables the bound. The deadline is
	// cleared after the write (LIFO defer, still under writeMu) so it never leaks into the next one.
	if wt := c.cfg.Load().writeTimeout; wt > 0 {
		_ = c.tr.SetWriteDeadline(conn, time.Now().Add(wt))
		defer func() { _ = c.tr.SetWriteDeadline(conn, time.Time{}) }()
	}

	// The wire observer's copy is taken now, because the write below consumes bufs as it goes.
	// It is reported only once the write has succeeded,
	// inside the socket's report scope, opened here and held across the write,
	// so the socket's close cannot be reported between the write and the frame's report.
	// The deferred release covers a panicking observer;
	// a failed write releases the scope itself, before it reports the failure.
	// The frame's At is taken immediately before the write, not after it returns:
	// the peer can read the frame, and answer it, before a write returns,
	// and a time taken at issue keeps the answer's inbound At after this frame's.
	var (
		wireFrame []byte
		release   func()
		issuedAt  time.Time
	)

	wireObs, reporter := c.outboundWireObserver()
	if wireObs != nil {
		wireFrame = e.captureWireFrame(bufs, c.cfg.Load().wireObserverBufferLimit)

		if release = reporter.WireReportScope(e.socketID()); release != nil {
			defer func() {
				if release != nil {
					release()
				}
			}()
		}
	}

	if release != nil {
		issuedAt = time.Now()
	}

	if err := c.tr.Write(ctx, conn, bufs); err != nil {
		// A frame that was not written is not reported.
		// Release the scope before anything below reports the failure,
		// so the socket's close report is never held back behind a report that waits on the connection.
		if release != nil {
			release()
			release = nil
		}

		// A write failure means this generation's stream is dead, whether the cause is a live link
		// (a deadline exceeded on a wedged peer, a broken socket) or teardown closing the socket out from under an in-flight write.
		// A deadline may have truncated a frame mid-writev either way, so the stream is desynced and cannot be reused.
		//
		// The two causes are told apart by e.ctx.
		// Teardown cancels it BEFORE closing the socket (epoch.teardown: markEnded -> cancel -> closeSocket),
		// so a write failure that observes a cancelled ctx means teardown had already started when the failure was observed —
		// whether teardown's own close caused it or it merely coincided with a live-link failure,
		// the generation is going down either way.
		// A write blocked mid-writev may have already sent part of the frame before failing,
		// so this says nothing about what the peer received.
		// It is therefore reported as a lifecycle outcome for THIS call, not a send failure,
		// rather than tearing the generation down a second time or counting a transaction error.
		// The raw error stays reachable via errors.Is:
		// secs1's Write can itself return ErrConnClosed during teardown,
		// and that exact sentinel must come back unwrapped, not doubled.
		if e.ctx.Err() != nil {
			if errors.Is(err, ErrConnClosed) {
				return err
			}

			return fmt.Errorf("%w: %w", ErrConnClosed, err)
		}

		// A write that fails on a still-live generation IS the transport I/O failure:
		// tear the generation down (an involuntary drop),
		// so the reconnect loop re-establishes it, rather than returning over a possibly-partial frame.
		// TCPDown only injects evDisconnect (the actual teardown runs on the supervisor goroutine), so it is safe under writeMu.
		// Reported for THIS epoch's generation (e.id), not whichever is current when the report lands:
		// a sender stalled across a reconnect must not drop the successor it never wrote to.
		// The error is recorded first, as this generation's close reason,
		// so the socket close that teardown performs carries it.
		e.recordCloseReason(err, CauseIOError)
		c.TCPDownFromGeneration(e.id, err, CauseIOError)

		return err
	}

	// On-wire send counters — the single "committed to the wire" chokepoint, mirroring
	// incDataMsgRecv in DeliverOwnedFrame on the receive side. Counted exactly once per frame
	// that reached the transport: v2 never retries a send, and a B1/B2-dropped data message
	// returns above without reaching here.
	if isData {
		c.metrics.incDataMsgSend()
	}

	if cfg := c.cfg.Load(); cfg.traceTraffic {
		cfg.logger.Debug("hsms: trace: sent frame",
			"session_id", msg.SessionID(), "system_bytes", msg.SystemBytes(), "raw", hexDump(msg.ToBytes()))
	}

	// Reported last, so a panicking observer cannot skip the accounting above;
	// the deferred releases still free the report scope and writeMu as the panic unwinds.
	// A frame the transport gave no scope for is not reported: its socket's close is already pending.
	if release != nil {
		wireObs(WireEvent{Direction: WireOutbound, Socket: e.socketID(), Generation: e.id, At: issuedAt, Frame: wireFrame})
	}

	return nil
}

// sendWaitReply is the SYNCHRONOUS W-bit / control send path (spec §5.5, D5a-1): it frames and
// writes msg on the caller's goroutine — the write returning IS "on the wire" (§9.4.1.2) — then
// awaits the correlated reply. The wait ends at the earliest of four DISTINGUISHABLE outcomes:
// the reply, the protocol timer (T3 for data, T6 for control), the connection drop
// (epoch.ctx → ErrConnClosed), or the caller's ctx (→ ctx.Err()).
//
// Invariants (spec §5.5, weaken none):
//   - B1 gate: a data message is refused with ErrNotSelectedState BEFORE any register/write
//     while !IsSelected(), counted once at the B3 chokepoint. Control messages are not gated.
//   - B2 gate: writeFrame re-checks IsSelected under writeMu (the write boundary) to close
//     the TOCTOU gap between B1 and the actual transport Write. A data message that passes
//     B1 but finds NotSelected at the write boundary is counted and returned as
//     ErrNotSelectedState — non-fatal, never a teardown (spec §5.5).
//   - Reply correlation: the sender owns the reply channel's whole lifecycle — register before
//     the write, deregister via defer on every return path.
//   - I1: for a DATA W-bit send, incDataMsgInflight EXACTLY ONCE after the frame is on the wire,
//     decremented in ALL FOUR terminal branches (one defer covers them). Control (T6)
//     transactions never touch the data gauge.
//   - ctx-cancel contract (D5a-7): cancelling the wait does NOT un-send the primary or
//     Reject/Separate the peer — the defer-deregister drops the reply channel and a late reply
//     misses the registry (routes unsolicited / drops), exactly like a T3 timeout.
//
//nolint:cyclop // one send path with a fire-and-forget short-circuit plus four DISTINGUISHABLE wait outcomes (reply/Reject, timer, teardown, caller-ctx); splitting the branches would obscure the reply-correlation invariants documented above.
func (c *connection) sendWaitReply(callerCtx context.Context, msg Message) (Message, error) {
	e := c.cur.Load()
	if e == nil {
		return nil, ErrNotOpen
	}

	return c.sendWaitReplyOn(callerCtx, e, msg)
}

// sendWaitReplyOn is sendWaitReply's body, performed on an ALREADY-RESOLVED epoch.
//
// Which epoch a synchronous transaction belongs to is the caller's decision, not this function's:
// [connection.sendWaitReply] resolves whatever generation is current,
// while [connection.WriteMessageFromGeneration] resolves the generation the caller speaks for and refuses a dead one.
// Everything downstream — the reply registration, the write, and the ErrConnClosed wait arm — uses e and only e,
// so the transaction lives entirely inside the generation that opened it.
//
//nolint:cyclop // see sendWaitReply: one send path with a fire-and-forget short-circuit plus four DISTINGUISHABLE wait outcomes.
func (c *connection) sendWaitReplyOn(callerCtx context.Context, e *epoch, msg Message) (Message, error) {
	dm, isData := msg.(*DataMessage)

	// A DATA message with the W-bit CLEAR is fire-and-forget on this synchronous path: it expects
	// no reply, so it neither registers a reply channel nor arms a protocol timer, and returns the
	// instant the frame is on the wire (short-circuit below). Control messages inherently expect a
	// rsp (dm == nil here) and are never short-circuited.
	fireAndForget := dm != nil && !dm.WaitBit()

	// B1 gate (data only) — refuse before any register/write while not Selected (B3 chokepoint).
	if isData && !c.IsSelected() {
		c.dropNotSelected()
		return nil, ErrNotSelectedState
	}

	// Reply correlation: the sender owns the channel lifecycle (register + defer-deregister). A
	// fire-and-forget data send skips this entirely — there is no reply to correlate, so the
	// registry stays empty for that send.
	var ch chan replyResult
	if !fireAndForget {
		key := msg.SystemBytes()

		// A data primary registers the header it is sent with:
		// route compares a reply's stream/function against it,
		// and an S9 error message's MHEAD is compared against all of it (WithS9Correlation).
		// A control primary (dm == nil here) has neither to register,
		// the same as the E37 §9.4.1 control-transaction exemption route enforces below.
		if dm != nil {
			ch = e.replies.registerData(dm.HeaderBytes())
		} else {
			ch = e.replies.registerControl(key)
		}
		defer e.replies.deregister(key)
	}

	// Synchronous writev == on-wire (§9.4.1.2). writeFrame runs the B2 write-boundary
	// re-check under writeMu; ErrNotSelectedState from B2 is counted, non-fatal.
	if err := c.writeFrame(callerCtx, e, msg); err != nil {
		// The write did not complete; part of the frame may already have reached the peer.
		// Only a data send increments DataMsgErrCount here,
		// and isCountedSendErr excludes ErrNotSelectedState (a B2 drop has its own counter), ErrConnClosed,
		// ErrMessageTooLarge, and caller cancellation or deadline: none of those is a transport write failure.
		if isData && isCountedSendErr(err) {
			c.metrics.incDataMsgErr()
		}

		return nil, err
	}

	// Fire-and-forget short-circuit: the frame is on the wire (incDataMsgSend already fired in writeFrame),
	// and no reply is expected.
	// Return immediately — no inflight gauge (I1 is W-bit only), no timer, no select-block.
	// This is also why a !W send that reached the wire records DataMsgSend+1 with DataMsgErr+0 here:
	// a write failure would have counted as an error and returned above,
	// and this path only ever skips the T3 timeout wait.
	if fireAndForget {
		return nil, nil //nolint:nilnil // fire-and-forget contract: a !W data send has no reply and no error once on the wire.
	}

	// I1: DATA W-bit inflight — incremented exactly once AFTER on-wire, decremented in every
	// terminal branch below via this single defer. Control (T6) transactions do NOT touch it.
	if dm != nil && dm.WaitBit() {
		c.metrics.incDataMsgInflight()
		defer c.metrics.decDataMsgInflight()
	}

	// Protocol timer: T3 for a data transaction, T6 for a control transaction.
	cfg := c.cfg.Load()
	timers := cfg.timers
	abortErr := isData && cfg.abortReplyError
	timeout := timers.T6
	timeoutErr := ErrT6Timeout
	if isData {
		timeout = timers.T3
		timeoutErr = ErrT3Timeout
	}

	timer := pool.GetTimer(timeout)
	defer pool.PutTimer(timer)

	// Test seam (nil in production): lets a test make the teardown outcome ready before the select
	// runs, so the select has only one live arm to pick.
	if c.testHookBeforeReplyWait != nil {
		c.testHookBeforeReplyWait()
	}

	select {
	case res := <-ch:
		return replyOutcome(res, abortErr)
	case <-timer.C:
		if c.testHookWaitPicked != nil {
			c.testHookWaitPicked(replyWaitArmTimer)
		}

		// The select above picks among whichever of these channels is ready at random,
		// so a reply that had already arrived before the timer fired can lose to it here.
		// Re-check the higher-priority outcomes non-blockingly, in priority order (reply, then teardown),
		// before treating this as a genuine protocol-timer (T3/T6) timeout.
		if res, ok := tryReply(ch); ok {
			return replyOutcome(res, abortErr)
		}

		if e.ctx.Err() != nil {
			// Teardown beat the protocol timer (T3/T6) to this select: the SAME lifecycle outcome as the e.ctx.Done() branch below,
			// reached here because the timer arm was the one Go's select picked.
			return nil, ErrConnClosed
		}

		// Protocol timeout: T3 (data) — a transaction failure.
		if isData {
			c.metrics.incDataMsgErr()

			if c.cfg.Load().autoS9F9 {
				c.sendAutoS9F9(msg)
			}
		}

		return nil, timeoutErr
	case <-e.ctx.Done():
		if c.testHookWaitPicked != nil {
			c.testHookWaitPicked(replyWaitArmTeardown)
		}

		// Connection teardown/drop while waiting for the reply — a lifecycle event, NOT a data transaction error,
		// so this branch does not count.
		// A write that teardown interrupts reports the same ErrConnClosed outcome (writeFrame wraps the raw transport error),
		// so a teardown never surfaces as a counted send error, whether it is caught here or at the write itself.
		//
		// A reply that had already arrived can still lose the random pick this select makes among several ready channels;
		// re-check it non-blockingly,
		// so an outcome the caller was actually waiting for is never discarded in favor of the teardown this call had no way to avoid.
		if res, ok := tryReply(ch); ok {
			return replyOutcome(res, abortErr)
		}

		return nil, ErrConnClosed
	case <-callerCtx.Done():
		return nil, callerCtx.Err()
	}
}

// replyWaitArm identifies which arm of sendWaitReplyOn's reply-wait select Go's runtime picked,
// before that arm's own post-pick re-check runs.
// It exists only for testHookWaitPicked (nil, and never constructed, in production).
type replyWaitArm uint8

const (
	// replyWaitArmTimer is the protocol-timer (T3/T6) arm.
	replyWaitArmTimer replyWaitArm = iota
	// replyWaitArmTeardown is the connection-teardown (e.ctx.Done()) arm.
	replyWaitArmTeardown
)

// tryReply performs a non-blocking receive on ch,
// giving the timer and teardown branches of sendWaitReplyOn's select a way to detect a reply
// that had already arrived before Go's select happened to pick a lower-priority ready case.
// ch is always the caller's own buffered registration (sendWaitReplyOn registers it before this select is ever reached),
// so this can never steal another sender's reply.
func tryReply(ch chan replyResult) (replyResult, bool) {
	select {
	case res := <-ch:
		return res, true
	default:
		return replyResult{}, false
	}
}

// replyOutcome turns a received reply result into sendWaitReplyOn's return values.
// abortErr is true only for a data transaction on a connection with WithAbortReplyError enabled;
// then a function 0 data reply (SxF0, SEMI E5 §10.4.1) is returned with ErrTransactionAborted instead of a nil error.
// The check reads only the header, so an SxF0 whose body fails to decode is still reported as aborted.
// Every other result is returned unchanged,
// including a *RejectError or an *S9Error (WithS9Correlation, with a nil message).
func replyOutcome(res replyResult, abortErr bool) (Message, error) {
	if abortErr && res.err == nil {
		if dm, ok := res.msg.(*DataMessage); ok && dm.Function() == 0 {
			return dm, ErrTransactionAborted
		}
	}

	return res.msg, res.err
}

// isCountedSendErr reports whether a writeFrame error on a DATA send counts as a data-message
// error (DataMsgErrCount).
// A NotSelected drop (B2) has its own dedicated counter; connection teardown (ErrConnClosed) and
// caller cancellation (context.Canceled / DeadlineExceeded) are lifecycle/caller events, not send
// failures.
// ErrMessageTooLarge is a local, caller-side message-construction error caught before writeMu is
// even acquired — never a transport/link event — so it is excluded here too, the same way
// ErrNotSelectedState is: DataMsgErrCount stays a transport/protocol-health signal (a real write
// failure or a T3 timeout), not a bucket for application bugs.
// Anything else (a genuine transport write error) does count — the exclusion is by error value, not by cause.
// A write failure observed after teardown has started is not an exception to that:
// writeFrame classifies it as ErrConnClosed before it ever reaches here,
// so it excludes on the same ErrConnClosed check as any other teardown outcome.
func isCountedSendErr(err error) bool {
	return !errors.Is(err, ErrNotSelectedState) &&
		!errors.Is(err, ErrConnClosed) &&
		!errors.Is(err, ErrMessageTooLarge) &&
		!errors.Is(err, context.Canceled) &&
		!errors.Is(err, context.DeadlineExceeded)
}

// newTxEvent builds the TxEvent for one completed synchronous send (WithTransactionObserver), classifying err with classifyTxOutcome.
// replyWaited is the W-bit for WriteMessage's own sendWaitReplyOn call
// (a reply-wait transaction was actually opened for a W-bit-set message, register() runs before every terminal return past the B1/e==nil early exits),
// and is always false for WriteMessageNoReply's sendNoReplyOn call, which never opens one regardless of msg's own W-bit.
//
// e is the epoch the send was pinned to, or nil when it found none (ErrNotOpen), which reports generation 0 and socket 0.
// Its id and socket are read from e itself, never from connection.cur,
// so a send that returns after a reconnect names the generation it ran on;
// the epoch keeps its socket id after teardown clears its conn, so a send its teardown ended still names the socket.
func newTxEvent(dm *DataMessage, e *epoch, replyWaited bool, start time.Time, err error) TxEvent {
	ev := TxEvent{
		Stream:      dm.Stream(),
		Function:    dm.Function(),
		ID:          dm.ID(),
		ReplyWaited: replyWaited,
		Duration:    time.Since(start),
		Outcome:     classifyTxOutcome(replyWaited, err),
		Err:         err,
		SessionID:   dm.SessionID(),
	}

	if e != nil {
		ev.Generation = e.id
		ev.Socket = e.socketID()
	}

	return ev
}

// classifyTxOutcome maps one completed sync send's terminal (replyWaited, err) pair to exactly one TxOutcome.
// It is the shared classifier for both WriteMessage (sendWaitReply) and WriteMessageNoReply (sendNoReply).
// sendNoReply never produces ErrT3Timeout or a *RejectError itself —
// it arms no protocol timer and registers no reply channel —
// but classification here is by error VALUE, not by call site:
// a live-generation writeFrame error is TxSendError unless it matches one of the cases below.
// A custom transport whose Write returns ErrT3Timeout, a *RejectError, ErrConnClosed, or a ctx error classifies the same way,
// regardless of which of the two functions called it.
//
// The return-path -> outcome mapping below is exhaustive over every return statement in sendWaitReply and sendNoReply reachable when isData is true
// (control sends, dm == nil, never reach this classifier —
// WriteMessage/WriteMessageNoReply gate on isData before calling it).
// Every branch fires through exactly one of the two call sites (connection_send.go WriteMessage / WriteMessageNoReply),
// so no return path is double-counted or skipped.
//
//	sendWaitReply (dm != nil):
//	  e == nil                                     -> ErrNotOpen            -> TxSendError
//	  B1 gate (!IsSelected)                         -> ErrNotSelectedState  -> TxSendError
//	  writeFrame: buildFrameBuffers too large       -> ErrMessageTooLarge   -> TxSendError
//	  writeFrame: conn == nil / e.ctx already done  -> ErrConnClosed        -> TxCanceled
//	  writeFrame: B2 gate (!IsSelected)              -> ErrNotSelectedState  -> TxSendError
//	  writeFrame: tr.Write ctx-cancel/deadline       -> context.Canceled /
//	                                                    DeadlineExceeded    -> TxCanceled
//	  writeFrame: tr.Write fails, teardown started  -> ErrConnClosed        -> TxCanceled
//	  writeFrame: tr.Write fails, generation live    -> (raw write err)     -> TxSendError
//	  fire-and-forget short-circuit (!W, on wire)    -> nil                 -> TxSent
//	  wait-select: res.err == nil (reply)            -> nil                 -> TxReplied
//	  wait-select: res.err is *RejectError           -> *RejectError        -> TxRejected
//	  wait-select: SxF0 reply, WithAbortReplyError   -> ErrTransactionAborted -> TxAborted
//	  wait-select: S9 error, WithS9Correlation       -> *S9Error            -> TxPeerError
//	  wait-select: timer.C (T3/T6)                   -> ErrT3Timeout        -> TxT3Timeout
//	  wait-select: timer.C, reply already ready      -> nil / *RejectError /
//	                                                    ErrTransactionAborted /
//	                                                    *S9Error            -> TxReplied / TxRejected /
//	                                                                           TxAborted / TxPeerError
//	  wait-select: timer.C, teardown started         -> ErrConnClosed        -> TxCanceled
//	  wait-select: e.ctx.Done() (teardown)           -> ErrConnClosed        -> TxCanceled
//	  wait-select: e.ctx.Done(), reply already ready -> nil / *RejectError /
//	                                                    ErrTransactionAborted /
//	                                                    *S9Error            -> TxReplied / TxRejected /
//	                                                                           TxAborted / TxPeerError
//	  wait-select: callerCtx.Done()                  -> context.Canceled /
//	                                                    DeadlineExceeded    -> TxCanceled
//
//	The writeFrame rows show the usual error for each path;
//	a raw or teardown-wrapped write error that matches the *RejectError, *S9Error, ErrT3Timeout,
//	or ErrTransactionAborted check takes that outcome instead, since those checks run first.
//
//	sendNoReply (dm != nil):
//	  e == nil                                    -> ErrNotOpen            -> TxSendError
//	  B1 gate (!IsSelected)                        -> ErrNotSelectedState  -> TxSendError
//	  writeFrame: same sub-cases as above           -> (same as above)      -> (same as above)
//	  success (on wire, no local reply awaited)     -> nil                 -> TxSent
//
// ReplyDataMessage and ReplyAbort are deliberately NOT in this table:
// session.reply enqueues via rt.SendAsync or SendAsyncFromGeneration,
// the async fire-and-forget primitives shared with SendDataMessageAsync and ForwardDataMessageAsync,
// not sendWaitReply/sendNoReply, so it never reaches this classifier —
// see WithTransactionObserver's godoc.
func classifyTxOutcome(replyWaited bool, err error) TxOutcome {
	if err == nil {
		if replyWaited {
			return TxReplied
		}

		return TxSent
	}

	var (
		rejectErr *RejectError
		s9Err     *S9Error
	)

	switch {
	case errors.As(err, &rejectErr):
		return TxRejected
	case errors.As(err, &s9Err):
		return TxPeerError
	case errors.Is(err, ErrT3Timeout):
		return TxT3Timeout
	case errors.Is(err, ErrTransactionAborted):
		return TxAborted
	case errors.Is(err, ErrConnClosed), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return TxCanceled
	default:
		return TxSendError
	}
}

// sendAutoS9F9 fire-and-forget sends an S9F9 (Transaction Timeout, SEMI E5 §10.13) notification to
// the peer after a data message's T3 reply-wait timed out, restoring v1's equipment-role behavior
// via WithAutoS9F9 (see hsmsss.WithEquipRole / secs1.WithEquipment). Per §10.13 the body is SHEAD —
// the 10-byte header of the timed-out message — obtained via msg.HeaderBytes(). Mirrors
// checkSessionID's S9F1 auto-reply construction exactly: a failure to send is not surfaced, since
// the caller already has the timeout error to report.
func (c *connection) sendAutoS9F9(msg Message) {
	// Test seam (nil in production): lets a test observe that a T3 timeout attempted the notification,
	// independent of whether the notification's own best-effort SendAsync enqueued.
	if c.testHookAutoS9F9 != nil {
		c.testHookAutoS9F9()
	}

	s9 := gem.S9F9(msg.HeaderBytes())
	notice, err := NewDataMessage(
		s9.StreamCode(), s9.FunctionCode(), s9.WaitBit(),
		c.SessionID(), c.NextSystemBytes(), s9.Item(),
	)
	if err == nil {
		_ = c.SendAsync(context.Background(), notice)
	}
}

// sendNoReply is the SYNCHRONOUS write path that does NOT correlate a reply — the forward/relay
// path behind SECS2Endpoint.ForwardDataMessage. It frames and writes msg on the caller's goroutine
// (the write returning IS "on the wire", §9.4.1.2), enforcing the SAME B1 pre-write gate and B2
// write-boundary re-check as sendWaitReply, but it registers NO reply channel and arms NO protocol
// timer. Because nothing is registered in the per-generation reply registry, a secondary the peer
// later sends against msg's System Bytes misses RouteReply and is delivered to the session's
// DataMessageHandlers (RouteData) — the caller owns reply correlation. A W-bit-set msg is written
// with its W-bit intact (the peer is still asked for a reply); only the LOCAL reply-wait is skipped.
func (c *connection) sendNoReply(callerCtx context.Context, msg Message) error {
	e := c.cur.Load()
	if e == nil {
		return ErrNotOpen
	}

	return c.sendNoReplyOn(callerCtx, e, msg)
}

// sendNoReplyOn is sendNoReply's body, performed on an ALREADY-RESOLVED epoch,
// the way sendWaitReplyOn is sendWaitReply's.
func (c *connection) sendNoReplyOn(callerCtx context.Context, e *epoch, msg Message) error {
	_, isData := msg.(*DataMessage)

	// B1 gate (data only) — refuse before any write while not Selected (B3 chokepoint).
	if isData && !c.IsSelected() {
		c.dropNotSelected()
		return ErrNotSelectedState
	}

	// Synchronous writev == on-wire (§9.4.1.2). writeFrame runs the B2 write-boundary re-check
	// under writeMu; ErrNotSelectedState from B2 is counted, non-fatal. No reply channel is
	// registered, so the reply (if any) routes to the session handlers, not back to a waiting sender.
	if err := c.writeFrame(callerCtx, e, msg); err != nil {
		if isData && isCountedSendErr(err) {
			c.metrics.incDataMsgErr()
		}

		return err
	}

	return nil
}

// drainSendCh is the per-generation async sender goroutine (spec §5.5, D5a-1 / J3). Spawned in
// Open via epoch.spawn (which passes e.ctx as ctx), it drains e.sendCh and writes each queued
// frame so the receiver never blocks on a wedged peer. It exits when the generation ctx is
// cancelled by teardown; frames still queued at that point are stranded in the (soon-GC'd)
// epoch channel — never flushed as a later generation's first frame (C1). The channel is never
// closed (F5: send-on-closed is structurally unreachable).
func (c *connection) drainSendCh(ctx context.Context, e *epoch) {
	for {
		select {
		case req := <-e.sendCh:
			// A write error on the async path is non-fatal (best-effort fire-and-forget) but no
			// longer silent: it is counted and, if a handler is installed, reported (Gap 4).
			if err := c.writeFrame(ctx, e, req.msg); err != nil {
				c.metrics.incAsyncSendErr()
				c.callAsyncSendErrorHandler(e.id, req.msg, err)
			}
		case <-ctx.Done():
			return
		}
	}
}

// callAsyncSendErrorHandler invokes the configured WithAsyncSendErrorHandler callback (if any) under [runCallback]'s panic/Goexit isolation:
// one panicking handler must not kill the per-generation async sender goroutine,
// which would silently stop draining e.sendCh for the rest of this generation.
//
// gen is e.id, the generation this sender is draining for (drainSendCh's own parameter),
// threaded straight through rather than re-resolved here — the same discipline
// [session.callDataHandler] follows and for the same reason: a Goexit-forced disconnect must name
// the generation the handler was actually running for.
//
// A recovered panic is counted and logged;
// a runtime.Goexit is logged and disconnects gen
// so the link reconnects instead of leaving this generation's sender goroutine gone with nothing draining e.sendCh for the rest of it.
func (c *connection) callAsyncSendErrorHandler(gen uint64, msg Message, err error) {
	h := c.cfg.Load().asyncSendErrHandler
	if h == nil {
		return
	}

	runCallback(
		func() { h(msg, err) },
		func(r any) { countHandlerPanic(c.handlerMetrics(), c.handlerLogger(), kindAsyncSendErrorHandler, r) },
		func() {
			c.disconnectHandlerGeneration(gen)
			logHandlerGoexit(c.handlerLogger(), kindAsyncSendErrorHandler)
		},
	)
}

// WriteMessage performs a synchronous framed write and awaits the protocol-bounded reply (TransportRuntime, spec §5.5/§6.2).
//
// It delegates to sendWaitReply, which enforces the B1 gate, the synchronous writev under epoch.writeMu, I1 inflight accounting,
// and the four-outcome reply correlation (reply / T3|T6 / conn-drop / caller-ctx).
//
// When WithTransactionObserver is configured and msg is a *DataMessage,
// it reports exactly one TxEvent here, timed around the send, on this call's own goroutine.
// A control send (dm == nil — Select.req, Linktest.req) never reports one.
// The observed send resolves its epoch here, exactly as sendWaitReply would,
// and runs sendWaitReplyOn on it, so the event names the generation the send was pinned to (see newTxEvent).
func (c *connection) WriteMessage(ctx context.Context, msg Message) (Message, error) {
	obs := c.cfg.Load().txObserver
	if obs == nil {
		return c.sendWaitReply(ctx, msg)
	}

	dm, isData := msg.(*DataMessage)
	if !isData {
		return c.sendWaitReply(ctx, msg)
	}

	start := time.Now()

	var (
		reply Message
		err   error
	)

	e := c.cur.Load()
	if e == nil {
		err = ErrNotOpen
	} else {
		reply, err = c.sendWaitReplyOn(ctx, e, msg)
	}

	obs(newTxEvent(dm, e, dm.WaitBit(), start, err))

	return reply, err
}

// WriteMessageFromGeneration is WriteMessage performed ON BEHALF OF gen, the generation whose procedure is sending.
//
// The two synchronous REQUESTS this module initiates — the active Select.req and the auto-linktest probe —
// run on generation-scoped goroutines that a bounded teardown join can abandon,
// and neither the caller's cancelled context nor writeFrame's own epoch binding can stop a straggler from starting a NEW transaction:
// the plain path resolves the live generation at call time,
// so it would register the transaction in the SUCCESSOR's reply registry and write the request through the successor's socket.
// The peer then sees a Select.req or a Linktest.req on an association that never asked for one —
// and if the answer beats the caller's cancellation, the successor's own FSM acts on a handshake it never ran.
//
// Binding the resolution closes both halves at once, because the epoch owns both the registry and the socket:
// gen is resolved under the generation gate with the same {id, not ended} test the commits use,
// and a request from a generation that has ended is DROPPED and counted before anything is registered or written.
//
// The refusal is reported as [ErrConnClosed], which both procedures already treat as their own generation's death
// (exit quietly, count nothing, drop nothing) — the same answer they get when a live generation's epoch ctx fires mid-wait.
//
// A gen of 0 takes the plain [connection.WriteMessage] path.
// This entry point reports no TxEvent: its callers are the in-module transports' control initiators,
// and WriteMessage does not observe control sends either.
func (c *connection) WriteMessageFromGeneration(ctx context.Context, gen uint64, msg Message) (Message, error) {
	if gen == 0 {
		return c.WriteMessage(ctx, msg)
	}

	e := c.liveEpoch(gen)
	if e == nil {
		c.staleSend.Add(1)
		c.cfg.Load().logger.Debug("hsms: dropped a synchronous send requested by a generation that is no longer live",
			"reported_generation", gen, "current_generation", c.CurrentGeneration())

		return nil, ErrConnClosed
	}

	return c.sendWaitReplyOn(ctx, e, msg)
}

// WriteMessageNoReply performs a synchronous framed write WITHOUT reply correlation (TransportRuntime, spec §5.5).
//
// It delegates to sendNoReply, which enforces the B1 gate and the synchronous writev under epoch.writeMu but registers no reply channel
// and arms no protocol timer, so any reply routes to the session's DataMessageHandlers rather than back to the caller.
// Backs SECS2Endpoint.ForwardDataMessage.
//
// When WithTransactionObserver is configured,
// it reports exactly one TxEvent, timed around the send, always with ReplyWaited false —
// this path never opens a reply-wait transaction, regardless of msg's own W-bit.
// The observed send pins its epoch here and runs sendNoReplyOn on it, as WriteMessage does.
func (c *connection) WriteMessageNoReply(ctx context.Context, msg Message) error {
	obs := c.cfg.Load().txObserver
	if obs == nil {
		return c.sendNoReply(ctx, msg)
	}

	dm, isData := msg.(*DataMessage)
	if !isData {
		return c.sendNoReply(ctx, msg)
	}

	start := time.Now()

	err := ErrNotOpen

	e := c.cur.Load()
	if e != nil {
		err = c.sendNoReplyOn(ctx, e, msg)
	}

	obs(newTxEvent(dm, e, false, start, err))

	return err
}

// SendAsync enqueues a fire-and-forget message on the per-generation async send channel (TransportRuntime, spec §5.5, J3).
//
// It applies the B1 IsSelected gate to data messages BEFORE enqueuing (data refused while not Selected yields a counted, non-fatal ErrNotSelectedState at the B3 chokepoint —
// never enqueued), then performs a bounded enqueue onto epoch.sendCh: the send is released only by the queue, the generation ctx (ErrConnClosed), or the caller's ctx (ctx.Err()),
// so it never blocks forever on a wedged peer.
func (c *connection) SendAsync(ctx context.Context, msg Message) error {
	e := c.cur.Load()
	if e == nil {
		return ErrNotOpen
	}

	return c.enqueueAsync(ctx, e, msg)
}

// SendAsyncFromGeneration enqueues msg on the send queue of gen, the generation that asked for it,
// and only while that generation is still the live one.
//
// [connection.SendAsync] resolves the epoch at call time, which is correct for a caller that speaks for
// whatever generation is current, and wrong for one that speaks for a specific generation.
// A transport goroutine abandoned by the bounded teardown join is the second kind:
// it answers a request that arrived on ITS socket, so a plain SendAsync would put that answer —
// carrying the old request's System Bytes — onto the successor's socket,
// where the peer never opened the transaction it replies to.
// The false FSM commit that follows protects the successor's state but cannot retract a queued frame,
// so the enqueue itself has to be bound to the generation.
//
// The binding uses the same {id, not ended} discipline as the synchronous commits, under the same gate.
// A refused send is DROPPED and counted, never redirected:
// the link the request came in on is over, even if its socket is not closed yet, so its answer is correctly unsendable.
//
// The gate is released before the enqueue,
// and the enqueue targets the epoch the gate RESOLVED rather than re-reading c.cur —
// the enqueue can block on a full queue, and nothing that blocks may run under the gate.
// A teardown that starts in between is therefore raced, not excluded, and that is harmless:
// the enqueue unblocks on the resolved epoch's own ctx,
// and a frame already queued on an epoch being torn down is stranded with it and never flushed (see drainSendCh).
//
// A gen of 0 — secs1, a transport that uses only TransportRuntime, or a caller that names no generation —
// takes the plain SendAsync path unchanged.
func (c *connection) SendAsyncFromGeneration(ctx context.Context, gen uint64, msg Message) error {
	if gen == 0 {
		return c.SendAsync(ctx, msg)
	}

	e := c.liveEpoch(gen)
	if e == nil {
		c.staleSend.Add(1)
		c.cfg.Load().logger.Debug("hsms: dropped an async send requested by a generation that is no longer live",
			"reported_generation", gen, "current_generation", c.CurrentGeneration())

		return ErrConnClosed
	}

	return c.enqueueAsync(ctx, e, msg)
}

// enqueueAsync is the shared body of the two async send entry points: the B1 gate, then the bounded enqueue on e.
func (c *connection) enqueueAsync(ctx context.Context, e *epoch, msg Message) error {
	// B1 gate (data only) — refuse before enqueue while not Selected (B3 chokepoint).
	// Uses the same type-assert idiom as sendWaitReply for consistency.
	if _, isData := msg.(*DataMessage); isData && !c.IsSelected() {
		c.dropNotSelected()
		return ErrNotSelectedState
	}

	cm, isControl := msg.(*ControlMessage)
	if isControl {
		e.owed.add(cm) // before the enqueue: the sender's turn for msg looks for it
	}

	select {
	case e.sendCh <- &sendRequest{msg: msg}:
		return nil
	case <-e.ctx.Done():
		return ErrConnClosed
	case <-ctx.Done():
		if isControl {
			e.owed.remove(cm)
		}

		return ctx.Err()
	}
}
