package hsms

import (
	"context"

	"github.com/arloliu/go-secs/v2/secs2"
)

// DataMessageHandler is the callback type for inbound HSMS data messages. ep is the SECS2Endpoint interface (not a concrete session type)
// so the session type remains unexported.
//
// A handler is invoked INLINE on the connection's single receive goroutine (not on a separate notifier goroutine —
// that is the StateChangeHandler contract, which differs).
// A handler therefore MUST NOT BLOCK: while it runs, the receive loop cannot read the next frame,
// and Close cannot complete until the handler returns (Close bounds this by the close timeout — see WithCloseTimeout —
// and returns ErrCloseTimeout if a handler stays blocked).
// For the same reason, calling Close from inside a handler always waits out the close timeout and returns ErrCloseTimeout:
// Close waits for the receive goroutine, which is the one running the handler.
// To close the connection from a handler, call Close on another goroutine.
// Offload slow work to your own goroutine.
//
// Observed-cancellation contract:
// once the fan-out observes the generation's teardown, no further handler is called.
// A handler already running is not interrupted.
// A teardown that starts between the check and the call can still reach that one handler.
//
// A panic inside a handler is recovered, logged at Error with its stack, and counted in
// [ConnectionMetrics.HandlerPanicCount]; the message still reaches the remaining handlers
// (and the registered channels) unless the fan-out observes teardown in the meantime,
// and the connection stays up.
// A handler should still not panic:
// a recovered panic can leave the application's own state inconsistent.
// Calling runtime.Goexit from a handler — for example via testing.T.FailNow — is not a panic;
// it is logged, not counted, and ends the goroutine running it,
// and it drops the generation the handler was running for so the connection reconnects,
// rather than sitting Selected with no receiver.
type DataMessageHandler func(msg *DataMessage, ep SECS2Endpoint)

// DecodeErrorHandler is the callback for an inbound data message whose SECS-II body failed to decode.
//
// The header accessors (Stream/Function/WaitBit/SessionID/ID) are valid; the body is not —
// do NOT call msg.Item() expecting success. err is the deferred decode error (equal to msg.DecodeErr()).
//
// A DecodeErrorHandler is invoked only for PRIMARY messages (and orphan secondaries that miss the reply registry).
// A malformed reply to a synchronous SendDataMessage / SendSECS2Message is surfaced to that call's error return instead.
//
// Like DataMessageHandler, a DecodeErrorHandler is invoked INLINE on the connection's single receive goroutine and MUST NOT BLOCK:
// while it runs, the receive loop cannot read the next frame and Close cannot complete until it returns.
// Calling Close from inside it therefore always times out, as for DataMessageHandler.
// Offload slow work to your own goroutine.
//
// The same observed-cancellation contract as [DataMessageHandler] applies:
// once the fan-out observes the generation's teardown, no further handler is called,
// a handler already running is not interrupted,
// and a teardown that starts between the check and the call can still reach that one handler.
//
// A panic inside a handler is recovered, logged at Error with its stack, and counted in
// [ConnectionMetrics.HandlerPanicCount], the same as [DataMessageHandler];
// the message still reaches the remaining decode-error handlers unless the fan-out observes teardown in the meantime,
// and the connection stays up.
// Calling runtime.Goexit from a handler is not a panic — see [DataMessageHandler] for what it does instead.
type DecodeErrorHandler func(msg *DataMessage, err error, ep SECS2Endpoint)

// SECS2Endpoint provides the capability surface exposed to message handlers.
//
// It covers all blocking SECS-II send/reply operations plus handler registration.
type SECS2Endpoint interface {
	// SessionID returns the HSMS session ID (no I/O; never blocks).
	SessionID() uint16

	// SendDataMessage sends a primary SECS-II data message.
	//
	// When replyExpected is true, it waits for the matching secondary reply or a protocol/context timeout.
	//
	// function must be odd (SEMI E5 §7.2); an even function returns ErrEvenFunctionPrimary without sending anything.
	//
	// Returns the reply DataMessage on success.
	// An SxF0 reply is returned with a nil error, or with its decode error if its body fails to decode,
	// unless [WithAbortReplyError] is enabled,
	// in which case it is returned together with [ErrTransactionAborted].
	// A Stream 9 error message about the send leaves it waiting for T3 unless [WithS9Correlation] is enabled,
	// in which case it ends the send with (nil, *S9Error).
	SendDataMessage(ctx context.Context, stream, function byte, replyExpected bool, item secs2.Item) (*DataMessage, error)

	// SendDataMessageAsync enqueues a fire-and-forget data message.
	//
	// The message is enqueued on the per-generation async send channel.
	// The caller is not blocked waiting for a reply; errors are surfaced only at the enqueue boundary.
	//
	// function must be odd (SEMI E5 §7.2); an even function returns ErrEvenFunctionPrimary without sending anything.
	// replyExpected must be false: the async path never begins a reply timer (SEMI E37 §9.4.1.2),
	// so a reply-expecting send returns ErrAsyncReplyExpected without sending anything;
	// use SendDataMessage instead.
	SendDataMessageAsync(ctx context.Context, stream, function byte, replyExpected bool, item secs2.Item) error

	// SendSECS2Message sends a pre-constructed SECS-II message.
	//
	// It waits for the reply when the W-bit is set.
	//
	// msg's function must be odd (SEMI E5 §7.2); an even function returns ErrEvenFunctionPrimary without sending anything.
	//
	// Returns ErrNilMessage if msg is nil or typed-nil.
	//
	// Returns the reply DataMessage on success.
	// An SxF0 reply and a Stream 9 error message are handled as SendDataMessage handles them.
	SendSECS2Message(ctx context.Context, msg secs2.SECS2Message) (*DataMessage, error)

	// ForwardDataMessage writes a pre-built data message verbatim on the caller's goroutine.
	//
	// It preserves the message's System Bytes, W-bit, session ID, and stream/function,
	// and returns once the frame is on the wire.
	//
	// Unlike SendDataMessage it does NOT register a reply expectation: any secondary the peer sends misses the reply registry
	// and is delivered to the registered DataMessageHandlers instead of being returned here.
	//
	// Use this when YOU own reply correlation — a router or proxy bridging transports
	// that matches a reply to an upstream request by System Bytes.
	//
	// Ordinary request/reply code should use SendDataMessage.
	//
	// A W-bit-set msg keeps its W-bit on the wire (the peer is still asked to reply); only the LOCAL reply-wait is skipped.
	//
	// Returns ErrNilMessage if msg is nil.
	//
	// The caller owns System Bytes: they are sent verbatim and are NOT drawn from the connection's monotonic generator,
	// so they may collide with an in-flight SendDataMessage/SendSECS2Message transaction OR another forwarded message on the same connection.
	//
	// On a collision the peer's reply is routed to whichever waiter/handler the registry resolves — reply theft.
	//
	// Keep forwarded System Bytes disjoint from the library-generated space (which starts at 1 and increments).
	//
	// The message's session ID is sent verbatim on HSMS-SS.
	//
	// If the connection enables WithSessionIDValidation, a forwarded session ID that differs from the connection's makes the peer's reply fail inbound validation
	// and be dropped (and, in the equipment role, answered with an S9F1), so it never reaches your handlers —
	// forward with the connection's own session ID, or leave validation disabled.
	//
	// On SECS-I the block-header device ID is always the configured device ID regardless of msg's session ID (only System Bytes / stream / function / W-bit go on the wire verbatim).
	ForwardDataMessage(ctx context.Context, msg *DataMessage) error

	// ForwardDataMessageAsync enqueues a pre-built data message verbatim.
	//
	// The message is enqueued on the per-generation async send channel instead of writing on the caller's goroutine.
	// A write failure is best-effort (surfaced only at the enqueue boundary, not the wire).
	//
	// The System Bytes / session-ID caveats on ForwardDataMessage apply here too.
	//
	// Returns ErrNilMessage if msg is nil.
	ForwardDataMessageAsync(ctx context.Context, msg *DataMessage) error

	// ReplyDataMessage sends a secondary data message in reply to a primary message.
	//
	// The reply reuses the primary message's System Bytes verbatim (E37 §8.2.6.9) and carries no W-bit.
	//
	// Returns ErrNilMessage if primary is nil.
	//
	// When primary was delivered by THIS connection's own inbound fan-out —
	// a DataMessageHandler, a channel registered via AddDataMessageChan, or a DecodeErrorHandler —
	// the reply is bound to the same generation that delivered primary and returns ErrConnClosed if that generation has since ended,
	// instead of going out on a reconnected successor under the wrong System Bytes context.
	// A primary received on a different connection, and a hand-built primary —
	// one your code constructed with [DataMessage.Derive] rather than received —
	// are not checked: the reply uses the ordinary send path (the same not-Selected, context, and validation errors as any other send apply),
	// and you own correlation for it.
	//
	// To close primary's transaction with SxF0 instead of a reply, call [ReplyAbort] in place of ReplyDataMessage.
	ReplyDataMessage(ctx context.Context, primary *DataMessage, item secs2.Item) error

	// AddDataMessageHandler appends one or more inbound data message handlers.
	//
	// Registration is not blocking I/O and does not take a context.
	AddDataMessageHandler(handlers ...DataMessageHandler)

	// AddDecodeErrorHandler appends one or more handlers for inbound data messages whose SECS-II body fails to decode.
	//
	// When at least one is registered, an undecodable primary is delivered to these handlers instead of the normal DataMessageHandlers/channel handlers.
	// With none registered, decoding stays lazy and the message routes normally (today's behavior).
	//
	// Registration is not blocking I/O and does not take a context.
	AddDecodeErrorHandler(handlers ...DecodeErrorHandler)

	// AddConnStateChangeHandler appends one or more connection state-change handlers.
	//
	// Handlers persist across Open/Close cycles and are never removed.
	// See [StateChangeHandler] for the delivery contract,
	// including why a handler must not call Close synchronously.
	// Registration is not blocking I/O and does not take a context.
	AddConnStateChangeHandler(handlers ...StateChangeHandler)

	// AddDataMessageChan registers ch to receive every inbound data message this connection
	// fans out to DataMessageHandlers: primaries, plus orphan secondaries — a late reply that
	// missed T3's window, and any reply to a message sent with ForwardDataMessage, which does
	// not register a reply-wait.
	// Nothing is filtered out at registration; use [DataMessage.IsPrimary] to split the stream
	// into primaries and secondaries yourself.
	//
	// Delivery to ch happens on the connection's receive goroutine, the same goroutine that
	// invokes DataMessageHandler — see that type's must-not-block contract, which applies here
	// too.
	// A full ch stalls the receive loop, including control-frame processing, exactly like a
	// blocked func handler.
	// A persistently full ch therefore surfaces as a linktest/T6 failure, which drops the
	// connection; teardown then unblocks the stalled delivery, and the connection reconnects.
	// Size ch's buffer for your consumer's burst depth, and keep the consumer loop draining.
	// Close's teardown cancels the connection's per-generation ctx immediately, which unblocks a stalled channel delivery —
	// Close still returns promptly, dropping the in-flight message.
	// A blocked func handler has no such escape:
	// it is what actually burns the full close timeout and returns ErrCloseTimeout.
	//
	// Do not send synchronously (SendDataMessage with the wait bit) from the goroutine that
	// drains ch while ch is full — the reply cannot be routed until the receive loop unblocks,
	// so the send self-deadlocks until its own T3 timeout expires.
	//
	// Do not close ch.
	// The channel delivery itself is not a callback and is not recovered the way a panicking
	// [DataMessageHandler] is, so a send on a closed ch still panics the receive goroutine.
	// End your consumer loop with your own quit signal instead.
	//
	// Registering the same channel more than once delivers each message once per registration
	// (parity with DataMessageHandler; registration is not deduplicated).
	//
	// Observed-cancellation contract: handlers always run before channels, in the registration order.
	// Once the fan-out observes the generation's teardown, ch is skipped, along with every channel registered after it —
	// delivery is at-most-once, with no teardown flush.
	// A send already blocked on a full ch when teardown starts is abandoned, and the message is dropped:
	// it unblocks via the select on the connection's teardown signal described above, not by completing the delivery.
	//
	// Registration is permanent for the connection's lifetime: there is no removal API, and ch
	// keeps receiving across Close/Open cycles, exactly like a registered DataMessageHandler.
	//
	// Panics if ch is nil — a nil channel would make every delivery select wait only on the
	// connection's teardown signal, wedging the connection from the first inbound message.
	//
	// Registration is not blocking I/O and does not take a context.
	AddDataMessageChan(ch chan *DataMessage)
}

// Connection is the app-facing handle for an HSMS connection.
//
// The concrete engine is unexported; hsmsss.New and secs1.New return this interface.
// Connection embeds SECS2Endpoint so callers can send/receive SECS-II messages and register handlers directly on the Connection value.
type Connection interface {
	SECS2Endpoint

	// Open starts the connection lifecycle (dial/listen + FSM).
	//
	// The mode selects blocking (OpenWaitSelected) or background (OpenBackground) behavior.
	// The ctx bounds the synchronous wait when mode is OpenWaitSelected,
	// and also bounds an active transport's FIRST dial in EITHER mode.
	// Under OpenBackground, a dial that is still blocked when ctx expires rolls back and returns ctx.Err(),
	// instead of falling into the cold-peer background retry described below
	// (see the (*connection).Open doc for the exact scoping).
	// A concurrent Close interrupts either the wait or the first dial and makes Open return ErrConnClosed.
	// This bounding applies to the transports this module ships;
	// a Start supplied by a custom, out-of-module TransportRuntime is not bounded this way,
	// and a custom DialFunc (the hsmsss and secs1 WithDialer option) that ignores its ctx is not interruptible either.
	//
	// For an active connection under OpenBackground, a peer that is not yet reachable at Open time is not an error:
	// Open returns nil and the connection retries the initial connect in the background
	// (see the (*connection).Open doc for the exact NotConnectedState-only scoping).
	//
	// When Open returns a dial or listen error, it tears down what it started,
	// even when a state-change callback was still running at the end of that teardown;
	// see [StateChangeHandler] for what such a callback may still deliver.
	// This does not apply to an OpenWaitSelected wait that fails afterwards
	// (ctx cancelled, or the link dropped before Selected):
	// the lifecycle keeps running, and the caller must Close it.
	Open(ctx context.Context, mode OpenMode) error

	// Close tears down the connection and all per-generation resources.
	//
	// Close is ctx-free.
	// It interrupts an Open that is itself blocked — in OpenWaitSelected's wait for Selected,
	// or in an active transport's first dial (see Open) — rather than waiting behind it.
	// Close's own bound has two parts, one after the other:
	// a best-effort farewell Separate write of at most 500ms (skipped rather than allowed to block),
	// then the configured close timeout for the teardown join and the notifier join (see WithCloseTimeout).
	// A custom net.Conn, or a custom DialFunc / ListenFunc (the hsmsss and secs1 WithDialer / WithListener options),
	// or a Logger (see WithLogger) that blocks can still keep Close from completing —
	// none of those hooks are preemptible by this package.
	//
	// It is idempotent: a second Close returns the prior error.
	//
	// Close also waits for the state-change notifier goroutine, bounded by the same close timeout.
	// If a StateChangeHandler or lifecycle subscriber is still running when it expires —
	// blocked, or itself the caller of this Close — Close returns ErrCloseTimeout
	// and that callback's goroutine finishes delivering its queued transitions after Close has returned.
	Close() error

	// State returns the current FSM ConnState.
	//
	// Returns NotConnectedState when the connection has not been opened or has been closed.
	// Never nil-derefs.
	State() ConnState

	// Metrics returns the live connection metrics (atomic counters).
	Metrics() *ConnectionMetrics

	// UpdateConfigOptions applies functional options to the connection's live configuration.
	//
	// The options are applied transactionally (validate-all, then commit atomically).
	UpdateConfigOptions(opts ...ConnOption) error

	// SubscribeLifecycle registers fn to observe every connection state transition together with the cause that drove it,
	// and returns the function that cancels the subscription.
	//
	// This is the cancellable, cause-carrying counterpart to AddConnStateChangeHandler.
	// Use it when the observer is shorter-lived than the connection,
	// or when it must tell a local Close from a peer Separate, a T7 expiry, or a dropped socket without correlating logs afterwards.
	//
	// fn runs on the connection's notifier goroutine — the same goroutine, in the same order, as a StateChangeHandler —
	// so it must not block: a slow fn delays delivery to every other subscriber and handler.
	// A panic inside fn is recovered, logged at Error with its stack, counted in
	// [ConnectionMetrics.HandlerPanicCount], and never stops the other subscribers.
	// Calling runtime.Goexit from fn is not a panic:
	// it is logged, not counted, and ends the notifier goroutine,
	// so no later notification for this Open cycle is delivered to any handler or subscriber; Close still completes.
	// The same limits apply as for a StateChangeHandler:
	// calling Close synchronously from fn returns ErrCloseTimeout after the close timeout,
	// and ordering holds within one Open/Close cycle, not across a shutdown that gave up on a still-running fn.
	//
	// LifecycleEvent.Cause names the event that drove the transition the connection actually reported.
	// Transitions are deduplicated on the state entered:
	// when a second event would land the connection back in a state it already reported, nothing further is reported for it.
	// A Close issued on a link that has already dropped and been reported therefore reports nothing —
	// the drop's earlier event already carried the cause, not CauseLocalClose.
	// A Select or a Deselect takes effect before it is reported,
	// so one that the other has already undone by then may not be reported at all.
	// A real drop into NotConnectedState always fires its reaction and enqueues its notification exactly once,
	// even when the connection passed through an intermediate state — NotSelected or Selected —
	// that was itself never reported.
	// Previous on that notification names the state the link actually left, not the unreported intermediate one;
	// it may not equal the Current of the last notification fn actually saw, if an earlier one was itself coalesced away.
	//
	// Delivery past that enqueue is best-effort under a subscriber that does not keep up:
	// notify is a small drop-OLDEST buffer, so an intermediate transition — or, under a subscriber
	// that stays behind across further reconnects, even a drop's own notification — can be
	// coalesced away by a later one before fn ever sees it.
	//
	// The subscription persists across Open/Close cycles until cancel is called.
	// cancel is idempotent and safe to call from any goroutine, including from inside fn.
	// It is not a delivery barrier:
	// an event already being dispatched may still reach fn, so keep fn safe to run once more after cancel returns.
	// A notifier goroutine left running by a shutdown that gave up on a blocked callback (see [StateChangeHandler])
	// holds its own dispatch in progress,
	// so with such goroutines alive fn can run once more per goroutine, possibly concurrently.
	//
	// A nil fn registers nothing and returns a cancel that does nothing.
	//
	// Registration is not blocking I/O and does not take a context.
	SubscribeLifecycle(fn func(LifecycleEvent)) (cancel func())
}
