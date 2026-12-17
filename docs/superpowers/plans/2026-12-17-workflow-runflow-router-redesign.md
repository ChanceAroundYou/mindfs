# Workflow / Runflow / Router Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace versioned workflow/direct execution with independently saved Workflows, mutable Runflows, one canonical Router surface, and uniform NodeRunner execution.

**Architecture:** Workflow is the saved graph; Runflow is the graph snapshot plus runtime state. Workflow and Runflow share inspect/edit tool shapes but use distinct persistence rules. NodeRuns own their Session binding and optional Worktree; Router chooses actions within a single active Runflow per Task, while hard identity, persistence, credential and approval boundaries remain enforced.

**Tech Stack:** Go backend, SQLite-backed kanban/workflow stores, Router tool registry and Agent SDK bindings, React/TypeScript UI and CLI surfaces, existing Go test and upstream-customization gates.

**Spec:** `docs/superpowers/specs/2026-12-17-router-workflow-node-resource-design.md`

## Global Constraints

- User-facing static definitions are named Workflow and running instances Runflow.
- Every Task allows at most one active Runflow, including concurrent start requests; starting the next Runflow requires explicitly stopping/ending the current one.
- Each executable node has exactly one Session binding; Sessions may be shared by nodes; existing non-agent gate/loop nodes need no Session.
- Node defaults are parallel, harness `claude`, model `sonnet`; Worktree defaults to Runflow main Worktree, or main when Worktrees are disabled.
- Workflow edits save in place or as a new Workflow; Runflow edits affect only its graph, auto-save and resume scheduling.
- Running nodes must be stopped before graph edits; prefer adding a message to the Session. Editing/retrying an unfinished node creates a new NodeRun attempt and preserves the old attempt and Session history.
- Runflow-to-Workflow save requires CLI/UI user approval bound to exact Runflow revision; Router cannot approve.
- No direct fallback, `directExecutor`, Draft/Publish/Version semantics, or legacy tool aliases remain after migration.
- Never delete existing user data without confirming the exact deletion scope; migration must fail atomically and must not silently discard records.
- Do not deploy, distribute, restart services, or push.

## Review Focus

- Concurrent start requests for one Task must not pass a check-then-write race and create two active Runflows; enforce in the database transaction and test under parallel starts.
- A Runflow edit racing a scheduler claim must not execute stale graph state or mutate completed results; test with concurrent CAS/claim.
- A user approval replayed after graph revision changes must not create a Workflow; test stale, duplicate, revoked and approved requests, and assert duplicate approval returns the same Workflow ID.
- Two parallel NodeRuns sharing one Session must not interleave turns or misattribute replies; test serialization and cancellation.
- A failed destructive migration must leave the old database usable and unchanged; test injected failure at each transaction boundary.
- An activity arriving while a Task already has an active Runflow must route to Router and must not create a second Runflow or invoke direct execution.

---

## File Map

- `server/internal/kanban/workflow_types.go`, `workflow_store.go`, `task_store_workflow_runs.go`: canonical Workflow/Runflow models, persistence and atomic migration.
- `server/internal/kanban/workflow_node_executor.go`, `workflow_driver.go`, `activity_service_turns.go`, `activity_route_apply.go`: NodeRun execution, session/worktree defaults and removal of direct execution.
- `server/internal/kanban/service_worktree_noderun.go`, `router_tool_finish_worktree.go`: NodeRun-owned worktree lifecycle.
- `server/internal/kanban/router_tools_specs.go`, `router_*`, `router_prompt.md`, `router_agent_types.go`: canonical tools, prompt, action routing and negative-boundary policy.
- `server/internal/api/router_runtime.go`, workflow/kanban API handlers: SDK bindings and public contract.
- CLI workflow/task commands and `web/src` workflow/task surfaces: expose Workflow/Runflow names and user approval flow.
- `server/internal/kanban/*_test.go`, `server/internal/api/*_test.go`, CLI golden inventory: behavior, migration, registry, UI/API contract tests.

## Tasks

### Task 1: Canonical Workflow and Runflow persistence contract

**Files:** `server/internal/kanban/workflow_types.go`, `workflow_store.go`, `task_store_workflow_runs.go`; focused store tests.

**Interfaces:** Produces distinct `Workflow` (ID, graph, revision) and `Runflow` (ID, workflow ID, graph snapshot, revision, lifecycle) repository contracts for later tasks. Enforce one active Runflow per Task transactionally in storage, including concurrent starts. Revision remains a CAS token, not a user-visible version chain.

- [ ] Add failing tests for Workflow in-place save (same ID, expected revision), save-as (new ID, no source link), Runflow snapshot independence, stale CAS rejection, and one-active-Runflow-per-Task.
- [ ] Run focused tests and confirm expected missing behavior.
- [ ] Implement storage/API contracts and transaction-backed writes; keep internal names only where they do not leak to API/CLI/UI.
- [ ] Run focused package tests and store migration tests.
- [ ] Commit `refactor(kanban): separate workflow and runflow persistence`.

### Task 2: Breaking database and API migration

**Files:** workflow database migrations, `workflow_store.go`, kanban API handlers, CLI workflow commands and migration tests.

**Interfaces:** Consumes Task 1 repositories. Produces one-way migration to canonical Workflow/Runflow storage; no old-format read adapter or version/alias API.

- [ ] Add failing tests for old Draft/Version/Publish/tombstone/sync records, Run history, migration conversion, preserved unconvertible rows, atomic rollback, and migration restart/idempotence.
- [ ] Inventory all persisted legacy record families and publish a table mapping each family to converted Workflow/Runflow data or preserved archival data; explicitly state that this migration does not physically delete old records.
- [ ] Implement atomic, restart-safe migration with rollback on injected failures; expose a clear migration error and prevent partially upgraded startup.
- [ ] Rename public CLI/API vocabulary to Workflow and Runflow; update golden inventory and remove legacy routes/commands.
- [ ] Run focused store/API/CLI tests and migration replay/idempotence tests.
- [ ] Commit `feat(kanban): migrate workflow storage to workflow and runflow`.

### Task 3: Workflow inspect/edit/save and Runflow inspect/edit APIs

**Files:** kanban workflow/runflow handlers and validators, `router_*workflow*.go`, focused API/tool tests.

**Interfaces:** Workflow edit takes Workflow ID, expected revision, graph and save mode (`in_place` or `as_new`). Runflow edit takes Runflow ID, expected revision and graph operation/full graph; returns new revision or explicit conflict/affected-completed-node error.

- [ ] Add failing tests for Workflow in-place save, save-as, Runflow-local edit, completed-node protection, dependency/meaning impact rejection and CAS conflict.
- [ ] Define validation of structural graph edits; completed nodes/results and their effective dependencies are immutable.
- [ ] Implement separate Workflow and Runflow inspect/edit handlers with shared schema shape but distinct persistence/validation.
- [ ] Verify existing Runflow graph edits never update Workflow definitions.
- [ ] Run kanban/API tests and commit `feat(kanban): add workflow and runflow edit operations`.

### Task 4: NodeRun session cardinality and runtime defaults

**Files:** `workflow_types.go`, `workflow_node_executor.go`, activity/session binding services and tests.

**Interfaces:** Node execution resolves `SessionBinding` from `new`, `session_id`, or `runflow_main`; resolves harness/model per node with defaults `claude`/`sonnet`; every executable Agent NodeRun gets exactly one SessionKey; existing non-Agent gate/loop nodes get none.

- [ ] Add failing tests for first-node Task primary Session establishment, ordinary-message reuse across Runflows, explicit per-node new Session without implicit primary replacement, and explicit primary Session change.
- [ ] Add failing tests for all three session sources, shared-session bindings, session-history retention, and missing/invalid binding rejection.
- [ ] Add failing tests for per-node harness/model overrides and `claude`/`sonnet` defaults.
- [ ] Implement binding resolution; do not impose one-session-per-node exclusivity across nodes. A Task primary Session is set from the first executable node's actual Session, reused by later ordinary-message Runflows; node-local new-session choices do not replace it unless Router explicitly changes the Task primary.
- [ ] Serialize agent turns per shared Session; queued work is FIFO, cancellation removes a queued turn, and results/events are attributed to the NodeRun whose turn acquired the Session. Stopping one node does not cancel other nodes' turns.
- [ ] Run focused session/executor tests and commit `feat(kanban): bind node sessions and runtime defaults`.

### Task 5: Parallel scheduling and Runflow main Worktree

**Files:** workflow scheduler/driver, `service_worktree_noderun.go`, NodeRun worktree tests.

**Interfaces:** Scheduler starts all dependency-ready nodes subject to existing resource limits; each node uses explicit Worktree, else Runflow main Worktree, else main when Worktrees are disabled. Router may request an isolated Worktree for a node.

- [ ] Add failing tests for independent nodes running concurrently, dependency-blocked nodes waiting, default shared main Worktree, and isolated Worktree opt-in.
- [ ] Implement Runflow main Worktree ownership and default resolution without allowing more than one Worktree per NodeRun.
- [ ] Test concurrent writers retain existing serialization/conflict-preservation guarantees.
- [ ] Run workflow/worktree tests and commit `feat(kanban): schedule parallel nodes with runflow worktrees`.

### Task 6: Runflow edit state transitions and fresh Runflow start

**Files:** Runflow edit service, scheduler claim/lease path, router supervision tools and tests.

**Interfaces:** `StopNodeRun` stops the active process while retaining its Session/history; an edit creates a new NodeRun attempt for the edited unfinished node, reusing the selected Session unless explicitly changed. `StartRunflow(task, workflowID, options)` requires an explicit Workflow and enforces the single-active invariant transactionally.

- [ ] Test runflow graph edits against the state matrix: editing a stopped/failed node creates a new NodeRun attempt; editing a running node fails until stopped; completed nodes/results remain unchanged and cannot be rerun.
- [ ] Add failing tests that starting a second Runflow is rejected until the existing Runflow is explicitly stopped/ended, and that a new Runflow has no inherited NodeRun/session/worktree bindings.
- [ ] Test statuses `queued/running/waiting/unknown/failed/cancelled/completed` against `retry/restore/cancel/interrupt/skip/set-status`; assert allowed actions, resulting NodeRun state, process/session side effect, and whether scheduling resumes.
- [ ] Test `retry_node` on unknown by reconciling persisted NodeRun, live process, and Session result; it must resolve to recovered, a new attempt, or explicit failure, never leave unknown indefinitely.
- [ ] Add failing tests for Runflow edit/retry attempt identity: editing an unfinished failed/stopped node creates a new NodeRun attempt, preserves the old attempt and Session history, reuses the selected Session unless changed, and never reruns a completed node.
- [ ] Run state-machine/scheduler race tests and commit `feat(kanban): edit stopped nodes and start fresh runflows`.

### Task 7: Runflow-to-Workflow approval

**Files:** approval persistence/service, CLI/UI approval endpoints and UI, Runflow tool handlers, tests.

**Interfaces:** `RequestWorkflowSave(runflowID, expectedRevision)` returns a pending approval bound to revision and graph digest; user approval creates a new Workflow idempotently; Router has no approve operation.

- [ ] Add failing tests for pending request, user-approved creation, rejection, revocation, stale revision, duplicate approval and Router self-approval denial.
- [ ] Implement approval state and CLI/UI action; approval must atomically verify the Runflow revision and create exactly one Workflow.
- [ ] Run API/UI tests and commit `feat(kanban): require user approval to save runflow as workflow`.

### Task 8: Fixed built-in Workflow and remove ordinary direct execution

**Files:** built-in Workflow identity/definition, `activity_service_turns.go`, activity routing, workflow driver/executor and tests.

**Interfaces:** Built-in Workflow is system-owned and immutable. Ordinary messages and explicit “no workflow” create Runflows from it; Agent/model/tier/Harness choices are run parameters; Session defaults to Task primary Session, and node-local `new` does not implicitly replace that primary Session.

- [ ] Replace the old direct-fallback test with failing behavior tests proving both ordinary message and “no workflow” create Runflow + NodeRun and call the real `WorkflowNodeRunner` with selected runtime parameters.
- [ ] Test existing Task primary-session continuation and no-runner failure behavior (never direct fallback).
- [ ] Implement built-in Workflow execution end-to-end, including replay/CAS idempotence.
- [ ] Run activity/executor tests and commit `feat(kanban): route direct turns through built-in workflow`.

### Task 9: Move internal finish/retry execution and remove directExecutor

**Files:** `activity_route_apply.go`, `router_supervision_actions.go`, worktree finish paths, direct executor and supervision tests.

**Interfaces:** Internal finish/retry creates or resumes Workflow/Runflow and NodeRun execution; no new direct activity or `retry_direct` path remains.

- [ ] Add failing tests proving worktree finish and supervision retry reach NodeRunner and create auditable NodeRuns.
- [ ] Migrate those callers; remove `directExecutor`, direct-only retry/settlement tools, and direct write-side persistence.
- [ ] Add regression tests that no ordinary/internal new action can dispatch direct execution.
- [ ] Run server tests and commit `refactor(kanban): remove direct executor paths`.

### Task 10: Canonical Router tool surface and hard boundaries

**Files:** `router_tools_specs.go`, Router tool handlers, `router_prompt.md`, `router_coordinate_evidence.go`, turn gates/validators, `api/router_runtime.go`, tool tests.

**Interfaces:** One registry entry provides canonical name, object (`task/workflow/runflow/node/user`), mutability, schema, hard-boundary flags, prompt group and dispatch action. No legacy aliases.

- [ ] Add failing registry/prompt/SDK tests for object grouping, unique canonical names, all tool schemas/bindings, and rejection of old names.
- [ ] Build two structurally similar but separately authorized core pairs: `inspect_workflow`/`edit_workflow` and `inspect_runflow`/`edit_runflow`; add explicit start/stop, NodeRun Session/Worktree and User actions without collapsing semantically different actions.
- [ ] Add failing tests for invalid/placeholder tool names and malformed input: dispatch must return visible diagnosis with the valid canonical schema/recovery guidance, must not call a handler, and must not retry indefinitely.
- [ ] Remove flow-action allow-lists, action-count ceilings, and prompt wording such as “only legal action”; retain only Task/root, identity, credential, CAS/data-integrity, approval and irreversible/high-impact boundaries.
- [ ] Test both Router registry exclusion and separate CLI/UI authorization for approve/reject; Router cannot call an approval handler even with guessed names or forged request fields.
- [ ] Verify prompt, SDK bindings, schemas, canonical dispatch and surface inventory agree; assert all prior tool aliases are absent and old-name invocation cannot trigger another action.
- [ ] Run kanban/API/surface inventory tests and commit `refactor(kanban): rebuild router tools around workflow and runflow`.

### Task 11: Final migration gates and independent review

**Files:** Scope/customization registration, history/design docs, tests and plan ledger.

- [ ] Update G-WTM and related upstream customizations/anchors; update historical fallback decisions to state no direct fallback.
- [ ] Run `go test ./server/...`, relevant CLI/UI tests, surface inventory, `make check-upstream`, and scope-id check; capture outputs.
- [ ] Verify migration family matrix and rollback; verify no physical deletion is introduced. If an irreversible cleanup is proposed later, stop and obtain confirmation for the exact record families/counts first.
- [ ] Run an independent whole-branch review focused on Review Focus cases, breaking migration rollback, approval race, shared Session serialization, and single-active Runflow.
- [ ] Fix Important/Critical findings with test-first verification; record deferred Minor findings.
- [ ] Commit documentation/registration fixes and report verification. Do not deploy, push or delete user data.
