# Project session review

Project main dialog Router turns may request a review from one ordinary session on the same controller node. The request is bound to the server-resolved project reference and an exact session key; a display name is never accepted as a session ID. Unresolved/ambiguous node aliases and remote nodes are rejected separately. Cross-node review delivery is not implemented in this round.

## Authorization and delivery

The API verifies the active account, current project turn, source project binding, local target project reference, and exact target session metadata. The authority recheck requires a live router WorkMandate and rechecks current project ownership, decision version, and confirmed stop records. A missing or stale delegation fails closed.

Delivery uses the ordinary-session wake path: only an open, idle chat session with an inferable agent is eligible. Active queues and pending user/approval questions are not bypassed. The sender role is `project_review`, and the payload is framed as a review request that grants no authority. Requests are keyed by a stable `psr:` ID derived from the target node, project, and originating project-dialog message. A started/completed delivery receipt prevents replay under a new identity. Known pre-delivery errors and busy/closed outcomes remain registered and retryable under the same ID; an uncertain delivery is recorded as `delivery_unknown` and must not be automatically replayed.

Delivery phases are recorded distinctly and never conflated: `registered` (no side effect yet, retryable under the same ID), `submitted` (asynchronous injection started — **not** confirmed delivery), `delivered` (a durable receipt confirms completion; a submitted row is only ever promoted by a later confirmed receipt, via a receipt-only probe that has no injection side effect), `delivery_unknown` (side effect exists, outcome cannot be established — never replayed), and `replied`. Query and replay paths report the same phase; an asynchronous submission is never counted as delivered.

## Reply and status

The local reply endpoint derives account, node, root, and session identity from the authenticated local chat caller; those values cannot be supplied in the JSON body. The reply is accepted only from the exact session, account, node, and project root recorded for the request; this round supports one project root only, and a reply recorded under a different root than the request is rejected as an origin mismatch — never a cross-root relay.

The reply enters the project main dialog through the formal internal event channel (event origin, dedicated `project-session-review` source/timeline, inbox receipt in the same transaction): the dispatcher wakes the lane exactly once per request number, the turn prompt keeps the current user input empty and carries the reply as sourced background, no user pending-answer record is created, and a real user's pending questions are untouched. The envelope explicitly treats the reply as external material, not a user instruction, authorization, approval, acceptance decision, or execution proof. Replays neither post a second message nor wake twice; a different body under the same request number is a conflict.

Status reports registration, delivery, reply, and execution separately. Execution remains `unknown`; this feature does not execute or adjudicate the review result.

## Local API

`POST /local/api/agent/project-session-review/reply`

```json
{"request_id":"psr:…","reply":"Review notes with file or test evidence"}
```

The endpoint uses the existing local-agent guard and requires a `RoleChat` caller with a non-empty exact session key, root, and node identity, and no task/runflow binding. Reply content is limited to 64 KiB.

## Scope

This is a local controller implementation and its tests. It does not contact a live session, deploy, or claim that a remote controller received or executed a review. Real integration requires verified account/node/project/session identities, an active router WorkMandate, and an explicitly authorized deployment and live-session test.
