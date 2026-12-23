# MindFS 看板、Router 与 Workflow 生命周期重构执行计划

> Scope IDs: G-WTQ（claimed 2026-12-19T12:02Z）

**版本：2026-12-19 · 统一修订稿 · S0–S12 已批准，实施中；生产窗口另批**

**执行索引**：第十八章为阶段依赖，第十九章为验收矩阵，第二十三、二十四章为最终工具与权限契约。S0–S12 在同一独立工作树内实施，独立模块并行，集成按阶段验收。S13 仅作另行授权的运维清单。

**不是在现有状态机上继续打补丁，而是重新划分业务对象、执行机制和决策职责，彻底移除不再需要的旧机制。**

整个改造在同一个独立 worktree 内完成，按依赖顺序实施、分阶段验证，中间不部署、不重启。全部完成后再统一处理生产环境。

---

# 一、范围与依据

## 1.1 本次重新核对的文档

| 文档 | 本次处理 |
|---|---|
| `docs/plans/2026-12-14-workflow-router-freedom.md` | 补入 Router 自主调度、运行副本编辑、上下文输入、工作区并发规则 |
| `docs/archive/plans/2026-12-15-router-deliver-nil-user-activity.md` | 检查无来源留言的事件回合投递 |
| `docs/archive/plans/2026-12-15-router-output-convergence.md` | 合并 Router 输出及动作收敛要求 |
| `docs/archive/plans/2026-12-16-workflow-node-status-narrowing.md` | 由本次最终状态模型替代 |
| `docs/archive/specs/2026-12-17-router-workflow-node-resource-design.md` | 恢复 Workflow、Runflow、资源管理、切换与审批设计 |
| `docs/archive/plans/2026-12-17-workflow-runflow-router-redesign.md` | 检查原架构重构是否真正完成 |
| `docs/archive/plans/2026-12-17-router-tool-object-refactor.md` | 合并工具命名及权限边界 |
| `docs/archive/plans/2026-12-18-kanban-node-state-and-exec-profile.md` | 合并执行配置、模型校验及节点状态修正 |
| `docs/archive/plans/2026-12-18-router-workflow-lifecycle-convergence.md` | 合并重复决策、副作用、恢复、审批和结算问题 |
| `docs/archive/plans/2026-12-19-router-conversational-turn-input.md` | 保留已经完成的普通对话输入改造，继续处理剩余成本问题 |
| `docs/analysis/2026-12-19-kanban-router-lifecycle-audit.md` | 本次实际故障回放和验收依据 |

归档不再作为功能已经完整实现的证明。每一项以当前代码、测试和实际运行行为重新判定。

**历史文档与本次讨论冲突时，以本次已经确认的决策为准。**

例如，原设计中的 NodeRun、每次重试创建新 attempt、主会话策略、审批 proposal、旧状态枚举等，不再照旧恢复。

## 1.2 已有工作基础

当前主分支已经包含：

- Router 回合输入改为普通对话消息。
- 对上述对话输入遗留问题的修正。
- Router/Workflow 生命周期审计文档。
- 此前部分执行配置校验、审批执行保护、节点状态修复等实现。

重新查到原有独立工作树：

`/home/xiaokubao/projects/worktrees/mindfs/router-session-authority`

当前分支为 `fix/router-session-authority`，已快进至 06ab90ce。

开发及验证仅在此持久工作树进行。

## 1.3 必须覆盖的实际问题

以下数字来自之前的运行审计记录，属于历史故障基线，不代表当前线上仍然保持相同数量。

| 编号 | 实际问题 | 历史证据 |
|---|---|---|
| F01 | Router 上下文与 token 消耗失控 | pc-wsl 24h 339 次决策，49.4M prompt tokens |
| F02 | 无变化心跳持续唤醒 Router | home #35，28 次决策中 27 次心跳 |
| F03 | 事件及日志空转 | 37,125 条 `step_observed`，24h 4,601 条 Step 记录失败 |
| F04 | Router 超时、空决策、动作参数错误 | 23 次 failed、6 次 rejected |
| F05 | 工具不可用、占位工具、旧工具名 | 事件回合工具生命周期及模型调用异常 |
| F06 | 结算额度耗尽后事件直接丢弃 | 11 次 budget exhausted |
| F07 | Router 无法修复节点或修改调度 | 14 次 `turn_settled failed` |
| F08 | 留言忙时拒绝、直递 Worker | 67 条失败的 `agent_reply` |
| F09 | 同一决策重复执行相同动作 | 重复 message、say、answer |
| F10 | Outbox 死信及重启污染 | unknown 56、blocked 21、needs_user 9 |
| F11 | Task 成功但节点仍未结束 | 5 个 success Task 存在非终态节点 |
| F12 | 等待外部执行错误归为等待用户 | 9 条 waiting_user 中 7 条 blocked、2 条 silent |
| F13 | 重试反复新建会话 | #69、#141、#47、#135 等 |
| F14 | 条件节点异常导致整个任务无法继续 | 条件计算失败、Router 无法修改或切换 |
| F15 | 收尾路径异常、重复合并和收尾循环 | #65、#67、#26、#23 等 |
| F16 | 执行配置错误直到运行时才暴露 | agent required、非法 model、无效 Workflow |
| F17 | 重启恢复重复触发、终态任务被唤醒 | `turn_interrupted` 重复派发 |
| F18 | 普通 Ask 与审批接线不完整 | 任务投影、会话卡、独立审批库分离 |
| F19 | 生产数据库被测试探针污染 | pc-wsl #123–#127 |
| F20 | 测试临时目录泄漏 | Kanban 模板临时目录未随测试生命周期释放 |
| F21 | 非 Git 目录反复执行 Git 探测 | 周期性 `rev-parse` 错误日志 |
| F22 | 上下文压缩失败、429、流中断 | #134、#141、#70、#68 等 |

这些问题全部纳入本轮，没有因为后面讨论架构和 Ask 而移出范围。

---

# 二、最终架构

## 2.1 核心原则

1. **Router 是 Task 的主控。**
2. **所有普通任务留言必须先交给 Router。**
3. **Workflow 是静态定义，Runflow 是运行副本。**
4. **Node 是唯一执行节点对象，不存在 NodeRun。**
5. **Node 持续使用当前 Session，不因继续、恢复或重试自动更换。**
6. **对话历史由 Session 转录负责，不额外建立任务消息历史。**
7. **待投递消息、待回答问题必须持久化。**
8. **系统负责执行可靠性，Router 负责理解和决策。**
9. **失败不等于取消，等待不等于等待用户。**
10. **不保留旧接口、旧命名、旧业务模型及运行时兼容层。**

## 2.2 业务对象关系

```text
Task
 ├── Router Session
 │
 ├── 当前 Runflow
 │    ├── Workflow 图快照
 │    ├── Node A
 │    │    ├── Current Session
 │    │    ├── History Sessions
 │    │    └── Worktree（可选）
 │    ├── Node B
 │    ├── Node C
 │    └── 路由、依赖、循环与执行配置
 │
 ├── 历史 Runflows
 ├── Worktree 注册信息
 └── 待处理信息
      ├── QueuedMessage
      └── PendingAsk

Workflow
 └── 可编辑、可保存的静态定义
      └── 创建 Runflow 时复制
```

核心业务对象只有四类：

| 对象 | 职责 |
|---|---|
| Task | 用户目标、任务生命周期、Router 管理入口 |
| Workflow | 可重复使用的静态流程定义 |
| Runflow | 某个 Task 实际使用的流程运行副本 |
| Node | Runflow 中的具体执行节点 |

Session、Worktree、QueuedMessage、PendingAsk 是执行资源或支撑对象，不再扩展出一套独立的任务执行模型。

---

# 三、最终状态模型

## 3.1 Task：4 个状态

| 状态 | 用户显示 | 含义 |
|---|---|---|
| `pending` | 未开始 / 待处理 | 尚未启动，或暂时没有正在推进的执行 |
| `running` | 运行中 | 存在实际执行中的工作 |
| `success` | 已完成 | 满足任务完成条件 |
| `cancelled` | 已取消 | 用户或主控明确决定不再执行 |

通过 `started_at` 区分：

| 条件 | UI |
|---|---|
| `pending` 且 `started_at` 为空 | 未开始 |
| `pending` 且 `started_at` 非空 | 待处理 |

删除：

- `paused`
- `waiting_user`
- `fail`

### 状态规则

- Node 失败不自动导致 Task 失败。
- Runflow 失败不自动导致 Task 取消。
- 超时、预算耗尽、调用失败、等待外部条件均不自动取消。
- 不自动归档。
- 运行中的任务需要取消时，先停止实际执行，再完成显式取消。
- 已完成任务不能被旧事件、重启恢复或后台扫描重新唤醒。
- 归档是普通任务管理操作，不是新增 Task 状态。用户可用 `mindfs task archive <task_id>` 归档成功或取消的任务，用 `mindfs task unarchive <task_id>` 取消归档；支持 `--node` 和 `--root`。取消归档不恢复执行，也不改变终态。列表默认包含已归档；`mindfs task list` / MCP `task_list` / `GET /api/tasks` 用 `archived=all|only|exclude` 过滤（默认 `all`），工作台 overview 始终隐藏已归档；受管 Agent 可直接使用 CLI 或 MCP `task_archive` / `task_unarchive`，Router 对当前任务使用 `router_archive_task` / `router_unarchive_task`，均无需审批。

**历史迁移例外：旧 Task 的 `fail` 一次性迁移为 `cancelled`，保留原失败原因和迁移来源。**

## 3.2 Workflow：无运行状态

Workflow 只保存：

- 图定义。
- 节点及依赖。
- 参数。
- 执行配置。
- 完成条件。
- revision。

没有运行中、失败、暂停或完成等状态。

## 3.3 Runflow：5 个派生状态

| 状态 | 含义 |
|---|---|
| `pending` | 尚未开始实际推进 |
| `running` | 正在执行或已经开始但仍有正常待推进节点 |
| `success` | 有效执行路径已经完成 |
| `fail` | 存在未解决的失败节点 |
| `cancelled` | 此运行副本被明确终止 |

Runflow 状态统一由后端计算，不再额外维护一个可独立写入的状态字段。

### 派生优先级

| 优先级 | 条件 | 结果 |
|---|---|---|
| 1 | Runflow 已明确终止 | `cancelled` |
| 2 | 存在实际运行节点 | `running` |
| 3 | 存在未解决的失败节点 | `fail` |
| 4 | 已完成部分节点，仍有待推进节点 | `running` |
| 5 | 有效路径全部成功或合法跳过 | `success` |
| 6 | 其他 | `pending` |

补充约束：

- 空图不能被误判为成功。
- 条件未选择的分支不阻塞完成。
- 必须执行的节点被取消后，不能直接视作成功。
- 历史 Runflow 不因当前 Task 取消而被改写。
- Runflow 成功不等于 Task 必然成功，后者仍需完成任务级验收和必要收尾。

前端彻底删除自己的第二套聚合逻辑。

## 3.4 Node：6 个状态

| 状态 | 含义 |
|---|---|
| `pending` | 等待依赖、资源、回答、外部条件或恢复 |
| `running` | 存在真实执行中的回合 |
| `success` | 节点执行完成 |
| `fail` | 节点实际执行失败 |
| `skipped` | 条件路径未选中或被明确合法跳过 |
| `cancelled` | 明确决定不再执行该节点 |

删除：

- `queued`
- `waiting_user`
- `unknown`

`pending_reason` 用于解释原因，不再作为第二套状态机。

典型原因：

| 原因 | 含义 |
|---|---|
| `dependency` | 前置依赖未满足 |
| `resource_busy` | 等待工作区或会话资源 |
| `external_condition` | 等待训练、构建或其他外部结果 |
| `awaiting_router_ask` | 等待 Router 处理节点问题 |
| `awaiting_approval` | 等待用户审批 |
| `session_unavailable` | 当前会话不可用 |
| `configuration_invalid` | 执行配置需修正 |
| `recovery_required` | 重启后需要核实执行事实 |
| `interrupted` | 已中断，等待后续调度 |

原有 `blocked`、`silent`、`unknown` 等模型输出只能作为诊断证据，不能直接决定用户等待状态。

---

# 四、对象属性与存储结构

以下是新模型的核心字段清单。实施时按现有数据逐项确认必要的业务字段，不能因为未列入简表而丢失有效数据。

## 4.1 Task

| 属性组 | 字段 |
|---|---|
| 标识 | `id`、`task_number`、`root_id` |
| 基本信息 | `name`、`labels` |
| 生命周期 | `status`、`pending_reason`、`last_error` |
| 任务结果 | `result_summary`、完成条件及验收信息 |
| 当前运行 | `runflow_id`、`router_session_key` |
| 执行绑定 | `execution_engine` 等必要绑定信息 |
| 工作区 | `create_worktree`、`worktree_branch_mode`、`worktree_branch` |
| 工作区位置 | `worktree_root_id`、`worktree_path`、`worktree_built` |
| 时间 | `created_at`、`started_at`、`updated_at`、`completed_at`、`archived_at` |
| API 派生 | `pending_asks[]`、工作区可用性、必要运行摘要 |

Router Session 和执行节点 Session 必须明确区分。

旧 `main_session_key` 不能直接当作 Router Session 迁移，必须根据实际绑定关系判断。

## 4.2 Workflow

| 属性组 | 字段 |
|---|---|
| 标识 | `id`、`name`、`description`、`tags` |
| 定义 | `graph`、`parameters` |
| 版本 | `revision` |
| 管理信息 | `author`、`created_at`、`updated_at` |

## 4.3 Runflow

| 属性组 | 字段 |
|---|---|
| 标识 | `id`、`task_id`、`workflow_id`（临时图可空） |
| 图快照 | `graph`、`graph_hash`、`revision` |
| 调度 | `selected_routes`、`loop_state`、`loop_exit_expr` |
| 执行资源 | `integration_branch`、主工作区绑定 |
| 来源 | `triggered_by` |
| 显式终止事实 | 终止时间、原因 |
| 时间 | `created_at`、`updated_at` |
| API 派生 | `status`、`nodes[]` |

不再重复保存：

- `node_states_json`
- `node_outputs_json`
- Runflow 级共享执行会话策略。

节点运行状态和输出由 Node 自身负责。

## 4.4 Node

| 属性组 | 字段 |
|---|---|
| 标识 | `id`、`runflow_id`、`graph_node_id` |
| 定义 | `name`、`kind` |
| 执行配置 | `agent`、`harness`、`model` |
| 状态 | `status`、`pending_reason`、`last_error`、`not_before` |
| 首次会话策略 | `session_strategy`、`specified_session_key` |
| 当前会话 | `current_session_key` |
| 历史会话 | `session_history[]` |
| 绑定事实 | 是否曾经绑定、会话绑定版本 |
| 工作区 | `worktree_id`、路径及分支引用 |
| 输出 | `output`、必要完成证据 |
| 并发保护 | `revision` 或等价 CAS 版本 |
| 时间 | `created_at`、`updated_at`、`started_at`、`finished_at` |

一个 Runflow 内，同一图节点只有一个运行时 Node 对象。

不保留：

- `attempt`
- `prev_attempt_id`
- 每次执行新建 NodeRun 行。
- 每次恢复复制一个节点对象。

循环节点需要的迭代游标属于 Runflow 调度信息，不恢复 NodeRun 模型。

## 4.5 QueuedMessage

| 字段 | 含义 |
|---|---|
| `id` | 稳定投递 ID |
| `root_id` | 所属项目 |
| `task_id` | 所属任务 |
| `runflow_id` | 所属运行副本，可空 |
| `target_kind` | Router 或 Node |
| `node_id` | 目标节点，可空 |
| `target_session_key` | 已确定的目标会话，可空 |
| `body` | 待投递内容 |
| `idempotency_key` | 防止重复入队 |
| `created_at` | 入队时间 |

只保存尚未成功消费的消息。

不保存已发送消息历史，不建立多级投递状态。

## 4.6 PendingAsk

| 字段 | 含义 |
|---|---|
| `id` | 问题唯一标识 |
| `task_id` | 所属任务，可空 |
| `runflow_id` | 所属运行副本，可空 |
| `node_id` | 所属节点，可空 |
| `source` | Node、Router、Workflow Gate、Action Gate、普通 Session |
| `kind` | `question` / `approval` |
| `session_key` | 来源会话，可空 |
| `tool_call_id` | 原始工具调用 |
| `questions` | 问题、选项、多选及自由输入 |
| `action_*` | 审批目标、动作、载荷和前置条件 |
| 身份与授权 | 用户、节点、项目根、调用来源及有效期 |
| `claim_*` | 并发领取及执行保护 |
| `created_at` | 创建时间 |

明确不加入：

- `audience`
- `excluded_options_json`
- `escalated_at`
- `parent_ask_id`

没有问题升级状态，没有选项转发协议。

## 4.7 Worktree 注册表

| 属性组 | 字段 |
|---|---|
| 归属 | `task_id`、`worktree_id`、`node_id` |
| 位置 | `root_id`、`branch`、`path` |
| 状态 | `state` |
| 合并事实 | `merged_commit` |
| 冲突信息 | `conflict_files`、`conflict_output` |
| 时间 | `created_at`、`updated_at` |

工作区状态以实际资源情况为准：

- `active`
- `merged`
- `closed`
- `conflict`

旧 `needs_user` 中不是 Git 冲突的情况，转为明确错误原因，不强行归入 `conflict`。

---

# 五、删除及重命名清单

## 5.1 业务对象与数据库

| 现有名称 | 新名称或处理 |
|---|---|
| `WorkflowRun` | `Runflow` |
| `workflow_runs` | `runflows` |
| `WorkflowRunEvent` | `RunflowEvent` |
| `workflow_run_events` | `runflow_events` |
| `workflow_run_id` | `runflow_id` |
| `Task.WorkflowRunID` | `Task.RunflowID` |
| 表示运行副本的 `run_id` | `runflow_id` |
| `NodeRun` | 删除 |
| `workflow_node_runs` | 删除，迁移至 `runflow_nodes` |
| `node_runs` | 删除旧投递执行模型 |
| `node_run_id` | 按实际归属改为 `node_id` |
| `TaskActivity` | 删除 |
| `task_activities` | 删除 |
| `ContinueRequestRecord` | 删除 |
| `continue_requests` | 删除 |
| `OutboxItem` | 删除 |
| `outbox_items` | 删除 |
| `OutboxService` | 简化为持久消息队列服务 |
| 新增 `QueuedMessage` | `message_queue` |
| 新增 `PendingAsk` | `pending_asks` |
| `action_approvals` | 迁移有效待审批事项后退出业务运行 |
| `aux_session_error` | `last_error` |
| `TaskAuxFlags` | 删除重复业务状态，改为必要字段和派生信息 |

不能机械替换整个仓库的 `run_id` 或 `node_id`，要区分部署节点、工作流节点、工具回合等不同语义。

## 5.2 会话及执行概念

| 现有名称 | 新名称或处理 |
|---|---|
| `SessionReusePolicy` | `SessionStrategy` |
| `always_new` | 删除 |
| `per_node` | 删除 |
| `new_session` | 首次创建新会话 |
| `specified_session` | 首次绑定指定会话 |
| `NodeRun.SessionKey` | `Node.CurrentSessionKey` |
| 原执行尝试历史 | `Node.SessionHistory` |
| `attempt`、`prev_attempt_id` | 删除 |
| `WorkflowNodeOutcome` | 不再承担持久化业务状态 |
| `main_session_key` | 按实际用途拆分 Router 与执行会话引用 |

## 5.3 Ask 与审批

| 现有名称 | 新名称或处理 |
|---|---|
| `TaskPendingApproval` | `PendingAsk` |
| `TaskRouterAsk` | `PendingAsk` |
| `pending_approval` | `pending_asks[]` |
| `TaskApprovalRequest` | 统一 Ask 请求结构 |
| `CreateTaskApproval` | 统一 Ask 创建入口 |
| `ApprovalCreator` | 统一 Ask 创建服务 |
| `ActionApprovalCard` | `AskCard` 的审批模式 |
| 独立 HumanGate 卡片 | `AskCard` 的审批模式 |
| `answer_waiting_node` | `answer_ask` |
| `ask_user` | 保留，作为通用 Router 提问工具 |
| `escalate_ask` | 不实现 |
| 独立审批列表和回答接口 | 统一 Ask 查询与回答入口 |
| 独立审批 WS 事件 | 统一 Ask 事件 |

## 5.4 工具、前端及旧执行路径

| 现有名称或机制 | 处理 |
|---|---|
| `router_say` | 删除旧名，统一普通用户回复工具 |
| `router_silent` | 删除旧名，统一当前静默工具 |
| `router_read_session` | 删除旧名，统一当前会话读取工具 |
| `router_resume_run` | 删除旧名，统一 Runflow 操作 |
| `patch_run` 等运行副本工具 | 统一 `runflow` 语义 |
| `runAggregateStatus` | 删除前端独立状态聚合 |
| Activity 消息时间线 | 改为 Session 转录展示 |
| `deliver_to_active_run` 用户直递路径 | 删除 |
| `directExecutor` 及直接执行 fallback | 删除 |
| `[WORKTREE-FINISH-DONE]` | 删除文本完成标记 |
| 收尾专用虚拟 Runflow | 删除 |
| `{previous_output}` 运行时兼容 | 一次性迁移后删除 |

旧名称只允许出现在专门的迁移逻辑、迁移测试和历史文档中，不能继续作为运行时接口或别名。

---

# 六、Router 主控与权限设计

## 6.1 Router 的职责

Router 对整个任务负责，而不是只负责选择一个 Workflow。

它可以：

- 理解用户留言。
- 直接回答用户。
- 创建和修改任务属性。
- 选择、创建、编辑、保存 Workflow。
- 创建、修改、切换 Runflow。
- 调整节点依赖和调度。
- 修改未完成节点的执行配置。
- 中断、恢复、继续或取消节点。
- 读取节点会话与执行结果。
- 回答 Node Ask。
- 主动向用户提问。
- 处理一般异常。
- 修正不一致的节点状态。
- 判断任务是否完成。
- 发起工作区收尾。
- 在需要时申请受保护动作审批。

## 6.2 Router 能力边界

| 操作 | Router 权限 | 系统保护 |
|---|---|---|
| 读取任务、流程、节点、会话 | 允许 | 归属检查 |
| 修改未完成节点 | 允许 | 配置与状态校验 |
| 修改运行副本 | 允许 | CAS、图校验、完成节点保护 |
| 修改调度顺序 | 允许 | 依赖有效性 |
| 回答 Node 普通问题 | 允许 | Ask 归属、单次回答 |
| 中断运行节点 | 允许 | 有界中断、执行归属 |
| 修正状态 | 允许 | 真实执行事实、完成证据 |
| 取消普通节点 | 允许 | 显式决策 |
| 发布或执行受保护操作 | 发起审批 | 用户批准后由服务端执行 |
| 修改已完成节点的结果 | 禁止直接修改 | 显式重新打开后重新验收 |
| 代替用户批准审批 | 禁止 | 服务端权限隔离 |
| 绕过工作区和项目根保护 | 禁止 | 路径与资源校验 |

统一用户回合与事件回合的正常调度能力，不再因为 Router 是由心跳、节点失败或结算事件唤醒，就无理由禁止其修复任务。

保留实际安全边界，不恢复历史上已经证明过度限制正常调度的授权条件。

## 6.3 状态操作矩阵

| Node 当前状态 | 继续/恢复 | 修改 agent/model | 中断 | 修正状态 | 显式取消 |
|---|---|---|---|---|---|
| `pending` | 允许 | 允许 | 不需要 | 按执行证据修正 | 允许 |
| `running` | 已在执行 | 允许 | 允许 | 先核实或停止执行 | 先中断 |
| `fail` | 允许 | 允许 | 不需要 | 允许 | 显式回到待处理后取消 |
| `success` | 显式重新打开后可执行 | 不允许 | 不适用 | 不允许覆盖完成结果 | 不适用 |
| `skipped` | 依图编辑规则恢复 | 冻结期间不允许 | 不适用 | 依路由规则 | 不适用 |
| `cancelled` | 显式恢复 | 恢复后允许 | 不适用 | 显式恢复 | 幂等 |

Router 应能从工具返回结果中知道：

- 当前状态。
- 可执行操作。
- 为什么某个操作不能执行。
- 如何修复或继续。

不再让 Router 通过反复试错来发现权限。

---

# 七、留言、通信与持久化队列

## 7.1 所有任务留言先进入 Router

```text
用户留言
   ↓
Router
   ├── 直接回答
   ├── 修改 Task
   ├── 修改 Workflow / Runflow
   ├── 中断指定 Node 后发送新指令
   ├── 排队等待 Node 当前工作结束
   ├── 同时调度多个 Node
   └── 组合上述操作
```

禁止以下自动路径：

```text
用户留言 → Worker
用户留言 → 当前运行节点
用户留言 → 最近一次执行节点
用户留言 → 最近一个 Session
用户留言 → 内置执行节点
```

即使用户的留言明确提到了某个节点，也必须先由 Router 理解。

## 7.2 Router 决定消息优先级

| 场景 | 建议行为 |
|---|---|
| 用户纠正当前执行方向 | 优先中断后执行 |
| 用户要求停止或更换方案 | 优先中断 |
| 用户发送新的紧急执行命令 | 优先中断 |
| 用户补充不影响当前执行的信息 | 排队 |
| 用户询问进度 | Router 自行读取并回答 |
| 用户同时要求修改流程与执行内容 | Router 分解后分别操作 |

系统不通过关键词硬编码这些判断。

由 Router 阅读上下文后决定。

## 7.3 简单持久化队列

每个 Router、每个 Node 有自己的逻辑队列。

规则如下：

1. 投递前持久化。
2. 同一目标按顺序消费。
3. 目标忙时保留，不拒绝。
4. 成功接收后删除。
5. 失败时保留，并向 Router 返回明确原因。
6. 重启后恢复尚未消费的消息。
7. 节点删除、显式解绑时清空对应待投递队列。
8. 会话切换后不得把旧绑定的消息误发给新会话。
9. 不保留已消费消息的第二份历史。

并发消费采用单目标互斥及必要的 CAS。

对于“接收成功但删除队列记录之前崩溃”的情况，使用稳定投递 ID 在接收端去重。实施时必须验证各实际会话接收路径的支持情况，不能仅依赖发送端数据库删除来保证不重复。

## 7.4 对话历史

彻底移除 TaskActivity 作为消息历史的职责。

| 内容 | 保存位置 |
|---|---|
| 用户留言 | Router Session 转录 |
| Router 回复 | Router Session 转录 |
| Router 给节点的指令 | 对应 Session 转录 |
| 节点执行过程 | Node Session 转录 |
| Ask 与回答历史 | 对应 Session 的工具调用和工具结果 |
| 未消费消息 | `message_queue` |
| 未解决问题 | `pending_asks` |
| 必要状态变更和执行审计 | 结构化事件，不重复保存整段对话 |

---

# 八、Session 生命周期

## 8.1 仅保留两种首次策略

| 策略 | 行为 |
|---|---|
| `new_session` | 创建新会话 |
| `specified_session` | 使用明确指定的已有会话 |

未配置时默认 `new_session`。

策略仅在节点首次建立会话绑定时使用。

## 8.2 后续会话使用规则

| 操作 | 会话行为 |
|---|---|
| 普通继续执行 | 当前 Session |
| Workflow 继续 | 当前 Session |
| Node 失败后重试 | 当前 Session |
| Node 中断后恢复 | 当前 Session |
| 服务重启后恢复 | 当前 Session |
| Router 回答 Ask | 原始 Session |
| 用户补充执行要求 | 当前 Session |
| 工作区收尾 | 最后一个相关执行节点的当前 Session |
| 显式切换会话 | 按指定操作切换 |

不能仅凭 `current_session_key` 为空就判断是首次创建。

必须区分：

- 从未绑定。
- 曾绑定但已显式解绑。
- 会话丢失。
- 会话损坏。
- 会话与当前执行配置不兼容。

后三种异常及显式解绑都不能静默新建会话。

## 8.3 显式会话切换

Router 或用户可以明确：

- 解绑当前会话。
- 创建新会话并绑定。
- 绑定指定已有会话。
- 从历史会话中选择恢复。

切换过程：

1. 如果有正在执行的回合，先有界中断。
2. 确认旧执行已经停止。
3. 核实会话归属与执行配置兼容性。
4. 将旧 current 记录为 history。
5. 绑定新会话并更新绑定版本。
6. 使旧回合的迟到结果无法覆盖新绑定。

## 8.4 多节点共享 Session

保留不同节点显式绑定同一已有 Session 的能力。

但：

- 同一 Session 同一时间只能执行一个实际回合。
- 排队请求必须记录真实发起节点。
- 停止某个节点不能误取消其他节点的排队请求。
- 结果只能回写给发起该回合的节点。

## 8.5 前端展示

Node 详情分成两个区：

```text
当前会话
  当前 Session
  执行配置
  查看 / 解绑 / 切换

历史会话
  Session A   切换时间   原因
  Session B   切换时间   原因
  Session C   切换时间   原因
```

当前会话不重复显示在历史列表。

不再展示一个虚构的 attempt 列表来表达会话历史。

---

# 九、Workflow 与 Runflow 管理

## 9.1 Workflow 编辑

Router 和用户均可：

- 查看 Workflow。
- 原位编辑并保存。
- 另存为新 Workflow。
- 修改节点配置、依赖和执行条件。

原位编辑只修改静态定义，不影响已经创建的 Runflow。

另存为新定义时生成新 ID，不需要额外的继承关系。

## 9.2 Runflow 编辑

从 Workflow 创建时复制定义；临时图直接校验后创建，无需预存 Workflow。

之后 Runflow 独立演化：

- 修改未完成节点。
- 新增节点。
- 移除不再需要的未完成节点。
- 修改依赖。
- 修改条件表达式。
- 调整执行策略。
- 修改 agent/model。
- 修改未完成节点的参数。

修改后：

1. 校验 revision。
2. 校验图结构及完成节点保护。
3. 原子保存。
4. 更新派生状态。
5. 唤醒调度器。

不再设置额外的 apply、switch、proposal 阶段。

运行中修改 agent/model 可以直接提交通过校验的配置；若需要当前执行立即使用新配置，则由 Router 决定是否中断并续接。涉及运行中节点结构修改时必须先安全停止相关执行。

## 9.3 切换 Workflow / Runflow

一个 Task 同时最多存在一个活动 Runflow。

Router 可以：

- 继续当前 Runflow。
- 修正当前 Runflow。
- 明确终止当前 Runflow。
- 使用另一 Workflow 创建新 Runflow。

创建全新 Runflow 时不隐式继承旧运行副本的：

- 节点成功状态。
- 节点输出。
- 节点会话绑定。
- 节点工作区绑定。
- 条件分支执行结果。

如需复用资源，必须明确指定。

旧 Runflow 保留历史可查，不再参与当前调度。

## 9.4 Runflow 另存为 Workflow

沿用之前已经确定的审批机制：

- Router 可以发起保存请求。
- 使用统一审批 Ask。
- 审批绑定当前 Runflow revision。
- 用户批准前不创建定义。
- revision 发生变化时，原审批不能继续执行。
- 重复提交批准不得重复创建 Workflow。

## 9.5 普通执行与内置 Workflow

用户不需要明确选择 Workflow 才能执行任务。

Router 可以：

- 自己直接分析和回复。
- 选择已有 Workflow。
- 使用固定的内置单节点 Workflow 执行普通 Agent 工作。
- 创建适合当前目标的运行副本。

需要执行节点时统一走 Runflow/Node 调度，不恢复独立直连 Worker 的旧执行器。

收尾是特例：复用原有节点会话，不为收尾额外创建内置 Runflow。

## 9.6 条件节点与循环

条件节点必须具备明确的恢复路径：

- 条件成立：选择对应分支。
- 未选择分支：标记为 `skipped`。
- 依赖尚未满足：保持 `pending`。
- 条件表达式错误：明确 `fail`，记录错误。
- Router 可以修改表达式并重新计算。
- Router 可以调整未完成路径、显式取消或替换条件节点。
- 非 Agent 节点不强制要求 Session。

循环使用 Runflow 的循环状态及游标，不通过新增 NodeRun 来表示每次迭代。

修复执行路径变化后旧取消状态、旧路由结果或孤儿节点继续阻塞任务的问题。

## 9.7 上下文输入与并行

补回之前计划中容易遗漏的设计：

- `context_in` 为可选的结构化上下文选择。
- 未指定时使用直接上游结果摘要。
- 上下文选择解析失败时，给出明确诊断并使用安全的降级输入，不因此重跑已经完成的节点。
- 删除 `{previous_output}` 的运行时兼容分支。
- 节点默认允许并行，由真实的 Session 和工作区资源限制并发。
- 同一共享工作区需要互斥的执行必须串行。
- 不同独立 Worktree 可以并行。
- `writes_workspace` 不再单独决定是否可以并发执行；完成证据要求与资源互斥分开处理。

---

# 十、统一 Ask 与审批

这一节按刚刚最终确认的版本实施。

## 10.1 Router 必须负责 Node Ask

```text
Node 提问
   ↓
Router 理解问题
   ├── 自行决定 → answer_ask → Node 继续
   │
   └── 需要用户判断
          ↓
       ask_user
          ↓
       用户回答 Router
          ↓
       Router 重新判断
          ↓
       回答 Node / 修改调度 / 修改任务 / 其他处理
```

Node 问题和 Router 向用户提出的问题是两个彼此独立的 Ask。

不存在升级、转交或选项继承关系。

Router 可以：

- 自行解决。
- 综合多个节点的问题。
- 重新组织问题和选项。
- 根据用户回答决定不再继续原节点。
- 修改任务或运行副本来解决问题。

用户仍然可以主动进入 Node Session，直接处理其中的 Ask。

## 10.2 各类 Ask 的显示及处理

| 来源 | 类型 | 处理者 | 展示位置 |
|---|---|---|---|
| Node | `question` | Router；用户可主动介入 | Node Session |
| Router | `question` | 用户 | 任务卡、任务详情、Router Session |
| Workflow Gate | `approval` | 用户 | 统一 AskCard |
| Action Gate | `approval` | 用户 | 统一 AskCard |
| 普通非看板 Session | `question` / `approval` | 用户 | 对应 Session |
| 无有效来源 Session 的审批 | `approval` | 用户 | 所属任务或全局待办 |

Node 普通问题不自动进入用户待办，也不触发用户提醒。

Router 自己发出的 `ask_user` 只能由用户回答，Router 不得代答或自行撤回。

## 10.3 Router 工具

| 工具 | 功能 |
|---|---|
| `ask_user` | 在任何场景下向用户提出独立问题 |
| `answer_ask` | 回答所属 Node 的普通问题 |

删除 `answer_waiting_node`。

不实现 `escalate_ask`。

原始问题保留稳定题目和选项 ID，只用于准确回答该问题，不用于跨问题映射。

## 10.4 修复审批接线

之前调查确认存在几个独立断点：

- Task 卡片从 Activity 中查询问题或 Human Gate，最多投影一项。
- 独立动作审批保存在另一套数据库。
- 前端审批列表加载和实时事件处理存在未接入路径。
- Session 徽标依赖来源 Session，来源缺失就无法展示。
- 审批执行结果与发起方之间缺少统一的可靠回传契约。

统一改造为：

1. 所有未解决问题进入 `pending_asks`。
2. Task 返回完整 `pending_asks[]`，不限制为一项。
3. 首次加载读取待办列表。
4. WS 负责增量变更。
5. 重连后重新核对待办。
6. Session 内从相同来源获取待处理问题。
7. 无 Session 绑定的有效审批仍然有可见入口。
8. 必要徽标由真实待办派生。
9. 多个待办中解决一个，其他待办不得误清。

统一用户回答入口及 AskCard，删除分叉的 Activity、HumanGate、ActionApproval 用户操作链路。

## 10.5 审批执行保护

审批 UI 可以统一，执行权限不能简化掉。

保留：

- 用户身份。
- 来源与目标节点。
- 项目根。
- 动作类型。
- 必要载荷。
- 前置条件。
- 有效期。
- 授权范围。
- 同源浏览器与用户请求校验。
- 单次领取保护。

处理流程：

```text
用户批准
   ↓
服务端校验授权与前置条件
   ↓
CAS 领取执行权
   ↓
执行受保护操作
   ↓
记录并可靠反馈结果
   ↓
清除已完成待办
```

用户拒绝只表示拒绝该动作，不自动取消 Task。

审批执行过程中崩溃：

- 不自动重新执行外部动作。
- 标记实际执行结果未知。
- 明确提示需要核查。
- 不在结果可靠反馈前删除唯一恢复依据。

## 10.6 Ask 并发与恢复

- Node Ask 持久化后通知 Router。
- Router 忙时排队。
- 通知按 `ask_id` 去重。
- 不在心跳中重复插入相同完整问题。
- 重启后可重新发现尚未处理的问题。
- 用户在 Node Session 手动回答，与 Router 回答共用 CAS。
- 两者竞争时只有一个答案生效。
- 回答送回原始 `session_key + tool_call_id`。
- 会话已经切换或调用失效时不得投递到错误会话。
- 回答确认可靠送达后删除待办。

如果 Router 根据用户回答决定停止原节点，需要明确结束对应工具等待，避免遗留孤儿 Ask；不能通过伪造一个用户答案来结束。

---

# 十一、Router 成本、事件与可靠性

## 11.1 普通对话输入

保留前一批已经完成的改造。

正常 Router 回合只发送当前新增信息，例如：

- 一条新用户留言。
- 某节点执行完成。
- 某节点发生错误。
- 一条新的 Node Ask。
- 一个需要 Router 处理的审批结果。

不重复发送：

- 全部历史留言。
- 全部节点历史。
- 完整运行副本。
- 重复工具介绍。
- 每次相同的健康摘要。
- 已经存在于会话上下文中的事实。

详细信息由 Router 主动使用查询工具读取。

## 11.2 Router 会话上下文管理

仅仅缩短新消息还不够，需要继续处理：

- 历史上下文持续增长。
- Session 恢复时不必要的全量重放。
- 上下文接近容量时的压缩失败。
- 长会话保留旧工具名与过期调度规则。
- 上游缓存不命中及异常 token 统计。

实施：

- 区分新消息大小、总输入 token 和实际上下文增长。
- 只增量更新必要的运行事实。
- 设置受控的 Router 上下文维护及必要轮换机制。
- Router 会话维护不能导致 Node Session 被更换。
- 保留任务目标、当前 Runflow、未解决事项和必要决策事实。

## 11.3 心跳抑制

默认心跳间隔仍为 **30 分钟**。

心跳扫描先由程序判断：

- 状态是否变化。
- 是否有新证据。
- 是否有到期外部条件。
- 是否存在尚未处理且需要恢复的事项。
- 是否需要处理真实执行异常。

没有任何新增信息时，不启动新的 Router 模型回合。

正常等待中的任务不应持续产生“无变化、保持静默”的决策。

## 11.4 事件及日志降噪

处理：

- `step_observed` 无意义落库。
- 明知不参与调度的事件反复标记 skipped。
- 已完成、已取消、已归档任务继续产生执行事件。
- 找不到节点后相同 Step 无限重复报错。
- 已经关闭的 Session 继续向旧 Task 写事件。
- `context canceled` 被当成需要持续报警的异常。
- 非 Git 目录反复执行 Git 探测。

保留真正有必要的：

- 调度事件。
- 状态变化。
- 新错误。
- 结果证据。
- 审批与关键副作用。
- 必要的异常诊断。

## 11.5 Router 工具生命周期

统一普通留言回合、节点事件回合、心跳回合及恢复回合的工具生命周期。

重点修复：

- `turnGate` 与空闲 Session 清扫竞争。
- 执行过程中 Router 工具注册被提前回收。
- 事件回合缺少普通回合具备的工具。
- `DeferredToolPlaceholder` 被错误当成真实工具。
- 长会话调用旧工具名称。
- JSON 参数不合法。
- 不存在的字段。
- 空决策。
- 动作额度耗尽后的错误恢复。

无效调用需要返回可理解的真实工具名称、参数结构及修正建议，不无限重试，不通过旧别名兼容。

## 11.6 同一决策动作去重

对同一 Router 决策中完全相同的动作进行规范化去重。

包括：

- 普通回复。
- 给 Node 发消息。
- 回答 Ask。
- 节点状态修改。
- 中断和恢复。
- Workflow / Runflow 调整。
- 审批申请。
- 收尾操作。

不能仅对 silent 去重。

不同目标、不同内容或有明确顺序依赖的动作不能错误合并。

## 11.7 结算预算

保留：

| 参数 | 默认值 |
|---|---|
| Settlement | 20 次/小时 |
| Router 回合超时 | 3 分钟 |
| Heartbeat | 30 分钟 |

不通过简单增加额度掩盖问题。

额度耗尽时：

- 不丢弃仍然有效的结算需求。
- 合并重复唤醒。
- 保存必要的待处理事实。
- 预算恢复后再次处理。
- 已失效、已完成的事项不再唤醒。

超时、429、流中断及压缩失败需要分类处理，区分尚未产生副作用与可能已经产生副作用的情况。

---

# 十二、状态一致性、CAS 与重启恢复

## 12.1 统一 CAS 保护

以下写入都必须具备并发保护：

| 操作 | 保护条件 |
|---|---|
| Runflow 编辑 | revision |
| Node 状态修改 | 当前状态、revision |
| 当前 Session 切换 | 当前绑定及绑定版本 |
| Node 执行回写 | 节点、当前会话、有效回合身份 |
| Router 决策应用 | 决策身份及应用事实 |
| 结算领取 | 唯一结算身份 |
| Ask 回答 | 未领取、未解决及合法回答者 |
| 审批执行 | 有效批准、唯一执行领取 |
| 队列消费 | 目标归属和投递 ID |
| Worktree 收尾 | 实际 Git 状态及资源归属 |

数据库条件更新是最终保护，不能只依靠进程内 mutex。

回合身份仅用于并发隔离和迟到结果保护，不重新引入 NodeRun 执行尝试模型。

## 12.2 运行状态必须符合执行事实

`running` 必须对应真实执行中的回合或进程。

以下情况不能长期保持 `running`：

- 没有有效 Session。
- 尚未获得工作区锁。
- 只创建了调度意图。
- 执行进程已经消失。
- 对应回合已经结束。
- 回调丢失但实际执行已完成。

恢复时结合 Session 转录、真实执行状态、工具结果和已有完成证据。

不能简单把所有异常统一设置为 `unknown`，然后交给用户。

## 12.3 启动恢复顺序

1. 识别终态或已归档 Task。
2. 核实当前活动 Runflow。
3. 核实 Node 与当前 Session 绑定。
4. 核实实际运行中的回合。
5. 恢复待投递消息。
6. 恢复 PendingAsk 和必要审批执行结果。
7. 恢复有效结算需求。
8. 清除或忽略已经过期的调度事件。
9. 仅针对真实未解决事项唤醒 Router。

必须避免：

- `turn_interrupted` 在重启后重复派发。
- 成功任务重新进入待处理。
- 已取消节点恢复为未知状态。
- 旧 Runflow 的事件污染新 Runflow。
- 旧会话回调覆盖当前会话。
- 执行事实不确定时自动重复执行有副作用的动作。

## 12.4 Task 完成守卫

Task 转为 `success` 前统一检查：

- 当前有效执行路径已经完成。
- 不存在仍实际运行的节点。
- 不存在未解决的必要失败。
- 不存在阻塞完成的 Node Ask 或审批。
- 不存在仍需执行的重要队列消息。
- 完成条件与验收证据成立。
- 必要的工作区收尾已经完成。

不能通过把未完成节点直接批量改为成功来满足守卫。

---

# 十三、执行配置管理

## 13.1 写入时校验

所有入口统一校验：

- Workflow 创建及保存。
- Runflow 创建及编辑。
- Node 新增。
- Node agent/model 修改。
- Router 工具写入。
- UI 与 CLI 写入。
- 迁移导入。

校验内容：

- agent 是否存在。
- harness 是否可用。
- model 是否允许。
- agent、harness、model 组合是否有效。
- 运行节点是否支持必要能力。
- 模板或历史配置是否引用了已经不存在的资源。
- 指定 Session 是否与目标配置兼容。

非 Agent 节点不要求配置 Agent。

## 13.2 修改正在运行的节点

未完成节点均允许修改合法的 agent/model。

区分：

- 修改后续回合使用的配置。
- 立即应用到当前工作。

后者需要安全中断和恢复。

如果新的执行配置无法复用当前 Session，明确提示：

> 当前会话与新的执行配置不兼容，请调整配置，或显式切换会话。

不能因为修改 model 或 agent 而自动创建新 Session。

## 13.3 错误提示

例如：

- 当前节点缺少有效 Agent。
- 指定模型不在该执行环境的可用列表中。
- 当前会话已经不存在。
- 当前工作区路径不可用。
- Workflow 定义不存在。
- 所选 Runflow 已经结束。
- 当前操作与已完成节点冲突。

所有错误需要返回原因和可执行的恢复方式，避免只显示底层 `agent required` 或 `not found`。

---

# 十四、Worktree 与任务收尾

这是单独的重点改造，不再依赖创建新 Runflow 来修复收尾问题。

## 14.1 收尾原则

- 不创建新的收尾 Runflow。
- 不创建 NodeRun。
- 不通过虚构的新任务回合表示收尾。
- 不依赖 `[WORKTREE-FINISH-DONE]` 等文本标记。
- 优先复用最后一个相关执行节点的当前 Session。
- 是否完成以 Git 事实、工作区注册表和任务完成条件为准。

## 14.2 收尾前检查

| 检查 | 处理 |
|---|---|
| 未使用 Worktree | 不进入不必要的合并路径 |
| 工作区路径有效 | 继续检查 |
| 路径缺失 | 核实注册表和 Git Worktree 实际位置 |
| 分支已经合并 | 不重复合并 |
| Worktree 有未提交内容 | 由 Router 判断并使用原会话继续处理 |
| 主工作区存在其他会话改动 | 不覆盖，不擅自清理 |
| 存在合并冲突 | 记录冲突事实，交 Router 分析 |
| 最后一个节点会话不可用 | 明确提示修复，不静默新建 |
| 执行配置不可用 | 明确提示调整配置 |
| 目录不是 Git 仓库 | 不反复执行 Git 探测 |

## 14.3 收尾流程

1. 判断任务业务工作是否完成。
2. 确认实际项目根及工作区归属。
3. 查询 Git 分支、HEAD、工作树和合并事实。
4. 确认是否存在需要继续处理的本任务改动。
5. 必要时复用相关节点现有会话完成修正。
6. 核验合并条件与授权。
7. 完成允许执行的合并操作。
8. 再次检查 Git 实际结果。
9. 更新工作区注册信息。
10. 完成任务级验收。

需要迁移 Session 工作区绑定时，继续严格遵循：

**Close → 搬文件 → 换绑定并推进游标 → 清归属。**

## 14.4 收尾失败的处理

- 合并成功后出现其他错误，不重新执行合并。
- API 502 或流中断后，先读取 Git 事实。
- 工作区冲突不自动取消任务。
- 业务节点已经验收完成时，不因收尾基础设施失败而篡改其结果。
- 没有新的修复事实时，不无限重复相同 finish 操作。
- 明确区分业务未完成、工作区未收尾、外部执行结果未知。

---

# 十五、前端完整改造

## 15.1 Task 看板

保留用户容易理解的显示：

| 分组或标签 | 来源 |
|---|---|
| 未开始 | pending + 未启动 |
| 待处理 | pending + 已启动 |
| 运行中 | running |
| 已完成 | success |
| 已取消 | cancelled |
| 已结束 | 已完成、已取消的 UI 分组 |

不再维护独立 paused、waiting_user、fail 列。

Ask 和审批以待处理卡片展示，不增加 Task 状态。

## 15.2 Task 详情

建议结构：

```text
任务信息
  名称、状态、目标、当前异常

Router 对话
  留言输入
  Router Session

待处理
  Router Ask
  Workflow 审批
  Action 审批

当前 Runflow
  图与执行状态
  节点详情
  当前会话与历史会话

历史 Runflows

工作区
  分支、路径、合并状态、冲突

完成结果
```

## 15.3 Node 详情

提供：

- 当前状态及原因。
- agent/model 修改。
- 当前会话。
- 历史会话。
- 显式绑定与解绑。
- 当前工作区。
- 中断、继续、取消、恢复等有效操作。
- 节点输出。
- 真正的 Node Ask。

不可执行操作应明确显示原因，而不是点击后才收到模糊错误。

## 15.4 删除重复前端实现

- Activity 消息列表。
- 独立 Activity 回答机制。
- 独立审批卡片体系。
- Human Gate 专属投递链。
- 前端 Runflow 状态聚合。
- NodeRun attempt 展示。
- 旧状态文案、类型和颜色映射。
- 失效的审批 Store、WS handler 和接口封装。

同时检查普通非看板 Session 的 Ask、审批、徽标和时间线，不能因看板重构出现回归。

---

# 十六、数据库破坏性升级与历史数据迁移

## 16.1 迁移原则

**不保留兼容层，不等于不保留用户数据。**

采用：

1. 只读盘点。
2. 完整备份。
3. 在副本上演练。
4. 确定性转换。
5. 完整性校验。
6. 正式切换。
7. 经授权后移除旧数据结构。

新版本只读取新模型，不长期维护双写或双读逻辑。

## 16.2 Task 状态迁移

| 旧状态 | 新状态 |
|---|---|
| `pending` | `pending` |
| `running` | 根据真实执行事实确定 `running` 或 `pending` |
| `paused` | `pending` |
| `waiting_user` | `pending`，恢复实际待办 |
| `success` | `success`，核对历史执行一致性 |
| `fail` | `cancelled`，保留历史失败原因 |
| `cancelled` | `cancelled` |

历史成功任务存在非终态节点时，先核实历史完成证据和实际运行情况，不允许启动恢复直接重新执行历史工作。

## 16.3 Node 迁移

| 旧状态 | 处理 |
|---|---|
| `pending` | `pending` |
| `queued` | `pending` |
| `running` | 核实真实执行 |
| `waiting_user` | `pending`，区分实际原因 |
| `unknown` | 根据实际证据确定 `pending`、`success` 或 `fail` |
| `success` | `success` |
| `fail` | `fail` |
| `skipped` | `skipped` |
| `cancelled` | `cancelled` |

旧 attempt 合并为唯一运行节点：

- 当前有效会话成为 current。
- 其他有效会话引用成为 history。
- 合并并校验历史执行结果。
- 保留必要的完成证据。
- 不依靠“最后一条非空 Session”盲目恢复已经显式解绑的会话。
- 无法确定的绑定停止自动恢复，提供明确诊断。

## 16.4 消息与 Activity 迁移

| 旧内容 | 处理 |
|---|---|
| 已进入 Session 的历史对话 | 不重复导入 |
| 历史 Activity 消息 | 普通历史不补录；有效待办单独提取，物理删除另批 |
| 有效未投递留言 | 迁入 `message_queue` |
| 旧 Outbox 已确认消费消息 | 不迁入队列 |
| 结果未知的旧投递 | 核实接收事实，不自动重复发送 |
| 未解决问题 | 迁入 `pending_asks` |
| 未完成 Human Gate | 迁入统一审批 Ask |
| 必要完成证据 | 迁入新的结果或事件结构 |

不因删除 Activity 模型而丢失尚未处理的有效用户指令。

## 16.5 审批迁移

旧 `action_approvals`：

- 仅迁移 pending。
- 已结束记录备份保留。
- 迁移时校验动作支持情况、目标、权限、有效期和前置条件。
- 不自动批准。
- 不自动执行。
- 不把不支持的旧动作静默映射为另一个动作。

上一轮调查发现的历史 `task.terminate`、`git.merge_and_push` 等待审批记录需要单独核实，因为原执行器的动作支持范围不完全一致。

不能执行的历史审批仍要明确展示原因，不能因为无法恢复执行而消失。

看板库与独立审批库之间采用可重复、可核对的迁移过程，不假设两个独立数据库天然具有跨库事务原子性。

---

# 十七、测试夹具泄漏与历史污染清理

## 17.1 修复临时目录泄漏

重点文件：

`server/internal/testutil/kanbantemplate.go:21`

处理：

- 测试创建的临时目录统一归属明确的测试生命周期。
- 使用测试清理机制。
- 关闭数据库、文件句柄和后台 goroutine 后再释放目录。
- 检查共享模板是否存在进程退出后遗留。
- 检查其他同类 `MkdirTemp` 用法。

验收：

- 重复执行 Kanban 测试。
- 对比执行前后的临时目录数量和空间。
- 不再出现每次测试持续累计的大量模板目录。
- Windows、Linux 文件句柄语义下均避免清理失败。

## 17.2 探针任务治理

针对 pc-wsl #123–#127：

- 核实任务真实 ID。
- 核实创建时间、来源、关联会话及执行情况。
- 确认是否确属测试污染。
- 形成明确的清理对象清单。
- 备份后按实际删除授权清理。

同时修正测试入口：

- 默认使用隔离测试实例。
- 普通自动化测试不能意外连接生产数据库。
- 写入型探针必须使用明确测试目标。
- 线上验证与隔离 E2E 明确区分。

## 17.3 旧日志与事件

- 停止新增无意义事件。
- 删除无效代码生产路径。
- 对存量事件、旧日志和临时目录先统计再处理。
- 不在代码升级过程中顺带清空历史现场。

---

# 十八、分阶段实施计划

以下是正式开发顺序。阶段之间允许本地提交和验证，不允许中间部署。

工时是工程工作量估算，不是已经验证的实际耗时，也不包含等待授权、线上观察窗口和外部服务异常时间。

| 阶段 | 优先级 | 工作内容 | 主要验收 | 估算 |
|---|---|---|---|---:|
| S0 | P0 | 工作树、基线、迁移盘点、历史故障复现 | 建立真实缺陷与现有实现对照表 | 2–4h |
| S1 | P0 | Router 回合生命周期、工具竞争、心跳与事件降噪 | 无变化不触发模型；事件回合工具可用 | 4–8h |
| S2 | P0 | Task/Workflow/Runflow/Node 新数据模型 | 唯一节点、统一状态、数据库副本迁移 | 8–14h |
| S3 | P0 | 调度状态机、CAS、条件节点与恢复 | 状态一致、故障可恢复、无重复结算 | 6–12h |
| S4 | P0 | Router 唯一留言入口、简单持久队列 | 忙时不丢留言、不直递、重启恢复 | 5–9h |
| S5 | P0 | Session 首次策略、当前与历史绑定 | 继续和重试不换会话，显式切换可靠 | 5–9h |
| S6 | P0 | 统一 Ask、审批迁移和执行接线 | 所有来源可见、可回答、无越权 | 8–14h |
| S7 | P1 | Workflow/Runflow 编辑、切换及执行配置 | Router 可以修复或重组流程 | 5–10h |
| S8 | P1 | Worktree、完成守卫及收尾重写 | 不新建收尾 Runflow，重复操作幂等 | 6–12h |
| S9 | P1 | Web 看板、任务详情、Node、Ask UI | 前后端一致，移除旧交互体系 | 8–14h |
| S10 | P2 | CLI/MCP、Router 工具、旧接口与旧代码清除 | 新工具契约完整，旧运行路径退出 | 4–8h |
| S11 | P2 | 测试夹具、探针隔离、日志及资源泄漏 | 重复测试无持续残留 | 2–5h |
| S12 | P0 | 完整迁移演练、并发测试、故障回放、全量验证 | 全部门禁与验收矩阵通过 | 8–16h |
| S13 | 发布 | 最终生产迁移、分发、运行核对 | 实际运行版本及关键行为验证 | 独立窗口 |

**合计约 71–135 工程小时（不含上线）。**

这是跨后端、数据库、前端、Router、CLI、执行资源及历史数据的一次完整重构，不再当成几个局部 Bug 修复处理。

---

# 十九、测试与验收矩阵

每个实施阶段采用失败测试先行，修复后重跑对应真实路径。已有通过测试也必须确认它验证的是新语义，而不是仅仅把旧断言改绿。

## 19.1 状态与调度

| 编号 | 验收场景 | 必须结果 |
|---|---|---|
| A01 | 新建未启动任务 | 显示未开始 |
| A02 | 运行中任务中断 | 回到待处理，不自动取消 |
| A03 | Node 执行失败 | Node fail，Runflow 派生 fail，Task 可继续处理 |
| A04 | 外部训练仍在执行 | pending，不出现虚假用户问题 |
| A05 | 条件表达式错误 | Router 可修复后继续 |
| A06 | 成功节点仍收到旧回调 | 不覆盖完成结果 |
| A07 | 失败与运行节点同时存在 | 后端派生结果符合优先级 |
| A08 | Runflow 切换 | 旧运行副本停止调度，新副本独立 |
| A09 | 并发修改同一 Runflow | CAS 只允许合法版本写入 |
| A10 | Task 完成时有必要节点未结束 | 拒绝错误成功 |

## 19.2 消息与 Session

| 编号 | 验收场景 | 必须结果 |
|---|---|---|
| B01 | 用户在 Node 执行时留言 | Router 实际收到并决策 |
| B02 | Router 决定立即干预 | 有界中断后继续原会话 |
| B03 | Router 决定等待 | 消息持久排队 |
| B04 | 队列存在时服务重启 | 未消费消息恢复 |
| B05 | 消费后删除前进程中断 | 验证接收端去重，不重复执行 |
| B06 | Node 失败后重试 | 当前 Session 不变 |
| B07 | Workflow 继续 | 原 Session 不变 |
| B08 | 指定不存在的 Session | 明确提示，不新建 |
| B09 | 已解绑节点恢复 | 不重新执行首次策略 |
| B10 | 切换 Session 后旧结果到达 | 拒绝过期回写 |
| B11 | 多节点共享 Session | 串行且结果归属正确 |
| B12 | 用户查看节点 | 当前与历史会话分开 |

## 19.3 Ask 与审批

| 编号 | 验收场景 | 必须结果 |
|---|---|---|
| C01 | Node 普通提问 | Router 收到，用户待办不被打扰 |
| C02 | Router 直接回答 | Node 原工具调用恢复 |
| C03 | Router 自行组织问题 | 用户看到独立的新问题 |
| C04 | 用户回答 Router | 回答只回 Router，不直接交 Node |
| C05 | Router 综合多个 Node 问题 | 可提出一个独立用户问题 |
| C06 | 用户进入 Node Session 直接回答 | 能正常处理 |
| C07 | 用户与 Router 同时回答 Node | 只有一个答案生效 |
| C08 | Workflow Gate | 用户能看到并批准或拒绝 |
| C09 | 无来源 Session 的审批 | 任务或全局待办可发现 |
| C10 | 多项同时待审批 | 所有事项均显示 |
| C11 | WS 断线后重新连接 | 未处理事项恢复 |
| C12 | Router 尝试批准受保护动作 | 服务端拒绝 |
| C13 | 两次提交同一审批 | 外部动作最多领取执行一次 |
| C14 | 审批执行期间崩溃 | 结果未知，不自动重放 |
| C15 | 普通非看板 Session 提问 | 原有交互功能仍正常 |
| C16 | 过期或前置条件失效的审批 | 明确拒绝执行并反馈原因 |

## 19.4 Router 与恢复

| 编号 | 验收场景 | 必须结果 |
|---|---|---|
| D01 | 无变化任务连续心跳 | 不产生重复模型回合 |
| D02 | 心跳与空闲清扫竞争 | Router 工具不会提前失效 |
| D03 | 同一决策重复动作 | 只执行一次 |
| D04 | 结算预算耗尽 | 有效事项保留等待恢复 |
| D05 | 已成功任务收到中断事件 | 不重新启动 |
| D06 | 同一恢复事件重复出现 | 不重复派发 |
| D07 | 无 Session 的孤儿 running | 自动核实并收敛 |
| D08 | 模型调用工具占位符 | 给出有效诊断，不循环 |
| D09 | 旧工具名调用 | 指引使用真实工具，不提供旧别名 |
| D10 | 模型 429、超时及流中断 | 不误取消、不重复未知副作用 |
| D11 | 已归档任务产生 Step | 不再进入调度事件流 |
| D12 | 非 Git 目录周期性扫描 | 不重复刷 Git 错误 |

## 19.5 Worktree 与收尾

| 编号 | 验收场景 | 必须结果 |
|---|---|---|
| E01 | 正常收尾 | 不创建新 Runflow 或 NodeRun |
| E02 | 合并已完成后中断 | 恢复时不重复合并 |
| E03 | Worktree 存在未提交内容 | 能定位并继续处理 |
| E04 | 主工作区存在他人改动 | 不覆盖、不误清理 |
| E05 | 合并冲突 | Router 获得完整冲突事实并处理 |
| E06 | 最后会话不可用 | 明确提示而非自动新建 |
| E07 | API 502 丢失文本回复 | 根据 Git 事实恢复 |
| E08 | Worktree 路径变化 | 注册表与路径绑定正确恢复 |
| E09 | 只读或无 Worktree 任务 | 不执行虚假的合并流程 |
| E10 | 收尾基础设施异常 | 不破坏业务节点成功结果 |

## 19.6 迁移与资源

| 编号 | 验收场景 | 必须结果 |
|---|---|---|
| G01 | 旧 Task fail | 迁移为 cancelled，原因保留 |
| G02 | 多次 NodeRun | 合并为唯一 Node |
| G03 | 已解绑的旧会话 | 不误恢复绑定 |
| G04 | 有效旧待投递消息 | 保留且不重复 |
| G05 | 旧未决审批 | 全部有明确落点 |
| G06 | 历史审批执行器不支持 | 明确不可执行 |
| G07 | 迁移中断及再次执行 | 不重复导入、不丢数据 |
| G08 | 重复运行 Kanban 测试 | 临时目录不持续增长 |
| G09 | 普通测试探针 | 无法意外写入生产库 |
| G10 | 新版本 API、CLI、UI | 无运行时旧接口依赖 |

---

# 二十、工程实施与交付约束

## 20.1 工作树与提交

- 在已确认的持久化独立工作树实施。
- 同步最新主分支后再动手。
- 每个逻辑单元独立提交。
- 使用中文 Conventional Commits。
- 通过 `scripts/scope-id claim` 分配实际 Scope。
- 同步 `docs/upstream-customizations.yaml`。
- 新增有针对性的行为测试。
- 不混入其他会话的修改。
- 不在开发阶段主动 push。

## 20.2 工具与文档同步

涉及 API、CLI、MCP 或 Router 工具变化时同步：

- `cli/cmd/testdata/surface_inventory.json`
- `server/internal/kanban/testdata/router_surface.json`
- Router Prompt。
- 内嵌 Skill 中的相关描述。
- 前端类型与服务调用。
- 用户帮助及相关架构文档。
- 数据库迁移说明。
- 生效中的计划状态与完成记录。

## 20.3 全量门禁

必须通过：

- Go 定向测试。
- Go 全量测试。
- 关键并发路径 race 测试。
- TypeScript 类型检查。
- Vitest。
- Router 工具 surface golden。
- CLI/MCP surface golden。
- Go 文件 500 行硬限制。
- `make check-upstream`。
- 迁移副本完整性测试。
- 隔离实例端到端验证。
- 历史故障回放。

测试顺利通过不等于生产已经验证，最终仍需独立核对线上实际行为。

---

# 二十一、最终迁移与部署窗口

**所有 S0–S12 完成之前，禁止执行部署和重启。**

## 21.1 部署前

1. 确认全部验收场景结果。
2. 确认代码审查和修复完成。
3. 确认迁移副本演练通过。
4. 确认新旧数据库记录数量及关键对象映射。
5. 确认所有待处理消息和审批均有落点。
6. 明确生产备份、数据删除及服务操作授权。
7. 确认目标节点连通性，包括此前不可达的 hasee。

## 21.2 正式处理

经最终授权后：

- 合并到 main。
- 运行正式门禁。
- 备份各节点相关数据库。
- 在受控窗口完成必要迁移。
- 按项目统一分发路径构建和安装。
- 核对各端版本与实际运行进程。
- 本机重启仅由用户执行。

不可达节点不得被计为部署成功，也不能因部分节点失败而未经确认再次重启其他节点。

## 21.3 部署后验证

重点核查：

- 已完成任务有没有重新被唤醒。
- 旧任务状态是否正确。
- Node 当前与历史 Session 是否正确。
- 用户留言是否真实经过 Router。
- Router 能否在执行中修改调度。
- Node Ask 是否正常由 Router 处理。
- 用户审批是否完整可见。
- 工作流继续是否复用原会话。
- 收尾是否不再新建虚假运行副本。
- 心跳是否停止无效模型调用。
- 事件及日志增长速率。
- Router 新增输入量与实际 token 消耗。

对比改造前后的同口径运行数据，不以页面正常打开或二进制版本更新作为最终成功依据。

---

# 二十二、最终完成判据

以下条件全部满足，才称为本轮改造完成。

- [ ] Task、Workflow、Runflow、Node 四层模型统一。
- [ ] NodeRun 及 attempt 业务模型彻底移除。
- [ ] Task 4 状态、Runflow 5 状态、Node 6 状态实现一致。
- [ ] 用户留言没有自动直达 Worker 的路径。
- [ ] Router 可以自主处理正常调度、修复及节点问题。
- [ ] 节点继续、重启和重试不自动换会话。
- [ ] 节点当前会话和历史会话独立展示。
- [ ] 消息队列持久化且能够恢复。
- [ ] TaskActivity 消息历史及旧 Outbox 机制移除。
- [ ] Node Ask 由 Router 负责解决。
- [ ] Router `ask_user` 是独立通用提问工具。
- [ ] 所有审批和 Ask 均可发现、可回答、可恢复。
- [ ] Router 无法代替用户执行受保护审批。
- [ ] 状态修改、结算、投递和回调具备并发保护。
- [ ] 条件节点错误可修复，Runflow 可正常切换。
- [ ] 未完成节点可以修改合法的 agent/model。
- [ ] Task 成功与节点执行事实一致。
- [ ] 无变化心跳不再持续消耗模型资源。
- [ ] 无意义 Step 事件和重复日志停止产生。
- [ ] 收尾复用现有节点会话，以 Git 事实判断完成。
- [ ] 测试临时目录泄漏修复。
- [ ] 生产探针污染来源查明并按授权处理。
- [ ] 旧名称、旧接口及运行时兼容路径退出。
- [ ] 历史有效数据迁移完成且核对通过。
- [ ] 全量测试及端到端验收通过。
- [ ] 最终部署经授权执行，实际运行行为核对完成。

---

# 二十三、终态权限、会话及通信执行细则

## 1. 已完成任务禁止留言

确定为严格的终态保护。

| Task 状态 | 接收留言 | 用户 UI/CLI 恢复 | Router 自动恢复 |
|---|---|---|---|
| `pending` | 允许 | — | — |
| `running` | 允许 | — | — |
| `success` | 禁止 | 允许 | 禁止 |
| `cancelled` | 禁止 | 允许 | 禁止 |

- UI 禁用留言输入框，提供「恢复任务」操作。
- CLI、API 同样在服务端拒绝终态任务留言。
- 恢复后进入 `pending`，由 Router 根据原任务上下文继续处理。
- 恢复任务本身不自动重跑已完成节点，也不自动创建新 Runflow。
- 后台事件、定时扫描、历史消息均不能恢复终态任务。

## 2. 取消权限与 CLI Headless 校验

### 2.1 取消权限

| 操作 | Router | 用户 UI/CLI |
|---|---|---|
| 取消 Node | 允许 | 允许 |
| 终止 Runflow | 允许 | 允许 |
| 取消 Task | 只能建议 | 允许 |
| 恢复终态 Task | 禁止 | 允许 |
| 归档 Task | 禁止 | 允许 |

Router 可以认为任务没有必要继续，但只能通过普通回复或 `ask_user` 向用户提出建议，不能自行取消整个 Task。

即使用户在普通留言中说「取消这个任务」，Router 也不能直接调用取消 Task 的执行能力，而应提示用户通过 UI/CLI 操作。

### 2.2 删除 CLI Headless 校验

基线实现：

| 位置 | 当前行为 |
|---|---|
| `cli/cmd/agent_cli_core.go:49` | 检测终端是否为 TTY |
| `server/internal/api/http_local_agent.go:156-169` | 根据调用者令牌和 TTY 标记区分 Headless 与 OperatorTTY |
| `server/internal/agentgw/policy.go:149-153` | Headless 执行 L3 动作时拒绝 |
| `cli/cmd/agent_cli_mcp.go:102` | 工具描述中也明确写有 Headless 限制 |

**修订为：CLI 是否具有交互式终端，不再参与操作权限判断。**

以下使用方式应具有一致的 CLI 行为：

- 用户在终端直接执行。
- SSH 远程执行。
- Shell 脚本执行。
- 管道、重定向执行。
- 无 TTY 的自动化调用。

删除 CLI 授权中的 TTY 检测、相关身份分叉和 `headless_l3_denied` 拒绝逻辑。

但保留真实的调用者身份认证和权限隔离。Router、Worker 等受管 Agent 不能通过调用 CLI、关闭 TTY 或丢弃调用者身份来获得用户权限。

**TTY 是终端特征，不是身份凭证。**

这一项纳入 S10，并增加有无 TTY、脚本调用、远程调用、受管 Agent 调用的权限矩阵测试。

---

## 3. 允许重新打开成功节点

按建议确定，增加 `resume_node`（显式重新打开）。

```text
success
   ↓ 显式 resume_node(reopen=true)
pending
   ↓ 继续原 Session
running
   ↓
success / fail / pending
```

规则：

- 保留原 Session。
- 保留已有输出和完成证据，直到新结果产生。
- 原结果在重新执行期间标明为旧结果，不能继续作为当前完成依据。
- 允许重新打开后修改 agent/model。
- 不自动重置全部下游节点。
- Router 判断哪些下游结果受到影响，需要重新验证。
- 不创建 NodeRun，不创建 attempt。

已经结束的 Task 必须先由用户恢复，Router 才能重新打开其中可继续使用的节点。

这同时修正原计划中「成功节点永久不可重跑」的限制。改为**成功节点不可直接篡改，但允许显式重新打开。**

---

## 4. 什么是 Router Session 的「受控自动切换」？

上下文增长本身不是切换理由。

而是当原会话确实无法继续正常工作时，系统具备自动恢复能力。

### 4.1 哪些情况允许自动切换

| 场景 | 处理方式 |
|---|---|
| 普通任务继续 | 复用原 Session |
| 服务重启 | 复用原 Session |
| 上下文较长但仍能正常工作 | 继续使用 |
| 上下文即将耗尽 | 优先压缩 |
| 上下文已满且压缩失败，确认无法继续 | 允许自动切换 |
| 原 Session 损坏、丢失且不可恢复 | 允许自动切换 |
| 单次 API 502 | 不切换 |
| 单次超时 | 不切换 |
| 429、额度不足 | 不切换 |
| 模型调用错误工具 | 优先纠正工具调用 |
| 用户主动指定更换 | 允许切换 |

### 4.2 切换时做什么

1. 确认原 Router 回合已经停止，不能有两个 Router 同时调度同一任务。
2. 固化尚未完成的决策和可能已经发生的副作用。
3. 保留原 Session 为历史会话。
4. 创建并绑定新 Router Session。
5. 向新会话提供必要的任务交接信息。
6. 恢复待处理留言、Ask、审批结果和调度事项。
7. 更新绑定版本，拒绝旧会话迟到的回调。

交接内容只包含：

- 用户目标及明确要求。
- 必要的历史决策。
- 当前 Runflow 及节点执行事实。
- 未解决问题。
- 当前工作区与收尾情况。
- 需要继续处理的事项。

不把旧转录全文重新灌入新会话。

如果原会话存在尚未返回的 `ask_user`，必须保留用户待办，并保证回答能够交给新 Router 继续处理。

### 4.3 为什么要「受控」

主要防止三种情况：

- Router 遇到普通错误就不断新建会话。
- 新旧 Router 同时工作，重复调度节点。
- 新 Router 不知道此前已经执行过什么，重复进行有副作用的操作。

**最终规则：只有会话自身已经不可继续使用时，才允许自动更换；其他问题均不通过更换会话解决。**

Node 不享有这种自动更换能力，仍严格遵循显式解绑、切换规则。

Router 也增加当前会话、历史会话分区，记录切换时间和原因。

---

## 5. 节点为什么会消失？什么是普通、独立问题？

上一版这里用词不准确。

### 5.1 节点不会无缘无故消失

实际上是以下几种不同的操作：

| 操作 | Node 是否仍存在 | 原 Session 是否仍存在 |
|---|---|---|
| 中断 Node | 存在 | 存在 |
| Node 执行失败 | 存在 | 存在 |
| 取消 Node | 存在 | 存在 |
| 解绑 Session | 存在 | 存在，解除当前绑定 |
| 切换 Session | 存在 | 存在，进入历史 |
| 从 Runflow 删除未完成节点 | 从当前图移除 | 保留历史会话 |
| 终止 Runflow | 保留历史节点 | 保留 |
| 切换到新 Runflow | 保留旧运行副本 | 保留 |

所以不应该笼统地叫「节点消失」。

真正需要处理的是：**原来的工具调用是否仍然有效，以及是否还有执行主体等待这个答案。**

### 5.2 普通问题、独立问题也不需要成为业务概念

举个例子：

Node 问 Router：

> 这里使用 SQLite 还是 PostgreSQL？

Router 阅读项目后，向用户询问：

> 这个服务未来是否需要支持多机部署？

这就是两个不同的 Ask。

| Ask | 提问者 | 回答者 |
|---|---|---|
| 数据库选择 | Node | Router，或用户主动进入 Session 回答 |
| 是否支持多机部署 | Router | 用户 |

假设 Router 随后发现这个 Node 根本不需要继续执行，决定取消它，那么：

- Node 原来的数据库选择问题已经没有必要继续等待。
- Router 向用户询问的多机部署问题仍可能有价值。
- 两者不互相删除，也不互相转发。

这里所谓的「独立」，仅仅是两个问题互不依赖，并不是新增一种 Ask 类型。

### 5.3 修订为按工具调用有效性处理

| 操作 | Node 原有 Ask |
|---|---|
| 普通等待、外部条件等待 | 保留 |
| 服务重启 | 恢复 |
| Router 正在向用户询问 | 保留 |
| Node 暂时中断 | 原工具调用仍有效则保留 |
| 显式取消 Node | 结束对应工具等待 |
| 删除 Node | 结束对应工具等待 |
| 显式解绑或切换 Session | 结束旧绑定中仍有效的工具等待 |
| 原工具调用已经失效 | 明确结束，不伪造回答 |

Router 自己提出的 Ask 不受上述操作自动影响。

审批则始终按照其目标、权限和前置条件判断有效性。

**不增加普通问题、独立问题、父问题、子问题、升级问题等额外分类。**

---

## 6. 用户直接介入 Node Session，以及 Router 发不到 Node 的问题

此项为 P0。

### 6.1 现有 Router 通信工具过于分散

当前 Router Prompt 中有以下工具：

| 当前工具 | 当前用途 |
|---|---|
| `router_message_agent` | 发给任务主会话的普通 Agent |
| `router_deliver_to_active_run` | 转交用户留言给正在执行的节点 |
| `router_send_to_node` | Router 自己向运行中的节点发送消息 |
| `router_answer_waiting_node` | 回答处于 waiting_user 的节点 |

来源：`server/internal/kanban/router_prompt.md:18-25`。

其中 `send_to_node` 在实际校验中还有这些限制：

- 必须具备 supervision block。
- 必须提供 `node_run_id`。
- 目标必须是正在运行的节点。
- 非 Agent 节点不能发送。

来源：`server/internal/kanban/router_supervision_actions.go:101-105,360-379`。

这就导致一个很不合理的现象：

**Router 明明知道要联系哪个节点，也知道该说什么，却可能因为当前回合缺少监管上下文、节点暂时没有运行、目标 ID 不符合旧模型而无法发送。**

另外，现有 Prompt 还要求实质性回答必须交给普通 Agent 或 Workflow，见 `router_prompt.md:71`。这也和现在 Router 自己分析、判断、解决问题的定位冲突。

这些都是当前源码可以确认的限制，需要一起删除。

### 6.2 收敛为统一发送工具

Router 普通节点通信只保留一个发送工具：

**`send_to_node`**

| 参数 | 含义 |
|---|---|
| `node_id` | 目标 Node |
| `body` | Router 要发送的实际内容 |
| `mode` | `interrupt` 或 `queue` |

不需要：

- `node_run_id`
- 来源 Activity。
- 当前用户留言 ID。
- supervision block。
- Router 手动填写 Session ID。
- 区分内容是用户原话还是 Router 自己组织的指令。

目标 Session 由服务端根据 Node 当前有效绑定解析。

### 6.3 各种节点状态下如何投递

| Node 情况 | `send_to_node` 行为 |
|---|---|
| 正在运行，`interrupt` | 有界中断，确认停止后向原 Session 发送 |
| 正在运行，`queue` | 持久排队 |
| `pending`，具备执行条件 | 投递并继续原 Session |
| `pending`，依赖或资源未满足 | 持久排队，条件满足后发送 |
| 尚未首次建立 Session | 入队，首次启动时消费 |
| `fail` | 可以接收修复指令，并通过恢复流程继续原会话 |
| `success` | 明确提示先 `resume_node`（显式重新打开） |
| `cancelled` | 明确提示先恢复节点 |
| 已显式解绑 | 提示需要绑定会话，不静默新建 |
| 等待 Ask | 提示存在待回答问题，提供对应 `ask_id` |
| 非 Agent 节点 | 明确提示应修改配置或调度，不存在 Agent 会话 |

发送工具必须返回实际结果，让 Router 区分：

- 已经送达。
- 已经排队。
- 正在等待中断确认。
- 当前无法投递，以及如何修复。

这些是工具调用结果，不增加持久化消息状态机。

### 6.4 Router 节点管理工具面

| 工具 | 职责 |
|---|---|
| `inspect_node` | 查询节点状态、绑定、可用操作 |
| `read_node_session` | 读取当前或历史节点会话 |
| `send_to_node` | 发送执行指令或补充消息 |
| `answer_ask` | 回答节点工具提问 |
| `interrupt_node` | 中断实际执行 |
| `resume_node` | 按当前状态继续，成功需显式 reopen=true |
| `cancel_node` | 显式取消节点 |
| `set_node_session` | 显式绑定、解绑或切换会话 |

节点消息工具、Ask 回答工具、调度管理工具各自负责一个明确的语义。

删除旧的多路径留言分发机制。

### 6.5 用户人工介入

确定允许：

- 用户主动进入 Node Session 发送普通消息。
- 用户直接回答其中的 Ask。
- 用户直接查看节点执行情况。

人工介入时：

- 遵守同 Session 串行执行规则。
- 不绕过节点绑定和资源保护。
- Router 获得一次人工介入通知及必要的结果信息。
- 不重复转发用户内容。
- 不允许 Router 根据人工介入前的旧状态覆盖新结果。

任务留言入口仍然只能进入 Router。

### 6.6 增加专项端到端验收

不能仅验证工具已经注册，必须实际驱动完整通信路径。

| 场景 | 验收要求 |
|---|---|
| 用户留言触发 Router | Router 能发送给指定 Node |
| 节点失败事件触发 Router | Router 能发送修复指令 |
| 心跳触发 Router | 具备相同的合法节点通信能力 |
| 多个 Node 同时运行 | 能准确指定目标，不误投 |
| Node 正在执行 | 可以中断或排队 |
| Node 空闲 | 可以实际唤醒并发送 |
| Node 提出 Ask | Router 能直接回答原工具调用 |
| Router 和 Node 多轮交流 | 始终使用正确的当前 Session |
| 服务重启后继续交流 | 绑定不变，消息不丢、不重复 |
| 用户人工介入 | Router 获知变化，后续调度正确 |

**这部分提升为 P0，不能只做工具改名和 Prompt 修改。**

---

## 7. 历史 Activity 数据处理

历史普通消息不补录。

| 内容 | 处理方式 |
|---|---|
| 已有 Session 转录 | 保留 |
| 历史 Activity 普通留言 | 不迁移 |
| 历史 Activity Router 回复 | 不迁移 |
| 历史 Activity 系统提示 | 不迁移 |
| 尚未投递的有效用户指令 | 迁入持久队列 |
| 尚未解决的 Ask | 迁入 PendingAsk |
| 尚未完成的审批 | 迁入 PendingAsk |
| 必要的任务结果及完成证据 | 保留 |

不再开发历史 Activity 消息补录、转录去重、历史消息归属推断等功能。

正式移除旧表时按生产数据操作边界单独确认具体删除范围。

---

# 二十四、最终简化与阶段增补（已批准，优先于前文）

## 24.1 系统职责边界

整个系统只需要三个层面的职责。

| 层面 | 负责什么 | 不负责什么 |
|---|---|---|
| 用户 | 确定目标、关键决策、授权、评价结果 | 日常调度、异常恢复、节点间协调 |
| Router | 理解目标、制定计划、组织执行、解决问题、验收、积累经验 | 维护数据库一致性、底层资源互斥 |
| 系统 | 可靠执行、持久化、资源管理、权限保护、事实记录 | 替 Router 判断业务方向、决定任务是否值得继续 |

Node 则是 Router 管理的执行单元。

**凡是需要理解语义、权衡利弊、结合上下文判断的事情，尽量交给 Router。凡是需要确定性、原子性、可靠性的事情，交给系统。**

后面的简化全部围绕这个原则。

---

## 24.2 最终简化规则

## 1. Ask 生命周期统一成一个概念

不需要针对 Node 取消、解绑、切换、删除、恢复等各种操作，分别设计一套 Ask 生命周期规则。

只需要一个原则：

> **Ask 依附于提出问题的有效请求。请求仍然有效，Ask 就存在；请求已经结束，Ask 就结束。**

| 情况 | 处理 |
|---|---|
| 请求仍在等待回答 | 保留 Ask |
| 请求得到回答 | 可靠交付后结束 Ask |
| 请求被明确终止 | 结束 Ask |
| 请求暂时无法恢复 | 保留并核实，不凭暂时失联删除 |

Node Ask、Router Ask、普通 Session Ask 都使用这套逻辑。

审批只是额外要求验证授权及动作有效性，已经领取执行的审批还必须保留执行结果恢复依据。

这样就不需要讨论所谓的普通问题、独立问题、父子问题以及各种级联关系。

**约定直接采用，不再增加生命周期分类。**

---

## 2. Router 不应该区分这么多回合类型

现在很多限制本质上来自 Router 被什么事件唤醒。

- 用户留言回合。
- 节点事件回合。
- 心跳回合。
- 监管回合。
- 结算回合。
- 恢复回合。
- Worker 请求回合。

结果是同一个 Router，有时候能操作节点，有时候不能，有时候能发消息，有时候找不到工具。

这不合理。

### 约定

**Router 只有一种普通工作回合。**

区别仅仅是这次收到了什么新信息。

| 收到的信息 | Router 能力 |
|---|---|
| 用户发来留言 | 完整的任务管理能力 |
| Node 执行失败 | 相同 |
| Node 提出问题 | 相同 |
| Runflow 执行结束 | 相同 |
| 发现执行异常 | 相同 |
| 收到审批结果 | 相同 |
| 服务恢复发现未完成事项 | 相同 |

事件来源可以保留用于诊断、预算和去重，但不再决定 Router 是否拥有某个正常管理工具。

不再要求必须存在：

- `supervision block`
- 来源 Activity
- 用户留言 ID
- 某种特定事件上下文

才能操作自己的任务。

**权限取决于 Router 的身份、任务归属和操作本身，而不是它为什么醒来。**

---

## 3. 不要程序化规定 Router 每轮应该做什么

现有 `router_prompt.md` 中有不少过度规定执行策略的内容，例如：

- 实质性回答必须交给 Agent。
- 某种留言必须使用某个分发工具。
- 先回复再执行。
- 某种事件应该静默。
- 某种情况下必须进入特定处理分支。

这些规定很容易互相冲突，而且模型需要花大量上下文理解这些规则。

### 约定改成目标导向的 Router Prompt

核心原则只需要：

1. 你是当前 Task 的负责人，对任务最终结果负责。
2. 理解用户目标，主动组织工作直至完成。
3. 自己能够处理的问题直接处理。
4. 需要执行时，合理使用 Workflow、Runflow 和 Node。
5. 主动检查并解决执行中的异常。
6. 不确定且无法自行查明的重要事项才询问用户。
7. 不重复执行已经完成或结果尚未核实的操作。
8. 根据真实结果验收任务。
9. 遵守系统明确规定的安全和权限边界。

具体操作由工具说明提供，不需要在 Prompt 里再维护一份工具状态机。

---

## 4. 合并 Node 的继续、重试、恢复、重新打开

上一版设计了：

- `retry_node`
- `restore_node`
- `reopen_node`
- 继续执行
- 恢复中断

仔细看，这些操作本质上都在表达：

**让这个 Node 再次具备执行条件，并继续推进。**

是否真的需要这么多工具？

### 约定统一为 `resume_node`

| 当前状态 | `resume_node` 的含义 |
|---|---|
| `pending` | 检查条件并继续 |
| `fail` | 修复后重试 |
| `cancelled` | 显式恢复 |
| `success` | 显式重新打开 |
| `running` | 返回已经在执行，幂等 |
| `skipped` | 核实当前图路径是否允许恢复 |

对于 `success`，要求显式表达重新打开意图，避免普通恢复误重跑已经完成的工作。

底层仍然保留不同的状态校验，但 Router 不需要学习四五个近似工具。

同样：

- `interrupt_node`：停止当前执行，保留继续意图。
- `cancel_node`：决定不再执行这个节点。

这两个语义不同，应该保留。

### 最终节点执行控制

| 工具 | 含义 |
|---|---|
| `resume_node` | 继续执行 |
| `interrupt_node` | 暂时中断 |
| `cancel_node` | 取消执行 |

成功节点仅接受 `resume_node(reopen=true)`；取消节点同样要求明确恢复意图。

---

## 5. 统一 Node 修改工具

现在有很多单独的属性修改工具：

- `set_node_model`
- `set_node_session`
- `set_node_status`
- `reconcile_node_state`
- 工作区修改。
- 节点参数修改。
- 节点依赖修改。

约定收敛。

| 工具 | 职责 |
|---|---|
| `inspect_node` | 查看节点完整信息及当前可执行操作 |
| `update_node` | 修改名称、agent、model、参数等配置 |
| `set_node_session` | 显式绑定、解绑或切换会话 |
| `reconcile_node` | 检查真实执行事实，修正状态不一致 |
| `edit_runflow` | 修改图结构、依赖、条件及节点组成 |

其中 Session 切换仍然独立，因为它涉及旧执行停止、回调隔离及绑定迁移，不是普通属性修改。

不提供完全不受约束的状态赋值，例如直接把一个正在执行的节点写成 `success`。

但 Router 应能够提供证据，让系统重新核实并修正错误状态，而不是被旧状态本身卡住。

---

## 6. Router → Node 通信进一步简单化

刚才核实的当前代码中，Router 给节点发消息确实存在不合理的限制：

- `router_supervision_actions.go:101-105` 要求监管上下文。
- `router_supervision_actions.go:360-379` 要求目标正在运行。
- `router_prompt.md:18-25` 同时存在多套消息工具。

普通节点通信只保留：

| 工具 | 用途 |
|---|---|
| `send_to_node` | 给节点发消息 |
| `answer_ask` | 回答节点提出的问题 |
| `read_node_session` | 查看节点上下文 |

其中 `send_to_node` 只需要：

| 参数 | 说明 |
|---|---|
| `node_id` | 发给谁 |
| `body` | 说什么 |
| `mode` | 立即干预或排队 |

Router 不需要知道：

- 当前 Session ID。
- 当前执行回合 ID。
- 当前消息队列内部情况。
- 当前是否有 supervision。
- 用户消息对应哪个 Activity。

系统负责解析这些信息。

### 再进一步

当 Node 空闲且具备执行条件时：

**发送消息本身就应该能够使节点继续执行。**

不要求 Router 先 `resume_node`，再 `send_to_node`。

仅在节点已经结束、取消、缺少有效绑定或存在明确阻塞条件时，要求先处理对应问题。

这样 Router 和 Node 的交互才真正接近正常的人与人协作。

---

## 7. 不要把 `pending_reason` 再做成另一套状态机

这是目前方案中的一个潜在陷阱。

我们已经删除了大量状态，但如果继续添加几十个：

- `awaiting_router_ask`
- `awaiting_approval`
- `external_condition`
- `resource_busy`
- `configuration_invalid`
- `session_unavailable`
- `recovery_required`
- ……

然后调度器又大量依赖这些原因进行分支判断，实际上只是把旧状态机换了个字段。

### 约定

严格区分三个概念：

| 信息 | 用途 |
|---|---|
| `status` | 当前业务状态 |
| `pending_reason` / `last_error` | 向用户和 Router 解释原因 |
| 真实执行条件 | 决定现在能否执行 |

例如：

- 是否存在未解决 Ask，查 PendingAsk。
- 是否缺少前置节点，查图依赖。
- 是否有执行中的回合，查实际执行事实。
- 是否占用工作区，查资源锁。
- 是否可以继续，检查真实条件。

不依靠一段原因字符串决定是否可以执行。

**能通过事实推导的，不再维护第二份可写状态。**

---

## 8. 让 Workflow 真正可选，但不需要两套执行架构

这里需要进一步区分用户体验和底层实现。

用户不应该为了一个简单任务专门设计 Workflow。

Router 也不应该每接到一个任务就先纠结 Workflow 是否存在。

### 约定最终只有三种处理方式

| 任务情况 | Router 的选择 |
|---|---|
| 自己能够解决 | 直接分析、回复、管理 |
| 普通执行工作 | 使用内置单节点执行流程 |
| 多阶段、复杂或已有成熟流程 | 使用已有 Workflow 或组织新的 Runflow |

底层需要执行节点的工作仍然统一使用 Runflow + Node。

但内置单节点流程属于实现细节。

用户不需要看到满屏的：

- 内置 Workflow 名称。
- 自动生成的版本号。
- 无意义的单节点流程层级。
- 每次对话产生的新运行副本。

### 进一步约定

对于同一个持续执行的普通任务，优先继续已有内置 Runflow 和 Node。

**不要每发一条新消息就创建一个新的 Runflow。**

只有真正换了一套工作组织方式时，才创建新 Runflow。

---

## 9. Workflow 不应该要求提前设计完整

之前的方案仍然有一点传统工作流系统的思维：

> 找到合适的 Workflow → 创建 Runflow → 按照图运行。

但实际 AI 任务经常是执行过程中才逐渐发现还需要哪些步骤。

### 约定支持渐进式组织工作

例如用户：

> 你帮我看看最近为什么任务总是卡死，顺便修好。

Router 可以：

1. 先创建一个调查节点。
2. 调查后发现有三个独立问题。
3. 增加三个修复节点。
4. 为需要隔离的节点创建独立 Worktree。
5. 增加一个验证节点。
6. 根据验证结果重新打开其中一个修复节点。
7. 最后完成集成与验收。

整个过程只需要一个不断演化的 Runflow。

**不要求事先存在一个完整的 Workflow，也不要求每次修改前保存为 Workflow。**

这意味着：

- Workflow 是可以复用的经验。
- Runflow 是正在进行的实际工作。
- Router 可以根据执行事实动态调整 Runflow。

而不是为了维护 Workflow 的完整性，限制 Router 解决当前任务。

---

## 10. 增加真正有价值的 Workflow 积累机制

这是现有方案相对欠缺的一块。

之前主要解决了 Workflow 怎么创建、保存、修改，却没有充分解决：

**哪些工作值得保存？以后怎么再次使用？**

增加一个轻量的复用闭环，不引入新的对象体系。

### 10.1 Router 开始任务时

允许 Router 查询已有 Workflow，包括：

- 名称。
- 用途描述。
- 适用场景。
- 标签。
- 参数。
- 节点结构。
- 历史使用及完成情况摘要。

Router 自己判断是否适用。

找不到合适的就直接组织当前工作，不让推荐失败成为执行障碍。

### 10.2 Router 执行过程中

允许 Router：

- 复用已有 Workflow。
- 修改运行副本。
- 根据新情况调整图。
- 添加或删除节点。
- 改进此前不合理的执行方式。

原 Workflow 不随当前 Runflow 自动改变。

### 10.3 任务完成后

如果 Router 判断当前运行过程具有明显复用价值，可以提出保存建议。

例如：

> 本次形成了一套比较稳定的多节点故障调查流程，后续可以复用于类似问题，建议保存为「跨节点服务故障定位与修复」。

但不是每完成一个任务就询问一次。

### 10.4 保存时必须抽象化

不能直接把运行副本原封不动地保存为 Workflow。

| Runflow 中的实际信息 | Workflow 中的处理 |
|---|---|
| 具体任务要求 | 抽象为输入参数 |
| 当前项目路径 | 参数化或使用项目上下文 |
| 当前 Session | 删除执行绑定 |
| 当前 Worktree | 删除实际资源绑定 |
| 当前分支名称 | 参数化或删除 |
| 节点执行结果 | 不保存 |
| 历史错误 | 不保存为执行状态 |
| 已验证有效的处理步骤 | 保留 |
| 条件与依赖 | 保留 |
| 验收条件 | 保留 |
| 可复用的执行配置 | 保留 |

保存后的 Workflow 应该能用于另一个任务，而不是只能重新运行当前任务。

### 10.5 不增加复杂的经验管理体系

暂时不需要：

- Workflow 评分系统。
- 自动进化系统。
- 复杂继承关系。
- 模板市场。
- 自动版本树。
- 独立经验数据库。

使用现有 Workflow，加上描述、参数、标签和从历史 Runflow 派生的使用情况即可。

**先形成能积累、能找到、能复用、能改进的闭环。**

---

## 11. Router 应该主动推进，而不是等事件通知后被动响应

这是另一个关键方向。

目前对心跳、事件降噪的讨论容易产生一个副作用：为了减少 token，Router 可能变得过于被动。

不能简单地把心跳全部砍掉。

### 约定统一成「有需要才唤醒」

以下情况值得唤醒 Router：

| 情况 | 行为 |
|---|---|
| 用户新留言 | 立即唤醒 |
| Node 提问 | 唤醒 Router 处理 |
| Node 失败 | 唤醒 Router 修复 |
| 执行结果需要判断 | 唤醒 Router |
| Runflow 无法继续推进 | 唤醒 Router 分析 |
| 任务达到验收条件 | 唤醒 Router 验收 |
| 到达 Router 指定的检查时间 | 唤醒 Router |
| 发现实际执行异常 | 唤醒 Router |
| 无变化的正常等待 | 不唤醒 |
| 普通工具步骤 | 不唤醒 |
| 已完成任务的迟到事件 | 不唤醒 |

### 约定增加一项轻量能力：Router 主动预约检查

例如：

> 训练预计需要 40 分钟，我先安排其他工作，45 分钟后再检查训练结果。

Router 可以设定下一次检查时间。

复用已有的定时调度基础设施，只保存必要时间与检查事项，不创建新的复杂调度系统。

这样既能主动推进，又不需要每隔 30 分钟把整个任务重新分析一遍。

原有 30 分钟心跳仍然保留，主要承担异常发现和恢复兜底。

---

## 12. 权限进一步收敛为默认允许，少数明确禁止

当前方案仍然有大量逐动作的权限矩阵。

约定将业务原则反过来：

**Router 对其负责的 Task 内部事务默认拥有管理权限。**

只有明确属于关键边界的操作才限制。

### Router 可以自主执行

| 类别 | 能力 |
|---|---|
| Task | 修改名称、说明、标签、工作安排、结果摘要 |
| Workflow | 查询、设计、编辑授权范围内的定义 |
| Runflow | 创建、修改、切换、终止、调整图结构 |
| Node | 创建、修改、中断、恢复、取消、重新打开 |
| Session | 查询、读取、显式绑定与切换、发送指令 |
| 执行配置 | 修改未完成节点的 agent/model |
| 异常修复 | 核实执行事实、修正投影、重新调度 |
| 资源 | 管理所属任务内允许的工作区资源 |
| Ask | 回答 Node 问题、向用户提问 |
| 验收 | 根据真实证据完成任务 |

### Router 不能自主执行

| 类别 | 限制 |
|---|---|
| 整体取消 Task | 只能建议，用户 UI/CLI 操作 |
| 恢复终态 Task | 用户 UI/CLI 操作 |
| 归档 Task | 终态任务直接操作 |
| 数据删除 | 用户授权 |
| 受保护的发布与外部动作 | 用户授权 |
| 权限、密钥及安全边界修改 | 用户授权 |
| 需要用户决定的产品方向 | 询问用户 |
| 跨任务、跨项目资源操作 | 必须具备对应授权 |
| 审批 | 不得代替用户批准 |

另外，资源互斥、执行事实、CAS、完成证据等属于系统正确性保护，不是对 Router 的业务权限限制。

---

## 三、进一步收敛后的 Router 工具体系

目前工具注册表中仍能看到 `router_cancel_task`、`router_pause_task`、`router_resume_task`、`router_set_node_status`、`router_reconcile_node_state` 等旧设计遗留。

约定最终按对象组织，而不是按历史故障场景不断增加工具。

以下是语义层面的目标工具面。

| 分组 | 工具 | 职责 |
|---|---|---|
| Task | `inspect_task` | 查看任务 |
| | `update_task` | 修改任务属性 |
| | `complete_task` | 验收并完成任务 |
| Workflow | `list_workflows` | 查找可复用流程 |
| | `inspect_workflow` | 查看定义 |
| | `edit_workflow` | 创建或编辑定义 |
| Runflow | `start_runflow` | 从定义或临时图开始执行 |
| | `inspect_runflow` | 查看运行副本 |
| | `edit_runflow` | 修改运行副本 |
| | `stop_runflow` | 终止当前运行副本 |
| | `save_as_workflow` | 申请保存为可复用定义 |
| Node | `inspect_node` | 查看节点及可用操作 |
| | `update_node` | 修改执行配置 |
| | `resume_node` | 继续、重试、恢复、显式重新打开 |
| | `interrupt_node` | 中断 |
| | `cancel_node` | 取消 |
| | `reconcile_node` | 核实并修正实际状态 |
| Session | `read_node_session` | 查看节点会话 |
| | `set_node_session` | 显式绑定或切换 |
| | `send_to_node` | 发送消息 |
| 交互 | `answer_ask` | 回答节点问题 |
| | `ask_user` | 询问用户 |
| | `message_user` | 普通回复 |
| | `request_approval` | 请求受保护操作审批 |
| | `stay_silent` | 本轮无需对用户回复 |
| 资源 | `inspect_worktree` | 查看工作区事实 |
| | `manage_worktree` | 管理允许的工作区操作 |
| | `finish_worktree` | 完成工作区收尾 |
| 调度 | `schedule_check` | 预约后续检查 |

具体名称及是否需要拆分，以实施时实际参数契约为准。

重点不在于工具数量越少越好，而是：

- 每个工具只有一个明确的职责。
- 相似操作具有一致的参数。
- 不需要 Router 了解内部数据库结构。
- 不依赖特殊回合上下文。
- 工具失败时提供明确原因和恢复方法。
- 不允许通过普通工具绕过关键审批。

---

## 24.4 删除项

| 不再需要的设计 | 替代方式 |
|---|---|
| 多类 Router 回合各自拥有权限 | 统一身份及工具能力 |
| 多套消息分发工具 | `send_to_node` |
| Ask 受众升级机制 | Router 自己提问和回答 |
| Ask 父子关系 | 相互独立的有效请求 |
| 选项继承、排除、映射 | Router 自行理解和组织 |
| 大量 Node 恢复工具 | `resume_node` |
| 任意状态强制写入 | 基于执行事实修正 |
| `pending_reason` 驱动调度 | 实际执行条件 |
| 每轮普通留言新建 Runflow | 持续使用当前执行节点 |
| 执行前必须有完整 Workflow | 动态组织 Runflow |
| Workflow 复杂继承与版本树 | 静态定义及 revision |
| 独立的经验管理系统 | 可复用 Workflow |
| 心跳固定调用模型 | 有变化、有到期事项才调用 |
| Router 细碎的行为规定 | 目标导向 Prompt |
| 权限按事件来源分叉 | 按身份、归属与操作授权 |

---

## 五、整体再审视后，需要特别防止的四个问题

## 1. Router 成为新的单点阻塞

所有任务留言都交给 Router 后，Router 自身如果卡死，整个任务就无法响应。

因此必须同时保证：

- Router 忙时可靠排队。
- 用户可以从 UI/CLI 直接中断和取消。
- Router 自身故障能够恢复。
- 受控自动切换 Session。
- 同一 Task 不会同时存在两个有效 Router 调度者。

## 2. Router 主动管理变成无限重试

积极主动不代表不停重试。

Router 应当能够判断：

- 这次修复是否改变了条件。
- 当前错误是否与之前完全一样。
- 是否已经消耗了用户设定的预算。
- 是否存在未知副作用。
- 是否可以换一种方案推进。

**重复失败且没有任何新事实时，应停止重复动作，改变方案或明确说明阻塞。**

## 3. Workflow 积累变成模板污染

不能每完成一个任务就生成一个 Workflow。

优先积累：

- 多次出现的任务。
- 有明确结构和验收标准的任务。
- 已经在实践中验证有效的流程。
- 明显能减少未来重复工作的流程。

一次性的调查、临时性修复、包含大量项目特例的执行过程，不需要保存。

## 4. Router 为了少打扰用户而擅自决定重大事项

少打扰用户的正确方式是提高自行调查、分析和执行的能力，而不是放宽关键授权边界。

Router 应该尽量带着自己的判断和推荐方案向用户提问，而不是把一堆未经分析的选项扔给用户。

---

## 六、对原执行计划的调整

不需要再增加新的大阶段，可以直接合并到已有 S0–S12 中。

| 阶段 | 本次补充 |
|---|---|
| S1 | 统一 Router 回合、工具生命周期、主动预约检查、目标导向 Prompt |
| S2 | 明确实际事实与派生字段的边界 |
| S3 | 合并节点继续操作、显式重新打开、统一执行条件判断 |
| S4 | 统一 `send_to_node`，确保各类回合均可可靠通信 |
| S5 | Router 受控自动切换、Session 交接及历史 |
| S6 | Ask 生命周期按有效请求统一处理 |
| S7 | 动态组织 Runflow、渐进式编辑、Workflow 积累和复用 |
| S8 | 收尾事实核验及重复动作抑制 |
| S9 | 简化普通任务展示，不暴露无意义的内置流程细节 |
| S10 | 权限收敛、删除 Headless 判断、统一工具契约 |
| S11 | 保持原资源治理范围 |
| S12 | 增加主动推进、动态改图、跨任务 Workflow 复用的端到端验收 |

约定额外增加五个完整场景验收，而不是仅仅做单个工具的单元测试。

1. Router 接到模糊任务，自行调查、拆解、创建节点并完成。
2. 执行中发现原工作安排不合适，Router 动态修改 Runflow 并继续。
3. 多个节点遇到问题，Router 自行解决大部分，只向用户询问一个关键问题。
4. 已完成节点被发现存在缺陷，Router 重新打开原节点，复用原会话修复并验收。
5. 已验证的执行过程抽象为 Workflow，在一个全新任务中成功复用，不继承上次的执行资源。

---

**执行口径**：单一 resume_node 入口；临时图无需 Workflow；保存抽象后的定义须绑定 revision 并经用户审批。新增五个场景列入 S12 强制验收。普通 CLI 不以 TTY 授权；认证失败不得提升权限。S13、生产删除、推送和服务操作不在本次授权内。
