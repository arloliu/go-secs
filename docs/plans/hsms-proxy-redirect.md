# HSMS proxy: several pods behind one address

Status: active (2027-01-02) — phases 1 and 2 are done; phase 3 needs a real cluster.

| Phase | Content | State |
|---|---|---|
| 1 | go-secs: `hsmsss.WithProxy` follows a redirect (§4) | done |
| 2 | `hsmsproxy`: a pod asks its peers and redirects the client (§3), with the Kubernetes section of the README (§5) | done |
| 3 | Trial in a real cluster (§7) | pending |

## 1. Purpose

A Kubernetes Deployment can run several proxy pods behind one Service.
A client that reconnects then reaches any pod, but the connection to its equipment lives in one pod.
On the wrong pod the client is refused, because the equipment accepts only one session.
If it does not reach the right pod within `maxClientAway`, the equipment loses its link,
which is what the proxy exists to prevent.

With this plan any pod takes the `CONNECT`.
It asks the other pods who holds the equipment, and sends the client there with a redirect.

### In scope

- Clients inside the cluster, which can reach the address of each pod.
- Any number of pods, added or removed at any time.

### Out of scope

- **Keeping the equipment's link when its pod stops.**
  The TCP connection ends with the pod.
  Several pods share the load; they are not a standby for each other.
- Clients outside the cluster that reach only the Service.
  They would need a pod that forwards their bytes, or pods with `hostNetwork: true`, which is not tested.
- Moving equipments between pods to balance them (§5, Spread).
- A container image.
  The module ships none today.

## 2. Principles

1. **The pod that has the connection is the only source of truth.**
   It is asked each time.
   There is no table that could be out of date, so none to clean up after a crash.
2. **The equipment decides a conflict.**
   This needs equipment that keeps its first session and refuses a second one.
   SEMI E37 §9.2.4.1.1 describes that for an equipment that serves one connection, and the notes of E37.1 call it typical.
   Two pods that dial the same equipment then cost the second client a refusal, not the first one its link.
   Equipment that behaves otherwise gets a proxy of its own (§7).
3. **Off by default.**
   Without the new setting the proxy behaves exactly as today, and so does a client that is never redirected.

## 3. The proxy

### Settings

```yaml
peers:
  address: ""        # host:port that resolves to every pod; empty: this proxy is alone
  timeout: 500ms     # for the lookup and the answers together
```

`address` is checked at the start: it is empty, or a host and a port from 1 to 65535.
A lookup that fails at the start is no error, because the name may not exist yet.

### The question

`GET /link?target=10.0.0.1:5000`, on the port the proxy already has:

| Status | Meaning |
|---|---|
| 200 | this pod has the target |
| 404 | it does not |
| 400 | no valid target |
| 503 | the pod stops |

- "Has" means that the target is in the map of links.
  That includes a running dial and a link whose clean-up is not finished, so a successor never overlaps either of them.
- The target is brought into the form of the map's key first, as for a `CONNECT`.
- It only takes the mutex of the map, changes nothing and is not logged.
- Without `peers.address` it is answered with 405 as today.

### A CONNECT

After the request has been read and checked:

1. If this pod has the target, go on as today.
2. Otherwise look up `peers.address` and ask every address at once, all within `peers.timeout`.
   The pod also asks itself: that costs one local request, and it needs no setting for its own address.
3. At the first 200, give up the other questions, answer the client and close the socket:

   ```
   HTTP/1.1 307 Temporary Redirect
   Hsms-Proxy: 10.1.2.3:7000
   ```

   The address is the one that has just answered, so it is known to work.
4. If the client has left meanwhile, stop here.
5. Otherwise nobody has the target: go on as today, and this pod dials the equipment.

- **The connect timeout of a client has to be longer than `peers.timeout`**, and should be 2 seconds or more.
  A client that gives up earlier can miss every answer: the redirect to the pod that has its equipment, and the dial while a peer is silent.
  It then never gets in.
  As today, the timeout may be shorter than the equipment needs for its connect and Select, because that dial goes on without the client.
- Step 4 keeps a request that is over from taking the waiting place of a newer one, and from dialing for nobody.
  It uses what `net/http` reports about the socket.
  A client that left unnoticed is treated as today.
- The questions end with `peers.timeout`, with the first 200, when the client leaves, or when the proxy stops.
  The stop has to end them by itself, because `net/http` does not report every closed socket.
  The handler waits for all of them, so `Close` leaves none behind and does not wait for the timeout.
- **A peer that does not answer counts as one that does not have the target**, and so does a lookup that fails.
  If the proxy goes on without them, it logs one warning per `CONNECT` with the peers that did not answer (§8).
- Each question opens a socket of its own, without `net/http`'s client:
  that one goes on with a connect after the question has ended, which to the address of a lost machine takes minutes.
- No lock is held while the pod asks.
- The new answers have the write deadline of every other one, `requestTimeout`.
- The header is `Hsms-Proxy`, not `Location`:
  a redirect from some other HTTP device between the two then stays a refusal, as today.
- Log: `client redirected`, with the client, the target and the peer.

### Races

| Case | Result |
|---|---|
| two clients ask two pods for a target nobody has | both pods dial, the equipment refuses one; that client gets 502 and is redirected at its next attempt |
| the link ends between the answer and the client's second `CONNECT` | the second pod finds that nobody has the target and dials, or redirects once more |
| a pod answers 200 for a dial that then fails, because another pod was faster | the redirected client gets 502, and its next attempt finds the other pod |
| the pod that has the target is not in the lookup yet, or does not answer | 502, and the next attempts go on until it is found |

**The last case has a limit.**
The pod that has the target counts `maxClientAway` meanwhile, and ends the equipment's link when it is over.
So a pod that cannot be found for that long costs its equipments their link, whatever the equipment does with a second connection.

## 4. The client: `hsmsss.WithProxy`

- A `307` with an `Hsms-Proxy` header makes the client close the socket, connect to that address, and send the same `CONNECT` there.
- Only the status `307` itself counts, not a longer number that starts with it.
- It follows up to three redirects in one dial; the next one is a dial error.
  One is the normal case, and a second one is possible when a link ends meanwhile.
- All of it is one dial: the same context, and the same `WithConnectTimeout`.
  The comment of `WithProxy` gets the lower limit of §3: with several pods, longer than `peers.timeout`.
- The configured dialer is called for each address.
  The comments of `WithProxy` and `WithDialer` say so, because a dialer that always connects to one address would loop.
- The next dial, a reconnect included, starts at the configured address again.
- An error names the address that failed and, after a redirect, the configured one.
- A `307` without the header, and every other 3xx, is a refusal as today.
  A header that is not `host:port`, or that comes twice, is a dial error.
- No new exported name.

### Compatibility

| Client | Proxy | Result |
|---|---|---|
| new or old | one pod, new or old | as today |
| new | several pods, all with `peers.address` | this plan |
| old | several pods | the `307` is a failed dial: with `OpenBackground`, and on a reconnect, it tries again and gets in by luck only; with `OpenWaitSelected` the first `Open` returns the error |
| any | several pods, some without `peers.address` or of an older version | those pods answer a question with 405, so nobody finds what they have; not supported |

Old means go-secs v2.9.0 or a proxy without this plan.
In the simulation old clients cost 10 of 24 equipments their link in eight restarts.
So the order is: every client on the new go-secs release, then `peers.address` with one pod, then more pods.

## 5. Kubernetes

This becomes a section of `hsmsproxy/README.md`, with a complete manifest.

### Objects

- A Deployment, whose pods carry a label with the version.
- A Service for the clients, `hsmsproxy:7000`, which selects one version.
- A headless Service for the pods of every version: `clusterIP: None` and `publishNotReadyAddresses: true`,
  used as `peers.address: "hsmsproxy-peers:7000"`.
  A pod that is alive and not ready still holds its equipments, so the others have to find it.

### Permissions

**No RBAC is needed.**
The lookup is a DNS query to the cluster's DNS and never reaches the Kubernetes API.
The pod needs no role and no token: `automountServiceAccountToken: false`.

Where NetworkPolicies are in force they have to allow:

| From | To | Port |
|---|---|---|
| clients and proxy pods | cluster DNS | 53, UDP and TCP |
| proxy pods | proxy pods | 7000 |
| clients | proxy pods, by the address of the pod too | 7000 |
| proxy pods | equipments | their HSMS ports |

With `hostNetwork: true` the pod also needs `dnsPolicy: ClusterFirstWithHostNet`,
or it does not resolve names of the cluster.

### Time limits

A new pod may be missing in the lookup for as long as the cluster DNS caches an answer.
The CoreDNS configuration in the Kubernetes documentation has 30 seconds; a cluster can have another value.
A client that comes back in that time can need several attempts.

`maxClientAway` has to cover all of this together:

- the restart of the client, with the time to schedule it and to load its image;
- the time until the lookup has the pod;
- an attempt that is under way at that moment, so the client needs a `WithConnectTimeout`;
- the client's retry delay, which grows up to T5, 10 seconds by default;
- the attempt that gets in.

The default of 40 seconds is too short for that.
The manifest starts with 2 minutes, and the trial checks it (§7).
A client that sends its own `MaxClientAway` overrides the file, so it has to send a value as long.

### Updates

Each restart of a pod costs its equipments their link.
An update costs each equipment one disconnect if the Service is switched:

1. Start the new version as a second Deployment, and wait until all its pods are ready.
2. Change the selector of the clients' Service to the new version.
   Clients then reach new pods only, and these still find what the old pods have.
3. Wait a minute.
   The nodes do not all take over the new selector at once, and an old pod may still be busy with a request.
   An old pod that takes an equipment after another old pod has stopped costs that equipment a second disconnect.
4. Delete the old Deployment.
   Its clients reconnect through the new pods.
   To choose the moment for some equipments, delete single old pods before that:
   the Deployment replaces them, and the replacements get no clients.

Neither strategy of a Deployment gives that, because an equipment can move to an old pod that stops next.
In the simulation a rolling update cost up to three disconnects for one equipment.
`Recreate` cost one if all pods stopped at the same moment, and up to three if they stopped half a second apart.

No autoscaler that removes pods.
A `PodDisruptionBudget` covers evictions such as a node drain, and neither an update nor a deletion.

The readiness probe is of the type `tcpSocket`, because an `httpGet` probe would get 405 or 400.
It finds a process that does not listen, not one that accepts connections and no longer answers.
There is no liveness probe: one that fails by mistake would cost every equipment of the pod its link.

### Spread

An equipment stays with the pod that got it first, and nothing balances them.
If one pod starts earlier than the others, it gets every client that tries in the meantime:
with a lead of two seconds it got all 24 equipments in the simulation, and 8 of 24 with no lead.
The switch above avoids that, because all new pods are ready before the first client comes.
After a crash the other pods keep what they took over, so each pod needs memory for more than its share.
Phase 3 measures the real spread; §8 has the alternative.

## 6. Evidence

A throwaway implementation of the questions and the redirect ran on loopback, outside this repository:
three to six proxies behind a round-robin balancer in the place of the Service, 24 go-secs equipments, `maxClientAway` 4 seconds.
It measured connections, not messages, and each scenario ran once except where the table says otherwise.
It does not have everything of §3 and §4: it follows two redirects at most, and has no checks of the header, no log and no orderly stop.

| Scenario | Equipments that lost their link | Slowest client back |
|---|---|---|
| 20 restarts of all clients | 0 | 0.02 s |
| one pod gone for 6 s | 8, those it had | – |
| 5 client restarts after that pod is back | 0 | 0.02 s |
| 5 client restarts after scaling from 3 to 4 | 0 | 0.02 s |
| a peer that accepts and never answers, nobody has the targets | 0 | 0.53 s |
| the same, 5 client restarts while the targets are held | 0 | 0.1 s |
| two clients at once for each equipment, 5 rounds, not forced to overlap | 0, and one client in each time | – |
| one pod missing in the lookup for 2 s, 5 restarts | 0 | 3.1 s |
| one pod missing in the lookup for good, 8 restarts | 4 | 6.3 s |
| clients that do not follow the redirect, 8 restarts | 10 | 6.3 s |
| connect timeout of 100 ms, one silent peer, `peers.timeout` 500 ms | none got in within 15 s | – |
| the same with 600 ms, 1 s and 2 s | 0 | 0.56 s |
| then 5 restarts at another pod than the one with the equipment | 0 | 0.03 s |
| all pods stop at the same moment and start again | 24, once each | – |
| the same, half a second or two seconds apart | 24, up to 3 times | – |
| new pods, Service switched, 3 client restarts, old pods stop half a second apart; 3 runs | 0 before the stop, then 24 once each | – |
| three rolling updates | 24 in each, up to 3 times | – |

**Not tested:** messages while clients are redirected, a real cluster with its DNS and Service, real equipment, more than 24 equipments.
The go-secs equipment answers a second Select with "already active", the option E37 prefers; real equipment may differ (§7).

## 7. Work

### Phase 1: go-secs

- `hsmsss/proxy.go`: `dialPeer` becomes a loop around the present dial, and `proxyConnect` reports a redirect.
- Comments of `WithProxy` and `WithDialer`; `CHANGELOG.md`.
  `WithProxy` also names the lower limit for the connect timeout (§3).
- Tests in `hsmsss/proxy_test.go`:
  1. One redirect, then a 200: both addresses are dialed in order, both requests are equal, settings included,
     and the first socket is closed.
  2. Three redirects and then a 200 work, a fourth redirect is an error; the same for a proxy that redirects to itself, and for two that redirect to each other.
  3. A `307` without the header, with an empty one, a malformed one and two of them; a `302` and a `3070` with the header; an IPv6 address.
  4. The second address cannot be reached, or refuses: the error names both addresses and the reason.
  5. The connect timeout and a `Close` during the second dial, and during the wait for its answer.
     One timeout counts for the whole dial.
  6. A reconnect after a redirect starts at the configured address.

Done when `make lint`, `make test` and `make stress-quick` pass.

### Phase 2: hsmsproxy

It needs the commit of phase 1 in `go.mod`, as a pseudo-version until go-secs is released.
That commit has to be on `main` first, and until then `make check-hsmsproxy-consumer` fails in the tests with several proxies.

- `config.go`: the group `peers` with its defaults and checks.
- `peers.go`, new: the answer to a question, the lookup and the questions.
- `proxy.go`: both are called from `handle`.
- `README.md`: settings, statuses, log lines and the section of §5; `doc.go`; `CHANGELOG.md`;
  rule 1, the settings and the log of `docs/plans/hsms-proxy.md`, if that plan is still open.
- Tests, with the lookup replaced by a list of addresses:
  1. Two and three proxies, clients that restart through changing ones, while the equipment sends numbered events:
     no equipment drop, every W event received and every reply to it delivered, and the redirect in the log.
     An event can come twice, and a reply to a client that has gone is dropped, both as today.
  2. The question: each status, a host name in capitals, an IPv6 target, a target whose dial runs, and one whose clean-up is held.
  3. `peers.address` empty: 405 for the question, and no lookup.
  4. A lookup that fails, a peer that refuses, one that never answers, one that answers 405 or nonsense:
     the equipment is dialed within `peers.timeout`, with one warning.
  5. A silent peer and a client whose connect timeout is longer than `peers.timeout`: it gets in.
     A request held after its last answer, whose client then leaves while a newer one waits at the same pod:
     the newer one keeps its place and its settings, and there is one dial.
  6. Two clients at two pods for one target that nobody has, both held until both pods have every answer:
     both pods dial, one client gets in, the other one's next attempt is redirected, and the equipment's first link stays.
     The same with one client that gives up at the first pod and tries the second, with either pod as the faster one,
     and with a third pod that is told 200 by the slower one.
  7. Held between the look at the own map and the questions: the own link ends and another pod takes the target; and another client gets the target at this pod.
  8. The pod that has the target never answers: the equipment keeps its link until `maxClientAway` and loses it then.
  9. A stop during a blocked lookup, during an unanswered question with a long `peers.timeout`, between the last answer and the dial,
     and during a redirect that the client does not read:
     `Close` does not wait for `peers.timeout`, and no goroutine and no socket is left.
  10. One pod alone with `peers.address` set behaves as one without it.
  11. Each test has to fail when the behaviour it covers is taken out.

Done when `make lint-hsmsproxy`, `make test-hsmsproxy`, `make check-hsmsproxy-consumer` and `make docs-check` pass,
and a run of 30 minutes with three proxies and clients that restart all the time shows no drop and no lost event.

### Phase 3: trial

In a real cluster, with simulated equipment first:

1. Restart the clients 100 times, also within 30 seconds after the pods started: no equipment disconnect.
   Note the longest time until a client was back, and set `maxClientAway` from it.
2. Scale up, then restart the clients: no disconnect.
3. Delete one pod: only its equipments disconnect.
4. Update with the switch of §5, with clients that restart during every step:
   one disconnect each, no old pod left, and note how the equipments spread.
   If some have two, the wait of step 3 is too short.
5. Stop a node without a shutdown: note how long its equipments are gone.
6. With a NetworkPolicy that denies everything else, on clients and proxies, and no service account token: 1 to 3 again.

With real equipment, one check more for each type:
open a second connection while the first is Selected, and send a `Select.req` on it.
The first one has to stay, and the second one must not become Selected.
A type that fails either gets a proxy of its own, with one pod.

### Releases

Phase 1 is a minor release of go-secs, and `hsmsproxy/go.mod` requires it before the module's next tag.
`hsmsproxy/v0.1.0` does not have to wait for this plan:
a proxy that runs alone never needs the new version, so adding it later forces no restart there.

## 8. Decisions

Made by the owner on 2027-01-02:

- **A pod that was asked and does not answer counts as one that does not have the target**,
  so the pod that took the `CONNECT` dials the equipment.
  After a node is lost its pod can stay in the lookup for minutes,
  and refusing would keep out every client whose equipment no other pod has.
  The price: if the silent pod is alive and holds the link, equipment that does not keep its first session could drop that link.
- **Redirect only.**
  All clients run in the same cluster as the proxy, so they reach the address of each pod.
- **No limit of equipments per pod for now.**
  The spread that phase 3 measures decides it.
  It would be one setting: a pod at its limit answers 503, and the client tries again and reaches another pod.

## 9. Not chosen

- **Raft, or a Lease per equipment.**
  Both keep a second copy of what the pods already know, and the copy has to expire after a crash.
  Neither can tell a dead pod from one that is out of reach, so the equipment would still decide.
  Raft adds a quorum, storage and membership changes, and a Lease needs RBAC and the Kubernetes API at each reconnect.
- **A hash of the target in a load balancer.**
  It moves equipments whenever the number of healthy pods changes, and each move is a disconnect.
  In the simulation 7 of 24 equipments dropped a second time after a pod came back, and 8 after scaling from 3 to 4.
- **One Deployment and Service for each pod, and a fixed address in each client.**
  It works today without any change, and remains the choice where clients can be configured one by one.
- **A StatefulSet.**
  The redirect carries an address, so stable names bring nothing,
  and after a node failure its pod is not replaced until someone steps in.
- **The pod forwards the bytes instead of redirecting.**
  It needs no change in the client, but each connection then depends on two pods.
