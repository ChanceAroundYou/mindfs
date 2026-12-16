# MindFS Meta-Harness Implementation Plan

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WU（claimed 2026-12-08T04:53Z）

> **For agentic workers:** Execution uses **MindFS Kanban Tasks + Workflows** (4 sequential Milestone Tasks, each orchestrated by the interleaved `antigravity/gemini-4-neon` + `claude/sonnet` + `claude/haiku` workflow defined in §0 below). Every code task follows strict TDD (RED → GREEN → REFACTOR) and checkbox (`- [ ]`) tracking.

**Goal:** Turn MindFS into a transparent Meta-Harness where every managed harness (Claude Code, Codex, Antigravity/ACP) knows its runtime identity, accesses all MindFS capabilities (cross-node agent conversation, tasks, workflows, schedules, topology) through a single `mindfs` CLI backed by an authoritative local-daemon gateway + embedded Skills, and enforces 3-tier worker / 2-tier daily-agent governance.

**Architecture:** The `mindfs` CLI is a thin loopback client talking exclusively to `/local/api/agent/*` on the local MindFS daemon (authenticated via `X-MindFS-Local-CLI-Token` + `X-MindFS-Local: 1` + session-bound `X-MindFS-Caller-Token`). The local daemon resolves authoritative caller identity, enforces L0–L3 governance (including `RouterEventWorkerRequest` escalation to the Task Router and SQLite-backed `action_approvals` rendered inline in chat/task timelines), and routes requests locally, to the controller over HTTPS+CA, or to remote nodes via optional direct URL with mandatory `/relay/<node_name>/` fallback. Built-in Skills are embedded via Go `embed.FS` and materialized on daemon startup.

**Tech Stack:** Go 1.26.5 (`chi/v5`, SQLite WAL, `embed.FS`), React + TypeScript + Vite (`web/`), existing MindFS Kanban/Router/Relay/ControlProxy subsystems.

**Spec:** [docs/superpowers/specs/2026-12-06-meta-harness-cli-and-governance-design.md](../specs/2026-12-06-meta-harness-cli-and-governance-design.md)

## Global Constraints

- **Mandatory Worker Relay (Amendment #1):** Every `role=worker` node MUST have `enrollment.relay` enabled with relay name defaulting to `node.name` (`<controller>/relay/<node_name>`). Relay is mandatory; direct node `url` is optional (direct failure falls back to `relayUrl`). Any live worker lacking relay config (`pc-wsl`, `fn`, etc.) must be brought into compliance in M1.
- **Keep `G-I` (No API Auth):** Do not add login gates to existing `/api/*` or Web UI. L3 approval protection is a tool-surface + approval-endpoint guard (`POST /api/approvals/{id}/decide` rejects `X-MindFS-Caller-Token` / `X-MindFS-Local-CLI-Token` and checks same-origin browser headers).
- **Shared-Process Harnesses:** Codex (`codex-sdk`) and Antigravity (`acp`) share one OS process per agent. Never rely on process env for per-session identity (`session_key`, `task_id`, `role`, `caller_token`); inject per-session context via `DeveloperInstructions` (Claude/Codex, every open/resume) and initial/switch/post-compact prompt preamble (ACP), ≤12 lines.
- **Relay 30s Header Timeout:** `relayResponseHeaderTimeout = 30s` (`server/internal/api/relay.go:47`). Every long-poll wait endpoint (`turns/{id}/wait`, `approvals/{id}/wait`) MUST cap a single HTTP wait slice at `≤20s` and return `200 OK {status:"running"|"pending"}` for client looping.
- **Worker Control-Plane Isolation:** External `/api/*` on `worker` MUST keep returning 403 for control-plane prefixes. The local agent gateway lives strictly under `/local/api/agent/*` (blocked by `relay.go:74` on relay tunnels).
- **Entry Point & Assets:** Release CLI binary builds from `./cli/cmd` (not `server/cmd/mindfs-server`). Frontend assets are not embedded (`make build-web && make install`). Never run `sudo systemctl restart mindfs` as an agent (controller restart is user-only).
- **Fork Tracking:** Before committing each milestone, claim real `Scope: G-XX` IDs via `go run ./scripts/scope-id claim docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md`, register all modified/added files + targeted tests in `docs/upstream-customizations.yaml`, tag commits with `Scope: G-XX`, and pass `make check-upstream`.
- **Pinned Defaults:** `max_hop_depth` default `5` (max `10`); `--wait` default total timeout `5m` (max `30m`); `action_approvals` TTL `24h`; exit codes `0` ok / `1` runtime / `2` usage / `10` worker-warn-confirm / `11` escalated-to-router / `12` pending-approval / `13` rejected-or-failclosed-or-timeout.

## Review Focus

1. **Shared-process harness concurrency (Codex/ACP):** Two concurrent sessions (`chat` + `worker`) on the same OS process call `mindfs` CLI simultaneously with distinct `--caller-token`s → daemon resolves identities purely from `caller_token` with zero cross-session bleed. *(Pinned in Task 2 & Task 3)*
2. **Stale/restarted daemon `caller_token`:** Daemon restarts while a long-lived session resumes → old token gets explicit `401 caller_token_expired` (never silently downgraded or elevated), and next turn re-injects a fresh valid token. *(Pinned in Task 2 & Task 3)*
3. **Relay 30s timeout under slow cross-node `--wait`:** Remote agent turn takes >45s across `/relay/<node>/` → server caps each wait slice at `20s` returning `status:"running"`, CLI loops transparently without 30s timeout or duplicate message submission. *(Pinned in Task 7 & Task 8)*
4. **Worker token omission & task-session side-channel:** Worker drops `--caller-token` in a non-TTY subshell trying L3 delete → classified `headless` and fail-closed with exit `13`; any agent running `session send` targeting a task-bound session (`TaskID != ""`) → rejected with `409 target_is_task_session` directing caller to `mindfs task message`. *(Pinned in Task 6 & Task 9)*
5. **Cross-node approval CAS race & self-approval attempt:** Draft or target changes while an approval card is pending → approving fails cleanly with `409 precondition_failed` and marks card `failed` instead of overwriting; calling `POST /api/approvals/{id}/decide` with `X-MindFS-Caller-Token`, `X-MindFS-Local-CLI-Token`, or missing browser origin headers returns `403`. *(Pinned in Task 13 & Task 14)*

---

## §0. MindFS Task + Workflow Orchestration Blueprint

Execute this plan as **4 sequential MindFS Kanban Tasks** under project `root_id: "mindfs"`, each running the reusable project workflow `meta-harness-milestone-delivery` that interleaves:
- **Lead (`antigravity` / `gemini-4-neon`)**: milestone kickoff, interface locking, cross-module integration, security/Review-Focus audit, subtle bug fixes.
- **Core Executor (`claude` / `sonnet`)**: heavy Go backend, gateway/router/SQLite/React core implementation strictly TDD.
- **Surface Executor (`claude` / `haiku`)**: mechanical CLI subcommand wiring, embedded Markdown Skills, i18n keys, auxiliary unit tests, `upstream-customizations.yaml` & `docs/plans/README.md` prep.

### Reusable Project Workflow Definition (`workflow_id: "meta-harness-milestone-delivery"`, `root_id: "mindfs"`)

Validated against `ValidateWorkflowDefinitionForAuthoring` (`server/internal/kanban/workflow_validate.go`: DAG, valid node kinds, no terminal `human_gate`, 6 nodes ≤ 12):

```json
{
  "root_id": "mindfs",
  "nodes": [
    {
      "id": "lead_kickoff",
      "name": "Neon 主导：锁定接口与测试契约",
      "kind": "agent",
      "params": {
        "agent": "antigravity",
        "model": "gemini-4-neon",
        "writes_workspace": true,
        "session_reuse_policy": "per_node",
        "prompt": "Read docs/superpowers/specs/2026-12-06-meta-harness-cli-and-governance-design.md and docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md for the milestone stated in the task. 1) Run `go run ./scripts/scope-id claim docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md --count 1` if this milestone has no claimed Scope ID yet. 2) Verify baseline tests pass and inspect target files. 3) Output a concise execution handoff listing exact Scope ID, locked Go/TS interface signatures, and exact task split for Sonnet (core) and Haiku (surface)."
      }
    },
    {
      "id": "exec_core",
      "name": "Sonnet 执行：核心后端/前端 TDD 实现",
      "kind": "agent",
      "params": {
        "agent": "claude",
        "model": "sonnet",
        "writes_workspace": true,
        "session_reuse_policy": "per_node",
        "prompt": "Follow the milestone's Sonnet tasks in docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md and lead_kickoff's locked interfaces + Scope ID. Implement strictly TDD (write failing test -> verify FAIL -> minimal implementation -> verify PASS -> Conventional Commit with Scope: G-XX). Report all created/modified files, exported signatures, and exact test commands run."
      }
    },
    {
      "id": "exec_surface",
      "name": "Haiku 执行：CLI 接线、内置 Skill 与补充单测",
      "kind": "agent",
      "params": {
        "agent": "claude",
        "model": "haiku",
        "writes_workspace": true,
        "session_reuse_policy": "per_node",
        "prompt": "Follow the milestone's Haiku tasks in docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md consuming exec_core's exact exported signatures. Keep every change strictly TDD, run targeted tests, and commit with the milestone's Scope: G-XX. Do not change locked core signatures."
      }
    },
    {
      "id": "lead_review_fix",
      "name": "Neon 主导：架构复核、集成验证与修补",
      "kind": "agent",
      "params": {
        "agent": "antigravity",
        "model": "gemini-4-neon",
        "writes_workspace": true,
        "session_reuse_policy": "per_node",
        "prompt": "Audit all commits from exec_core and exec_surface against the spec and the Review Focus checklist in docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md. Fix any race condition, missing boundary test, or spec drift directly. Run full package tests (`go test ./...` for touched packages, `npm test` / `tsc` if web touched) and verify no uncommitted debug artifacts remain."
      }
    },
    {
      "id": "gate_milestone",
      "name": "里程碑人工验收门",
      "kind": "human_gate",
      "params": {
        "prompt": "请审阅本里程碑的测试证据、接口变更与 Review Focus 核验结果；批准后进入收尾建档与本地构建准备（不含本机 sudo 重启）。"
      }
    },
    {
      "id": "ship_prepare",
      "name": "Haiku 收尾：登记清单、构建与交接摘要",
      "kind": "agent",
      "params": {
        "agent": "claude",
        "model": "haiku",
        "writes_workspace": true,
        "session_reuse_policy": "per_node",
        "prompt": "Complete milestone housekeeping: 1) Fill in real entries and targeted test mappings in docs/upstream-customizations.yaml for the claimed Scope ID. 2) Update docs/plans/README.md status. 3) Run `make check-upstream` and `make build` (or `make build-web` if web changed) and verify green. 4) Commit housekeeping with Scope: G-XX. NEVER run `sudo systemctl restart mindfs`; report clear next steps for user restart / next milestone."
      }
    }
  ],
  "edges": [
    { "from": "lead_kickoff", "to": "exec_core" },
    { "from": "exec_core", "to": "exec_surface" },
    { "from": "exec_surface", "to": "lead_review_fix" },
    { "from": "lead_review_fix", "to": "gate_milestone" },
    { "from": "gate_milestone", "to": "ship_prepare" }
  ]
}
```

### 4 Kanban Tasks & Model Interleaving Map

| Kanban Task | Milestone | `lead_kickoff` (`agy/neon`) | `exec_core` (`claude/sonnet`) | `exec_surface` (`claude/haiku`) | `lead_review_fix` (`agy/neon`) |
|---|---|---|---|---|---|
| **KT-1** | **M1: 底座、全员 Worker Relay 与透明感知** | Claim Scope, lock gateway/caller/token interfaces, audit `pc-wsl`/`fn` relay configs | Task 1 (Worker relay baseline + `LocalStatus` + token meta), Task 2 (Local gateway + `CallerRegistry` + cross-node router), Task 3 (Claude/Codex/ACP thin injection) | Task 4 (`internal/agentskills` embed + 5 Skills + `whoami`/`status`/`node`/`root`/`skill` CLI) | Verify shared-process concurrency + stale token + live `pc-wsl`/`fn`/`pc` relay connectivity |
| **KT-2** | **M2: 跨节点 Agent 互相对话** | Claim Scope, lock `POST /api/sessions`, `sender` envelope & 20s wait contract | Task 5 (`POST /api/sessions` + `GET .../messages`), Task 6 (sender envelope + `hop_depth` + `409 target_is_task_session`), Task 7 (`turns/{id}/wait` 20s chunked wait) | Task 8 (`mindfs session ...` CLI + `--wait` loop + minimal frontend sender badge + skill refresh) | Verify slow >45s cross-node `--wait` over `/relay/<node>/` and anti-loop guard |
| **KT-3** | **M3: 任务/Workflow CLI 与三层治理** | Claim Scope, lock policy table, `RouterEventWorkerRequest` & `router_create_approval` | Task 9 (Governance engine + worker warn/confirm audit + unpublished-version rule), Task 10 (`RouterEventWorkerRequest` + fire-and-yield `escalate` + non-coordinate fallback + `router_create_approval`) | Task 11 (`mindfs task/workflow/schedule ...` CLI + skill refresh) | Task 12 (End-to-end Worker→Router escalation integration tests & live check) |
| **KT-4** | **M4: 统一审批账本与前端聊天流确认卡** | Claim Scope, lock `action_approvals` schema, CAS contract & WS event shape | Task 13 (`action_approvals` SQLite store + CAS + cross-node deferred executor), Task 14 (HTTP/WS decide guard + `aux_flags` + Feishu/WebPush alert hook), Task 15a (React `ActionApprovalCard`) | Task 15b (`mindfs approval ...` CLI + i18n keys + `mindfs-ops` skill refresh) | Task 16 (CAS race + self-approval 403 + `e2e/live/` cross-node verification + final gate) |

---

## File Structure Map

| Path | Action | Responsibility |
|---|---|---|
| `cli/cmd/relay.go` | Modify | Enforce worker relay default-on using `node.name`; reject worker `relay.enabled=false` |
| `server/app/local_admin.go` | Modify | Populate `LocalStatus.ControllerURL` from `ControlSync.PrimaryURL` or `Relay.PrimaryURL` |
| `server/app/local_cli_token.go` | Modify | Store `prefix` and `node_name` alongside `tokens` and `tls` per listen addr |
| `server/internal/agentgw/types.go` | Create | `CallerIdentity`, `CallerRole`, exit-code error types, action kinds, approval/escalation structs |
| `server/internal/agentgw/caller_registry.go` | Create | In-memory opaque `caller_token` registry, role derivation, non-TTY `headless` fallback |
| `server/internal/agentgw/router.go` | Create | Local/control-plane/remote-node router (direct optional, `relayUrl` mandatory fallback, `edge` ControlProxy delegation) |
| `server/internal/agentgw/policy.go` | Create | L0/L1/L2/L2-W/L3 governance policy evaluator + worker audit hook |
| `server/internal/agentgw/approvals_store.go` | Create | Per-account SQLite `action_approvals` ledger + CAS transitions + TTL expiry |
| `server/internal/agentgw/approvals_exec.go` | Create | Precondition capture/verification + local/remote deferred execution on approve |
| `server/internal/api/http_local_agent.go` | Create | `/local/api/agent/*` loopback-only gateway handlers + `X-MindFS-Local-CLI-Token` & `caller_token` auth |
| `server/internal/api/http_approvals.go` | Create | Browser-only `GET /api/approvals`, `POST /api/approvals/{id}/decide` (rejects agent/CLI tokens, same-origin check) |
| `server/internal/api/http_sessions_create.go` | Create | `POST /api/sessions` + `GET /api/sessions/{key}/messages` structured reader |
| `server/internal/api/http_session_message.go` | Modify | Accept `sender` envelope, enforce `hop_depth` limit & `409 target_is_task_session` |
| `server/internal/api/http_session_turn_wait.go` | Create | Relay-safe `GET /api/sessions/{key}/turns/{request_id}/wait` (≤20s slice cap) |
| `server/internal/session/types_exchange.go` | Modify | Optional `Sender *ExchangeSender` persisted on user exchange |
| `server/internal/api/usecase/session_runtime_ctx.go` | Create | ≤12-line `[MINDFS_RUNTIME]` builder + `CallerRegistry` wiring |
| `server/internal/api/usecase/session_send.go`, `session_prompt.go` | Modify | Inject runtime context on every Claude/Codex open/resume and ACP initial/switch/post-compact turns |
| `server/internal/agent/pool_open.go` | Modify | Inject node-level `MINDFS_*` env (plus Claude per-session `MINDFS_CALLER_TOKEN`) |
| `server/internal/kanban/workflow_publish.go` | Modify | Add `HasPublishedVersions(ctx, id)` so unpublished project drafts publish at L2 |
| `server/internal/kanban/router_event_types.go`, `router_coordinate*.go`, `router_tools_approval.go` | Modify/Create | `RouterEventWorkerRequest` (allows `RunID == ""`), `router_create_approval` tool, brief rendering |
| `internal/agentskills/` | Create | `embed.FS` for 5 focused Markdown skills + atomic startup materializer |
| `cli/cmd/agent_cli*.go` | Create | Thin loopback CLI client + subcommand tree (`whoami/status/node/root/session/task/workflow/schedule/approval/skill`) |
| `web/src/components/session/ActionApprovalCard.tsx`, `web/src/components/session/AgentSenderBadge.tsx` | Create | Inline approval confirmation card + agent-sender origin badge + WS wiring |

---

## Milestone 1: Relay Baseline, Local Agent Gateway, Thin Runtime Injection, Embedded Skills & Core CLI (KT-1)

### Task 1: Mandatory Worker Relay Baseline, `LocalStatus.ControllerURL` & Token Store Metadata `[Exec: claude/sonnet]`

**Files:**
- Modify: `cli/cmd/relay.go:45-115`
- Modify: `server/app/local_admin.go:52-72`
- Modify: `server/app/local_cli_token.go:19-76`
- Test: `cli/cmd/relay_test.go`, `server/app/local_admin_test.go`, `server/app/local_cli_token_test.go`

**Interfaces:**
- Consumes: `app.RelayOptions`, `app.StartOptions` (`server/app/server_options.go`)
- Produces:
  - `relayOptions(cfg startupConfig, nodeRole string, cs *app.ControlSyncOptions) (*app.RelayOptions, error)` — rejects `role=worker` when `enrollment.relay.enabled == false`; defaults `RelayOptions.Name` to `node.name` when `enrollment.relay.name` is empty
  - `app.LocalCLIEndpoint{Addr, Prefix, NodeName string; Token string; TLS bool}` + `app.EnsureLocalCLIEndpoint(addr, prefix, nodeName string, useTLS bool) (string, error)` + `app.ReadLocalCLIEndpoint(addr string) (app.LocalCLIEndpoint, error)` (keeps `EnsureLocalCLIToken`/`ReadLocalCLIToken` wrappers backward compatible)
  - `localAdmin.Status` returns `ControllerURL` from `opts.ControlSync.PrimaryURL` fallback `opts.Relay.PrimaryURL`

- [x] **Step 1: Write failing tests for worker relay enforcement, `LocalStatus.ControllerURL`, and token metadata**
  - `cli/cmd/relay_test.go`:
    - `TestRelayOptionsWorkerRejectsDisabledRelay`: `role="worker"` with `enrollment.relay.enabled=false` returns error containing `"worker requires relay"`.
    - `TestRelayOptionsWorkerDefaultsNameToNodeName`: `role="worker"` with `node.name="pc-wsl"` and empty `enrollment.relay.name` yields `opts.Name == "pc-wsl"` and `opts.Enabled == true`.
  - `server/app/local_admin_test.go`:
    - `TestLocalAdminStatusControllerURLFromWorkerRelay`: `newLocalAdmin` with `ControlSync: nil`, `Relay: &RelayOptions{Enabled: true, PrimaryURL: "https://home.xiaokubao.space/mindfs"}` returns `status.ControllerURL == "https://home.xiaokubao.space/mindfs"`.
  - `server/app/local_cli_token_test.go`:
    - `TestLocalCLIEndpointStoresPrefixAndNodeName`: `EnsureLocalCLIEndpoint("127.0.0.1:7331", "/mindfs", "home", false)` round-trips `Prefix == "/mindfs"`, `NodeName == "home"`, non-empty `Token`, and `ReadLocalCLIToken` still returns the same token.

- [x] **Step 2: Run tests to verify failure** *(Observed: disabled worker relay returned `<nil>`/`nil`; implicit relay returned `<nil>`; `server/app` failed to compile on undefined `EnsureLocalCLIEndpoint`/`ReadLocalCLIEndpoint`.)*
  Run: `go test ./cli/cmd -run 'TestRelayOptionsWorker' -v && go test ./server/app -run 'TestLocalAdminStatusControllerURLFromWorkerRelay|TestLocalCLIEndpointStoresPrefixAndNodeName' -v`
  Expected: FAIL (missing error on disabled worker relay, empty `ControllerURL`, undefined `EnsureLocalCLIEndpoint`).

- [x] **Step 3: Implement worker relay validation, `LocalStatus.ControllerURL` fallback, and endpoint metadata**
  - `cli/cmd/relay.go`: in `relayOptions`, when `role == "worker"` and `cfg.Enrollment != nil && cfg.Enrollment.Relay != nil && cfg.Enrollment.Relay.Enabled != nil && !*cfg.Enrollment.Relay.Enabled`, return `errors.New("worker requires relay enabled (direct URL is optional)")`; when `role == "worker"` and `cfg.Enrollment != nil && cfg.Enrollment.ControllerURL != nil && cfg.Enrollment.Relay == nil`, treat relay as implicitly enabled using `node.name` and default `<token_dir>/relay.token` if present.
  - `server/app/local_admin.go`: fall back `controllerURL` to `strings.TrimSpace(opts.Relay.PrimaryURL)` when `ControlSync` has none.
  - `server/app/local_cli_token.go`: extend `localCLITokenStore` with `Prefixes map[string]string` and `NodeNames map[string]string` (omitted when empty for legacy compatibility) + wire `EnsureLocalCLIEndpoint` in `server/app/server.go`.

- [x] **Step 4: Audit live worker configs (`pc-wsl`, `fn`, `pc`) for node-name relay compliance** *(Verified in `lead_kickoff`, Scope `G-WI`: active `~/.config/mindfs/profiles/default/config.json` on `pc-wsl` & `fn` both have `enrollment.relay.enabled=true` with node names `pc-wsl` / `fn`, and `/mindfs/relay/{pc-wsl,fn,pc}/health` all return `200 OK`; no live patching required.)*
  - Verify `GET /mindfs/api/nodes` + `ssh wsl` / `ssh fn` config files have `enrollment.relay` enabled with relay names `pc-wsl` and `fn`; if any worker lacks relay enrollment or uses non-node-name relay, generate enrollment token and patch its config (user approval if any disruptive restart is needed on controller; `wsl`/`fn` user units may be restarted per `AGENTS.md`).

- [x] **Step 5: Run tests to verify pass and commit** *(PASS: `go test ./cli/cmd ./server/app -run 'TestRelay|TestLocalAdmin|TestLocalCLI'`; commit `feat(relay): 强制 worker 默认启用节点名 relay 并补全本地端点元数据`.)*
  Run: `go test ./cli/cmd ./server/app -v -run 'TestRelay|TestLocalAdmin|TestLocalCLI'`
  Expected: PASS.
  Commit: `git commit -m "feat(relay): 强制 worker 默认启用节点名 relay 并补全本地端点元数据\n\nScope: <G-XX>"`

---

### Task 2: Local Daemon Agent Gateway (`/local/api/agent/*`), `CallerRegistry` & Cross-Node Router `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/agentgw/types.go`
- Create: `server/internal/agentgw/caller_registry.go`
- Create: `server/internal/agentgw/router.go`
- Create: `server/internal/api/http_local_agent.go`
- Modify: `server/internal/api/http_local.go:130-140`
- Modify: `server/app/server.go` (wire `AgentGateway` onto `workspaces` / `HTTPHandler`)
- Test: `server/internal/agentgw/caller_registry_test.go`, `server/internal/agentgw/router_test.go`, `server/internal/api/http_local_agent_test.go`

**Interfaces:**
- Consumes: `api.HTTPHandler.localGuard`, `api.HTTPHandler.isLocalCLIRequest`, `api.ControlProxy` (`server/internal/api/controlproxy.go`), `nodes.Store`
- Produces:
  - `agentgw.CallerRole` constants: `RoleChat = "chat"`, `RoleWorker = "worker"`, `RoleSchedule = "schedule"`, `RoleHeadless = "headless"`, `RoleOperatorTTY = "operator_tty"`
  - `agentgw.CallerIdentity{UserID, NodeName, RootID, SessionKey, TaskID, WorkflowRunID, NodeRunID string; Role CallerRole}`
  - `(*agentgw.CallerRegistry).Issue(id CallerIdentity) (token string)` / `Resolve(token string) (CallerIdentity, bool)` / `RevokeSession(sessionKey string)` / `DeriveRole(taskID string, scheduled bool) CallerRole`
  - `(*agentgw.Router).DoControlPlane(ctx, userID, method, path, body)` / `DoNode(ctx, userID, targetNode, method, path, body)` — on remote node: tries optional direct `url` if non-empty, automatically falls back to mandatory `relayUrl` (`<controller>/relay/<name>`); on `edge`, delegates control-plane calls through existing `ControlProxy` semantics (offline local replica / 409 when frozen; 503 for relay when offline)
  - Loopback endpoints under `/local/api/agent`: `GET /whoami`, `GET /status`, `GET /nodes`, `GET /roots`, `POST /roots`, `DELETE /roots`, plus generic action dispatch seam for Tasks 5–14

- [x] **Step 1: Write failing unit + HTTP tests (including Review Focus #1 and #2)**
  - `caller_registry_test.go`:
    - `TestCallerRegistryConcurrentIsolation`: issue tokens for concurrent `chat` (`sess-a`) and `worker` (`sess-b`, `task_1`) sessions; resolve from 16 goroutines; assert zero identity bleed. *(Review Focus #1)*
    - `TestCallerRegistryExpiredAfterRestart`: fresh `NewCallerRegistry()` rejects a token issued by an earlier registry instance (`ok == false` → HTTP `401 caller_token_expired`). *(Review Focus #2)*
    - `TestDeriveRoleDirectTaskIsWorker`: `DeriveRole("task_123", false) == RoleWorker`; `DeriveRole("", false) == RoleChat`; `DeriveRole("", true) == RoleSchedule`.
  - `router_test.go`:
    - `TestRouterRemoteNodeFallsBackToRelay`: node has unreachable direct `url` and live `relayUrl` → `DoNode` succeeds via `relayUrl`.
    - `TestRouterRemoteNodeRelayOnly`: node has empty `url` and live `relayUrl` → `DoNode` routes directly via `relayUrl`.
    - `TestRouterEdgeOfflineControlPlaneDegradesAndRelay503`: `edge` offline returns local replica for control-plane read and `503` for remote relay call.
  - `http_local_agent_test.go`:
    - `TestLocalAgentGatewayRequiresLoopbackAndCLIToken`: missing `X-MindFS-Local-CLI-Token` → `403`; stale `X-MindFS-Caller-Token` → `401 caller_token_expired`; valid token → `GET /local/api/agent/whoami` returns exact `CallerIdentity`.
    - `TestLocalAgentGatewayBlockedOverRelay`: `/relay/edge1/local/api/agent/whoami` returns `404` via `NewRelayHandler`.

- [x] **Step 2: Run tests to verify failure** *(Observed: `agentgw` package had no non-test files; `api` failed to compile on the missing `CallerRegistry`/gateway symbols.)*
  Run: `go test ./server/internal/agentgw/... ./server/internal/api -run 'TestLocalAgentGateway' -v`
  Expected: FAIL (package/files do not exist).

- [x] **Step 3: Implement `agentgw` types, `CallerRegistry`, `Router`, and `/local/api/agent/*` handlers**
  - `CallerRegistry` uses `crypto/rand` 24-byte base64url tokens guarded by `sync.RWMutex`, indexed by token and `sessionKey` for O(1) revoke on session close.
  - `Router` builds its outbound HTTPS client using the exact TLS + optional `CAFile` helper extracted from `controlproxy.go` (no `InsecureSkipVerify` on controller links), resolves controller URL from `ControlSync.PrimaryURL` or `Relay.PrimaryURL`, caches `/api/nodes` with short TTL (10s) and refreshes on miss.
  - `http_local_agent.go` registers `/local/api/agent` inside `registerLocalRoutes`; requires `localGuard` + constant-time `X-MindFS-Local-CLI-Token` check (on both GET and POST); distinguishes absent `X-MindFS-Caller-Token` (maps to `RoleHeadless` unless `X-MindFS-CLI-TTY: 1` from interactive CLI) from invalid/expired token (`401 caller_token_expired`).

- [x] **Step 4: Run tests to verify pass and commit** *(PASS: `go test ./server/internal/agentgw/... ./server/internal/api -run 'TestLocalAgentGateway|TestRelay'`; commit `feat(agentgw): 新增本机 Agent 回环网关、调用者令牌注册表与跨节点路由器`.)*
  Run: `go test ./server/internal/agentgw/... ./server/internal/api -run 'TestLocalAgentGateway|TestRelay' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(agentgw): 新增本机 Agent 回环网关、调用者令牌注册表与跨节点路由器\n\nScope: <G-XX>"`

---

### Task 3: Thin Runtime Context Injection Across Claude, Codex & Antigravity (ACP) `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/api/usecase/session_runtime_ctx.go`
- Modify: `server/internal/api/usecase/session_send.go:139-175`
- Modify: `server/internal/api/usecase/session_prompt.go:14-66`
- Modify: `server/internal/agent/pool_open.go:245-385`
- Test: `server/internal/api/usecase/session_runtime_ctx_test.go`, `server/internal/agent/pool_open_test.go`

**Interfaces:**
- Consumes: `agentgw.CallerRegistry`, `agentgw.CallerIdentity`, `agentgw.DeriveRole`
- Produces:
  - `usecase.RuntimeContextConfig{NodeName, LoopbackAddr, CLIPath, SkillsDir string; Registry *agentgw.CallerRegistry}`
  - `usecase.BuildRuntimePreamble(id agentgw.CallerIdentity, callerToken, skillsDir string) string` (pinned ≤12 lines, contains `[MINDFS_RUNTIME]`, never hardcodes HTTP routes)
  - `pool.SetManagedEnv(env map[string]string)` — injects node-level `MINDFS_MANAGED=1`, `MINDFS_NODE`, `MINDFS_ADDR`, `MINDFS_CLI`, `MINDFS_SKILLS_DIR` into Claude/Codex/ACP child processes; injects `MINDFS_CALLER_TOKEN` only into Claude per-session processes (never shared Codex/ACP processes)

- [x] **Step 1: Write failing tests (including Review Focus #1 and #2)**
  - `session_runtime_ctx_test.go`:
    - `TestBuildRuntimePreambleLineLimitAndRoleRules`: output has `<= 12` non-empty lines, includes `node=`, `role=`, `root_id=`, `session_key=`, `--caller-token`, `mindfs skill list`, and distinct `chat` vs `worker` rules; contains zero `/api/` strings.
    - `TestClaudeAndCodexInjectRuntimeContextOnResume`: when `isInitial == false` (resume turn) on Claude or Codex, `DeveloperInstructions` still includes `[MINDFS_RUNTIME]` with a valid token registered in `CallerRegistry` (so daemon restart re-issues a fresh token). *(Review Focus #2)*
    - `TestACPInjectsRuntimeContextOnInitialSwitchAndPostCompact`: on ACP (where `SupportsDeveloperInstructions == false`), `BuildPrompt` includes `[MINDFS_RUNTIME]` on `IsInitial`, on agent-switch (`linesToRead > 0`), and when `JustCompacted == true`.
    - `TestRouterSessionDoesNotReceiveUserRuntimePreamble`: `session.TypeRouter` keeps its own `RouterDeveloperInstructions()` untouched.
  - `pool_open_test.go`:
    - `TestPoolOpenInjectsNodeEnvWithoutLeakingCallerTokenToSharedProcesses`: Claude env includes `MINDFS_MANAGED=1` + `MINDFS_CALLER_TOKEN`; Codex & ACP env include `MINDFS_MANAGED=1`, `MINDFS_NODE`, `MINDFS_ADDR`, `MINDFS_CLI`, `MINDFS_SKILLS_DIR` and NEVER set `MINDFS_CALLER_TOKEN`. *(Review Focus #1)*

- [x] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/api/usecase -run 'TestBuildRuntimePreamble|TestClaudeAndCodexInject|TestACPInjects|TestRouterSessionDoesNot' -v && go test ./server/internal/agent -run 'TestPoolOpenInjectsNodeEnv' -v`
  Expected: FAIL.
  Result: usecase failed to build on `RuntimeContextConfig`/`BuildRuntimePreamble`/`UserAgentDeveloperInstructions`/`RuntimeInUserPrompt`/`JustCompacted`; agent package failed on `SetManagedEnv`/`runtimeChildEnv`. Both RED for the expected missing API.

- [x] **Step 3: Implement runtime context builder, session-lifecycle injection, and process env wiring**
  - Replace the ad-hoc `MindFS context: root_id=...` tail in `session_prompt.go:26-34` with `BuildRuntimePreamble` (for ACP initial/switch/post-compact) and combine `replyTips + "\n\n" + runtimePreamble` in `session_send.go:150-153` for **every** Claude/Codex open/resume (removing the `isInitial`-only restriction on `DeveloperInstructions`).
  - Wire `Registry.Issue(...)` on turn start (reusing existing live token for the session if still valid in registry, re-issuing automatically after daemon restart) and `Registry.RevokeSession(key)` on session close/delete.
  - Notes: token reuse is `CallerRegistry.TokenForSession` + `callerTokenFor`; `RuntimeContextConfig` reaches every ad-hoc `usecase.Service{Registry: AppContext}` through the optional `RuntimeContext()` provider, so no call site changed. Node env is set on the process-wide pool in `workspace_runtime.go`; `CallerToken` travels on `agenttypes.OpenSessionInput` and the pool only emits `MINDFS_CALLER_TOKEN` for `ProtocolClaudeSDK`.

- [x] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/api/usecase ./server/internal/agent -v -run 'TestBuildRuntimePreamble|TestClaudeAndCodex|TestACP|TestPoolOpenInjectsNodeEnv|TestBuildPrompt'`
  Expected: PASS.
  Commit: `git commit -m "feat(runtime): 为 Claude/Codex/ACP 注入极薄会话级 MindFS 运行时上下文与令牌\n\nScope: <G-XX>"`
  Result: PASS (plus `TestRouterSessionDoesNotReceiveUserRuntimePreamble`, `TestBuildPromptDoesNotRecommendRemovedTaskFeatures`); committed as `feat(runtime): ...` with `Scope: G-WI`.

---

### Task 4: Embedded Built-in Skill Suite & Core CLI Subcommands (`whoami`/`status`/`node`/`root`/`skill`) `[Exec: claude/haiku]`

**Files:**
- Create: `internal/agentskills/embed.go`
- Create: `internal/agentskills/skills/mindfs-core.md`
- Create: `internal/agentskills/skills/mindfs-sessions.md`
- Create: `internal/agentskills/skills/mindfs-tasks.md`
- Create: `internal/agentskills/skills/mindfs-workflows.md`
- Create: `internal/agentskills/skills/mindfs-ops.md`
- Create: `cli/cmd/agent_cli.go` (shared loopback HTTP client, `--node`/`--root`/`--user`/`--json`/`--caller-token`/`--addr`, exit code mapping)
- Create: `cli/cmd/agent_cli_core.go` (`whoami`, `status`, `node`, `root`, `skill`)
- Modify: `cli/cmd/mindfs_entry.go:15-78` (dispatch subcommands while keeping existing flags & `<rootid> -task <n>` 100% compatible)
- Modify: `server/app/server.go` (call `agentskills.Materialize` on startup)
- Test: `internal/agentskills/embed_test.go`, `cli/cmd/agent_cli_test.go`

**Interfaces:**
- Consumes: `app.ReadLocalCLIEndpoint`, `/local/api/agent/{whoami,status,nodes,roots}`
- Produces:
  - `agentskills.List() []SkillMeta`, `agentskills.Get(name string) (string, error)`, `agentskills.Materialize(dataDir, version string) (string, error)` (atomic stamp file `.version`, overwrites only when version changes), `agentskills.SyncToHarnessDirs(skillsDir string, targets []string) ([]string, error)`
  - `cli/cmd/agent_cli.go`: `type agentCLIClient struct` with `Do(ctx, method, path, body, out) (exitCode int, err error)` and `printCLIOutput(stdout, isTTY, data, tableFn)` reused by Tasks 8, 11, 15b

- [x] **Step 1: Write failing tests for embedded skills and core CLI subcommands**
  - `embed_test.go`:
    - `TestEmbeddedSkillsAllPresentAndBounded`: all 5 skills load cleanly, each ≤120 lines, frontmatter has `name` and `description`, zero hardcoded `127.0.0.1` or raw `/api/` curl examples.
    - `TestMaterializeWritesAndUpdatesOnVersionChange`: materializes 5 files + `.version`; skips rewrite on same version; overwrites on bumped version.
  - `agent_cli_test.go`:
    - `TestCoreSubcommandsDispatchWithoutBreakingLegacyFlags`: `mindfs whoami`, `mindfs skill list`, `mindfs skill show mindfs-core`, `mindfs node list`, `mindfs root list` route to `runAgentCLICommand`; legacy `mindfs <rootid> -task 12` and `mindfs profile status` remain unhandled by agent CLI and keep working.
    - `TestCLIExitCodeMapping`: HTTP `401` → exit `1` with expiry hint; gateway `action_status="warn_confirm"` → exit `10`; `"escalated"` → exit `11`; `"pending_approval"` → exit `12`; `"rejected"|"fail_closed"|"timeout"` → exit `13`.

- [x] **Step 2: Run tests to verify failure**
  Run: `go test ./internal/agentskills/... ./cli/cmd -run 'TestEmbeddedSkills|TestMaterialize|TestCoreSubcommands|TestCLIExitCode' -v`
  Expected: FAIL.

- [x] **Step 3: Implement embedded skills package, startup materialization, shared CLI client, and core subcommands**
  - Keep every skill Markdown file concise (≤120 lines), task-focused, citing `mindfs` CLI commands and exit codes only.
  - `agent_cli.go` auto-discovers loopback base URL from `MINDFS_ADDR` → `ReadLocalCLIEndpoint("")`, attaches `X-MindFS-Local-CLI-Token`, `X-MindFS-Local: 1`, `X-MindFS-Caller-Token` (from `--caller-token` or `MINDFS_CALLER_TOKEN`), and `X-MindFS-CLI-TTY: 1` when both stdin & stdout are TTYs; read-only `status`/`node list` honor `--addr` fallback when local daemon is stopped.

- [x] **Step 4: Run full M1 tests and commit**
  Run: `go test ./internal/agentskills/... ./server/internal/agentgw/... ./server/internal/api/... ./server/app/... ./cli/cmd/...`
  Expected: PASS.
  Commit: `git commit -m "feat(cli): 新增二进制内嵌 Skill 套件与核心 Meta-Harness CLI 子命令\n\nScope: <G-XX>"`
  Result: PASS；提交 `29fac676`，`Scope: G-WI`。

### M1 收尾记录（2026-12-07，Scope: G-WI）

- 分支 `task-160` 上 M1 共 6 个提交：`b4ae8cce`（relay 基线）、`891348ec`（agentgw）、`3cb90463`（运行时注入）、`e155a3a9`（G-QL 锚点迁移 + G-WI 补登）、`29fac676`（内嵌 Skill + 核心 CLI）、`6ae82b25`（Review Focus #1/#2 修复与集成测试）。
- 验证：`go test ./internal/agentskills/... ./server/internal/agentgw/... ./server/internal/api/... ./server/app/... ./cli/cmd/...` 全绿；`make check-upstream` 通过（534 组 / 3330 个 delta 文件）；`go run ./scripts/scope-id check` 通过；`make build` 通过。M1 未改 `web/`，故无需 `build-web` 单独验证。
- 登记：G-WI 补齐 `boundary`，并为 35 个改动文件、15 个针对性测试与 56 条锚点做逐条对账（锚点全部避开缩进/对齐空格，防止 gofmt 改动造成假红）。
- 未做：未 push、未部署、未重启任何节点。本机 `sudo systemctl restart mindfs` 仍只由用户执行；WSL / fn 的 user 单元与 pc 的计划任务可在部署时由 Agent 重启。

---

## Milestone 2: Cross-Node Agent-to-Agent Conversation (KT-2)

### Task 5: `POST /api/sessions` & Structured `GET /api/sessions/{key}/messages` `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/api/http_sessions_create.go`
- Modify: `server/internal/api/http_routes.go:110-122`
- Modify: `server/internal/api/http_local_agent.go` (route session list/get/read/create/fork/compact/archive/repoint/diagnose)
- Test: `server/internal/api/http_sessions_create_test.go`

**Interfaces:**
- Consumes: `usecase.Service.CreateSession`, `session.Manager.GetWindow` / blocks reader, `agentgw.Router`
- Produces:
  - `POST /api/sessions` (`{ root_id, agent, model?, mode?, effort?, name?, worktree_mode?, branch? }` → `201 Created { session_key, root_id, name, agent, model }`, broadcasts `session.created`)
  - `GET /api/sessions/{key}/messages?root=<id>&tail=10&max_chars=16000` → `200 OK { root_id, session_key, total_exchanges, truncated, messages: [{ seq, role, agent, sender?, text, timestamp }] }`

- [ ] **Step 1: Write failing tests**
  - `TestHTTPSessionCreateCreatesAndBroadcasts`: `POST /api/sessions` creates a persisted `TypeChat` session, returns `201` with non-empty `session_key`, and emits `session.created` WS event; missing `root_id` or unknown `agent` returns `400`.
  - `TestHTTPSessionMessagesTailAndCharCap`: session with 20 exchanges queried with `tail=5&max_chars=500` returns at most 5 messages, total text ≤500 chars with `truncated: true`, and preserves `sender` metadata.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/api -run 'TestHTTPSessionCreate|TestHTTPSessionMessages' -v`
  Expected: FAIL (404).

- [ ] **Step 3: Implement endpoints and gateway pass-through**
  - Delegate session creation directly to `usecase.Service.CreateSession` (same path as `ws_session_message.go:89`), plus optional worktree creation when `worktree_mode != ""`.
  - Assemble structured message text from MindFS's authoritative block stream (never reading `LegacyContent` except via existing window backfill).

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/api -run 'TestHTTPSessionCreate|TestHTTPSessionMessages' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(session): 新增 POST /api/sessions 与结构化消息读取端点\n\nScope: <G-XX>"`

---

### Task 6: Sender Attribution, Anti-Loop `hop_depth` & Task-Session Guard (`409`) `[Exec: claude/sonnet]`

**Files:**
- Modify: `server/internal/session/types_exchange.go:23-66`
- Modify: `server/internal/api/http_session_message.go:15-82`
- Modify: `server/internal/api/ws_session_message.go` (propagate `Sender` through `sessionMessageJob` → `usecase.SendMessageInput`)
- Modify: `server/internal/api/usecase/session_send.go`, `session_prompt.go` (persist `Sender` on user exchange; prepend `[AGENT_MESSAGE from=...]` to prompt; track active turn `hop_depth` on `CallerRegistry`)
- Test: `server/internal/api/http_session_message_sender_test.go`

**Interfaces:**
- Consumes: `agentgw.CallerRegistry`
- Produces:
  - `session.ExchangeSender{FromNode, FromRootID, FromSessionKey, FromAgent, FromRole, FromTaskID string; HopDepth int; ReplyMode string}`
  - `POST /api/sessions/{key}/messages` accepts optional `sender *session.ExchangeSender`; returns `409 Conflict` with `code="target_is_task_session"` if `sender != nil && target.TaskID != ""`, and `409 Conflict` with `code="loop_limit_exceeded"` if `sender.HopDepth > maxHopDepth` (default `5`, max `10`); response includes `turn_seq` and `hop_depth`

- [ ] **Step 1: Write failing tests (including Review Focus #4)**
  - `TestSessionMessageRejectsTaskSessionFromAgent`: `POST /api/sessions/{taskSessKey}/messages` with non-nil `sender` returns `409` JSON containing `target_is_task_session` and hint `"mindfs task message"`; human UI message (nil `sender`) keeps existing behavior. *(Review Focus #4)*
  - `TestSessionMessageEnforcesHopDepthLimit`: `sender.hop_depth == 5` succeeds (`202`); `sender.hop_depth == 6` fails with `409 loop_limit_exceeded`.
  - `TestSessionMessagePersistsSenderAndPrefixesPrompt`: persisted user exchange has exact `Sender` struct; prompt sent to target agent begins with `[AGENT_MESSAGE from=home/sess-1 (agent=antigravity, role=chat)]`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/api -run 'TestSessionMessage(RejectsTaskSession|EnforcesHopDepth|PersistsSender)' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement `ExchangeSender`, guards, hop tracking, and prompt prefix**
  - When a session handles a turn whose incoming `Sender` has `HopDepth = k`, bind `InboundHopDepth = k` on its `CallerIdentity` for the duration of that turn so outbound `session send` calls via `/local/api/agent/*` automatically stamp `hop_depth = k + 1` (preventing models from resetting hop count).

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/session/... ./server/internal/api/... -run 'TestSessionMessage|TestExchange'`
  Expected: PASS.
  Commit: `git commit -m "feat(session): 支持跨会话消息来源信封、防环跳数与任务会话隔离护栏\n\nScope: <G-XX>"`

---

### Task 7: Relay-Safe 20s Chunked Turn Wait `GET /api/sessions/{key}/turns/{request_id}/wait` `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/api/http_session_turn_wait.go`
- Modify: `server/internal/api/stream_hub.go` (expose lightweight turn-completion waiter keyed by `(rootID, sessionKey, requestID)`)
- Modify: `server/internal/api/http_routes.go`
- Test: `server/internal/api/http_session_turn_wait_test.go`

**Interfaces:**
- Consumes: `SessionStreamHub`, `session.Manager`
- Produces:
  - `GET /api/sessions/{key}/turns/{request_id}/wait?root=<id>&timeout=<dur>` — clamps `timeout` to `[1s, 20s]` (never approaching `relayResponseHeaderTimeout = 30s`); returns `200 OK { status: "queued"|"running"|"completed"|"failed"|"cancelled"|"awaiting_user", reply_text?, exchange_seq?, question_summary?, error?, elapsed_ms }`

- [ ] **Step 1: Write failing tests (including Review Focus #3)**
  - `TestTurnWaitClampsSliceTo20SecondsAndReturnsRunning`: requesting `timeout=120s` on a running turn with mocked clock/wait cap returns `200 OK {status:"running"}` within the clamped slice (never hanging >20s). *(Review Focus #3)*
  - `TestTurnWaitReturnsReplyTextImmediatelyOnCompletion`: completing the turn after 50ms wakes waiter immediately with `status:"completed"`, exact `reply_text`, and `exchange_seq`.
  - `TestTurnWaitReturnsAwaitingUserOnAskUser`: emitting an awaiting `ask_user` event on the target session wakes waiter with `status:"awaiting_user"` and `question_summary`.
  - `TestTurnWaitOverRelaySurvivesMultiSliceWait`: end-to-end test routing through `NewRelayHandler` where target turn finishes after two wait slices succeeds with zero 30s timeout and zero duplicate messages. *(Review Focus #3)*

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/api -run 'TestTurnWait' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement turn waiter registry and HTTP handler**
  - Track recent turn outcomes (ring/TTL map, e.g., 30m retention) by `request_id` so a waiter arriving *after* a fast turn already finished still immediately receives `completed` + `reply_text` instead of hanging until timeout.

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/api -run 'TestTurnWait' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(session): 新增适配 relay 30s 限制的 20s 分片回合等答接口\n\nScope: <G-XX>"`

---

### Task 8: `mindfs session ...` CLI Subcommands & Frontend Agent-Sender Badge `[Exec: claude/haiku]`

**Files:**
- Create: `cli/cmd/agent_cli_session.go`
- Modify: `cli/cmd/agent_cli.go` (register `session` domain)
- Modify: `internal/agentskills/skills/mindfs-sessions.md` (pin exact `session` subcommand usage & exit codes)
- Create: `web/src/components/session/AgentSenderBadge.tsx`
- Modify: `web/src/shared/sessionTypes.ts`, `web/src/components/session/SessionViewerTimeline.tsx` (render subtle `来自 <node>/<session>` badge when `exchange.sender` is present)
- Test: `cli/cmd/agent_cli_session_test.go`, `web/tests/agent-sender-badge.test.mjs`

**Interfaces:**
- Consumes: `agentCLIClient`, `/local/api/agent/sessions/*`, `session.ExchangeSender`
- Produces:
  - CLI commands: `mindfs session list|get|read|create|send|fork|compact|archive|delete|repoint|diagnose`
  - `mindfs session send <key> <message> [--node N] [--root R] [--wait] [--timeout 5m]` — loops 20s wait slices until terminal or `--timeout` (exit `13` on timeout or `awaiting_user`)

- [ ] **Step 1: Write failing CLI and frontend tests**
  - `agent_cli_session_test.go`:
    - `TestCLISessionSendAsyncAndWaitMultiSlice`: async send exits `0` with `request_id`; `--wait` loops across two `status:"running"` responses and exits `0` with `reply_text` on third `status:"completed"`; `awaiting_user` exits `13` printing `question_summary`. *(Review Focus #3)*
    - `TestCLISessionSendTaskTargetPrintsRedirectHint`: `409 target_is_task_session` exits `1` and stderr directs to `mindfs task message`.
  - `web/tests/agent-sender-badge.test.mjs`:
    - renders `"来自 home / sess-1"` (and agent name) when `sender` is populated; renders nothing for normal human turns.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./cli/cmd -run 'TestCLISession' -v && node --test web/tests/agent-sender-badge.test.mjs`
  Expected: FAIL.

- [ ] **Step 3: Implement `agent_cli_session.go`, `AgentSenderBadge.tsx`, and timeline integration**
  - Respect `--timeout` cap of `30m` (default `5m`) on `--wait` loop and honor `SIGINT`/`SIGTERM` cleanly.

- [ ] **Step 4: Run tests + frontend typecheck and commit**
  Run: `go test ./cli/cmd -run 'TestCLISession' -v && (cd web && npx tsc --noEmit) && node --test web/tests/agent-sender-badge.test.mjs`
  Expected: PASS.
  Commit: `git commit -m "feat(cli,web): 新增跨节点 session CLI 子命令与前端 Agent 来源标签\n\nScope: <G-XX>"`

### M2 实施记录

- **2026-12-07（`lead_kickoff`，Scope: `G-WN`）**：确认 `task-161` 与 `main`（`b0792faf`，已合入 M1）齐平并沿用 `G-WN`；完成相关 Go/Web 基线核验（全包通过，另记录 `usecase` 既有 `TestSendMessageRecordsRouterStepsFromRealAgentCallback` 握手卡顿），并将 Task 5–8 锁定接口与 `exec_core`/`exec_surface` 拆分写入 `docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance-m2-interfaces.md`。
- **2026-12-07（`exec_core` + `exec_surface`，Scope: `G-WN`）**：完成 Task 5–8（提交 `8ac27e61`、`94502cdf`、`4927f508`、`8bc49291`、`08d95fc6`、`46e5b8e3`）。

### M2 复核记录（2026-12-07，antigravity/gemini-4-neon，Scope: G-WN）

审计范围：`b0792faf..46e5b8e3` 全部 M2 提交（`exec_core` 5 笔 + `exec_surface` 1 笔），并复核与 M1 共享进程/ACP 令牌机制的衔接。

- **通过项**：
  1. **Review Focus #1（共享进程不串号、重启后 ACP 令牌补注）**：Codex/ACP 共享进程仅注节点级 env、绝不写 `MINDFS_CALLER_TOKEN`；并发 `chat`/`worker` 令牌解析与每会话 `inboundHop` 均按 `CallerRegistry` 互斥隔离零串号；重启后旧令牌严格返回 `401 caller_token_expired`（不被 `X-MindFS-CLI-TTY` 静默提权），续跑 ACP 回合通过 `RuntimeTokenRefreshed` 重新注入新令牌。
  2. **Review Focus #2（task-bound 会话 `409 target_is_task_session`、20s 分片等待不阻塞连接）**：Agent 通道带 `sender` 命中 `TaskID != ""` 会话时返 `409 target_is_task_session` + `mindfs task message` 指引，人类 UI（nil `sender`）不受阻；防环 `hop_depth` 默认上限 5（最大 10）且由网关按 `inboundHop+1` 权威盖章；`GET /api/sessions/{key}/turns/{request_id}/wait` 单片夹紧 `[1s, 20s]`，经 `NewRelayHandler` 多片等答不触发 30s 头超时，快回合命中 30m 终态留存，不阻塞 WS 单读循环；前端 `AgentSenderBadge` 与实时 WS / timeline 透传通过类型检查、单测与架构规则门禁；全仓 `.go` 满足 500 行硬线。
- **修复项（均严格 TDD，提交 `Scope: G-WN`）**：
  1. **`ab4614c9`（运行时身份与 ACP 重启补注）**：① `ensureAgentSession` 不再对不支持 `DeveloperInstructions` 的 ACP 预签发令牌，修复重启后首次打开失败导致重试误判「已有活令牌」而跳过 `[MINDFS_RUNTIME]` 补注的隐患；② `runtimeCallerIdentity` 写入 `Agent` 字段，避免网关盖章 `from_agent` 恒空；③ 新增 `CallerRegistry.ReplaceSessionToken` 在切换 agent 时原子撤销旧令牌并保留 `inboundHop`，消除 map 随机遍历导致旧令牌残留。
  2. **`94eed311`（分片等答生命周期与网关契约）**：① `MarkTurnAwaitingUser` 改为仅唤醒 `running` 回合，修复前序回合 `ask_user` 把同会话排队中 `queued` 回合误结死的问题；② `SendMessage` 入口即 defer `OnComplete`、`runSessionMessage` panic 恢复补调 `FinishTurn`、未排队回合立即标 `running`，杜绝早退/panic 导致 `WaitTurn` 挂死；③ 网关 `/local/api/agent/sessions/*` 补齐 wait `timeout<=20s` 转发前夹紧、本机默认 `identity.RootID`、`NodeID` 判本机、`/diagnose` 别名与尾斜杠归一化（防 `/messages/` 绕过 `sender` 盖章）；④ `handleSessionTurnWait` 缺 `root` 或非法 `timeout` 返 `400`。
  3. **`e89f0712`（`mindfs session` CLI）**：① `sessionSend` 把子命令级 `--node` 透传给 `waitSessionTurn`（原丢 `--node` 致跨节点 `--wait` 误打本机 404）；② `waitSessionTurn` 优先读取服务端 `TurnWaitOutcome.error` 字段（原错读 `error_message`）；③ 片内 `ctx` 取消统一退 `130`；④ `sessionSimpleRequest` 输出 `string(encoded)` 而非 `[]byte` 数字数组；⑤ `session list` 补传 `--limit`。
- **遗留项**：
  - `server/internal/api/usecase` 中既有 `TestSendMessageRecordsRouterStepsFromRealAgentCallback` 的测试握手卡顿为 M2 前存量问题（已在 `lead_kickoff` 基线记录），非本里程碑引入。
  - `docs/upstream-customizations.yaml` 的 `G-WN` 明细登记与 `make check-upstream` / `make build` 已在 M3 同轮收尾补齐
    （`7bee1b48` 把空占位补成文件/测试/锚点，`check-upstream` 全绿；本次未 push、未部署、未执行 `sudo systemctl restart mindfs`）。

---

## Milestone 3: Task & Workflow CLI + 3-Tier Worker Governance (KT-3)

### Task 9: Governance Policy Engine, Worker Warn+Confirm Audit & Unpublished Workflow Rule `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/agentgw/policy.go`
- Modify: `server/internal/kanban/workflow_publish.go:99-135` (add `HasPublishedVersions` and update `workflowPublishNeedsApproval` for draft-first publish flow)
- Modify: `server/internal/api/http_local_agent.go` (evaluate policy before every mutating gateway call; write task activity audit row on confirmed worker L2 writes)
- Test: `server/internal/agentgw/policy_test.go`, `server/internal/kanban/workflow_publish_test.go`

**Interfaces:**
- Consumes: `agentgw.CallerIdentity`, `kanban.WorkflowStore`, `kanban.ActivityService`
- Produces:
  - `agentgw.DecisionKind`: `DecisionAllow`, `DecisionWarnConfirm` (exit `10`), `DecisionEscalateRouter` (exit `11`), `DecisionRequireApproval` (exit `12`), `DecisionFailClosed` (exit `13`)
  - `agentgw.EvaluatePolicy(req PolicyInput) PolicyDecision` implementing §5.6 matrix verbatim
  - `(*kanban.WorkflowStore).HasPublishedVersions(ctx, workflowID string) (bool, error)` — returns `true` only when ≥1 published `WorkflowVersion` exists (NOT merely a draft)

- [ ] **Step 1: Write failing tests (including Review Focus #4)**
  - `policy_test.go`:
    - `TestPolicyMatrixDailyAgent`: L0/L1/L2 (incl. `workflow.patch_apply` and unpublished project `workflow.publish`) → `DecisionAllow`; L3 (`session.delete`, `task.delete`, `task.terminate`, `workflow.publish_global`, `workflow.publish_overwrite`, `workflow.delete`, `schedule.delete`) → `DecisionRequireApproval`.
    - `TestPolicyMatrixWorker3Tier`: own-task L2 without `--confirm` → `DecisionWarnConfirm` (exit `10`); with `--confirm --reason "..."` → `DecisionAllow` + `AuditRequired: true`; L2-W (`task.retry_node`, `task.patch_run_graph`, `task.pause`, `task.spawn`) → `DecisionEscalateRouter` (exit `11`); L3 (`workflow.publish_global`, cross-task `task.delete`, `session.delete`) → `DecisionRequireApproval` (exit `12`).
    - `TestPolicyHeadlessAndScheduleFailClosedOnL3`: `RoleHeadless` (omitted token in non-TTY) and `RoleSchedule` hitting any L3 action → `DecisionFailClosed` (exit `13`). *(Review Focus #4)*
  - `workflow_publish_test.go`:
    - `TestWorkflowPublishNeedsApprovalAllowsFirstPublishOfProjectDraft`: newly created project draft with zero published versions returns `needsApproval == false`; once v1 is published, second publish returns `needsApproval == true`; any `scope == "global"` draft always returns `needsApproval == true`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/agentgw -run 'TestPolicy' -v && go test ./server/internal/kanban -run 'TestWorkflowPublishNeedsApprovalAllowsFirstPublish' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement policy matrix, worker activity audit writer, and `HasPublishedVersions`**
  - When a `RoleWorker` L2 call passes with `confirm=true` and non-empty `reason`, append a structured system/audit activity row to `caller.TaskID` (`"[Worker 自管操作] <action>: <reason>"`) before returning success.
  - Keep existing `WorkflowPublishRequest` (full-graph Router path) working cleanly alongside draft-based `HasPublishedVersions`.

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/agentgw/... ./server/internal/kanban -run 'TestPolicy|TestWorkflowPublish'`
  Expected: PASS.
  Commit: `git commit -m "feat(governance): 实现两层/三层策略引擎、Worker 留痕审计与未发布项目工作流判据\n\nScope: <G-XX>"`

---

### Task 10: `RouterEventWorkerRequest`, Fire-and-Yield `escalate`, Non-`coordinate` Fallback & `router_create_approval` Tool `[Exec: claude/sonnet]`

**Files:**
- Modify: `server/internal/kanban/router_event_types.go:20-220` (add `RouterEventWorkerRequest = "worker_request"`, allow `RunID == ""` for direct-activity tasks)
- Modify: `server/internal/kanban/router_event_brief.go`, `router_coordinate_turn.go`, `router_prompt.md` (render `worker_request` in brief; allow `router_create_approval` in runtime-event turns)
- Create: `server/internal/kanban/router_tools_approval.go` (`router_create_approval` tool spec & action kind `RouterActionCreateApproval`)
- Modify: `server/internal/kanban/router_tools_specs.go:28-50`, `router_types.go`, `router_service.go` (register tool + inject `ApprovalCreator` port)
- Modify: `server/internal/api/http_local_agent.go` (`POST /local/api/agent/tasks/{id}/escalate`)
- Test: `server/internal/kanban/router_worker_request_test.go`

**Interfaces:**
- Consumes: `kanban.TaskStore.AppendRouterEvent`, `kanban.RouterService.ConsumeRouterEvents`
- Produces:
  - `kanban.RouterEventWorkerRequest RouterEventKind = "worker_request"` + `kanban.WorkerRequestPayload{WorkerSessionKey, NodeRunID, RequestedAction string; Target map[string]any; Params map[string]any; Reason string}` (validated ≤ `RouterEventMaxPayloadBytes = 8192`)
  - `kanban.ApprovalCreator` port interface (`CreateTaskApproval(ctx, in TaskApprovalRequest) (approvalID string, err error)`) consumed by `router_create_approval` (M3 tests use an in-memory fake; until M4 Task 13 wires the real SQLite `ApprovalStore`, production returns explicit `501 approval_store_not_ready`)
  - `POST /local/api/agent/tasks/{id}/escalate`: if node `router.mode == "coordinate"` (and supervision enabled when action needs supervision), appends `RouterEventWorkerRequest` + visible task activity and returns `202 { action_status: "escalated", event_id, yield_required: true }` (CLI exit `11`); otherwise falls back directly to L3 approval creation (`action_status: "pending_approval"`, CLI exit `12`)

- [ ] **Step 1: Write failing tests**
  - `TestWorkerRequestEventSupportsDirectTaskWithoutRunID`: appending `RouterEventWorkerRequest` with `RunID == ""` succeeds, enforces 8192B cap, and renders clearly in `BuildEventSituationBrief`.
  - `TestRouterCreateApprovalToolAppliesAndCallsPort`: Router turn handling `worker_request` for `patch_run_graph` / `spawn_task` calls `router_create_approval` + optional `router_say`; `ApprovalCreator` receives structured payload; Router still rejects cross-task direct mutations.
  - `TestEscalateFallsBackToL3WhenRouterNotCoordinate`: when `router.mode == "off"`, `/local/api/agent/tasks/{id}/escalate` does not enqueue an orphan `RouterEvent`, instead returns `action_status: "pending_approval"` with `fallback_reason: "router_not_coordinate"`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/kanban -run 'TestWorkerRequest|TestRouterCreateApproval' -v && go test ./server/internal/api -run 'TestEscalateFallsBack' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement `RouterEventWorkerRequest`, `router_create_approval`, and escalate handler**
  - Keep Router's existing toolset intact (do NOT add `patch_run_graph`/`pause_task`/`spawn_task` execution tools per ruling 3A); update `router_prompt.md` with concise instructions on handling `worker_request` events (execute via existing tools if in scope, else call `router_create_approval` or reject via `router_deliver_to_active_run` / `router_say`).

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/kanban -run 'TestWorkerRequest|TestRouterCreateApproval|TestRouterEvent|TestRouterTool' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(router): 新增 worker_request 持久事件、fire-and-yield 升级与 router_create_approval 工具\n\nScope: <G-XX>"`

---

### Task 11: `mindfs task`, `mindfs workflow` & `mindfs schedule` CLI Subcommands `[Exec: claude/haiku]`

**Files:**
- Create: `cli/cmd/agent_cli_task.go`
- Create: `cli/cmd/agent_cli_workflow.go`
- Create: `cli/cmd/agent_cli_schedule.go`
- Modify: `cli/cmd/agent_cli.go` (register `task`, `workflow`, `schedule`)
- Modify: `internal/agentskills/skills/mindfs-tasks.md`, `mindfs-workflows.md`, `mindfs-ops.md`
- Test: `cli/cmd/agent_cli_kanban_test.go`

**Interfaces:**
- Consumes: `agentCLIClient`, `/local/api/agent/{tasks,workflows,schedules}/*`
- Produces:
  - `mindfs task list|get|overview|create|message|start|pause|resume|complete|cancel|terminate|delete|activities|decisions|router-transcript|escalate`
  - `mindfs workflow list|get|available|create|patch-validate|patch-apply|dry-run|publish|proposals` (supports `--file -` stdin JSON for graphs/patches)
  - `mindfs schedule list|create|update|delete|run`

- [ ] **Step 1: Write failing CLI tests**
  - `TestCLITaskWarnConfirmAndEscalateExitCodes`: worker `task message` without `--confirm` exits `10` with warning; with `--confirm --reason "sync"` exits `0`; `task escalate --action skip_node --reason "blocked"` exits `11` and prints fire-and-yield reminder.
  - `TestCLIWorkflowPatchValidateDryRunAndPublish`: reads patch JSON from `--file`, hits gateway endpoints, passes `--scope project|global` cleanly, returns exit `12` on L3 pending approval.
  - `TestCLIScheduleCRUDAndRun`: covers `list/create/update/delete/run` JSON output and `--node` routing.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./cli/cmd -run 'TestCLITask|TestCLIWorkflow|TestCLISchedule' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement CLI subcommands and refresh Skill docs**
  - Keep legacy `mindfs <rootid> -task <n>` path untouched (`containsTaskFlag` check runs only when `-task` flag is present, never conflicting with `mindfs task <verb>`).

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./cli/cmd -run 'TestCLI' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(cli): 新增 task/workflow/schedule CLI 子命令并同步内置 Skill\n\nScope: <G-XX>"`

---

### Task 12: M3 End-to-End Worker → Router Escalation & Regression Suite `[Lead: antigravity/gemini-4-neon]`

**Files:**
- Create: `server/internal/api/agent_gateway_m3_integration_test.go`
- Test: `server/internal/api/agent_gateway_m3_integration_test.go`

**Interfaces:**
- Consumes: M1–M3 gateway, `CallerRegistry`, policy engine, `RouterService`

- [ ] **Step 1: Write end-to-end integration test covering all 3 worker governance tiers**
  - `TestM3WorkerGovernanceEndToEnd`:
    1. Worker (`RunDirectActivity` task session with `task_id != ""`) calls L2 write → blocked with exit-mapped `warn_confirm` → retries with `confirm+reason` → succeeds AND audit entry appears in `/api/tasks/{id}/activities`.
    2. Worker calls L2-W action → returns `escalated` (`event_id`) → `ConsumeRouterEvents` wakes mocked Router → Router handles in-scope request OR emits `router_create_approval`.
    3. Daily agent publishes unpublished project draft → succeeds at L2; second publish of same workflow → intercepted at L3 (`pending_approval`).

- [ ] **Step 2: Run full kanban + api + agentgw + cli tests and fix any edge issues**
  Run: `go test ./server/internal/agentgw/... ./server/internal/kanban/... ./server/internal/api/... ./cli/cmd/...`
  Expected: PASS.
  Commit: `git commit -m "test(agentgw): 补齐 M3 Worker 三层治理与工作流发布端到端集成测试\n\nScope: <G-XX>"`

### M3 实施记录

- **2026-12-07（`lead_kickoff`，Scope: `G-WQ`）**：已将 `task-161`（含 M1 `G-WI` 与 M2 `G-WN`）无冲突 rebase 至 `main`（`4a8a1212`），领取独立组号 `G-WQ` 并完成 M3 关联包基线核验（`agentgw`/`kanban`/`cli/cmd`/`agentskills` 全绿，`api` 记录 `main` 存量 `workspace.go` 506 行超线与 M2 测试一次 TempDir 清理抖动），并将 Task 9–12 锁定接口契约与 `exec_core`/`exec_surface` 拆分写入 `docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance-m3-interfaces.md`。

### M3 复核记录（2026-12-08，Scope: G-WQ）

审计范围：M3 核心 `0f591b9d`、`a11d76a8`、`a37391ca`，表层 `c21fd301`、`817ee26b`，后续修复 `b27ade73`、`7bee1b48`，对照 `2026-12-06-meta-harness-cli-and-governance-m3-interfaces.md` 与 §Review Focus 复核 Task 9–11。

- **通过项**：
  1. **策略矩阵（Task 9）**：chat 两层、worker 三层、headless/schedule/未知角色 fail-closed 均已按 §5.6 落地；退出码 10/11/12/13 与 `action_status` 一一对应；worker `--confirm --reason` 审计与跨任务/跨节点/跨会话升级有测试钉住（`agentgw/policy_test.go`）。
  2. **Review Focus #4（worker 令牌缺失 → headless fail-closed / 任务会话 409）**：直达网关无令牌返回 401；`session send` 到任务绑定会话返回 `409 target_is_task_session`，由 `http_session_message_sender_test.go` 钉住。
  3. **CLI（Task 11）**：`task`/`workflow`/`schedule` 子命令与 `--root/--node/--json/--confirm/--reason` 透传正确，治理指引与退出码映射有测试。

- **修复项（均严格 TDD，先观察 RED 再实现）**：
  1. **`AppendWorkerRequestEvent` 缺确定性 `TurnID`**：`ConsumeRouterEvents` 直接跳过无 turn id 的事件（`router_coordinate.go` 的 `missing deterministic turn id`），fire-and-yield 升级在 coordinate 模式下**从未到达 Router**。修复：按 `requestID` 派生 `routerEventTurnID(requestID, worker_request, instanceKey)`，重试幂等。RED 证据：去掉该字段后消费计数变成 `Skipped:1`。
  2. **升级回退原因恒为 `router_not_coordinate`**：supervision 关闭时也报错因，误导调用方。新增 `Service.WorkerEscalationFallbackReason(rootID, action)`，区分 `router_not_coordinate` 与 `router_supervision_disabled`，并接受裸动作与 `task.` 前缀两种写法；`WorkerEscalationCoordinate` 委托给它；`/local/api/agent/tasks/{id}/escalate` 的 202 与 501 两个分支都改用真实原因。
  3. **worker_request 带 RunID 时丢失节点证据**：`attachRouterEventEvidence` 无条件按「无 Run」处理。改为仅在 `RunID == ""` 时跳过，否则走默认节点证据路径。
  4. **Router 对 worker_request 触发无 Leader 授权**：`RouteDecisionOrigin` 的已知触发集合不含 `RouterTriggerWorkerRequest`，导致 `create_approval` 的 `plan_mutation` 被团队角色门判为 `role="unknown"` 而失败。把 `worker_request` 列为平台触发（等同巡检），Router 以 Leader 身份裁决；工作者诉求本身不构成授权。

- **同轮收尾**（`b27ade73` 修复 + `7bee1b48` 登记）：按 `check-upstream` 红项补齐 `docs/upstream-customizations.yaml` 的 `G-WN` 空占位为完整登记（文件/测试/锚点与 M2 交付一致），`make check-upstream` 全绿。

- **存量问题（非本轮引入，未修）**：`server/app/workspace.go` 506 行超 500 硬线（`main` 上 `71225faf` 引入），`api` 包的 `TestAllGoFilesStayBelowTheHardLine` 因此红；`kanban` 全量测试偶发 TempDir/sqlite 抖动，单跑或重跑即过。

---

## Milestone 4: Unified Action Approval Ledger & Frontend Chat Confirmation Card (KT-4)

### Task 13: Persistent `action_approvals` SQLite Store, CAS Verifier & Deferred Cross-Node Executor `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/agentgw/approvals_store.go`
- Create: `server/internal/agentgw/approvals_exec.go`
- Modify: `server/app/server.go` (open per-account `action_approvals` store in `MetaDir()` and wire as `kanban.ApprovalCreator` + gateway store)
- Test: `server/internal/agentgw/approvals_test.go`

**Interfaces:**
- Consumes: `agentgw.Router`, `kanban.WorkflowStore`
- Produces:
  - `agentgw.ActionApproval` struct (`ID`, `UserID`, `OriginNode`, `OriginRootID`, `OriginSessionKey`, `OriginTaskID`, `CallerRole`, `CallerAgent`, `Reason`, `TargetNode`, `TargetRootID`, `ActionKind`, `Summary`, `PayloadJSON`, `PreconditionJSON`, `Status`, `DecisionNote`, `ResultJSON`, `CreatedAt`, `DecidedAt`, `ExpiresAt`)
  - `(*agentgw.ApprovalStore).Create(ctx, a)` / `Get(ctx, id)` / `List(ctx, filter)` / `TransitionDecide(ctx, id, approve bool, note string, now time.Time) (ActionApproval, error)` (atomic CAS `pending -> approved|rejected`, rejects expired rows) / `MarkOutcome(ctx, id, executed bool, resultJSON string)`
  - `(*agentgw.ApprovalExecutor).CapturePrecondition(ctx, req) (string, error)` + `ExecuteApproved(ctx, approval) (ActionApproval, error)` (verifies CAS before executing locally or via `Router.DoControlPlane` / `Router.DoNode`)

- [ ] **Step 1: Write failing tests (including Review Focus #5)**
  - `TestApprovalStoreLifecycleAndExpiry`: `pending -> approved -> executed`, `pending -> rejected`, duplicate decide returns `ErrApprovalAlreadyDecided`, expired row (`now > expires_at`) transitions to `expired` and refuses execution.
  - `TestApprovalExecutorWorkflowCASConflict`: global workflow draft modified between approval creation and human click (`base_draft_revision` mismatch) → `ExecuteApproved` fails cleanly with `ErrPreconditionFailed` (`409`), sets `status = "failed"`, and does NOT overwrite the newer draft. *(Review Focus #5)*
  - `TestApprovalExecutorCrossNodeSessionDelete`: approval initiated on `home` targeting `pc-wsl` session routes `DELETE /api/sessions/{key}` via `Router.DoNode("pc-wsl", ...)` only after `TransitionDecide(approve=true)`.

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/agentgw -run 'TestApproval' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement SQLite store (WAL mode, schema migration), precondition capture, and deferred executor**
  - Default TTL `24h`; single SQLite file `<account MetaDir>/action_approvals.db` matching account-private data boundary (`AGENTS.md` #4).
  - For chat-originated L3 `workflow.publish`, store only this `action_approvals` row (with `workflow_id`, `scope`, `base_draft_revision`) and invoke the control-plane publish API on approve — never dual-writing `WorkflowStore.publish_proposals`.

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/agentgw/... -v`
  Expected: PASS.
  Commit: `git commit -m "feat(approvals): 实现持久化 action_approvals 账本、CAS 校验与跨节点延迟执行器\n\nScope: <G-XX>"`

---

### Task 14: Approval HTTP/WS Endpoints, Tool-Surface Guard, `aux_flags` & Read-Only Feishu/WebPush Alert `[Exec: claude/sonnet]`

**Files:**
- Create: `server/internal/api/http_approvals.go`
- Modify: `server/internal/api/http_local_agent.go` (add `/local/api/agent/approvals/{id}/wait` ≤20s chunked long-poll + `list`/`get`/`cancel`)
- Modify: `server/internal/api/http_routes.go` (register `GET /api/approvals`, `GET /api/approvals/{id}`, `POST /api/approvals/{id}/decide`)
- Modify: `server/internal/session/types_worktree.go:31-58`, `server/internal/api/appcontext_notify.go` (add `ApprovalWaiting bool` to `SessionAuxFlags`, `SessionAuxFlagsPatch`, and `AuxFlagsPayload()` + broadcast WS `approval.created` / `approval.updated` + read-only WebPush / Feishu alert link)
- Test: `server/internal/api/http_approvals_test.go`

**Interfaces:**
- Consumes: `agentgw.ApprovalStore`, `agentgw.ApprovalExecutor`, `SessionStreamHub`, `feishu`/`webpush` notifier hooks
- Produces:
  - `GET /api/approvals?session_key=...&task_id=...&status=...`
  - `POST /api/approvals/{id}/decide` (`{ decision: "approve"|"reject", note? }` → `200 OK { approval }`; `403` if `X-MindFS-Caller-Token` or `X-MindFS-Local-CLI-Token` present OR cross-site/non-browser origin check fails; `409` on CAS conflict or already decided)
  - WS events `approval.created` and `approval.updated` (asynchronously broadcast; never blocking `ws.go` reader)
  - Read-only Feishu alert text with MindFS Web UI deep link (per ruling 4A; no interactive Feishu approve/reject callback)

- [ ] **Step 1: Write failing tests (including Review Focus #5)**
  - `TestApprovalDecideRejectsAgentAndCLITokens`: calling `POST /api/approvals/{id}/decide` with `X-MindFS-Caller-Token` → `403`; with `X-MindFS-Local-CLI-Token` → `403`; with `Sec-Fetch-Site: cross-site` → `403`; browser same-origin request succeeds (`200`) and executes deferred action. *(Review Focus #5)*
  - `TestApprovalDecideRouteNotExposedOnAgentGateway`: `POST /local/api/agent/approvals/{id}/decide` returns `404`.
  - `TestApprovalWaitWakesOnDecideAndCaps20s`: `/local/api/agent/approvals/{id}/wait?timeout=60s` clamps single slice to `≤20s` and wakes immediately when human decides, returning final `executed` / `rejected` / `failed` payload.
  - `TestApprovalCreationBroadcastsWSAndReadOnlyAlert`: creating an approval broadcasts `approval.created`, sets session waiting badge, and triggers read-only alert notifier (never registering a Feishu interactive action card).

- [ ] **Step 2: Run tests to verify failure**
  Run: `go test ./server/internal/api -run 'TestApproval' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement approval HTTP handlers, WS notifications, `aux_flags` update, and alert hook**
  - Reuse `transferBrowserOriginAllowed`-style same-origin guard on `POST /api/approvals/{id}/decide`.
  - On decide completion, recalculate session pending approval count and clear waiting badge when count reaches 0.

- [ ] **Step 4: Run tests to verify pass and commit**
  Run: `go test ./server/internal/api -run 'TestApproval' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(api): 新增审批决断端点（防 Agent 自批）、分片等待、WS 广播与只读通知\n\nScope: <G-XX>"`

---

### Task 15: Frontend Inline Approval Card & `mindfs approval` CLI `[Exec: claude/sonnet + claude/haiku]`

**Files:**
- Create: `web/src/components/session/ActionApprovalCard.tsx` (`Sonnet`)
- Create: `web/src/services/approvals/approvalApi.ts` (`Sonnet`)
- Modify: `web/src/components/session/SessionViewerTimeline.tsx`, `web/src/components/session/SessionCardTopBadges.tsx`, WS event subscription hook (`Sonnet`)
- Create: `cli/cmd/agent_cli_approval.go` (`Haiku`)
- Modify: `cli/cmd/agent_cli.go`, `internal/agentskills/skills/mindfs-ops.md`, `web/src/i18n/locales/{zh-CN,en-US}*.ts` (`Haiku`)
- Test: `web/tests/action-approval-card.test.mjs`, `cli/cmd/agent_cli_approval_test.go`

**Interfaces:**
- Consumes: `GET /api/approvals`, `POST /api/approvals/{id}/decide`, WS `approval.created` / `approval.updated`, `/local/api/agent/approvals/*`
- Produces:
  - Inline `<ActionApprovalCard />` in chat/task timeline showing summary, target node, caller role/agent, reason, collapsible JSON/CAS details, optional note input, Approve & Execute / Reject buttons, and immutable terminal receipt state
  - `mindfs approval list|get|wait|cancel` + `--wait` integration on all L3 commands (exit `12` without `--wait`, exit `0` if approved+executed, exit `13` if rejected/failed/timeout)

- [ ] **Step 1: Write failing frontend & CLI tests**
  - `web/tests/action-approval-card.test.mjs`:
    - renders pending card with target node badge, reason, Approve/Reject actions;
    - clicking Approve sends `POST /api/approvals/{id}/decide` with `{decision:"approve", note}` via `appPath(..., nodeId)` (data-plane initiating node!) and transitions to terminal executed receipt;
    - incremental WS `approval.updated` updates only the affected node's approval state without clearing other nodes (respecting `AGENTS.md` #6).
  - `cli/cmd/agent_cli_approval_test.go`:
    - `TestCLIApprovalWaitHandlesApproveRejectAndCASFailure`: `--wait` exits `0` on `executed`, exits `13` on `rejected` or `failed` (CAS conflict).

- [ ] **Step 2: Run tests to verify failure**
  Run: `node --test web/tests/action-approval-card.test.mjs && go test ./cli/cmd -run 'TestCLIApproval' -v`
  Expected: FAIL.

- [ ] **Step 3: Implement frontend card, API client, WS incremental sync, i18n, and CLI subcommands**
  - Ensure `approvalApi.ts` uses `appPath` + originating `nodeId` (approvals are stored on the initiating node's data plane, never hitting `controlPath` without `nodeId`).
  - Match visual grammar of existing `TaskHumanGate` / `WorkflowPublishCard`.

- [ ] **Step 4: Run tests + typecheck + frontend build and commit**
  Run: `(cd web && npx tsc --noEmit) && node --test web/tests/action-approval-card.test.mjs web/tests/cross-node-replying-state.test.mjs && go test ./cli/cmd -run 'TestCLIApproval' -v`
  Expected: PASS.
  Commit: `git commit -m "feat(web,cli): 新增聊天流内联审批确认卡与 approval CLI 子命令\n\nScope: <G-XX>"`

---

### Task 16: Full-Stack Integration, Cross-Node Live Verification & Release Gate `[Lead: antigravity/gemini-4-neon]`

**Files:**
- Create: `e2e/live/meta-harness-cli.spec.mjs` (or Go live test matching `e2e/live/` conventions)
- Modify: `docs/upstream-customizations.yaml`
- Modify: `docs/plans/README.md`

**Interfaces:**
- Consumes: Complete M1–M4 implementation across Go backend, CLI, embedded skills, and Web frontend

- [ ] **Step 1: Verify all 5 Review Focus items have passing targeted tests**
  - Confirm tests pass for: (1) shared-process concurrent token isolation, (2) daemon-restart stale token `401` + refresh, (3) >45s cross-node `--wait` over relay, (4) omitted-token non-TTY fail-closed + `409 target_is_task_session`, (5) approval CAS race `409` + self-approval `403`.

- [ ] **Step 2: Run full test & build gates**
  Run:
  - `make test`
  - `(cd web && npx tsc --noEmit && npm test)`
  - `make build`
  - `make check-upstream`
  - `go run ./scripts/scope-id check`
  Expected: ALL PASS with zero skipped gates and zero uncommitted temp artifacts.

- [ ] **Step 3: Install & verify on local + workers (respecting `AGENTS.md` restart boundary)**
  - Run `make install` locally and prepare `bash scripts/deploy-all.sh` (or hand off to user for `sudo systemctl restart mindfs` on controller `home`).
  - After user restarts `home` (and `pc-wsl`/`fn`/`pc` upgraded + verified online via node-name relay), run live smoke verification:
    1. `mindfs whoami` & `mindfs node list` from `home`, `pc-wsl`, `fn`, `pc`
    2. Cross-node `mindfs --node pc-wsl session send ... --wait` from `home`
    3. Daily chat L3 action (`mindfs --node pc-wsl session delete ... --wait`) pops confirmation card in `home` chat stream and executes on `pc-wsl` only after human clicks Approve.
    4. Worker L2 warn+confirm audit + L2-W `mindfs task escalate` → Router wake-up.

- [ ] **Step 4: Commit final documentation & upstream registry**
  Commit: `git commit -m "docs(plan): 收口 Meta-Harness 计划索引、定制清单与实测验证记录\n\nScope: <G-XX>"`

### M4 实施记录

- **2026-12-08 接口锁定（`lead_kickoff`，Scope: `G-WU`）**：领取独占组号 `G-WU`，读设计 §5.7 与主计划 Task 13–16，把 M4 的锁定接口写入
  [`2026-12-06-meta-harness-cli-and-governance-m4-interfaces.md`](2026-12-06-meta-harness-cli-and-governance-m4-interfaces.md)：
  - **持久化与状态机**：`action_approvals` 单账户 SQLite（`<MetaDir>/action_approvals.db`，WAL），
    `pending → approved → executed | failed`、`pending → rejected | cancelled | expired`（TTL 24h 惰性清理）；`failed` 是终态，重试=新卡。
  - **Go 端口与依赖方向**：`agentgw.ApprovalStore`（Create/List/Get/Decide/Cancel/ExecuteApproved/Wait）与既有
    `kanban.ApprovalCreator` 由 `server/app/approval_wiring.go` 用同一实例适配；`agentgw`↔`kanban` 保持互不 import；
    store 未装配时沿用 `ErrApprovalStoreNotReady`→`501`。`server/app/workspace.go`（506 行，`main` 存量超线）**不再改动**，装配落新文件。
  - **路由与 JSON**：浏览器 `/api/approvals`(list/get/decide) 是**数据面**（不入 `controlPlanePrefixes`，逐节点账本）；
    CLI `/local/api/agent/approvals*` 增 list/get/cancel/wait，**decide 在网关返 404**；`wait` 单片 ≤ 20s、默认 5m、上限 30m。
  - **Review Focus #5 双防线**：`/api/approvals/{id}/decide` 拒绝 `X-MindFS-Caller-Token` / `X-MindFS-Local-CLI-Token`（自批 403），
    并复用 `transferBrowserOriginAllowed` 同源校验；唯一决定权归同源浏览器（保持 G-I 无鉴权）。
  - **CAS 语义**：`precondition_json`（workflow `base_draft_revision`、目标 `updated_at`）冲突时**在 200 body** 里返回
    `approval.status=failed` + `code=precondition_failed`，不用 409（409 只留给「已被决定/过期」），避免前端误判重复提交；
    失败卡置灰并显示 `execution_error`，绝不覆盖新草稿。
  - **WS 与提醒**：`approval.created/updated` 增量替换（不整体替换，防跨节点误清）；`SessionAuxFlags` 增 `ApprovalWaiting`；
    WebPush/Feishu 仅只读通知，不注册交互卡片。
  - **逐任务拆分**：Task 13/14（`exec_core`，sonnet，两提交）→ Task 15a/15b（`exec_surface`，haiku，前端卡 + CLI）→ Task 16（`lead_review_fix`）。
- **基线（2026-12-08，`task-161` @ `b27ade73`）**：`agentgw` PASS、`cli/cmd` PASS；`server/app` 单测量下全包并发跑
  `TestWorkspaceWorkerDerivesAccountID` 一次 TempDir 清理抖动（单跑 PASS，与 `kanban-gate-flaky-sqlite-io` 同类）；
  `server/internal/api` 仅存量 `TestAllGoFilesStayBelowTheHardLine`（`workspace.go` 506 行，`main` `71225faf`/G-WL）；
  `web` 仅存量 `agent-docs.test.mjs`（`AGENTS.md` 8438 B > 8 KiB，`main` `2ee860f2`/G-WJ）。M4 起点无新增红。

### M4 复核记录（2026-12-08，Scope: G-WU）

审计范围：锁定 `b5b5c7d7`，核心 `b1935917`（Task 13）、`c6dd8ef5` + `8dfc19a9`（Task 14），
表层 `7e752f05`（Task 15a）、`5c4ec9c2`（Task 15b），对照 `m4-interfaces.md` 与 §Review Focus #5。

**通过项**
- 账本与端口：`approvals_types.go` 字段/错误名、`ApprovalStore` 七方法、状态机与 TTL 惰性清理与 §2.1/§2.2 一致；
  `agentgw`↔`kanban` 无交叉 import，装配经 `approval_wiring.go` 同一实例。
- 路由与形状：浏览器 `/api/approvals` list/get/decide，网关 list/get/cancel/wait，网关 decide→404 `route_not_found`；
  detail 返回裸 `Approval`，CAS 冲突按锁定 §3.1 走 **200 body**（`code=precondition_failed`），与实施记录一致。
- Review Focus #5 双防线：令牌（`X-MindFS-Caller-Token`/`X-MindFS-Local-CLI-Token`）先于同源校验，
  `TestApprovalDecideRejectsAgentAndCLITokens`、`TestApprovalExecutorWorkflowCASConflict` 通过。
- WS/徽标：`approval.created/updated` 走 `BroadcastAll`，前端按 id 增量 upsert；`aux_flags.approval_waiting` 置/清并广播
  `session.meta.updated`（`updateSessionAuxFlags`）。
- 执行器：四类 delete/archive + 两个 workflow publish 的 `action_kind`、目标路径与 `confirmed_revision/published_by`
  体与 §3.4 一致（服务端按 `string` 解码 revision，匹配）。
- 治理：M4 新增文件均 < 500 行；`scope-id check`、`check-upstream` 全绿；`workspace.go 506` 与 `AGENTS.md 8438B`
  为 `main` 存量红，非 M4 引入。

**本轮 TDD 修复**（`9217a050`）
1. §4.1 错误响应缺 `code`：审批域与网关的 404/409/410/501/400 只回 `error` 文案。新增 `respondApprovalCode`，
   按 `approval_not_found/already_decided/expired/precondition_failed/unsupported_action_kind/store_not_ready/invalid_request`
   输出 `{error,code}`；RED `TestApprovalErrorBodiesCarryCode` → GREEN。
2. §4.2 `wait` 超时未回打最后状态：`--timeout` 用尽只写 stderr。新增 `approvalPrintLastStatus`，超时把最后一片
   `approval`/status 写 stdout 后退 13；RED `TestCLIApprovalWaitTimeoutPrintsLastStatus` → GREEN。

**记录的接口内部矛盾与残余限制（不改锁定契约）**
- §3.1 `execution.body`：锁定 §2.1 的 `Approval` 无 body 字段、§2.2 `ExecuteApproved` 只回 `(Approval,error)`，
  body 无处承载；实现只回 `execution.status`（前端/CLI 均不消费 body）。属接口自相矛盾，按 §2.1/§2.2 落。
- `updated_at` 目标锚点在 `readTargetUpdatedAt` 恒 fail-closed（无单行 GET 暴露），且现无 creator 写入该锚点；
  目标时刻 CAS 目前只是 dormant 能力，workflow revision CAS 才可实际触发。
- `kanban.TaskApprovalRequest` 无 `Precondition` 字段，agent 网关发起的工作流发布审批因 precondition 为空而跳过 CAS
  （接口允许空锚点放行）；若需对该路径强制 CAS，应在创建侧补快照，属后续增量。
- `agentCLIApproval`/`wireApprovalLedger` 采用本仓既有函数形态而非 §2.6/§2.7 的伪签名；对外子命令、路由与 JSON 契约不变。