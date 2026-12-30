---
type: Mechanic
title: How the Select.rsp stays ahead of data
description: Why a responder that is already Selected can still owe its peer the Select.rsp, which write puts it on the wire first, and why neither the queue nor a wait can order the two.
tags: [hsms, hsmsss, send, select, e37, concurrency]
status: draft
generated: {by: "claude/opus-5.6", at: 2026-12-30T13:00:00Z}
sources:
  - {resource: hsms/supervisor.go, digest: sha256:6503d966a4eeeca3, revision: a28bca8}
  - {resource: hsms/owed_controls.go, digest: sha256:d62ff1564b36a1a4, revision: a28bca8}
  - {resource: hsms/connection_send.go, digest: sha256:a7107aa76b8184e0, revision: a28bca8}
  - {resource: hsms/connection_runtime.go, digest: sha256:7a7016e50475a610, revision: a28bca8}
  - {resource: hsms/epoch.go, digest: sha256:d37e7574844dbd8b, revision: a28bca8}
  - {resource: hsmsss/transport_control.go, digest: sha256:45d39fdb07d65eff, revision: a28bca8}
  - {resource: hsms/select_rsp_order_test.go, digest: sha256:707451d8c8d46a0e, revision: a28bca8}
  - {resource: hsmsss/integration_select_rsp_order_test.go, digest: sha256:bbea7a3629c04b9d, revision: a28bca8}
---

# What it does

`hsms/doc.go` and `hsmsss/doc.go` do not say in which order a responder's `Select.rsp` and its first data message reach the wire.
The responder commits Selected before it answers ([the synchronous commits](/hsms/synchronous-commit-gate.md)),
and the answer goes through `epoch.sendCh`,
so a sender that sees Selected could write first.
This entry records what keeps the answer first.

# How it works

`handleSelectReq` builds the status-0 rsp and passes it to the commit, `CommitSelectedOwingFromGeneration`.
`epoch.owed` lists the control messages that wait in `epoch.sendCh`, in queue order.
The commit's CAS and the entry for the rsp happen in one step under `owedControls.mu`;
`enqueueAsync` adds every other async control message just before it enters the queue.

Every frame passes `writeFrame`, under `epoch.writeMu`:

- A data message asks `owedControls.next` until nothing is left to write first.
  If a Select.rsp is owed, that is each unwritten control message up to and including the last such rsp, in order.
  Without one it is nothing, and the queue keeps its own pace.
- A control message at its own turn, when `drainSendCh` reaches it, is removed from the list.
  It is not written again if a data write got there first.

A refused commit records nothing, so its status-1 answer is an ordinary queued message.

# Invariants

- The CAS and the entry are one step.
  Recording the rsp before the CAS leaves it behind when the commit is refused:
  the supervisor can restore Selected from an older queued Select event, so a refusal does not mean the generation is over.
- Data that found the link not Selected stays refused, even if B2 finds it Selected a moment later:
  `next` reads the state in one step with the list, and `writeFrameLocked` takes its answer as `ready`.
- Data never waits for the rsp.
  On the async path the rsp can be queued behind that very message, so waiting would deadlock `drainSendCh`.
- The recv goroutine writes nothing itself; a blocked socket must not stop it from reading.
- The flush uses the epoch's ctx, not the data sender's, whose cancellation has nothing to do with it.
- `owedControls.mu` is a leaf lock, taken under `writeMu` and under `genGate`; nothing blocks while it is held.

# Failure modes

- **Without the flush** the peer reads data while it is not Selected and answers with a Reject.req (reason 4);
  a send with the W-bit fails, and one without it is lost with no error.
- **Without the check at the message's own turn** the peer gets the Select.rsp twice.
- **Flushing the Select.rsp alone** puts it ahead of a Deselect.rsp that is still queued,
  when the peer deselects and selects again on one connection;
  `TestSelectRsp_KeepsControlOrder` catches it.
- **A transport whose runtime lacks the generation capability** gets no ordering.

# Where to look

- the commit that takes the answer along: `hsmsss/transport_control.go` → `handleSelectReq`, `commitSelectedOwing`; `hsms/connection_runtime.go` → `(*connection).CommitSelectedOwingFromGeneration`; `hsms/supervisor.go` → `(*supervisor).CommitSelectedOwing`
- the list: `hsms/owed_controls.go` → `owedControls`; `hsms/epoch.go` → `owed`
- the write order: `hsms/connection_send.go` → `(*connection).writeFrame`, `(*connection).writeFrameLocked`, `(*connection).enqueueAsync`
- unit tests: `hsms/select_rsp_order_test.go` → `TestSelectRsp_WrittenBeforeData`, `TestSelectRsp_KeepsControlOrder`, `TestSelectRsp_CommitDuringWriteDropsData`
- end-to-end test: `hsmsss/integration_select_rsp_order_test.go` → `TestSelectRspOrder_PeerReadsResponseBeforeData`
