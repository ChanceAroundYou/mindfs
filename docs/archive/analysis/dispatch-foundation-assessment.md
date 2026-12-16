# Dispatch 作为 Workflow 底座的可行性评估

> 状态：评估稿（只读调研，不含方向性改动）
> 后续决策（2026-12-10）：方案 B（分层共存）未采纳，改为统一收束，见 [unification-plan.md](../specs/dispatch-unification-plan.md)
> 日期：2026-12-10
> 范围：`internal/dispatch`、`server/internal/dispatchjob`、workflow 引擎（`server/internal/kanban`）、MCP/CLI 接口
> 证据基线：HEAD `f2238ded`；cross-node 真机验证仅到「隔离实例 + 单节点不可达（exit 7）」，控制器重启后的 pc-wsl/fn 真机派发尚未执行（见 §7）

## 0. 结论先行

**不把 dispatch 改成 workflow 的运行底座；两者分层共存，共享「模型目录 + 回执契约」这一层。**

理由：dispatch 与 workflow 节点是两种**不同原语**，不是同一件事的两种实现。

- dispatch = **无状态、一次性、fail-closed、模型必须显式且在白名单内、无会话延续、无 worktree、只产一份回执**。
- workflow 节点 = **有状态、会话可延续、worktree 隔离、验收/写证据门禁、可取消、可并行的 DAG 节点**。

把 dispatch 当底座，workflow 会丢掉会话延续/子会话流式事件/worktree 生命周期/验收与完成校验/有界取消——这些正是 session Manager 已经做好的东西，要在 dispatch 里重建等于重写一遍 session 层。反向把 workflow 语义塞进 dispatch，也等于在一个一次性原语上重建 DAG 引擎 + 验收。两条都不划算。

真正值得统一的只有**契约**（离散、可复用、不绑执行模型）：模型目录/白名单、回执结构、退出码词汇、harness 适配器注册表。这三样统一后，workflow 可以**借用** dispatch 作为「叶子节点的一次性跨节点执行器」，但 DAG/会话/worktree/验收仍留在 kanban 引擎。

## 1. 现状：三条并行的执行路径

| 层 | 入口 | 执行后端 | 导入关系 |
|---|---|---|---|
| **dispatch 核心** | `internal/dispatch` | 直接起 harness 子进程（claude/codex）或 MindFS adapter | 仅被 `dispatchjob` 与 CLI 导入 |
| **dispatch 跨节点** | `server/internal/dispatchjob` | 目标节点上的 `dispatch.Run`，异步 job + 长轮询 | 导入 `internal/dispatch`；被 `http_dispatch_jobs.go` / `http_local_agent_dispatch.go` 调用 |
| **workflow 引擎** | `kanban` DAG driver | `usecase.Service.SendMessage` → session Manager → agent 运行时 | **不导入任何 dispatch 包** |

关键证据：

- `internal/dispatch` 的导入方只有 `cli/cmd/agent_cli_dispatch.go:13`、`cli/cmd/agent_cli_mcp.go`、`server/internal/dispatchjob/{remote,service}.go`（`grep -rl '"mindfs/internal/dispatch"'`）。
- workflow 节点执行：`kanban/workflow_executor.go:17` `RunWorkflowNodeAttempt` → 端口 `WorkflowNodeRunner`（`workflow_node_executor.go:99`，在 `server/app/workspace.go:421` 注入 `AppContext`）→ `appcontext_workflow.go:158` `RunWorkflowNode` → `:284` `executeWorkflowTurn` → `:313` `uc.SendMessage(Router: s.Kanban)` → session Manager/agent 运行时。全程**不 spawn harness 进程**，也**不经过 `internal/dispatch`**。
- dispatch 跨节点：`dispatchjob/service.go:181` `dispatch.Run(context.Background(), …)`，job 存内存、异步、长轮询最多 20s（`MaxWait`）。

**一句话**：workflow 走「会话/流式/可续跑」这条路；dispatch 走「一次性子进程 + 回执」这条路。二者只在 MindFS session 这一后端上有交集（dispatch 的 `mindfs` adapter 会建一条 MindFS 会话），但代码路径完全分开。

## 2. 语义差异（决定「能不能统一」的核心）

| 维度 | dispatch | workflow 节点 |
|---|---|---|
| 状态 | 无状态，一次性 | 有状态，可续跑/重试/循环 |
| 会话延续 | 无（每次独立） | 有：`EnsureWorkflowNodeSession`（`appcontext_workflow.go:57`），策略 `per_node`/`per_run`，默认 policy `run` |
| 子会话/流式 | 无，只回文本 | 有：`OnSubSessionCreated`/`OnSubAgentAttached`/`OnUpdate` 全量事件（`appcontext_workflow.go:336-385`） |
| worktree | 无 | 有：`PrepareWorkflowNodeWorktree`（`service_workflow_workspace.go:45`）+ 独立树合并 `:145` |
| 验收/完成 | 无 | 有：`evaluateAcceptanceItems`（`workflow_acceptance.go:121`）、`EvaluateCompletion`（`workflow_completion.go:135`）、独立 verifier 回合 |
| 写证据门禁 | 无 | 有：`workflowWriteCounter` 统计本轮流式写工具调用（`appcontext_workflow.go:184-187`），与「说做完了」核对 |
| 取消 | **无**（见 §4-1） | 有：`CancelWorkflowNode` → `usecase.CancelSessionTurn`，会话层自带超时（`appcontext_workflow.go:247`） |
| 模型选择 | **显式必填 + manifest 白名单，无模型即 fail-closed** | 节点 `Params["model"]` > `WorkflowDefaults.Model` > **空（即 harness 默认）** |
| 跨节点 | 有（scheme C，节点 token） | 无（节点在会话所在机器跑） |
| 并行 | 无（一次一个 job） | 有：`workflow_parallel.go:85` |

> **最重要的一处语义分歧**：dispatch 明令「缺省显式模型永远到不了 harness 默认」（`internal/dispatch/types.go` 包注释、`manifest.go` 白名单）；而 workflow 允许 `model` 为空并回落到 harness 默认（`workflow_types.go:96-101`、`workflow_node_executor.go:66-82`）。也就是说，**同一套系统里，dispatch 杜绝的「未审模型静默运行」，workflow 是允许的**。这是要先收敛的一致性缺口，不是底层架构问题。

## 3. 三个选项

**A. dispatch 成为 workflow 底座（workflow 节点改为调 dispatch）**
- 代价：workflow 丢会话延续、子会话流、worktree、验收门禁、有界取消、并行——全部要在 dispatch 上重建。
- 结论：**不推荐**。等于用一个一次性原语重写一个有状态 DAG 引擎。

**B. 分层共存 + 共享契约（推荐）**
- dispatch 维持「唯一经过校验的一次性 harness 入口」；workflow 维持会话/DAG/worktree/验收。
- 只统一三样契约：① 模型目录/白名单（`manifest.go`）；② 回执结构与退出码词汇（`types.go`）；③ harness 适配器注册表（`Registry()`）。
- 落地动作：workflow 的模型选择**引用** dispatch 的 allowlist（拒绝未审模型，而不是静默回落 harness 默认）；可选地把 dispatch 暴露成一种**叶子节点能力**（见下）。
- 代价最小、风险最低、保留各自所长。

**C. 暂不统一**
- 维持现状（三条并行路径）。代价：上面那处「未审模型静默运行」的一致性缺口继续存在；跨节点一次性执行无法被 workflow 借用。

**推荐 B。** 并给出一个具体、克制的「借用」形态：

> **workflow 新增一种叶子节点能力：一次性跨节点 dispatch。** 纯生成/纯校验类节点（不需要 worktree、不需要多轮会话）声明 `capability: dispatch` 时，走 `dispatchjob` 的跨节点一次性执行并拿回执；DAG 驱动、会话、worktree、验收仍由 kanban 负责。这样 workflow 借到「跨节点 + 白名单 + 回执」，而不把 DAG 引擎压到一次性原语上。

## 4. 能力缺口清单（按优先级）

### P0 — 安全/正确性，建议先做
1. **dispatch 任务无取消路径**。`dispatchjob.Service` 没有 Cancel；`run` 用 `context.Background()`（`service.go:181`），提交后无法中止。一个最长 6h 的 job 只能等超时。需：可取消 ctx + `cancel` 路由/方法。
2. **运行中 job 无法回收**。`evictLocked` 只清 `endedAt` 非零的 job（`service.go:252`），运行中的永远不淘汰；一旦全是在跑 job，`len>=max` 也会 `break`，map 可超过 `MaxJobs`。需：孤儿 job 回收 + 运行态超出上限时的策略。
3. **未审模型静默运行（workflow 侧）**。模型为空回落 harness 默认（§2）。需：workflow 模型选择走 dispatch allowlist，未在白名单即拒绝。
4. **嵌套/递归无深度预算**。dispatch 的 prompt 可再让被派发的 agent 调 dispatch（MCP `dispatch` 工具），无最大深度、无循环防护。需：深度 header（如 `X-MindFS-Dispatch-Depth`）超过阈值 fail-closed。

### P1 — 运维/可观测
5. **无集中回执归档/检索**。job 存内存、TTL 10min、重启即失；回执只在调用方存活期内可取。需：可查询的回执索引（落盘或 DB）。
6. **远程派发无结构化审计**。token 拦了未授权，但没有「谁在何时向哪个节点派了什么 harness/模型、exit 为何」的审计行。需：每次远程 dispatch 记一行审计（origin_node、user、harness、model、target、exit）。
7. **hasee 类不可达节点无运维路径**。exit 7 是正确 fail-closed，但节点挂掉时既查不到目标侧 job、也拿不到远端回执。需：节点不可达时的运维兜底（远端 job 查询 / 明确诊断出口）。

### P2 — 目录/能力
8. **manifest 模型目录为静态内置，无自动更新**。`manifest.go` 是编译期白名单；网关模型目录变化需手动改。需：可配置/可拉取的模型目录（评估后再决定是否自动化）。
9. **MCP/CLI 无 job 生命周期接口**。见 §5。

### 待真机验证（不是缺口，是尚未证实的假设）
- 控制器重启后 `--node pc-wsl` / `--node fn` 的真机成功路径。当前只有隔离实例成功 + 单节点不可达（exit 7）两类回执。

## 5. MCP / CLI 更新建议

**现状（先说清楚，避免重复造）**：MCP 的 `dispatch` 工具**已经带 `node` 参数**（`cli/cmd/agent_cli_mcp.go:124`，`dispatchOnce` 实现 `:234`），CLI `mindfs dispatch` 也已有 `--node`（`cli/cmd/agent_cli_dispatch.go`）。**跨节点从 MCP/CLI 已经可用**，不需要再加 node 透传。

缺的是**job 生命周期**：

| 建议新增 | 作用 | 依赖 | 改动面 |
|---|---|---|---|
| `dispatch_status <job>` | 长任务/调用方超时后取回 job 状态与回执 | 无（`GET /api/dispatch/jobs/{job}` 已有） | 仅 MCP/CLI，无后端改动 |
| `dispatch_cancel <job>` | 中止在跑 job | 需后端取消（缺口 1） | `dispatchjob/service.go`（可取消 ctx + Cancel 方法）、`http_dispatch_jobs.go`、`http_routes.go`（新增 `DELETE /api/dispatch/jobs/{job}`）、MCP/CLI |
| `dispatch_receipt <job>` | 跨进程/重启后读回执 | 需持久回执（缺口 5） | 回执存储 + 路由 + MCP/CLI |

可选项：`GET /api/dispatch/manifests`（返回各 harness 的白名单模型），让调用方在派发前校验模型，而不是等到 `exit 4 (unsupported model)` 才失败；改动面 `manifest.go` 暴露 + 一条 GET 路由 + MCP 读工具。

**优先级**：`dispatch_status` 零后端改动、立刻可加；`dispatch_cancel` 与缺口 1 绑定一起做；`dispatch_receipt` 与缺口 5 绑定。

## 6. 推荐路线图

**先做（P0 + 零成本可观测）**
1. 缺口 1 + 2：job 可取消 + 孤儿回收（同时解锁 `dispatch_cancel`）。
2. 缺口 6：远程派发审计行（低成本、立刻提升可追责性）。
3. `dispatch_status` MCP/CLI 工具（零后端改动）。
4. 缺口 4：嵌套深度预算（安全兜底，防止递归派发）。

**再做（一致性 + 目录）**
5. 缺口 3：workflow 模型选择引用 dispatch allowlist（收敛「未审模型静默运行」）。
6. 可选叶子能力：workflow 纯生成/校验节点走 `dispatchjob` 跨节点一次性执行（选项 B 的「借用」形态）。
7. 缺口 5 + `dispatch_receipt`：持久回执与检索。
8. 缺口 8：模型目录可配置化（评估后再决定是否自动拉取）。

**等控制器重启后的真机验证**
9. 在重启后的控制器上跑真实 `--node pc-wsl` / `--node fn`，产出成功回执；在此之前，「跨节点生产可用」只是隔离实例级结论。
10. 缺口 7 的 hasee 类不可达运维路径，放在真机验证拿到可达/不可达两态回执之后再定形态。

## 7. 证据强度与边界

- 「三条路径并行、workflow 不经过 dispatch」：**已确立**（导入关系 + 执行链逐段核对）。
- 「dispatch 无取消 / 运行中 job 不回收 / 回执不持久」：**已确立**（`service.go` 全文：无 Cancel、`context.Background()`、`evictLocked` 只看 `endedAt`）。
- 「workflow 允许空模型回落 harness 默认」：**已确立**（`workflow_types.go:96-101`、`workflow_node_executor.go:66-82`）。
- 「跨节点真机生产可用」：**未确立**，仅有隔离实例成功 + 单节点 exit 7 两类回执；真实 pc-wsl/fn 派发待控制器重启后验证。
- 本文不含任何方向性代码改动；§6 各项均为建议，需你拍板后再进入执行。