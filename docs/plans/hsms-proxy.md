# HSMS proxy: keep the equipment link up while the client restarts

Status: active (2026-12-31) — phases 1 to 3 are merged, the pilot is next.

| Phase | Content | State |
|---|---|---|
| 1 | go-secs: a data message no longer answers a control request, and never precedes the `Select.rsp` (§6) | done, #73 |
| 2 | go-secs: the client option `hsmsss.WithProxy` (§6) | done, #76 |
| 3 | The proxy, as the nested module `hsmsproxy/`: a package and a service, with build, CI and document wiring (§3–§5, §8) | done, #77 |
| 4 | Pilot with real equipment (§10) | pending |

## 1. Purpose

A factory program that talks HSMS to equipment has to restart now and then: an upgrade, a configuration change, a crash.
Today the equipment sees its HSMS link drop each time.
Many equipment types raise an alarm, leave the remote-control state, or stop the running job.

The proxy sits between the two.
The client can disconnect and come back within a time limit, about 30 seconds in the intended use,
and the equipment sees one HSMS link that never dropped.

One proxy serves many equipments, because one client program usually has a connection to each of several equipments.
The client names the equipment when it connects, so the proxy needs no list of equipments.

Terms used here:

- **client**: the factory-side program, the *host* in SEMI terms.
  It connects to the proxy.
- **equipment**: the machine.
  The proxy connects to it.
- **leg**: one HSMS connection over one socket.
  The proxy has a *client leg* and an *equipment leg*.
- **target**: the equipment's address, `host:port`, as the client names it.
- **link**: everything the proxy keeps for one target: at most one equipment leg, one client leg and one waiting client.
- **primary**: a message with an odd function or with the W-bit set.
  **reply**: any other message.
  This is `DataMessage.IsPrimary`.
- **W message**: a primary with the W-bit set, so its sender waits for a reply until its T3 expires.

### In scope

- HSMS-SS, any number of targets per process, one client per target, all through one port.
- The client is active and the equipment is passive, which is the usual arrangement.
- Clients that use go-secs with the option of §6, or any client that sends the same HTTP `CONNECT`.

### Out of scope

- Several clients that share one equipment at the same time.
- Equipment that connects to the host (active equipment), HSMS-GS, SECS-I, TLS.
- Clients that speak plain HSMS to the proxy: they name no target, and are refused.
- Surviving a restart of the proxy itself: it drops every leg.

## 2. Principles

1. **No business logic.**
   The proxy decides from the HSMS header only.
   It never decodes a body, never answers a data message for the client, and never treats one stream or function differently from another.
2. **Data messages pass verbatim.**
   Session ID, System Bytes, W-bit and body bytes are unchanged.
3. **Control messages stop at each leg.**
   Select, Deselect, Linktest, Separate and Reject belong to one TCP connection (SEMI E37),
   so go-secs answers them on that leg and the proxy never forwards them.
4. **The client leg is up only while the equipment leg is up.**
   When the equipment's link drops, the client's drops too, as it does today.
5. **The equipment leg outlives the client leg, but only for a limited time.**

## 3. Behaviour

### Structure

The proxy has one listener, served by `net/http`.
It keeps its links in a map with the target as the key.
The key is the address in one form: an IP address and a port as Go prints them, a host name in lower case.

- The first client that names a target creates the link.
- The link is forgotten when it has no leg, no waiting client and no dial.
- One mutex guards the map.
  It is taken before the mutex of a link, and never by a go-secs callback.

One mutex per link guards its state: the equipment leg, the client leg, one waiting client, whether a dial runs, and the away timer.

A leg owns one socket and one `hsmsss.Connection`, and is never reused.

- The proxy hands go-secs a wrapped `net.Conn`, through `WithDialer` or `WithListener`.
  A second dial or listen on the same leg is refused, so go-secs never reconnects a leg by itself.
- The equipment leg owns both queues: `held`, towards the client, and `out`, towards the equipment.
  A client leg keeps a pointer to the equipment leg it was started for, and uses only that one.
  Nothing from an earlier equipment link can therefore reach a later one.
- Each leg has one goroutine, its *worker*.
  It opens the connection with `OpenBackground` and writes to it one message at a time with `ForwardDataMessage`.
  The worker of a client leg is the goroutine that serves the client's HTTP request.
  Before the `Open` it checks under the mutex whether the leg has already ended, and then skips the `Open`.
  Between the check and the `Open`, the worker of a client leg takes over the socket and answers the client (rule 2).
  A client leg that ends right after the check is still opened, and then closed at once.
  The client may get its answer and a `Select.rsp` first, as it does without a proxy when the equipment drops right after the Select.
  It does the clean-up of rules 7 and 8 after its last write has returned and `Close` has returned.
  `Close` waits for the leg's data callbacks, but for `closeTimeout` at most, 10 seconds by default (`ErrCloseTimeout`, which the proxy logs).
  A callback can therefore still arrive after the clean-up; rule 5 says what happens to it.
- The worker picks no message for a leg that has ended.
  A write that it had picked before the leg ended may still complete, and is booked as rules 4 and 7 say.

go-secs callbacks run on go-secs' own goroutines: the data handler, the state handler, the wire observer and the wrapped socket's `Close`.
Four rules keep them safe:

1. A callback only takes the mutex of its link, changes state, and wakes a worker.
2. No network call, `Open`, `Close` or wait happens while the mutex is held.
3. *Ending* a leg sets its `ended` flag under the mutex, once.
   One new goroutine waits until the worker has opened the connection or skipped that,
   and then calls `Close`, which also unblocks a write in progress.
   A client that does not take its `200` can hold this up, but for `requestTimeout` at most (rule 1).
   A `Close` that comes before the `Open` does nothing in go-secs, and the `Open` would then stay up.
   Every cause uses this one path, and nothing can make an ended leg ready again.
4. A link's client slot and equipment slot become free only when the worker has finished,
   so a successor never overlaps a write whose result is not known yet.

A leg ends when any of these happens:
its wrapped socket is closed, it leaves Selected or becomes NotConnected, a write fails,
a `Deselect.req` arrives, or a rule below ends it.
The clean-up also closes the socket itself, in case go-secs never took it.
Any `Deselect.req` ends the leg, a malformed one included, because HSMS-SS does not allow it at all.
It is a frame with PType 0 and SType 3; go-secs answers another PType with a Reject and keeps the link.
The `Deselect.req` is seen by the wire observer,
because a new Select right after it can hide the state change from the state handler.

### Rule 1: admitting a client

- A client sends an HTTP `CONNECT` with the target, waits for the answer, and starts HSMS on the same socket after a `200`.
  This happens on every TCP connection, reconnects included.
- With several proxies a `307` sends it to the one that has the target (`docs/plans/hsms-proxy-redirect.md`).
- Any other status refuses it, and the proxy closes the socket.
  The body says why, in one line; only the answer to a `HEAD` has none, as HTTP wants it.

| Status | Reason |
|---|---|
| 400 | not HTTP/1.1 (plain HSMS included), no valid target, an unknown or invalid setting, a `CONNECT` with a body |
| 403 | the target is outside `allowedTargets` |
| 405 | another method than `CONNECT` |
| 409 | another client is live on this target, or a newer client took the waiting place |
| 502 | the equipment could not be reached or did not accept the Select |
| 503 | the proxy stops |

- A port scan or a TCP health check therefore never reaches any equipment and never disturbs a client.
- While a client leg is *live*, that is started and not ended, another client for the same target is refused.
- Otherwise the client becomes the waiting client.
  A newer one replaces it.
- `requestTimeout` is the `ReadTimeout` of the `net/http` server.
  It closes a connection that has not sent its request in time, and a refused one whose body never comes.
  `net/http` lifts it while a request without a body waits for its answer, so it does not limit the wait of rule 2.
- A `CONNECT` with a body, chunked included, is refused before anything else happens:
  `net/http` does not watch the socket of such a client while it waits.
- The proxy writes each answer with a deadline of `requestTimeout`.
  For a `200` it is set after the socket was taken over, because that clears all deadlines, and lifted before the `Open`.
  What `net/http` answers by itself, for example to plain HSMS, has no deadline; a stop closes that socket.
- `net/http` also closes a connection whose headers are much longer than 8 KiB, and retries a failed `Accept`.
- The proxy checks `allowedTargets` against the address it is about to connect to, after the name was resolved.
  Without this list anyone who reaches the port could make the proxy connect to any machine it can reach.

The request can carry settings for this target (§8, Settings).
A setting with a name the proxy does not know refuses the client,
because an ignored one would leave the operator with a value nobody asked for.
A new setting therefore needs the new proxy first, and the new client after it.

### Rule 2: connecting the equipment

- The proxy dials the equipment only while a client waits.
  One dial per target runs at a time.
- The client gets its `200` when the equipment leg is Selected and the client slot is free.
  Then its client leg starts.
  The proxy looks at the waiting client again whenever a dial ends, the equipment leg becomes Selected, or a slot becomes free.
  If the dial or the equipment's Select fails, the client is refused.
- A client has nothing to send before the `200`.
  `net/http` watches the socket meanwhile, and the proxy forgets a client that has closed it.
  A client that has sent something is closed when its turn comes, without an answer.
- A client that leaves unnoticed just before its `200` does no harm:
  it never sends a `Select.req`, so its leg never becomes ready and no message is written to it.
- If the client gives up first, because its own connect timeout is shorter, the dial goes on.
  The client's next attempt, if it makes one (§6), finds the equipment up.
- The proxy dials TCP itself, bounded by `equipment.connectTimeout`, and creates the leg only with a connected socket.
  go-secs would otherwise keep retrying a failed first dial in the background.
- The equipment's Select is bounded by `equipment.t6`.
  go-secs also runs T7 on an active connection, 10 seconds by default, so the leg sets T7 to `equipment.t6` plus 5 seconds.
- The proxy has no T5 of its own.
  Each dial is caused by one client attempt, so the client's reconnect delay sets the pace, as it does without a proxy.
  Two clients that both wait for a refusing equipment double that pace;
  go-secs' default delay already starts below E37's T5, and this plan does not change that.

### Rule 3: when a client is ready

- The client leg is *ready* at the first of two events:
  the state handler reports Selected, or the client sends a data message.
  The second event closes the gap in which a fast client's request would otherwise get its reply before the proxy calls the leg ready,
  because the state handler runs on a goroutine of its own.
- The proxy may send as soon as the leg is ready, although go-secs commits Selected before it writes the `Select.rsp`:
  with the second change of §6, go-secs writes the `Select.rsp` ahead of the first data message.
  Without that change the client would reject such a message, because it is not Selected yet.

### Rule 4: from the equipment to the client

- A primary joins the end of `held`, whether or not a client is ready.
- A reply joins `held` only while the client leg is ready.
  Otherwise it is dropped: the client that asked is gone.
- The client leg's worker writes `held` in order.
- A message without the W-bit, and a reply, leave `held` once written.
- A W message stays in `held`, marked with the client leg it was written to, until its reply passes (rule 5) or it expires (rule 6).
  The mark is set before the write, because the reply can arrive before the write returns.
- If a write fails, the peer never had the whole frame.
  The primary is unmarked, the leg ends, and the next client gets the message.

### Rule 5: from the client to the equipment

- Every data message joins the end of `out`, and the equipment leg's worker writes it.
  A slow equipment therefore never stops the client leg's receive goroutine, which also answers linktests.
- A reply first removes its W message from `held`:
  the most recent one with the same System Bytes and stream that was last written to *this* client leg.
- A reply counts as received only here, when it removes its W message under the mutex.
  go-secs drops a reply that it has read but not yet delivered when the leg ends, so that message is repeated or times out like any unanswered one.
- A reply from a client leg that has already ended is used only if it finds such a message.
  Once the next client has been given the message, the old reply is dropped.
  Every other message from an ended leg is dropped.

### Rule 6: age and size limits

- Each message keeps the time it was received from the equipment, and a repeat does not change it.
  A W message that was written to a client completely, at least once, and is older than `maxClientAway` is forgotten.
  Rule 4's mark is not enough to decide this, because it is set before the write; a message whose only write failed stays.
  This is checked when a client becomes ready and when a message joins `held`.
  Without it, an event no client ever answers would be sent again at every restart, for days.
- More than `queueSize` in the two queues of an equipment leg together ends that leg, with an error in the log.
  The limit counts the memory a message takes: its body plus 400 bytes.
  Counting only the bytes on the wire let a queue of messages without a body take 26 times its limit.
  Dropping single messages instead would lose data without anyone noticing.
- `queueSize` limits one target, not the process.
  Rule 11 covers the sum.

### Rule 7: the client leg has ended

The cause does not matter: Separate, Deselect, a linktest failure, or a lost socket.

- Replies in `held` are dropped.
  Primaries that were not written stay.
- W messages that were written and not answered:
  - `resendUnanswered: true` (default, §8 says whose value counts): they go to the next client, in their original order.
  - `resendUnanswered: false`: they are dropped, and the equipment's T3 expires for them.
- What the client had already sent stays in `out` and is still written.

### Rule 8: the equipment leg has ended

- Its queues are gone with it.
- The client leg ends at once.
- The proxy does not dial again until a client asks (rule 2).

### Rule 9: the client stays away too long

- The away timer starts when the equipment leg becomes Selected, and at the moment a ready client leg is marked ended.
  It does not wait for the clean-up, so a slow `Close` does not extend the absence.
  Only a client leg that becomes ready stops it, so failed attempts of a client do not extend the time.
  They do not shorten it either: a running timer keeps its time, whatever `maxClientAway` a waiting client sends (§8).
- When it fires, the equipment leg ends.
  The equipment sees a Separate, as it does today.
- The callback compares its own timer with the current one under the mutex.
  A callback of an earlier absence that was already running does nothing.

### Rule 10: stopping the proxy

`Close` stops the proxy; the service calls it on SIGTERM and SIGINT.
It sets a flag that forbids new links, and each link one that forbids new legs and dials.
It closes the listener and the sockets that have no leg yet, cancels the dials, ends the legs and closes the memory guard.
Then it waits for its goroutines.

`net/http` does not wait for its handlers when it is closed.
The proxy therefore counts them itself, refused and waiting ones included.
A handler looks at the flag and counts itself in one step under the mutex of the map.
One that finds the flag set answers 503 and touches nothing else, and `Close` does not wait for it.

### Rule 11: memory is short

A memory guard, `github.com/arloliu/oomori`, compares the memory in use with the limit of the container or host.
One goroutine asks it every `memory.checkInterval`:

1. If the level is not critical, there is nothing to do.
2. Otherwise it asks the guard for a collection (`Reclaim`).
   If the collection ran and gave room, nothing else happens.
   If none ran, because the last one was a moment ago, or if the guard reports an error, nothing ends either:
   the next check asks again.
3. If the collection ran (`Collected`) and left no room (`Available` is 0 or less),
   the equipment leg with the most queued bytes ends, with an error in the log.
   The queues are measured one after the other, so the chosen one may have become shorter than another by the time its leg ends.
   A leg with less than `memory.minQueueSize` at that time never ends this way, because that would free nothing worth a disconnect.

- The check is not made per message.
  A refusal at that point would end whichever leg receives next, not the one that uses the memory.
- If the guard cannot read the memory limits, the proxy logs a warning and runs without it.
  A wrong setting (`oomori.ErrInvalidConfig`) stops the start.
  That includes the environment variable `OOMORI_MEMORY_LIMIT`, which oomori reads itself.
- The guard lowers the chance of an out-of-memory kill, it does not rule one out.
  An operator who knows the number of targets sizes the container for it.

### Separate

A leg that ends while it is Selected sends a Separate before its socket closes.
go-secs does this on a best-effort basis: not after a communication failure, and not while another write blocks the socket.
The same holds for a client's own `Close` today.

## 4. Consequences to know about

### One process for many equipments

A restart of the proxy drops every equipment it serves, for a new version or a changed file alike.
It must therefore not run in the same process group, container or pod as the client, or it restarts with it.
An operator who wants to separate equipments runs more than one proxy.
Settings that a client sends with its `CONNECT` need no restart of the proxy.

### Who can use the port

The proxy asks for no password, as equipment does not today.
Whoever reaches its port can take the place of a client that is away, and receives its waiting events.
The operator limits this with the listen address and the network, and the targets with `allowedTargets`.

### One equipment under two names

An address and a host name, or two host names, are two targets even if they lead to the same machine.
The equipment then sees two connections and, being HSMS-SS, refuses the second Select.
All clients of one equipment should name it the same way.

### A client that does not get in at once

A client can be refused, or give up while it waits: the equipment is off or slow to accept the Select,
or the proxy has not yet noticed that the machine of the previous client is gone (§5).
With `OpenBackground` go-secs tries again by itself.
With `OpenWaitSelected` the first `Open` returns the error and the program has to call it again.
It is the same today, without a proxy, when the equipment is off.

### Messages that arrive twice

The client can receive a W message twice in one case only:
it received the message, and its leg ended before the proxy took the reply (rule 5).
The proxy cannot know whether the client had processed it.
The repeated message carries the same System Bytes.
The longer the client takes to answer, the more often this happens (§7).

With `resendUnanswered: false` nothing arrives twice, but messages can be lost:
a message the proxy wrote to the socket may never have been read by the client,
and the proxy cannot tell that apart from a message that was read and not answered.

### Messages that can be lost

- A message without the W-bit that was written while the client was disconnecting.
  Nothing confirms such a message, today or with the proxy.
- The reply to a request of a client that has gone.
- A W message that no client has answered within `maxClientAway` (rule 6).
  It was written to a client at least once.
- Everything in the queues when the equipment leg ends.

### Messages that arrive in another order

A repeated W message reaches the next client after later messages that the previous client had already received.
Otherwise each direction keeps the order in which the proxy received the messages.

### Timers

| Timer | Whose setting applies |
|---|---|
| T3, client's requests | the client's own; the proxy adds no timer |
| T3, equipment's messages | the equipment's own; time spent in the queue counts |
| T5 | the client's; the proxy has none (rule 2) |
| T6, T7, T8, linktest | each leg has its own; the client can send the values for the equipment leg with its `CONNECT` |

The proxy does not need the equipment's T3.
If a client stays away longer than that T3, the equipment's transaction expires,
and the client still receives the message later and answers it late, as a slow client does today.

### System Bytes

The proxy does not rewrite them.
A client that restarts and counts from 1 again can reuse a number that its previous run left open.
A late reply to the old request would then look like the reply to the new one.
go-secs clients avoid this when they number their requests with `hsms.GenerateMsgSystemBytes`, which starts at a random value.
The requests that `SendDataMessage` numbers start at 1 in each process.
A client that sends different requests that way should turn on `WithStrictReplyMatching`,
which leaves only a reply of the same stream and function open to confusion.

### Reject

A `Reject.req` about a forwarded message is counted by go-secs and goes no further, so the sender waits for its T3.
A client that forwards messages with `ForwardDataMessage` has the same behaviour today.
The proxy logs the leg's Reject counters when the leg ends.

### Slow peers

Each direction is queued, so a peer that reads slowly does not slow the other one down until `queueSize` is reached.
A peer that stops reading ends its leg after `writeTimeout`: by default 10 seconds on the client leg, 30 seconds on the equipment leg.
One message cannot be larger than go-secs' `hsms.MaxMessageSize`, about 16 MiB, on either leg.

## 5. Linktest

These are the defaults; each value is a setting (§8).

| Leg | Interval | T6 | Failures until drop | Suppression |
|---|---|---|---|---|
| equipment | 60 s | 5 s | 3 | on |
| client | 5 s | 5 s | 1 | **off** |

go-secs sends no linktest by default, so the proxy turns it on for both legs.
On the equipment leg an interval of 0 turns it off, for equipment that a client uses without linktest today.
Then nobody notices equipment that hangs, as today.
Both peers may also send their own; go-secs answers them on that leg at once.

**Client leg: suppression off.**
With suppression on, go-secs skips the probe while frames move in either direction.
When the client's machine is lost without closing the socket, the equipment's events keep the line "active" and the probe never runs.
In an earlier trial a new client was still refused after 9 seconds, when the measurement ended.
With suppression off it was connected within 4 seconds, with a 1-second interval and T6 (§7).
Dropping a client by mistake costs little: it reconnects, and rule 7 applies.

With the defaults a lost client is noticed within 10 seconds, the interval plus T6, as long as the proxy can still write to the socket.
If its send buffer is full, a linktest has to wait behind the blocked write, and the write timeout ends the leg instead.
That is 10 seconds after the write began, so up to about 15 seconds after the loss, or later if the buffer fills later than that.
The new client then connects at its next attempt (§6), which its own reconnect delay bounds.

**Equipment leg: suppression on, as clients use it today.**
Dropping the equipment by mistake is what the proxy exists to prevent,
and some equipment answers no linktest while it works on a long command.
go-secs does not count a forwarded request as one that waits for a reply, so it does probe during such a command.
The default threshold is therefore 3, as in go-secs.
A silent line with hung equipment is noticed after about three minutes;
an operator whose equipment always answers linktests can set 1 and get about one minute.

The price is the same as today:
equipment that hangs but still accepts bytes is not noticed by linktest while the client keeps sending to it.
The client sees T3 expire on each request, as it does without the proxy.

## 6. Prerequisites in go-secs

The first two changes are merged, with pull request #73.
The third is phase 2.

### Data must not end a control request

`replyRegistry.route` (`hsms/reply_registry.go`) matches a reply to a waiting request by System Bytes.
If the waiting request is a control message, any reply with those System Bytes completes it, a data message included.
The opposite case is already refused: a control response does not complete a data request.

In a normal client both kinds draw from one counter, so they never share a number.
The proxy's linktests have their own counter on each leg, starting at 1, while the forwarded messages carry the peers' numbers.
If a forwarded message is answered while a linktest with the same number waits on that leg,
go-secs takes the data reply as the linktest response.
The sender never gets its reply and waits for T3.
This happens on both legs, and the client leg sends a linktest every 5 seconds.
The trial reproduced it on both legs, with and without `WithStrictReplyMatching`.
The window is one linktest round trip, so it is rare, but the loss is silent.

A `Reject.req` has the same fault.
`routeReplyOn` (`hsms/connection_runtime.go`) turns it into an error for whatever request waits under those System Bytes.
A Reject that names a forwarded data message can thus fail the proxy's linktest.
On a leg without suppression and with a threshold of 1 that dropped the link in the trial.

The change:

- A data message that meets a waiting control request is a miss: it goes to the data handlers.
- A `Reject.req` that names a data message is a miss for a waiting control request.
  It names one when its reason is not 2 (PType not supported) and header byte 2, the rejected SType, is 0 (E37 §8.3.21).

In both cases the control request keeps waiting for its own response.
With the change the client got its reply in both modes, and the Reject no longer dropped the link.
A control request is still never compared by stream and function, because a control response completes the wait uncompared.
A Reject with reason 2 does not say which kind of message it rejects, so it can still end either kind of wait.

### Data must not precede the `Select.rsp`

go-secs commits Selected before it writes the `Select.rsp`, on purpose (`hsmsss/transport_control.go`, `handleSelectReq`):
data that the peer sends right after the `Select.rsp` must find this side Selected.
The `Select.rsp` goes through the send queue, so a message sent as soon as the leg reports Selected could overtake it.
Rule 3 relies on the order.

The change: the Select commit takes its `Select.rsp` along in one step.
Data written while that response is still queued writes it first, with the control messages queued ahead of it, so their order stays.
Their own turns in the queue then write nothing.
Without the change a raw peer read data as the first frame within a few connections;
with it the first frame was always the `Select.rsp`.

### A client option for the proxy

```go
cfg, err := hsmsss.NewConfig("10.0.0.1", 5000, // the equipment, as without a proxy
	hsmsss.WithProxy("hsms-proxy:7000", hsmsss.ProxySettings{
		LinktestFailThreshold: new(2),
	}),
)
```

- The connection keeps the equipment's address.
  On every dial the option connects to the proxy instead, through the configured dialer,
  sends the `CONNECT` with that address and the given settings, and hands the socket to go-secs after a `200`.
- `ProxySettings` has one pointer per setting that a client can send (§8).
  A nil one is not sent, so the proxy's file decides.
- go-secs does not send the connection's own T6, T8 or linktest values by itself.
  These always have a value, if only the default, so the proxy's file would never count.
- The proxy is dialed with the configured dialer whether `WithDialer` comes before or after this option.
- `NewConfig` refuses a host of the equipment that is empty or contains a space or a control character,
  because it could not be sent in the `CONNECT`.
- Any other status is a dial error that contains the status and the proxy's reason.
  So is an answer that is not well-formed HTTP/1, that is longer than 8 KiB, or that comes with data behind the `200`:
  the proxy sends nothing before the client's `Select.req`.
  Data that arrives after the `200` was read goes to the HSMS connection, which judges it like that of any peer.
  As `net/http` does, the client ignores the text behind the status code of a `200`.
- The reason is the first line of the answer's body.
  It counts with a `Content-Length` and without one, because `net/http` sends none when it answers by itself;
  a chunked body gives no reason.
- go-secs treats it as any failed dial, and the option adds no retry of its own:
  - a reconnect tries again;
  - the first `Open` tries again in the background with `OpenBackground`, and returns the error with `OpenWaitSelected`;
  - an `Open` whose own context ends during the first dial returns an error in both modes.
- `WithConnectTimeout` bounds the whole dial, the wait for the `200` included.
  With the proxy's defaults that wait takes up to 8 seconds, `equipment.connectTimeout` plus `equipment.t6`.
  A client with a shorter timeout fails, and gets in at a later attempt (rule 2) if there is one.
- go-secs sets no such timeout by default.
  A proxy that hangs then keeps the client in its dial, so the comment of the option recommends to set one.
  With `OpenWaitSelected` it should be above that sum.
  With `OpenBackground` a shorter one is fine, because a later attempt gets in;
  the client may then report its own timeout instead of the proxy's reason.
- The first `Open` returns after its first dial, with `OpenBackground` too, so it can now take as long as the equipment's Select.
  Today it takes as long as the equipment's TCP connect.
- The option is for active connections; with `WithPassive` it is a configuration error.
  The later of `WithActive` and `WithPassive` wins, so this is checked after all options.
- It writes and reads the few header lines itself, with `net/textproto`.
  `hsmsss` does not depend on `net/http` today, and a program without HTTP should not have to link it.

## 7. Evidence from the trials

A throwaway implementation of §3 ran on loopback with `-race`,
with go-secs connections or scripted sockets as client and equipment.
It used go-secs with the changes of §6, except where a row says v2.8.0.
The code is not part of this repository, so these are reported observations; phase 3 repeats them as tests.
The suite ran fifteen times with an earlier entry, in which clients spoke plain HSMS to one port per equipment,
and three times with the `CONNECT` entry described here: the proxy never failed and there was no race.
Rules 3 to 9 are the same in both.

| Scenario | Result |
|---|---|
| 25 client restarts, one every 400 ms, client answers at once; about 4,400 events, one in five without W, and 1,430 client requests | equipment drops 0, timeouts 0, wrong replies 0; W missed 0, twice 0 to 1; without W missed 0 to 3, twice 0; no request answered twice |
| the same, client answers after 10 ms | equipment drops 0, timeouts 0; W missed 0, twice 82 to 90; without W missed 0 to 3, twice 0 |
| the same, `resendUnanswered: false` | nothing twice; timeouts 83 to 93, of which 0 to 4 never reached a client; without W missed 0 to 2 |
| client machine lost with the socket open, 20 events follow, a second client connects | connected within 4 s; every event answered in time and received once by the new client; equipment drops 0 |
| client machine lost, 32 MiB of events fill its socket, write timeout 2 s | client leg ended after 2 s; equipment linktests every 200 ms all answered |
| three TCP probes without a `CONNECT` | no dial to the equipment |
| the only waiting client leaves before the equipment is up | nothing written to it; the next client gets both events; without a next client the away timer closes the equipment |
| the only waiting client sends something and leaves, or leaves just before its `200` | no event written to it; the next client gets the event |
| equipment link lost, or proxy stopped, just before the worker's check | client refused with 502, or closed by the stop |
| equipment link lost, away limit reached, or proxy stopped, between that check and the `200`, and between the `200` and the `Open` | client closed at once; no message passed; the next client connected |
| second client while one is live | refused with 409; neither link dropped |
| every status of rule 1 except 503, among them a host name that resolves to an address outside the list | the expected status and reason; a go-secs client's dial error shows both |
| eight equipments behind one port, all eight clients restart together five times, about 4,000 events | equipment drops 0, timeouts 0, nothing to a wrong client; no link left after the last client stayed away |
| four clients race for one target whose link lives a few milliseconds without a client, 8 s | about 700 links made and forgotten; never two equipment connections at once; no link left |
| linktest interval in the `CONNECT` | used on the equipment leg; another value from the next client counts only after the equipment leg was replaced |
| memory short, simulated guard | nothing ends when a collection gives room; otherwise the longest queue first, and a leg with a short queue never |
| memory short, oomori with 450 MiB of room, three absent clients, about 830 MiB of events in 20 s | the three legs ended one after the other; the fourth equipment and its client kept their link |
| ten absences of 300 ms with a limit of 1 s | equipment drops 0 |
| client away past the limit | equipment closed once, and up again when the client returned |
| client gives up after 1 s, equipment Select 2.5 s | client connected after 2.5 s with one dial |
| equipment Select after 11 s, `t6` 12 s | connected with T7 at 17 s; closed after 10 s with the default T7 |
| equipment stops reading, 16 MiB on the way | client link up with linktests every 200 ms, until the equipment's write timeout ended both |
| Deselect and at once a new Select from the equipment | both legs replaced |
| client leaves while a finished write is not booked yet | without W not repeated; W repeated once, or not at all with `resendUnanswered: false` |
| leg ends after go-secs read a reply and before it delivered it | event repeated, equipment gets one reply |
| `Close` held up by a callback | equipment closed at the away limit, counted from the end of the client leg |
| a message whose first write failed is older than `maxClientAway` | kept, and delivered to the next client |
| a reply held back until both legs were replaced and its number was in use again | dropped |
| a W message no client answers, over five restarts | forgotten after `maxClientAway` |
| more than the size limit held | equipment leg ended |
| a forwarded message and a proxy linktest share System Bytes, on v2.8.0 | reply lost, on either leg; with suppression off a Reject dropped the link |
| the same with the first change of §6 | reply delivered; link stays up |
| legs ended by a peer, a refused or unanswered Select, a linktest, the away limit and a stop | the cause was known at every clean-up |
| proxy stopped with legs and an idle socket open | stopped within 1 s, no goroutine left |
| `net/http` alone, a refused request whose body never comes | socket still open after 4 s without a read timeout; with one of 1 s, closed after 1 s |
| `net/http` alone, a `CONNECT` without a body that waits longer than the read timeout | not disturbed |

An earlier trial kept the client away for 30 seconds with an equipment T3 of 45 seconds: no timeouts, no drops.
On v2.8.0, sending as soon as the leg was Selected lost 27 to 28 messages to Reject in 20 restarts; that is the second fault of §6.

**Not tested:** real equipment, malformed bodies, slow equipment under linktest, runs longer than a minute,
more than eight targets, and the memory guard inside a container with a limit.
Phase 3 tests cover the second, the third and the last two; phase 4 covers the others.

The trial also has no count of the HTTP handlers, no refusal of a request with a body, and no collection that the guard puts off.
It applies the settings of a client as soon as the client asks, not when it is ready.
These parts of §3 and §8 are therefore new with phase 3 (tests 9, 11, 12, 15 and 16), and so is the package API.

## 8. Implementation

### Module

`hsmsproxy/` is a nested module, `github.com/arloliu/go-secs/hsmsproxy`, with its own tags `hsmsproxy/vX.Y.Z`.
Like `tracepack/` it holds both a package and a command:

- the package `hsmsproxy`, which another program can import and run inside its own process;
- the service `cmd/hsmsproxy`, a small `main` around that package.

The service is the one for production.
A proxy inside the client's process ends with it, so it keeps no equipment link up;
it is meant for integration and end-to-end tests of client programs.
The library's dependencies stay as they are.

| File | Content |
|---|---|
| `cmd/hsmsproxy/main.go` | `-config` flag, logger (`log/slog`, JSON to stderr), listener, signals |
| `config.go` | the settings struct with its `fuda` tags, `DefaultConfig`, `LoadFile`, the check for unknown keys |
| `proxy.go` | `New`, `Serve`, `Close`, the HTTP handler, the map of links, rules 1 and 10 |
| `memory.go` | rule 11 |
| `leg.go` | socket wrapper, one-shot dialer and listener, options of a leg |
| `link.go` | the state and rules of §3 |
| `queue.go` | the two queues of an equipment leg |
| `README.md`, `CHANGELOG.md` | use, settings, §4 for operators, the embedded proxy for tests |

The whole public API of the package:

```go
func DefaultConfig() Config
func LoadFile(path string) (Config, error)

func New(cfg Config, log *slog.Logger) (*Proxy, error) // checks cfg, fills in nothing
func (p *Proxy) Serve(ln net.Listener) error           // returns nil after Close
func (p *Proxy) Close() error                          // rule 10
```

A test embeds it like this:

```go
cfg := hsmsproxy.DefaultConfig()
cfg.AllowedTargets = []string{"127.0.0.1/32"}
cfg.MaxClientAway = 2 * time.Second
cfg.Memory.Guard = false // it would watch the whole test process
p, err := hsmsproxy.New(cfg, slog.Default())
// ...
ln, err := net.Listen("tcp", "127.0.0.1:0") // ln.Addr() goes to WithProxy
// ...
go p.Serve(ln)
defer p.Close()
```

- The package keeps no state outside a `Proxy`, handles no signal, reads no environment and never ends the process,
  so a test can run several proxies side by side, and restart one.
  One exception: with `memory.guard` on, oomori reads `OOMORI_MEMORY_LIMIT` (rule 11).
- `New` starts the memory guard, so whoever got a `Proxy` calls `Close`, even without a `Serve`.
- `Serve` closes its listener whenever it returns, and called after `Close` it returns nil at once.
  If the listener fails it returns that error, and the links stay until `Close`.
- `Close` returns after the wait of rule 10.
  Another call, meanwhile or later, waits for the same.
- The caller opens the listener, so a test gets a free port, and `listen` of the settings counts for the service only.
- `DefaultConfig` is the only place that fills in defaults for an embedded proxy.
  `New` checks the settings and changes none, so a `false` or a 0 set by the caller stays.

Dependencies: go-secs with §6; `github.com/arloliu/fuda` for the settings; `github.com/arloliu/oomori` for memory;
`gopkg.in/yaml.v3`, which fuda brings; `testify` for tests.
They stay in this nested module.

Options of both legs: `WithLogger` with an adapter to the proxy's logger, because the default one writes to stdout;
`WithSocketObserver`, for the "leg ended" line (see Log);
`WithWriteTimeout` as §4 says; the timers and linktest values of §5.
`WithSessionIDValidation`, `WithAutoS9F9` and the equipment role stay off, so go-secs sends no data message of its own;
no decode-error handler is registered, so a malformed body passes through as bytes.

### Settings

The file has one value for each default in this plan.
Only `allowedTargets` is required; the other values shown are the defaults.

```yaml
listen: ":7000"
allowedTargets: ["10.0.0.0/8"]   # networks the proxy may connect to
requestTimeout: 5s               # for a client to send its CONNECT, and to take the answer
closeTimeout: 10s                # go-secs' limit for closing a leg

client:                          # the leg to the client
  t6: 5s
  t7: 10s
  t8: 5s
  writeTimeout: 10s
  linktest: {interval: 5s, failThreshold: 1, suppression: false}

equipment:                       # the leg to the equipment
  connectTimeout: 3s
  t6: 5s
  t8: 5s
  writeTimeout: 30s
  linktest: {interval: 60s, failThreshold: 3, suppression: true}

maxClientAway: 40s
resendUnanswered: true
queueSize: 32MiB                 # per target, both directions together
frameBufferLimit: 512KiB         # largest buffer a leg keeps for the messages it sends

peers:                           # several proxies that share the clients (docs/plans/hsms-proxy-redirect.md)
  address: ""                    # empty: this proxy is alone
  timeout: 500ms

memory:
  guard: true
  checkInterval: 100ms
  safetyMargin: 0.2              # part of the limit that is kept free
  minQueueSize: 1MiB
```

A client can send these for its target:

| Header of the `CONNECT` | Setting |
|---|---|
| `Hsms-T6`, `Hsms-T8` | `equipment.t6`, `equipment.t8` |
| `Hsms-Linktest-Interval`, `Hsms-Linktest-Fail-Threshold` | the same in `equipment.linktest` |
| `Hsms-Max-Client-Away` | `maxClientAway` |
| `Hsms-Resend-Unanswered` | `resendUnanswered` |

- The value in the `CONNECT` counts first, then the file, then the default.
  Values are written as in the file: `5s`, `3`, `false`.
- Each `CONNECT` is worked out by itself:
  a setting that it leaves out has the value of the file, whatever an earlier client sent.
- An equipment leg starts with the values of the newest client that has waited for it, and keeps its T6, T8 and linktest values.
  If the values of a later client differ, the proxy logs a warning, and they count from the next equipment leg on.
  Changing them on a live leg would work for some only: go-secs reads the linktest interval when the link becomes Selected.
  To apply them at once, keep the client away for `maxClientAway`.
- `maxClientAway` and `resendUnanswered` change on a live equipment leg when a client becomes ready.
  The values of that client then count for rule 6, for the end of its leg (rule 7) and for the absence after it (rule 9).
  A client that never becomes ready changes nothing.

`fuda` reads the file, fills in the defaults and checks the values.
`DefaultConfig` takes the defaults from the same tags and `New` the checks, so an embedded proxy has the same ones as the service.
An explicit `0` or `false` stays what it is and is not replaced by the default.
These stop the start with an error:

- `allowedTargets` missing, or an entry of `allowedTargets` that is not a network;
- a duration that is not positive, except `equipment.linktest.interval`, where 0 turns the linktest off;
- a threshold below 1, a safety margin that is not at least 0 and below 1, or a `queueSize` without room for the largest message;
- a `peers.address` that is not a host and a port;
- an unknown key, or a second YAML document in the file.
  fuda ignores those, so the proxy decodes the file once more with `KnownFields` of `yaml.v3`.

The durations are `time.Duration`: `fuda.Duration` in v1.7.1 rejects a default such as `5s` and reads a bare `7` as 7 nanoseconds.
The file is read at start only.

Two values are no settings: T7 of the equipment leg, because any value up to T6 would break the link (rule 2),
and the 8 KiB for the headers of a `CONNECT`.

### Log

One line for each, with the target: leg up, leg ended (with cause, duration and Reject counters), client refused (with status and reason), client redirected (with the peer), peers that did not answer or were not found, dial failed,
equipment closed because the client stayed away or memory is short, settings that wait for the next equipment leg, messages sent again or dropped (counts).
Bodies are never logged.

The worker writes "leg ended" in its clean-up.
If the proxy ended the leg, the cause is its own reason:
a `Deselect.req`, the queue limit, short memory, the equipment leg has ended, the client stayed away, the client left before its leg was opened, or a stop.
`SocketClosed` is of no use then: it says only that the close was local, or what the peer did meanwhile, and it can come after `Close` has returned.
If go-secs ended the leg, the cause and the error are those of `SocketClosed`, which then comes before `Close` returns.
Only after a `Close` that ran into `closeTimeout` it can be missing, and the line says `Unknown`; a warning about the timeout comes before it.

There is no metrics or status endpoint in the first version:
because of principle 4, the client's own connection metric still shows whether the equipment is reachable.

### Tests

Unit tests in the module, with go-secs connections or scripted sockets as peers, following `.agents/rules/300-testing.md`:

1. Every rule of §3, at least one test per bullet, with the condition that makes it fail.
2. The scenarios of §7, with asserted numbers:
   equipment drops 0, W messages missed 0 and wrong replies 0 when `resendUnanswered` is true; nothing twice when it is false.
   Every send is joined before anything is counted.
3. Barriers at the points where goroutines cross:
   before and after a worker's check of its leg, after go-secs has read a client's data and before it delivers it, before the proxy takes that data, after the worker picked a message and before it writes it, after a write returned and before it is booked,
   in the away callback, and between a leg's end and its clean-up.
   For the map of links: between forgetting a link and a new client for the same target, and while the proxy stops.
   At each barrier the other leg is replaced, the client is replaced, and the link is stopped, with `resendUnanswered` on and off.
   One callback is held longer than the close timeout.
   The wire observer ends a leg while another callback and the worker want the mutex.
4. An away callback that was already running when a client became ready and left again: the new absence keeps its full time.
5. Verbatim bytes: a random session ID, an empty body, a malformed body and a body of 8 MiB, compared frame by frame in both directions.
6. The System Bytes collision of §6 on each leg, end to end,
   and a client that reads the `Select.rsp` as its first frame while events are waiting for it.
7. Linktest from each side on each leg, while the other leg is up, down and busy.
   No control frame crosses the proxy.
8. Silent equipment that hangs: the client's link drops, and no later client is accepted until the equipment answers again.
   Equipment that answers the Select after more than 10 seconds, with a longer `t6`.
9. Settings: every value of the file and every header reaches the place where it counts, the header before the file before the default;
   an explicit `false` and 0; unknown keys and headers, bad values; a listener that cannot open stops the start.
   A client with other equipment settings than the live leg: one warning, and the leg stays.
   A client that leaves a setting out after one that sent it: the value of the file counts again.
   While the clean-up of the previous client is held up, a new one sends a shorter and a longer `maxClientAway` and the other `resendUnanswered`, and leaves:
   the running absence and the clean-up keep the old values.
10. The size limit reached by both queues together, `queueSize` for one target only, and a client lost just before its next linktest while a write blocks.
11. Every status of rule 1, with the reason in the body and in the dial error of a go-secs client.
    A client that sends something before its `200`, or leaves while it waits, just before its `200` and just after it: no message is written to it.
    `allowedTargets` with IPv4, IPv6, IPv4-mapped addresses, and names that resolve to an address inside and outside.
    A `CONNECT` and another method, each with a body that never comes, with a length and chunked:
    refused, no dial, and the socket closed within `requestTimeout`.
    A client that waits longer than `requestTimeout` for its `200` gets it.
12. No goroutine and no socket left after 100 client restarts, and after a stop during a request, a refusal, a dial, a Select and a blocked write.
    A stop, and a lost equipment link, while the `200` is blocked (a listener with in-memory connections):
    over within `requestTimeout`.
    A handler that is held before it counts itself, and one held in a refusal, during a `Close`.
    No link left in the map once its target is not used any more.
13. The "leg ended" line for every cause, written when the stop returns; nothing on stdout, and no body bytes in the log.
14. Eight targets and more with a restart of all their clients at once: every message reaches the client of its own target.
15. The package from outside, with its public API only: two proxies in one process, one closed and started again on the same port,
    `Close` before `Serve`, during it, twice and from two goroutines, a listener that fails,
    a `Config` that is not valid, an invalid `OOMORI_MEMORY_LIMIT`, and a `false` and a 0 that are still so after `New`.
    The service: it stops with status 0 on SIGTERM, and with another status and a message for a bad file.
16. Memory: rule 11 with a guard made for the test, and once with oomori in a container with a limit.
    The test's guard also puts a collection off, reports an error, and recovers:
    no leg ends until a collection has run and left no room.

The tests of the first two changes of §6 came with pull request #73.
Phase 2 brings its own: the request on the wire, each setting sent and not sent, every refusal,
an answer that is slow, malformed (a status `2000`), cut off, too long or followed by data, the connect timeout and a `Close` during the wait, and a reconnect.
It also covers both `Open` modes with a refusal, a timeout and an `Open` context that ends;
`WithDialer`, `WithActive` and `WithPassive` before and after the option; and an IPv6 address of the equipment.

### Order

Phase 1 is on `main` and in no release yet.
Phase 2 is a pull request of its own.
Clients can only use the proxy with a go-secs release that contains it, so that release comes before the pilot.
The consumer check runs with `GOWORK=off` and a nested module carries no `replace`,
so phase 3 requires go-secs by the pseudo-version of a commit that contains both, and by the release that contains them before the first `hsmsproxy/` tag.

### Wiring

- `Makefile`: `lint-hsmsproxy`, `test-hsmsproxy`, `check-hsmsproxy-consumer`, `update-pkg-cache-hsmsproxy`, modelled on the tracepack targets;
  `ci` runs the first two; `work` adds the module to `go.work`.
- `.github/workflows/ci.yaml`: workspace and consumer legs, as for tracepack.
- `docs/guides/releasing.md`: the third module and its tags, with `gorelease` for its package as for tracepack.
- `.agents/rules/100-overview.md`, `500-workflow.md` and `700-lint-after-write.md`: the module and its targets.
- `CLAUDE.md`: its identity line says "no binary"; it becomes "the library has no binary; the nested modules can have one".
- `.knowledges/CONVENTIONS.md`: `hsmsproxy` joins `exclude`, as tracepack does.
- `README.md`: one paragraph that links to `hsmsproxy/README.md`.

## 9. Decisions

Made by the owner on 2026-12-30.

- **The first two go-secs changes of §6**, before the proxy, in one pull request.
  Not taken: an option that starts a connection's System Bytes at a random number.
  It makes a collision very unlikely instead of impossible, and adds public API.
- **The client names the equipment** with an HTTP `CONNECT`, and can send settings with it.
  The proxy's file lists no equipment.
- **One module with a package and a service.**
  The service is for production, the package lets a client project embed the proxy in its integration and end-to-end tests.
- **Every default is a setting**, and `queueSize` is 32 MiB for each target.
- **`fuda` for the settings, `oomori` for the memory guard.**
- **A second client is refused while one is live.**
  With replacement a new client would get in at once even if the old one is hung.
  But two clients that are both alive would throw each other out without end:
  go-secs resets its reconnect delay to 100 ms once a link was Selected.
  Refusing costs about 10 to 15 seconds (§5), plus the new client's retry delay, when the old client's machine is lost.
  A client that stops or crashes closes its socket, so this delay does not apply to it.

Made by the owner on 2026-12-31.

- **`allowedTargets` is required.**
  The alternative, any target by default, is one setting less, and makes the proxy a way into every network it can reach.
- **An equipment leg keeps its settings while it lives.**
- **Short memory ends the leg with the longest queue**, not the one that receives next.
- **`maxClientAway` and `resendUnanswered` of a client count from the moment it is ready.**
  The alternative, from its request on, would let a client that never gets in change the limit of an absence that is running.
- **Where each client has its own network namespace, each gets its own proxy inside it**, on the loopback address.
  The equipment keeps seeing the client's address, two equipments may have the same address,
  and one proxy can stop without the others.
  The alternative, one proxy for all clients of the machine,
  saves 20 to 50 MB of memory for eight clients with six equipments each.
  It needs an address in every equipment network and a way from every client to it.

## 10. Rollout

1. Release go-secs with §6, and give the client a setting for the proxy's address.
   Without it the client connects directly, as before.
   Check how the client opens its connections:
   it should set `WithConnectTimeout` as §6 says,
   and with `OpenWaitSelected` it has to repeat an `Open` whose dial failed (§4).
   An `Open` that fails later, while it waits for Selected, leaves the connection open, as today:
   it needs a `Close` before another `Open`.
2. Start the proxy, apart from the client's own process and container (§4), with `allowedTargets`.
   Nothing changes until a client connects.
3. If the equipment accepts only known addresses, add the proxy's.
4. Turn the setting on for one equipment.
   The equipment sees one last disconnect.
   Let the client send the T6, T8 and linktest values it uses for this equipment.
5. Restart the client and check: the equipment shows no disconnect, and its queued events arrive.
   After a restart the client usually sends S1F13 again; check that this equipment accepts it while it is already communicating.
6. Keep the client away longer than `maxClientAway` once and check that the equipment shows a disconnect.
7. Go on with the next equipment.

To go back, turn the setting off for that equipment.
The proxy still holds the equipment's only session until `maxClientAway` has passed, and the equipment refuses the client until then, 40 seconds by default.

The plan closes when the pilot has run for one week with no equipment disconnect caused by a client restart.

## 11. Not chosen

- **Rewriting System Bytes.**
  It would remove the case in §4 completely, at the price of a mapping table and messages that differ on the two legs.
  Clients with random numbering do not need it.
- **Answering events for the client while it is away.**
  The equipment would believe the factory has data that may still be lost.
- **Forwarding linktests end to end.**
  While the client is away nobody would answer the equipment's linktest,
  and the proxy could not tell a client that dropped its link because the equipment is dead from a client that restarts.
- **A port and an address per equipment in the proxy's file.**
  Plain HSMS clients could then use the proxy by changing an address.
  But each equipment would be entered twice, in the client and in the proxy, and a new one would need a restart that drops all others.
- **A second connection for the settings**, such as an HTTP API beside HSMS.
  It would need its own port and access rules, and a way to match it with the HSMS connection it belongs to.
- **A limit on connections that have not sent a request.**
  `requestTimeout` closes them, and only programs inside the factory network reach the port.
- **A status or metrics endpoint.**
  The listener speaks HTTP, so one can be added on the same port.
