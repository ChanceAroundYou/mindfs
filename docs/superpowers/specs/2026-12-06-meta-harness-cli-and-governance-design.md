# MindFS Meta-Harness：统一 CLI、运行时注入、内置 Skill 与分层治理设计

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> 日期：2026-12-06
> 状态：Approved（含用户修订 #1：所有 worker 必配 relay 且以节点名命名，直连可选）
> 范围定位：项目级设计（分 4 个独立可验证里程碑交付）

---

## 1. 目标与动机（Intent & Why）

MindFS 的定位是 **harnesses 的 harness（Meta-Harness）**：它同时托管多种 Agent 运行时（Claude Code、Codex、Antigravity / ACP）并横跨多台节点（`controller` / `edge` / `worker`，如 `home` / `pc` / `wsl` / `fn`）。

当前后端能力已经相当完整（任务对话与 Router 调度、workflow 草稿与 typed patch、会话管理与维护、跨节点 relay 转发），但对 Agent 几乎完全不透明：
- CLI 侧只有服务启停、profile、增删目录和一条只读的 `mindfs <rootid> -task <n>`（`cli/cmd/task_cli.go`）。
- 现有的 20 余个管理类工具只挂在隐藏的 Router 会话上且硬绑 Claude 协议（`server/internal/agent/pool_open.go`），普通对话 Agent、任务执行 Agent 以及 Codex / Antigravity 均无法使用。
- 普通会话首轮仅注入 3 行 Markdown 格式提示（`server/internal/api/usecase/session_prompt.go`）与一行极简 `MindFS context`，切换 Agent 或压缩后即丢失。
- Agent 只能靠读源码、手拼 `curl` 碰内部 HTTP 接口，既脆弱又缺乏权限护栏与审计。

本设计的目标是把 MindFS 的全部核心管理与协作能力**统一收口到一套面向 Agent 的能力面**：
1. **运行时强感知**：所有被 MindFS 托管的 harness 在运行时都明确知道自己归 MindFS 控制与管理，并知道当前所在的节点、项目、会话、任务与角色。
2. **CLI 作为唯一执行原语 + 薄注入 + 内置 Skill 组**：跨 Claude / Codex / Antigravity 无协议绑定地暴露能力，避免把几十个 MCP tool schema 和长篇手册塞进每轮上下文，且文档与二进制同版本分发、杜绝漂移。
3. **所有 Agent 互联互通**：任意节点上的任意 Agent 都能发现、新建、读取并与其它普通会话/Agent 对话（默认异步投递，支持 `--wait` 同步等答），对话全程在 MindFS UI 中对人可见。
4. **分层治理与审批护栏**：
   - **任务/Workflow 执行者（`worker`）走三层链**：Worker 自管（带警告、显式二次确认与活动流留痕）→ 任务 Router 裁决 → 用户审批。
   - **日常对话 Agent（`chat`）走两层链**：Agent 自管（常规读写与编排）→ 用户确认（高危/破坏性/全局共享操作由服务端拦截并弹出聊天流内联审批卡）。

---

## 2. 目标、非目标与反目标

### 2.1 目标（Goals）
- 任意托管 harness（Claude Code、Codex、Antigravity/ACP）开箱即可通过 `mindfs` CLI 感知自身身份并操控 MindFS 能力。
- 一期覆盖 6 个能力域：`node/root`（拓扑与项目）、`session`（列表/读/建/互发与 `--wait`/维护）、`task`（CRUD/活动流/生命周期/Router 决策与升级）、`workflow`（目录/草稿/typed patch/dry-run/发布）、`schedule`（定时任务）及只读 `status/whoami`。
- 跨节点（`home` / `wsl` / `fn` / `pc`）一视同仁：Agent 不必关心 `controller_url`、部署前缀 `/mindfs`、自签 CA、直连还是 `/relay/<name>/`。
- 在**不打破 `G-I`（API 层免鉴权）**的前提下，把治理与审批锁死在工具面和审批端点层：Agent 通过 `mindfs` CLI 与审批接口绝不能自我放行或靠漏传参数提权。

### 2.2 非目标（Non-Goals）
- **一期不做通用 MCP server**（原裁定聚焦 CLI + 薄注入 + Skill）。**2026-12-09 用户裁定扩展**：新增 `mindfs mcp` 薄壳 stdio MCP server，只暴露 task/workflow 的最小只读与调度工具，见 §2.4；完整能力面仍以 CLI 为准，不复制几十个 tool schema。
- **不打破 `G-I` API 免鉴权假设**（用户裁定）：不引入新的 Web 登录口令或破坏现有 `/api/*` 调用方；防线定位为**工具面与审批入口护栏**（防模型正常干活时的偷懒、幻觉越权与误删），不防同 OS 用户下恶意进程绕过 CLI 手敲 `curl` 或伪造 PTY。
- 不改变现有 Web 前端控制面/数据面的直接路由模型（`controlPath` / `appPath`），也不破坏 worker 对外 `/api/*` 拒绝控制面（403）的既有隔离边界。
- 不替换内部隐藏的 Task Router 工具协议（`router_*`），M3 也不给 Router 扩张跨任务或实时改运行图工具（用户裁定：保持 Router 现有单任务工具边界，只增 `router_create_approval`）。
- M4 **不做**跨节点全局「待审批收件箱」页面，**不做**飞书卡片直接交互批准/拒绝（用户裁定：无交互会话的无人值守 L3 直接 fail-closed；飞书只发提醒通知跳 Web UI）。

### 2.4 扩展裁定（2026-12-09）：`mindfs mcp` 薄壳

背景：worker 上的普通会话此前完全看不到 MindFS 的看板任务与 workflow 能力——这些能力只经
CLI 与 HTTP 网关暴露，而多数 harness 侧只认 MCP 配置。用户裁定新增薄壳，同时保留「CLI 是
唯一执行原语」：MCP 工具只做参数映射，全部落到同一个 `agentCLIClient.Do` 网关调用上，治理、
审批、跨节点路由与审计逻辑零复制。

- **传输**：stdio，newline-delimited JSON-RPC 2.0，协议版本 `2024-11-05`，方法
  `initialize` / `ping` / `tools/list` / `tools/call`；只写协议到 stdout。
- **工具集（8 个，最小面）**：`task_create`、`task_list`、`task_get`、`task_message`、
  `task_cancel`、`workflow_list`、`workflow_get`、`workflow_available`。
- **刻意不暴露**：`workflow publish/patch-apply`、`task delete/terminate`、`schedule *` 等
  治理或破坏性动作——它们需要人工审批语义，MCP 客户端不能绕过 CLI 的确认链。
- **认证**：不新增密钥。沿用 CLI 已加载的本机 local token（`host:port` 维度）与调用者 token；
  连接目标仍是本机回环网关，跨节点由网关既有 `node` 参数与 relay 逻辑处理。
- **治理结果**：`pending_approval` / `escalated` 等不伪装成成功——工具返回 `isError`，
  文本直接给网关响应体（含 `approval_id`），让模型知道要等人审批。
- **worker 本地 workflow**：MCP 能看到本机草稿（`workflows.local.json`，版本 `<id>:draft-rN`），
  并以 `workflow: "specified"` + `workflow_version_id` 关联任务启动；草稿创建与发布仍在
  CLI（首次项目级发布 L2 免审批，global 走审批），MCP 不暴露 publish。
- **接入**：harness 的 `mcpServers` 配 `command: "mindfs", args: ["mcp"]` 即可；工具集刻意
  保持小，避免重蹈「几十个 schema 塞满每轮上下文」的覆辙。

### 2.3 反目标（Anti-Goals：即使技术上跑通也算失败）
- **提示词与接口漂移**：重演 `session_prompt.go` 历史教训——在静态提示词里写死 HTTP 字段，后端升级后 Agent 拿旧字段撞 400。
- **上下文通胀**：向每轮对话灌入几千 token 的 CLI 手册或全量工具 schema。
- **CLI 侧纸面护栏**：仅靠提示词约定或客户端传参（如 `--role` / `--user-confirmed`）守高危操作，或 Worker 省略 `--caller-token` 即可降级为普通调用者逃逸拦截。
- **跨节点审批迷失**：`home` 上的日常 Agent 申请删除 `wsl` 上的会话，确认卡却弹在 `wsl` 或丢失归属，导致人在当前聊天界面看不到、点不了。
- **Relay 30 秒断线**：跨节点 `--wait` 干等长回合导致触发 `relayResponseHeaderTimeout = 30s` 报错。
- **旁路穿透 Task Router**：经 `session send` 直接往绑定任务的会话灌消息，绕过 Task Router 调度。

---

## 3. 现有代码硬约束（Constraints）

以下均经代码核实，设计必须严格遵守：

1. **Codex 与 Antigravity（ACP）按 Agent 共享常驻子进程**（`server/internal/agent/codex/session_open.go:194-203`、`server/internal/agent/acp/session_runtime.go:49`）：进程级环境变量无法区分同一节点上并发运行的多个会话。因此**会话级身份必须走会话级指令注入，进程 env 只放节点级连接信息**。
2. **ACP 目前未接 `DeveloperInstructions`**（`server/internal/agent/pool_open.go:366-385`），且现有 `MindFS context` 仅在 `IsInitial` 注入（`server/internal/api/usecase/session_prompt.go:26-34`），切换 Agent 或上下文压缩后会丢失。
3. **Relay 响应头超时为 30 秒**（`server/internal/api/relay.go:47`），响应体时长不受该值限制；且 relay 转发明确拒绝 `/local/*` 路径（`server/internal/api/relay.go:74`）。
4. **三角色与主控发现现状**（`docs/multi-node-control-plane.md`、`server/app/local_admin.go:52-55`、`cli/cmd/relay.go:45-115`）：
   - `worker` 对外 `/api/*` 拒绝控制面请求（403）；
   - `edge` 已具备基于 HTTPS + 可选 `ca_file` 的 `ControlProxy`（`server/internal/api/controlproxy.go:43-102`），离线可降级到本地副本，对账/冲突期写返回 `409`；
   - 目前 `localAdmin.Status` 仅从 `opts.ControlSync.PrimaryURL` 填充 `ControllerURL`（漏读 `opts.Relay.PrimaryURL`）；
   - **所有 worker 必须启用 `enrollment.relay` 且默认以节点名作为 relay 名称（用户裁定修订 #1）**：relay 是必须存在的基础通道，直连 URL 仅为可选加速项；任何尚未配齐 relay 的 worker 必须在 M1 补齐。
5. **Router 现状与守卫**（`server/internal/kanban/`）：`router.mode` 默认 `off`（仅 `coordinate` 消费事件账本），`router.supervision.mode` 默认 `off`；`router_prompt.md` Rule 8 禁止跨任务操作，Rule 20 及节点管理校验禁止改动 `running` 态节点。
6. **Workflow 既有规则冲突点**（`server/internal/kanban/workflow_publish.go:100-132`、`http_workflow_agent.go:178-219`）：既有 `workflowPublishNeedsApproval` 调 `store.WorkflowExists(id)`（草稿存在即返回 `true`），且 `WorkflowStore.publish_proposals` 与 daemon 本地审批分属两套存储。
7. **CLI 入口与分发约束**（`AGENTS.md`）：发布二进制入口是 `./cli/cmd`；`wsl`/`fn`/`pc` 上没有源码库；前端静态资源不 embed，仍走 `make build-web && make install`。
8. **WS 单读、Interrupt 超时与 Fork 追踪**（`AGENTS.md`）：新增 WS 广播/处理器异步派发，取消/超时显式绑定 context，实施时登记 `docs/upstream-customizations.yaml`、留针对性测试、提交标 `Scope: G-XX`。

---

## 4. 备选方案与选型（Approaches）

| 方案 | 架构简述 | 优点 | 缺点 / 排除原因 |
|---|---|---|---|
| **方案 1（已选定）**：本机 Daemon 统一网关 + 服务端权威治理 + 二进制内嵌 Skill | CLI 只连本机回环网关；本机 Daemon 统一完成身份核验、三层/两层治理、审批卡落库与跨节点路由（复用 HTTPS+CA 到主控及 `/relay/<name>/`）；Skill 随二进制 `embed` 分发。 | 零证书/前缀配置；跨节点审批卡自然落在发起会话；工具面防绕过；四端零漂移；天然预留未来 MCP 底座。 | 需在本机回环网关上给 worker/edge 增加受控的跨节点代发通道（不触碰对外 `/api/*` 403 边界）。 |
| 方案 2：智能 CLI 直连路由 + 目标端治理 + 二进制内嵌 Skill | CLI 读本地配置直连主控或 `<controller>/relay/<node>`，各目标节点自行校验治理。 | 不必给 worker 增加对外代发代码；本机停服也可直连主控。 | CLI 变厚需管 TLS/CA；**跨节点审批归属割裂**（目标节点不知发起会话的聊天流），多节点 token 校验复杂。 |
| 方案 3：厚 CLI 客户端治理 + 最小服务端增量 + 外部 Skill 仓库 | 服务端仅加极少端点；Worker 警告放 CLI 本地；Skill 放 `~/.agents/skills/` 外部同步。 | 首期改动面最小。 | Worker 护栏靠客户端自律易绕过；Skill 与二进制解耦易漂移；Windows `pc` 同步难统一。 |

用户已选定 **方案 1**（并保留只读排障场景的 `--addr` 直连兜底）。

---

## 5. 详细设计

> 标注说明：`（用户裁定）` 表示明确由用户决定的边界；`（设计默认）` 表示本设计替实施者敲定的工程默认方案。

### 5.1 总体拓扑、本机网关与主控发现

```
Agent (Claude / Codex / Antigravity / 人工终端)
  │  调用 mindfs <domain> <verb> [flags]
  ▼
薄 mindfs CLI
  │  只连本机回环 + X-MindFS-Local-CLI-Token + X-MindFS-Local: 1 + X-MindFS-Caller-Token
  ▼
本机 MindFS Daemon: /local/api/agent/...
  ├─ 1. 身份解析器：解析 caller_token → (user_id, root_id, session_key, task_id, node_run_id, role)
  ├─ 2. 治理策略引擎：按 (role, action_kind, target_scope) 裁决
  │     ├─ Allow             → 直接执行/转发
  │     ├─ WarnConfirm       → 首次拒返退出码 10；带 confirm+reason 放行并写活动流审计
  │     ├─ EscalateToRouter  → 写持久化 worker_request 事件进任务 Router 账本（退出码 11）
  │     └─ RequireApproval   → 落 Action Approval 账本，并在发起会话/任务弹确认卡（退出码 12）
  └─ 3. 统一路由器：
        ├─ 目标=本机数据面   → 进程内直调本机 Service/Handler
        ├─ 目标=控制面       → controller 直调；edge 走 ControlProxy；worker 经 HTTPS+CA 转发到主控
        └─ 目标=远端节点     → 查主控 /api/nodes，走节点直连或 <controller_url>/relay/<relay_name>/
```

**关键衔接与边界**：
- **回环隔离**：网关挂在 `/local/api/agent/*`（复用 `localGuard` 回环校验 + 必带 `X-MindFS-Local-CLI-Token`）。由于 `relay.go:74` 已显式拒绝 `/local/*`，外部网络和 relay 永远不可触达该网关，不破坏 worker 对外 `/api/*` 控制面 403 不变量。
- **本机自动发现**（设计默认）：`local-cli-tokens.json`（`server/app/local_cli_token.go`）补充记录对应监听地址的 `prefix`（如 `/mindfs`）与 `node_name`。CLI 启动按序解析：`MINDFS_ADDR` → `local-cli-tokens.json` 默认项 → `127.0.0.1:7331`。
- **所有 worker 强制启用 relay（以节点名命名），直连可选（用户裁定修订 #1）**：
  - 所有 `role=worker` 节点统一通过 `enrollment` 配置接入主控 relay（`enrollment.controller_url` + `enrollment.relay.token_file` + 可选 `ca_file`），`enrollment.relay.name` 缺省即取 `node.name`（且禁止 worker 通过 `enrollment.relay.enabled=false` 静默关掉 relay）；现网尚未补齐 relay 的 worker 节点须在 M1 一并补齐并以节点名挂通 `/relay/<node_name>`。
  - 主控地址与 CA 统一从 `ControlSync`（`edge`）或 `Relay`（`worker` / `edge`）派生，不再另起冗余顶层字段；扩展 `LocalStatus.ControllerURL`（`server/app/local_admin.go`）在 `opts.ControlSync.PrimaryURL` 为空时自动读取 `opts.Relay.PrimaryURL`，供 `mindfs status` 与运维核验。
  - 跨节点路由时，目标节点的 `relayUrl`（`<controller_url>/relay/<node_name>`）是必选权威通道；若节点表额外配了直连 `url` 则作为可选直连路径（直连不可达自动回落到 `relayUrl`）。
  - 转发到主控的 HTTP 客户端复用 `ControlProxyOptions` 的 HTTPS + 可选 CA 校验规则（`server/internal/api/controlproxy.go:73-102`），并显式透传 `user=`。
- **离线/对账态的 `edge`（`pc`）行为**（设计默认）：
  - 在 `edge` 上，网关发往控制面的请求直接复用既有 `ControlProxy` 降级语义：主控在线时转发主控；`offline-local` 时落本地控制面副本；`reconciling` / `conflict-review` 冻结期写操作回 `409`。
  - 经主控 `/relay/<name>/` 访问其它远端节点的数据面请求，在主控不可达时直接失败返回 `503`（清晰提示主控离线）。
- **只读诊断兜底**（设计默认）：当本机 daemon 停服时，`mindfs status`、`mindfs node list` 等只读命令允许显式传 `--addr https://...` 直连目标节点排障；所有写操作均不走无网关兜底。

---

### 5.2 运行时感知、角色判定与极薄上下文注入

#### 两层注入分工
1. **进程级环境变量（节点级静态信息，全 3 类 harness 通用）**：
   - `MINDFS_MANAGED=1`
   - `MINDFS_NODE=<当前节点名>`
   - `MINDFS_ADDR=<本机回环基址，含部署前缀>`（如 `http://127.0.0.1:7331/mindfs`）
   - `MINDFS_CLI=<当前 mindfs 二进制绝对路径>`
   - `MINDFS_SKILLS_DIR=<物化后的内置 skill 目录绝对路径>`
   - 对每会话独立进程的 harness（Claude Code），额外注入 `MINDFS_CALLER_TOKEN=<token>` 作便利默认；但会话级提示词中仍携带 token，确保共享进程的 Codex / ACP 行为完全一致。

2. **会话级极薄上下文（权威身份，固定 ≤12 行，覆盖全生命周期）**：
   - **Claude Code & Codex**：每次 `OpenSession` / resume / rethread 都随 `DeveloperInstructions` 注入（与 `replyTips` 合并），确保重启、长对话、压缩后不丢失。
   - **Antigravity (ACP)**：在 `BuildPrompt` 的三个节点自动注入——① 首轮（`IsInitial`）、② 切 Agent 续跑（`prependSwitchHint`）、③ 压缩后首轮（未来 ACP 原生支持 session instructions 时升级为原生通道）。
   - **注入正文模板（不硬编码任何 HTTP 路径或业务字段）**：
     ```text
     [MINDFS_RUNTIME]
     Managed by MindFS (node=<node>, role=<chat|worker>, root_id=<root>, session_key=<key>[, task_id=<tid>[, node_run_id=<nrid>]]).
     CLI: `mindfs` (pass `--caller-token <tok>` if MINDFS_CALLER_TOKEN is unset; run `mindfs whoami` to verify).
     Skills: run `mindfs skill list` / `mindfs skill show <name>` (or read files under <skills_dir>) before managing sessions, tasks, workflows, or schedules.
     Rules:
     - Always use `mindfs` CLI for MindFS management and cross-agent communication; never bypass CLI to call raw internal `/api/*` endpoints directly.
     - (role=chat) Routine ops are self-managed; high-risk/global ops create a user approval card in this chat.
     - (role=worker) Focus on your assigned task/node output. Managing tasks/workflows directly is discouraged: low-risk writes require explicit confirmation + reason; scheduling/graph changes escalate to the task Router (`mindfs task escalate`); global/cross-task changes require user approval.
     ```

#### 调用者角色判定与令牌策略
- **角色判定（用户裁定 2a-A）**：
  - **`worker`（三层治理）**：凡是绑定看板任务的执行会话（`session.TaskID != ""`——包括 **Workflow 节点会话**和 **直连看板任务 `RunDirectActivity` 会话**）均归为 `worker`。
  - **`chat`（两层治理）**：不绑定任务的普通交互聊天会话（`session.Type == "chat"` 且 `session.TaskID == ""`）。
  - **`schedule` / `headless`**（用户裁定 2c-A）：由定时任务触发且无交互窗口的会话，或无 `caller_token` 的非 TTY 无头调用者；允许 L0/L1/常规 L2，**触及 L3 高危动作一律 fail-closed 拒执行**（返回退出码 `13` 与明确原因）。
- **`caller_token` 签发与防降权**（设计默认）：
  - 本机 Daemon 在内存中维护 `CallerRegistry`（或以进程启动随机密钥签发的 HMAC 短令牌），绑定服务端权威 `CallerIdentity{UserID, NodeName, RootID, SessionKey, TaskID, WorkflowRunID, NodeRunID, Role}`，**绝不信任客户端自报 `--role`**。
  - 定时任务会话可由服务端绑定 `Role=schedule` 的令牌；无 `caller_token` 的非 TTY 调用统一归入 `headless`（L3 直接 fail-closed），保证 Worker 故意丢弃 token 只会更严格、不可能提权。
  - 交互式 TTY 人工终端（无 `caller_token` 且 stdin/stdout 为 TTY）允许人工在终端确认后执行高危运维写操作（与 `G-I` 一致，定位为防误触工具护栏）。

---

### 5.3 内置 Skill 套件与零漂移分发

- **打包与物化**：源码位于 `internal/agentskills/skills/`，使用 Go `embed.FS` 编进 `mindfs` 单二进制；Daemon 启动时按版本戳原子物化到 `<mindfs-data-dir>/skills/mindfs/`（四端含无源码的 `wsl`/`fn`/`pc` 升级二进制即同步更新，彻底杜绝漂移）。
- **双消费路径**：
  1. 任意 harness 直接调 `mindfs skill list` / `mindfs skill show <name>` 按需拉取，零路径依赖；
  2. 提供 `mindfs skill sync`（显式触发或可选配置，默认不改写用户 `~/.agents` / dotfiles），可将内置 Skill 注册到本机各 harness 的 skill 发现目录。
- **一期 5 个聚焦 Skill（渐进式披露，单个 ≤120 行）**：
  1. `mindfs-core`：Meta-Harness 心智模型、`whoami`、多节点 `--node` 路由、退出码与 JSON 契约、两层/三层治理速查。
  2. `mindfs-sessions`：会话发现、建新会话、跨节点互聊（异步 vs `--wait`）、禁止 `session send` 穿透任务会话、防死循环与维护诊断。
  3. `mindfs-tasks`：看板任务创建/留言/推进/查询、Router 决策与转录排障、Worker 自管确认与 `task escalate`（fire-and-yield）规范。
  4. `mindfs-workflows`：workflow 目录查询、草稿创建、typed patch 校验与 dry-run、项目级新 workflow 自管发布 vs 全局/覆盖审批流程。
  5. `mindfs-ops`：多节点拓扑与健康、定时任务 `schedule`、审批卡查询与等待。

---

### 5.4 CLI 命令树与输出契约

挂在现有 `cli/cmd/mindfs_entry.go` 入口下，100% 保持既有服务启停标志、`profile`、`--status`、`<rootid> -task <n>` 兼容。

#### 命令树总览
| 域 | 子命令 | 说明 |
|---|---|---|
| 身份/状态 | `whoami`, `status` | 打印调用者身份（节点/账户/项目/会话/任务/角色）与本机/主控健康 |
| 节点/项目 | `node list\|info`, `root list\|add\|remove` | 发现四端节点在线态与角色、管理项目目录 |
| 会话/互聊 | `session list\|get\|read\|create\|send\|fork\|compact\|archive\|delete\|repoint\|diagnose` | 跨节点查/读/建/互发（支持 `--wait`）及维护 |
| 任务/升级 | `task list\|get\|overview\|create\|message\|start\|pause\|resume\|complete\|cancel\|terminate\|delete\|activities\|decisions\|router-transcript\|escalate` | 全生命周期管理、排障取证、Worker 向 Router 升级 |
| Workflow | `workflow list\|get\|available\|create\|patch-validate\|patch-apply\|dry-run\|publish\|proposals` | 复用现有 typed patch、dry-run 与发布 |
| 定时任务 | `schedule list\|create\|update\|delete\|run` | 管理节点级定时 Agent 任务 |
| 审批 | `approval list\|get\|wait\|cancel` | 查询/等待/撤回自己发起的待批动作 |
| Skill | `skill list\|show\|sync` | 列出/按需阅读/同步内置 Skill |

#### 通用标志与稳定退出码（设计默认）
- 全局标志：`--node <name>`（默认本机）、`--root <id>`（默认当前会话 root）、`--user <id>`（默认当前账户）、`--json`（stdout 非 TTY 默认紧凑 JSON，TTY 默认简洁表格）、`--caller-token <tok>`、`--confirm`、`--reason <text>`、`--wait`、`--timeout <duration>`、`--addr <url>`（仅只读排障兜底）。
- 退出码：
  - `0`：成功完成
  - `1`：运行时/网络/远端节点错误
  - `2`：参数校验或用法错误
  - `10`：Worker 自管软闸拦截（返回明确警告，需带 `--confirm --reason` 重试）
  - `11`：已成功升级交由任务 Router 裁决（fire-and-yield，返回 `event_id`）
  - `12`：已创建待用户确认卡（返回 `approval_id`，未传 `--wait` 时立即返回；传 `--wait` 则阻塞至终态）
  - `13`：用户拒绝、无人值守 fail-closed、CAS 冲突过期或等待超时

---

### 5.5 跨节点 Agent 互相对话（用户裁定：双模式 + 跨节点 + 禁穿透任务会话）

#### 新增与增强的服务端端点
1. **新建会话：`POST /api/sessions`**
   - 入参：`{ root_id, agent, model?, mode?, effort?, name?, worktree_mode?, branch? }`。
   - 复用 `usecase.Service.CreateSession` 与 `session.created` 广播，返回 `{ session_key, root_id, name, agent }`。
2. **结构化读取会话：`GET /api/sessions/{key}/messages?root=...&tail=10&max_chars=16000`**（设计默认）
   - 复用 `session.Manager` 窗口/块读取，返回最近 N 轮结构化对话（角色、发送方来源、最终正文与截断提示）。
3. **增强发消息：`POST /api/sessions/{key}/messages`**（扩展 `server/internal/api/http_session_message.go`）
   - **目标护栏（用户裁定 2b-A）**：当请求来自 Agent 通道（带 `sender` 或经 `/local/api/agent/*`）且目标会话绑定了看板任务（`target.TaskID != ""`）时，服务端与网关均返回 `409 Conflict (target_is_task_session)`，明确提示改用 `mindfs task message` 与该任务沟通，防止旁路消息绕过 Task Router。
   - 增加可选来源信封 `sender`：`{ from_node, from_root_id, from_session_key, from_agent, from_role, from_task_id, hop_depth, reply_mode }`。
   - **防死循环护栏**（设计默认）：由 A 触发的新出站消息自动递增 `hop_depth + 1`；超过上限（默认 `5`，最大可配 `10`）返回 `409 Conflict (loop_limit_exceeded)`。
   - **人机双可见**：投递给目标 Agent 的 prompt 前附 `[AGENT_MESSAGE from=<node>/<session_key> (agent=<agent>, role=<role>)]`；来源元数据落盘在目标会话 user exchange 上，前端对话流以轻标签标注「来自 `<node>/<会话名>`」。
   - 返回 `202 Accepted`：`{ root_id, session_key, request_id, turn_seq, queued, hop_depth }`。
4. **Relay 安全的分段等答：`GET /api/sessions/{key}/turns/{request_id}/wait?root=...&timeout=20s`**
   - 单次长轮询上限卡在 **20s**（安全低于 `relay.go:47` 的 `30s` 响应头超时）。
   - 终态（`completed` / `failed` / `cancelled` / `awaiting_user`）立即返回 `{ status, reply_text, exchange_seq, error }`；仍在 `queued` / `running` 则 20s 返回 `{ status: "running", elapsed_ms }`，由本机网关/CLI 自动续片直至终态或总 `--timeout` 到期（默认 `5m`，最大 `30m`）。
   - 目标 Agent 调 `ask_user` 等人工回答时返回 `awaiting_user` 并附提问摘要，避免发起方白等。

---

### 5.6 分层治理矩阵与 Worker → Router → 用户三层升级链

#### 治理裁决表（服务端网关强制执行）

| 操作类别 | 示例命令 | 日常 Agent（`chat`，两层） | 任务执行者（`worker`，三层） | 无人值守（`schedule`/`headless`） |
|---|---|---|---|---|
| **L0 只读 / 排障** | `whoami`, `status`, 各域 `list\|get\|read`, `task decisions`, `workflow dry-run\|patch-validate` | 直接放行 | 直接放行 | 直接放行 |
| **L1 协作对话** | `session create`, `session send [--wait]`（仅普通非任务会话） | 直接放行（带防环） | 直接放行（带防环） | 直接放行（带防环） |
| **L2 常规写** | `task create/message/start/pause/resume/complete`, `workflow create/patch-apply`（草稿）, 项目级**新** workflow 发布（尚无已发布版本）, `schedule create/update/run`, `session fork/compact/archive` | **自管**：直接放行 | **本任务/本会话内低风险写**（`task message`、项目草稿 `workflow create/patch-apply`、`session compact`）：**第 1 层 Worker 自管**——首次拒返退出码 `10` + 警告；带 `--confirm --reason` 放行并强制写入任务活动流审计。 | 允许常规写（遵循各自参数校验） |
| **L2-W 任务调度变更** | Worker 请求重试/跳过/取消节点、改运行中图、暂停/取消/重开本任务、派生子任务 | 日常 Agent 按 L2 自管（其中强停/取消运行中任务归 L3） | **第 2 层 Router 裁决**：不直接改库，经 `mindfs task escalate` 写入持久化 `worker_request` 事件进本任务 Router 账本（退出码 `11`，fire-and-yield）。 | 不适用（非任务会话）或拒绝 |
| **L3 高危 / 共享 / 破坏性写** | 发布或覆盖**全局** workflow、覆盖**已有已发布** workflow、删除任务、删除会话、强制终止/取消运行中任务（尤其非本任务/跨节点）、删除 workflow 草稿、删除定时任务 | **第 2 层 用户确认**：服务端拦截，在发起者当前聊天流建确认卡（退出码 `12`，支持 `--wait`）。 | **第 3 层 用户审批**：由 Worker 直接触发或由 Router 调 `router_create_approval` 升级，在任务活动流落审批卡。 | **fail-closed 拒执行**（退出码 `13`，用户裁定 2c-A） |

#### Workflow 草稿与发布的统一口径（设计默认，消除既有冲突）
1. **草稿编辑归 L2，发布归 L2/L3**：`workflow create` 与 `workflow patch-apply` 修改的是草稿（不影响已发布版本和运行中 Run），因此对日常 Agent 归 L2，避免每次局部 patch 都弹审批卡；真正的审批门禁设在 `workflow publish`（带 diff 摘要与 `base_draft_revision` CAS 校验）。
2. **「新项目级 workflow」判据修正**：`mindfs workflow publish <id>` 基于现有草稿（`id` + 当前 `revision`）发起发布；判断「是否需要审批」的规则为：`scope == "global"` **OR** 该 `workflow_id` **已有至少一个已发布版本**（区别于 `store.WorkflowExists(id)` 把刚建的草稿也判为已存在）。因此日常 Agent `workflow create`（项目级）→ `patch-apply` → `dry-run` → 首次 `workflow publish` 可流畅自管；一旦已发布过，后续再发布升级或提升为全局一律进 L3 审批。
3. **单一审批源**：日常聊天会话触发 L3 workflow 发布时，**仅**在发起端 `action_approvals` 建一张审批卡（载荷含 `workflow_id`、`scope`、`base_draft_revision` 与变更摘要），人类点批准后由发起端网关直接调用主控发布端点并校验 `base_draft_revision` CAS；不再同时向控制面 `WorkflowStore.publish_proposals` 写第二条待批记录，避免双存储状态撕裂。

#### 第 2 层 Worker → Router 升级细节（用户裁定 3A + 工程默认）
- 在 `server/internal/kanban/router_event_types.go` 新增持久化事件类型：`RouterEventWorkerRequest RouterEventKind = "worker_request"`；**允许 `RunID == ""`**（与 `direct_stalled` / `turn_settled` 同口径，完整支持直连看板任务 `RunDirectActivity`）。
- 载荷遵守 `RouterEventMaxPayloadBytes = 8192`，字段：`{ worker_session_key, node_run_id?, requested_action, target, params, reason }`。
- **生命周期为严格 fire-and-yield**（设计默认）：`mindfs task escalate` 落库事件、往任务活动流写入可见的「Worker 升级请求」条目后立即以退出码 `11` 返回（不提供回合内 `--wait`），提示 Worker 结束当前回合把控制权让给 Router，从而避免与 `router_prompt.md` Rule 20（禁止改动 `running` 态节点）冲突。
- **非 `coordinate` 模式回退**（设计默认）：若该节点 `router.mode != coordinate`（或请求依赖监管动作而 `router.supervision.mode != on`），网关不写一条无人消费的孤儿事件，而是明确提示并**直接降级为任务活动流里的 L3 用户审批卡**（退出码 `12`）。
- **Router 工具范围（用户裁定 3A）**：
  - M3 **不扩容** `patch_run_graph` / `pause_task` / `spawn_task` 等新执行工具，保住 Router 既有的单任务边界；
  - 仅给 Router 新增一个 `router_create_approval` 工具：既有工具可处理的请求（如 `retry_node` / `skip_node` / `cancel_node` / `save_workflow` / `deliver`）由 Router 直接裁决执行；超出既有工具范围或 Router 认为需要人拍板的请求，由 Router 评估并附上理由调用 `router_create_approval` 生成第 3 层可执行 L3 审批卡（或明确驳回并经 `deliver` 告知 Worker）。

---

### 5.7 统一待批动作账本（Action Approval）与聊天流确认卡

#### 持久化与隔离模型
- 在发起端按账户存储 `action_approvals` SQLite 表（账户私有 `MetaDir()`，重启存活）：
  - `id`（`appr_...`）、`user_id`
  - 归属锚点：`origin_node`、`origin_root_id`、`origin_session_key`、`origin_task_id`
  - 发起信息：`caller_role`、`caller_agent`、`reason`
  - 目标与载荷：`target_node`、`target_root_id`、`action_kind`、`summary`、`payload_json`、`precondition_json`（CAS 锚点，如 workflow `base_draft_revision`、目标资源 `updated_at/status`）
  - 状态机：`pending` → `approved` → `executed` | `failed`；或 `pending` → `rejected` | `cancelled` | `expired`（默认 TTL 24 小时，设计默认）
  - 决断结果：`decision_note`、`result_json`、`created_at`、`decided_at`、`expires_at`
- **工具面审批护栏（用户裁定 1A）**：
  - 批准/拒绝端点 `POST /api/approvals/{id}/decide`（`{ decision: "approve"|"reject", note? }`）**绝不注册到 `/local/api/agent/*` 网关**；
  - 显式拒绝携带 `X-MindFS-Caller-Token` 或 `X-MindFS-Local-CLI-Token` 的请求，并复用类似 `transferBrowserOriginAllowed` 的同源浏览器请求头校验（保留 `G-I` 免登录体验）。

#### 审批闭环与前端聊天流卡片
1. **落卡与通知**：网关拦截 L3 动作 → 只读预检提取 CAS 锚点 → 写入 `action_approvals(pending)` → 广播 WS `approval.created` 并在发起会话流/任务流挂载内联卡片 → 更新会话 `aux_flags` 等待提示，同时触发 WebPush 及**只读飞书提醒通知**（附跳转 MindFS Web UI 审批链接，用户裁定 4A）。
2. **CLI 响应**：未传 `--wait` 时返回退出码 `12` + `{ approval_id, summary }`；传 `--wait` 时经 `/local/api/agent/approvals/{id}/wait` 分片长轮询（每片 ≤20s）等用户决断。
3. **点击后代发执行**：用户在前端卡片点「批准并执行」→ 发起端 Daemon 原子 CAS 将 `pending` 置为 `approved` → 校验前置条件未漂移 → 本地执行或经跨节点路由代发至主控 / 目标 `--node` 执行 → 写回 `executed`/`failed` 与 `result_json` → 广播 `approval.updated` → 唤醒 `--wait` 中的 CLI 返回最终结果。

```text
┌─ ⚠️ 需要你确认 · 跨节点操作 ──────────────────────────────┐
│ 删除会话：pc-wsl / mindfs / "旧调试会话" (claude-1796...)  │
│ 发起者：日常 Agent (antigravity) · 目标节点：pc-wsl        │
│ 原因：该会话已为空转残留，清理后释放列表                   │
│ ▸ 查看请求详情 (JSON / CAS 锚点)                          │
│ 备注（可选）：[                                         ] │
│                         [ 拒绝 ]   [ 批准并执行 ]         │
└───────────────────────────────────────────────────────────┘
```
- 终态原地保留在会话/任务时间线中（显示「已批准并执行」或「已拒绝」与时间），全程可审计。

---

## 6. 分阶段交付路线（Milestones）

1. **M1：底座、全员 Worker Relay 基线与透明感知**
   - Worker 必配 relay 基线：`cli/cmd/relay.go` 强制 worker 默认启用 relay 并以 `node.name` 命名、`server/app/local_admin.go` 从 `opts.Relay.PrimaryURL` 补齐 `LocalStatus.ControllerURL`、核验并补全现网所有 worker 的节点名 relay；
   - `/local/api/agent/*` 本机网关骨架、`local-cli-tokens.json` 补 `prefix/node_name`、跨节点 HTTPS+CA 路由器（`relayUrl` 必选、直连 `url` 可选；`edge` 复用 `ControlProxy` 语义）；
   - `CallerRegistry`（含 `chat` / `worker` / `schedule` / `headless` 判定）+ 三类 harness（Claude / Codex / ACP）会话级极薄注入（含切 Agent 与压缩后补注）；
   - `internal/agentskills` 二进制 `embed` + 启动物化 + `mindfs skill list/show/sync`；
   - 只读与拓扑 CLI：`whoami` / `status` / `node` / `root`。
2. **M2：跨节点 Agent 互相对话**
   - `POST /api/sessions`、`GET /api/sessions/{key}/messages`、增强 `POST /api/sessions/{key}/messages`（来源信封 + 防环跳数 + 禁穿透任务会话 `409` + 前端来源轻标签）、Relay 安全 20s 分片等答 `GET /api/sessions/{key}/turns/{id}/wait`；
   - `mindfs session ...` 完整命令组（含跨节点 `--wait` 实测）。
3. **M3：任务与 Workflow CLI + Worker 三层治理（至 Router）**
   - `mindfs task ...`、`mindfs workflow ...`（含修正后的「尚无已发布版本」判据）、`mindfs schedule ...`；
   - 治理策略引擎（L0/L1/L2/L2-W）、Worker 首次警告 + `--confirm --reason` 活动流留痕；
   - `RouterEventWorkerRequest`（支持 `RunID == ""`）、`mindfs task escalate`（fire-and-yield + 非 `coordinate` 回退 L3）、Router 新增 `router_create_approval` 工具与消费闭环。
4. **M4：统一审批账本 + 前端聊天流确认卡（L3 硬防线）**
   - `action_approvals` 持久化存储、与 workflow 发布 CAS 对齐、`POST /api/approvals/{id}/decide`（工具面防绕过 + 同源校验）、跨节点延迟代发执行与 `--wait`；
   - 前端聊天流/任务流内联确认卡、WS `approval.created/updated` 增量同步、会话等待徽标与只读飞书/WebPush 提醒；
   - 全量 Go/前端测试、`e2e/live/` 跨节点验证与 `upstream-customizations.yaml` 收口。

---

## 7. 留给实施者的决策空间（What's Left to the Builder）

以下实现细节由后续编写计划与实施阶段自行敲定，不改变对外行为契约：
- `/local/api/agent/*` 内部是采用 REST 映射还是动作 RPC 形态（只要遵守回环网关边界、退出码与治理裁决点）。
- `action_approvals` SQLite 表索引、过期清理周期与具体 migration 序号。
- CLI 参数解析方式（沿用标准库分层 subcommand 或轻量库，兼顾二进制体积与既有 flags 兼容）。
- 5 个内置 Skill 文件的具体行文与示例细节。
- 前端确认卡的组件拆分、响应式样式与国际化 key 命名。