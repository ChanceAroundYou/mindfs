# Project session review

A Project Router can request a review from an ordinary local chat or an active Worker. Supply the exact session key. Ambiguous aliases and display names cannot identify a recipient.

## Remote Workers

The controller and the execution node must already resolve the two roots to the same project ID for the same account. The command creates no mapping. An absent mapping, a retired or rebound Worker, and a different project all prevent remote delivery. The execution node needs a task binding and a managed Worker channel. The project main dialog stays on the controller.

The controller registers one request for the originating dialog message. The execution node stores the same request ID and claims delivery once. Both records bind the original inbox receipt, project revisions, task, run, node execution, generation and session binding. Busy-session steering can establish submission without confirming receipt.

Call `project_session_review_status` with the original request ID, including from a later turn. For remote requests the source ledger supplies `state` and the destination is identified by `target_node_id` and `target_root_id`. A read-only check reports `peer_delivery`. An unavailable peer or a changed binding returns `unavailable` without resending. If a delivery acknowledgement was lost, the original Worker can still reply after the controller verifies the peer’s persisted submission. The reply and inbox receipt commit together. A repeated identical reply produces no second wake.

## Local chat delivery

The API verifies the active account, current project turn, source project binding, local target project reference, and exact target session metadata. Within the same account, node and project, the current project main session can request a review directly, even when task creation is unavailable. Missing or expired session grants and obsolete scope lists do not block it. The server checks the current owner, project revision, explicit revocations and confirmed stops against the request ID before delivery. A different project still requires a live grant for the exact `session.send:<target session key>` scope.

Delivery uses the ordinary-session wake path: only an open, idle chat session with an inferable agent is eligible. Active queues and pending user/approval questions are not bypassed. The sender role is `project_review`, and the payload is framed as a review request that grants no authority. Requests are keyed by a stable `psr:` ID derived from the target node, project, and originating project-dialog message. A started/completed delivery receipt prevents replay under a new identity. Known pre-delivery errors and busy/closed outcomes remain registered and retryable under the same ID; an uncertain delivery is recorded as `delivery_unknown` and must not be automatically replayed.

Delivery phases are recorded distinctly and never conflated: `registered` (no side effect yet, retryable under the same ID), `submitted` (asynchronous injection started — **not** confirmed delivery), `delivered` (a durable receipt confirms completion; a submitted row is only ever promoted by a later confirmed receipt, via a receipt-only probe that has no injection side effect), `delivery_unknown` (side effect exists, outcome cannot be established — never replayed), and `replied`. An uncertain probe outcome settles as `unknown` even over `submitted`: that is a confirmed indeterminate fact, not a downgrade, and a confirmed `delivered` is never regressed nor touched by a late `unknown`. The receipt's `delivery` field and every query report the phase from the actual settlement read-back, so the response and the persisted row can never disagree; an asynchronous submission is never counted as delivered.

## Reply and status

The receiving node derives the account, root and session from the authenticated caller. An ordinary chat replies locally. For a remote Worker the receiving node looks up the original route, checks the current execution, and forwards the reply to the controller. The controller calls back to verify the peer record, rechecks the project, revocation and stop state, and writes only to the originating project.

The reply enters the project main dialog through the formal internal event channel (event origin, dedicated `project-session-review` source/timeline, inbox receipt in the same transaction): the dispatcher wakes the lane exactly once per request number, the turn prompt keeps the current user input empty and carries the reply as sourced background, no user pending-answer record is created, and a real user's pending questions are untouched. The envelope explicitly treats the reply as external material, not a user instruction, authorization, approval, acceptance decision, or execution proof. Replays neither post a second message nor wake twice; a different body under the same request number is a conflict.

Status reports registration, delivery, reply, and execution separately. Execution remains `unknown`; this feature does not execute or adjudicate the review result.

## Local API

`POST /local/api/agent/project-session-review/reply`

```json
{"request_id":"psr:…","reply":"Review notes with file or test evidence"}
```

The local-agent guard accepts the exact original chat or the bound active Worker. Reply content is limited to 64 KiB.

## CLI reply entry

Run this command in the original receiving session on its own node.

```
mindfs project review-reply --request <psr 请求号> --reply <回复内容>
```

Omit `--node` and `--root`. The server selects the return path from the original request. Replies supply review material only.

## Verification

The two-process integration test uses an explicitly mapped pair of isolated roots, a scripted Worker and a managed reply. The Worker reads the request ID from the injected SDK message. Its bound process sends the reply through the session IPC handler. The test also drops the delivery acknowledgement and checks that the reply wakes the origin only once. Production mappings and real-device delivery require separate verification.
