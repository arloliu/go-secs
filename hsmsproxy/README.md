# hsmsproxy

`hsmsproxy` keeps the HSMS connection to an equipment up while the client restarts.

A factory program that talks HSMS to equipment has to restart now and then.
Without a proxy the equipment sees its link drop each time, and many equipment types raise an alarm or stop the running job.
With the proxy between the two, the client can disconnect and come back within a time limit, 40 seconds by default,
and the equipment sees one HSMS link that never dropped.
Events from the equipment wait in the proxy and reach the client when it is back.

- One proxy serves any number of equipments through one port.
  The client names its equipment when it connects, so the proxy needs no list of equipments.
- The client is active and the equipment passive (HSMS-SS), with one client per equipment.
- Data messages pass unchanged; the proxy never decodes a body and never answers for the client.

The module is versioned on its own, with tags `hsmsproxy/vX.Y.Z`.
It is pre-v1: its API and settings may still change between minor versions, as [CHANGELOG.md](CHANGELOG.md) records.

## Run the service

```sh
go install github.com/arloliu/go-secs/hsmsproxy/cmd/hsmsproxy@latest
hsmsproxy -config proxy.yaml
```

The smallest file names the networks the proxy may connect to:

```yaml
allowedTargets: ["10.0.0.0/8"]
```

The log goes to stderr, one JSON object per line, and never contains the body of a message.
SIGTERM and SIGINT stop the proxy, with exit status 0.

**Run it apart from the client**: not in the same process group, container or pod, or it restarts together with the client.

### With systemd

The proxy has a unit of its own:

```ini
[Unit]
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=0

[Service]
ExecStart=/usr/local/bin/hsmsproxy -config /etc/hsmsproxy.yaml
DynamicUser=yes
Restart=always
RestartSec=1
MemoryMax=320M

[Install]
WantedBy=multi-user.target
```

The memory guard reads its limit from `MemoryMax`; [Memory](#memory) says how much to give.

If each client has a network namespace of its own, run one proxy in each of them,
with `NetworkNamespacePath=` in the unit and `listen: "127.0.0.1:7000"` in the file.
The equipment then sees the address of the client, and nobody outside the namespace reaches the port.

- The loopback interface of the namespace has to be up, and a firewall inside the namespace has to accept it.
- Do not restart the unit that makes the namespace: systemd also restarts the units that require it, the proxy included.
- To take an equipment away from the machine, stop the client first and the proxy after it.

### On Kubernetes, with several pods

Several proxies can share the work behind one address.
A client may reach any of them:
a proxy that does not have the equipment asks the others, and redirects the client to the one that does.

- **It is not a standby.**
  The link to an equipment lives in one pod and ends with it.
- **The equipment has to keep its first connection and refuse a second one.**
  Two pods can connect to the same equipment at the same moment, or when one of them does not hear from the other.
  Check it for each type of equipment: open a second connection while the first is Selected, and send a `Select.req` on it.
  The first has to stay, and the second must not become Selected.
  A type that fails gets a proxy of its own, in one pod.
- **Every client has to follow the redirect**, and has to reach the address of each pod, so it runs in the same cluster.
  With go-secs that needs a version after v2.9.0; update the clients before the second pod starts.
- **The connect timeout of every client has to be longer than `peers.timeout`**, and should be 2 seconds or more.
  A client that gives up earlier may never get in.
- All pods need `peers.address`, or the others do not find what they have.

The module has no container image; `make build` makes a static binary for yours.
These are the objects for three pods:

```yaml
apiVersion: v1
kind: ConfigMap
metadata: {name: hsmsproxy}
data:
  proxy.yaml: |
    allowedTargets: ["10.0.0.0/8"]
    maxClientAway: 2m
    peers: {address: "hsmsproxy-peers:7000"}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: hsmsproxy-v1}
spec:
  replicas: 3
  selector:
    matchLabels: {app: hsmsproxy, version: v1}
  template:
    metadata:
      labels: {app: hsmsproxy, version: v1}
    spec:
      automountServiceAccountToken: false
      containers:
        - name: hsmsproxy
          image: registry.example/hsmsproxy:v1
          args: ["-config", "/etc/hsmsproxy/proxy.yaml"]
          ports: [{containerPort: 7000}]
          readinessProbe:
            tcpSocket: {port: 7000}
          resources:
            limits: {memory: 640Mi}
          volumeMounts:
            - {name: config, mountPath: /etc/hsmsproxy}
      volumes:
        - name: config
          configMap: {name: hsmsproxy}
---
apiVersion: v1
kind: Service   # for the clients: one version
metadata: {name: hsmsproxy}
spec:
  selector: {app: hsmsproxy, version: v1}
  ports: [{port: 7000}]
---
apiVersion: v1
kind: Service   # for the pods: every version, and a pod that is not ready too
metadata: {name: hsmsproxy-peers}
spec:
  clusterIP: None
  publishNotReadyAddresses: true
  selector: {app: hsmsproxy}
  ports: [{port: 7000}]
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: hsmsproxy}
spec:
  maxUnavailable: 1
  selector:
    matchLabels: {app: hsmsproxy}
```

**Permissions.**
The pods need no role and no token, because they find each other through DNS only.
Where a NetworkPolicy is in force it has to allow:

| From | To | Port |
|---|---|---|
| clients and proxies | the DNS of the cluster | 53, UDP and TCP |
| clients and proxies | the proxies, by the address of each pod too | 7000 |
| proxies | the equipments | their HSMS ports |

With `hostNetwork: true` the pod also needs `dnsPolicy: ClusterFirstWithHostNet`.

**`maxClientAway`.**
A pod that has just started can be missing in the DNS for as long as the cluster caches an answer, often 30 seconds.
Its clients do not find it during that time, and the time counts.
So `maxClientAway` has to cover all of this together:

- the restart of the client's pod, with the time to schedule it and to load its image;
- the delay in the DNS;
- an attempt of the client that is under way at that moment, which can take its whole connect timeout, so the client has to set one;
- the delay until its next attempt, which grows up to T5, 10 seconds by default;
- the attempt that gets in, until the client is Selected.

The two minutes above are a start; measure it in your cluster.
A client that sends a `MaxClientAway` of its own needs the same.

**Updates.**
Each pod that stops drops its equipments, and a rolling update can drop the same equipment several times:
it moves to an old pod, which stops next.
This order drops each of them once:

1. Start the new version as a second Deployment, `hsmsproxy-v2`, and wait until all its pods are ready.
2. Change `version` in the selector of the Service for the clients.
   New connections then go to new pods only, and these still find what the old pods have.
3. Wait a minute, until every node uses the new selector and the old pods have no request left.
4. Delete the old Deployment.

The pods read their file at the start only, so a new setting needs the same steps, with a ConfigMap of its own.
Do not use an autoscaler that removes pods.

**Spread.**
An equipment stays with the pod that connected it first, and nothing balances them.
After a pod was lost the others keep what they took over, so give each pod memory for more than its share; see [Memory](#memory).

## Connect a client

With go-secs it is one option.
The connection keeps the equipment's address:

```go
cfg, err := hsmsss.NewConfig("10.0.0.1", 5000, // the equipment, as without a proxy
	hsmsss.WithProxy("hsms-proxy:7000", hsmsss.ProxySettings{
		MaxClientAway: new(time.Minute), // optional; a setting that is left out has the value of the proxy's file
	}),
	hsmsss.WithConnectTimeout(10*time.Second),
)
```

Another client does the same by hand:
it opens a TCP connection to the proxy, sends an HTTP `CONNECT`, waits for a `200`, and starts HSMS on the same socket with its `Select.req`.

```
CONNECT 10.0.0.1:5000 HTTP/1.1
Host: 10.0.0.1:5000
Hsms-Max-Client-Away: 1m
```

The `200` comes when the equipment is connected and has accepted the Select,
so the connect timeout of the client should be longer than `equipment.connectTimeout` plus `equipment.t6`.
A `307` comes from one of [several proxies](#on-kubernetes-with-several-pods):
close the socket, and send the same `CONNECT` to the address in the header `Hsms-Proxy`.
Follow no more than three in a row, and start at the configured address again for the next connection.
Any other status is a refusal, with the reason in one line (except in the answer to a `HEAD`, which has no body):

| Status | Reason |
|---|---|
| 400 | not HTTP/1.1 (plain HSMS included), no valid target, an unknown or invalid setting, or a request with a body |
| 403 | the target is outside `allowedTargets` |
| 405 | another method than `CONNECT` |
| 409 | another client is connected to this equipment, or a newer one took the waiting place |
| 502 | the equipment could not be reached or did not accept the Select |
| 503 | the proxy stops |

A port scan or a TCP health check never reaches any equipment.

## Settings

Only `allowedTargets` is required; the other values shown are the defaults.
The file is read at the start only, and a wrong value, an unknown key or a second YAML document stops the start.

```yaml
listen: ":7000"
allowedTargets: ["10.0.0.0/8"]   # networks the proxy may connect to; a host name is checked by its address
requestTimeout: 5s               # for a client to send its CONNECT, and to take the answer
closeTimeout: 10s                # for closing one connection

client:                          # the connection to the client
  t6: 5s
  t7: 10s
  t8: 5s
  writeTimeout: 10s              # for one message to a client that does not read
  linktest: {interval: 5s, failThreshold: 1, suppression: false}

equipment:                       # the connection to the equipment
  connectTimeout: 3s
  t6: 5s                         # also how long the equipment may take to accept the Select
  t8: 5s
  writeTimeout: 30s
  linktest: {interval: 60s, failThreshold: 3, suppression: true}   # an interval of 0s turns it off

maxClientAway: 40s               # how long the equipment's link is kept without a client
resendUnanswered: true           # whether the next client gets a message that the last one did not answer
queueSize: 32MiB                 # memory for waiting messages, per equipment, both directions together
frameBufferLimit: 512KiB         # largest buffer a connection keeps for the messages it sends; a larger message gets its own

peers:                           # several proxies that share the clients
  address: ""                    # host:port that leads to all of them, this one included; empty: this proxy is alone
  timeout: 500ms                 # to find and ask them; one that has not answered counts as one without the equipment

memory:
  guard: true                    # end the longest queue when the container or host runs out of memory
  checkInterval: 100ms
  safetyMargin: 0.2              # part of the limit that is kept free
  minQueueSize: 1MiB             # a shorter queue is never ended
```

Durations need a unit, a zero too: `0s`.

A client can send some settings for its own equipment, in a header of the `CONNECT` or in `hsmsss.ProxySettings`.
They count before the file.

| Header | Setting |
|---|---|
| `Hsms-T6`, `Hsms-T8` | `equipment.t6`, `equipment.t8` |
| `Hsms-Linktest-Interval`, `Hsms-Linktest-Fail-Threshold` | `equipment.linktest.interval`, `equipment.linktest.failThreshold` |
| `Hsms-Max-Client-Away` | `maxClientAway` |
| `Hsms-Resend-Unanswered` | `resendUnanswered` |

- `maxClientAway` and `resendUnanswered` count once the client is Selected.
  A client that leaves before that changes nothing.
- The others count when the equipment is connected the next time.
  Until then the proxy logs a warning if they differ from the values in use.
  To apply them at once, keep the client away for `maxClientAway`.
- A header the proxy does not know refuses the client, so update the proxy before a client that sends a new one.

## What an operator has to know

**A restart of the proxy drops every equipment it serves.**
Run more than one proxy to separate equipments.

**Whoever reaches the port can take the place of a client that is away**, and receives its waiting events.
The proxy asks for no password, as equipment does not.
Limit access with the listen address and the network, and the equipments with `allowedTargets`.

**All clients should name an equipment the same way.**
An address and a host name are two targets, and the equipment refuses the second connection.

**A client whose machine is lost blocks its place for a short time.**
The proxy notices after about 10 seconds with the default linktest, 15 if messages were on the way, and refuses other clients until then.
A client that stops or crashes closes its socket, so its place is usually free at once; closing the connection can take up to `closeTimeout`.

**Equipment that hangs is noticed as late as its linktest says**, after about three minutes with the defaults.
The client's link drops at the same moment as the equipment's.

**A message can arrive twice.**
If the client received a message that asks for a reply, and disconnected before the proxy had the reply,
the next client gets the message again, with the same System Bytes.
With `resendUnanswered: false` nothing arrives twice, but a message that was on its way to the client is lost.

**A message can be lost** in these cases only:

- It asks for no reply, and was sent while the client was disconnecting.
- It is the reply to a client that has gone.
- No client answered it within `maxClientAway`, although at least one received it.
- It was in a queue when the connection to the equipment ended.

**A client that is away longer than `maxClientAway` costs the equipment its link.**
Set it above the longest absence to expect, such as an upgrade that fails and is taken back,
and see that `queueSize` is enough for it:
50 events of 1 KB each second for four minutes take about 17 MB.

**The equipment's T3 keeps running while the client is away.**
A client that comes back later than that still gets the message, and answers it late.
Equipment that reports each timeout with an S9F9 sends those to the client too, and they wait in the same queue.

**System Bytes are not changed.**
A client that numbers its requests from 1 after each start can meet a late reply to a request of its former run.
Number them with `hsms.GenerateMsgSystemBytes`.
`hsms.WithStrictReplyMatching` helps too, but still takes a late reply of the same stream and function for the new one.

### Memory

The messages waiting for one equipment and its client can use up to `queueSize`,
where a message counts as its body plus 400 bytes, about what the proxy needs to hold it.
Many absent clients together can therefore need more memory than the container has.
The memory guard then ends the equipment connection whose queue it measured as the longest, with an error in the log, rather than let the container be killed.
It makes that less likely and does not rule it out: size the container for the number of equipments.
Every queue can fill if the container has `queueSize` for each equipment, 64 MiB for the proxy itself,
and a quarter on top for `safetyMargin`: 320 MiB for six equipments with the defaults.
If the limit cannot be read from inside the container, set it in the environment variable `OOMORI_MEMORY_LIMIT`.

Besides its queue, each equipment has two connections, and each of them can keep one buffer of up to `frameBufferLimit` as long as it lives.
Raise the limit only if messages larger than it are frequent: the proxy then passes them on a little faster, and holds more memory.

### Log

| Message | Meaning |
|---|---|
| `leg up` | the connection to a client or an equipment (`leg`) is ready |
| `leg ended` | it has ended: `cause`, `duration`, the `Reject` counters, and how many messages were kept for the next client (`sent_again`) or lost (`dropped`) |
| `client refused` | with `status` and `reason` |
| `client redirected` | another proxy, `peer`, has the equipment |
| `peers did not answer` | these `peers` may have the equipment, and the proxy connects to it nevertheless |
| `peers not found` | the same, because the lookup of `peers.address` failed |
| `dial failed` | the equipment could not be reached |

A connection that the proxy itself ended because the client stayed away is a warning.
So is any end that lost messages.
A connection that the proxy ended because of `queueSize` or memory is an error.

## Test a client program

The package runs the same proxy inside a test, so an end-to-end test can restart its client, or the proxy:

```go
cfg := hsmsproxy.DefaultConfig()
cfg.AllowedTargets = []string{"127.0.0.1/32"}
cfg.MaxClientAway = 2 * time.Second
cfg.Memory.Guard = false // it would watch the whole test process

p, err := hsmsproxy.New(cfg, slog.Default())
// ...
ln, err := net.Listen("tcp", "127.0.0.1:0") // ln.Addr() goes to hsmsss.WithProxy
// ...
go p.Serve(ln)
defer p.Close()
```

It is not meant for production: a proxy inside the client's process ends with it.

## Build from source

In the module's directory of a go-secs checkout:

```sh
make build                            # dist/hsmsproxy, a static binary
make build GOOS=linux GOARCH=arm64    # for another platform
make test                             # the tests, with the race detector
make help                             # every target
```

A build uses the go-secs version that `go.mod` names.
In a checkout with a `go.work`, which is for development, it uses the go-secs of that checkout; `GOWORK=off make build` does not.
`go version -m dist/hsmsproxy` shows which one a binary has.
