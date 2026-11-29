# Dynamic Workflow Run / Step 轨迹计划

- 日期：2026-11-29
- 状态：讨论稿，未批准，未执行
- 前置设计：`docs/superpowers/specs/2026-11-28-router-task-owner-design.md`
- 前置实现计划：`docs/superpowers/plans/2026-11-28-router-message-and-advancement.md`
- 产品收敛：`docs/superpowers/specs/2026-11-28-router-raven-aionui-convergence.md`
- 外部调研：`docs/research/raven-aionui-mindfs.md`

## 目标

在现有 Router、Workflow Run、Workflow Node Run、任务卡和 `router_events` 基础上，实现：

- 单 Run 多 Agent 的两层轨迹，Run → Agent Turn → 子事件。
- Router 按需生成动态 Workflow，普通任务仍走单 Agent Run。
- 一个节点固定一个 `harness + model`，同一 Run 的不同节点可以使用不同组合。
- 任务卡复用现有 `TaskInspectEntries` / `RunViewEntry` / `RunTimeline` 展示当前 Run，历史 Run 折叠展示。
- 失败节点和任务卡提供继续入口。
- 成功完成的动态 Workflow 才进入保存确认，并沿用现有 Workflow 保存、编辑、发布和版本机制。
- 定时任务只复用已保存 Workflow，不在每次触发时动态生成。

## 范围边界

本计划不新建独立 Team 编排器、Team 数据模型、mailbox、远程轨迹界面、远程操作通知、技能管理、长期记忆管理或第二套 Workflow 版本系统。

Team 在本计划中表示动态 Workflow 的运行时协作方式。Leader 是 Router 的协调角色，Teammate 是动态图中的 Agent 节点。

## 依赖和顺序

1. 先完成已批准的 Router 消息与推进计划 Task 0–4，保证 `turn_settled`、`run_settled`、heartbeat、summary、progress 和去重语义稳定。
2. 本计划先扩展 `router_events` 的兼容事件信封，再实现投影和动态 Workflow。
3. 轨迹和运行时语义稳定后，接入任务卡展示和失败续跑。
4. 最后接入成功 Workflow 保存，复用现有 WorkflowStore 和编辑器。

## Task 0：登记范围与现有能力对账

检查并登记本计划涉及的 fork 定制文件和 Scope 组，确认当前代码已有能力：

- `router_events` 现有表、Kind、扫描、领取、重试和清理。
- `workflow_runs`、`workflow_node_runs`、工作流恢复和节点续跑。
- `router_run_workflow` 的临时 graph 入口。
- `router_save_workflow`、publish proposal 和任务详情批准卡。
- `TaskInspectEntries`、`RunViewEntry`、`RunTimeline` 和现有任务卡折叠结构。

验收：计划写清保留的现有行为、需要扩展的文件、Scope 组和针对性测试，未登记前不改实现。

## Task 1：扩展 router_events 事件信封

在不破坏旧 `RouterEventKind`、旧扫描器和历史数据的前提下，增加兼容的事件元数据：

- `event_schema` 和 subtype payload schema。
- `category`，取 lifecycle、action、evidence。
- `subtype`，保留现有 Kind 到 subtype 的映射。
- 显式 `run_id`、`turn_id`、`event_id`、`parent_turn_id`、`parent_event_id`。
- `node_id` 和跨节点 execution segment 标识。
- `agent`、`harness`、`model`、`trigger`、`purpose`。
- 结构化短摘要和外部 artifact / session 引用。

采用向后兼容迁移。旧事件读取时按 Kind 补默认 category、subtype 和 schema。完整 prompt、大段工具输出和文件内容继续由现有 session、文件和工具记录承载。

失败测试：旧事件重放、迁移幂等、旧扫描器继续工作、节点事件增量合并、重复事件不产生重复投影。

## Task 2：Run / Agent Turn 投影

以 `router_events` 为唯一账本，建立可重建的 Run / Agent Turn 聚合读取模型，不复制完整事件内容。

规则：

- 一个全局逻辑 Run 可以包含多个节点 execution segment。
- 每个 segment 下包含 Agent Turn 和子事件。
- Agent 和 subagent 都是独立 Agent Turn，subagent 使用 `parent_turn_id`。
- 节点内固定一个 `harness + model`。
- 所有未取消的 Agent Turn 结束后，Run 才统一结算。
- 失败、取消和未完成的 Run 不进入 Workflow 保存。
- 节点本地写入，查询层按 `run_id + node_id + event_id` 增量合并。

首版提供可诊断轨迹和从明确失败节点继续，不支持任意节点重放或完整运行回放。

失败测试：并行 Agent、subagent 父子关系、主 Agent 提前结束、节点失败续跑、跨节点单点失败、重复投影和重启恢复。

## Task 3：动态 Workflow 生成和执行边界

复用现有临时 graph 入口和 Workflow 执行器。Router 只在任务存在可并行工作、不同 Agent 能力需求或明确依赖时生成动态图，简单任务继续走单 Agent Run。

规则：

- 动态计划生成后立即显示，执行同步开始。
- 已启动节点冻结，只允许编辑尚未启动的节点。
- 每个节点绑定一个 `harness + model`，不同节点可使用不同组合。
- 原组合不可用时，运行前选择满足能力要求的兼容组合并显示实际选择。
- 无兼容组合时进入现有暂停或失败处理，不静默降级。
- B2、高成本、跨项目和不可逆动作继续使用现有硬门。
- 计划、节点、Agent Turn、产物和汇总全部进入统一轨迹。

失败测试：简单任务不生成动态图、并行图、节点冻结、运行中修改未启动节点、模型兼容选择、B2 暂停和活动执行硬闸。

## Task 4：任务卡和轨迹展示

复用现有任务卡设计，不创建独立 Team 页面：

- `TaskCardRows` 继续显示任务状态、当前 Run 摘要和活动 Agent。
- `TaskInspectEntries` 的 Run 入口承载当前 Run 轨迹。
- `RunViewEntry` / `RunTimeline` 扩展为 Run → execution segment → Agent Turn → 子事件。
- 默认显示 Agent Turn，工具、文件和审批事件折叠。
- 当前 Run 默认展示，历史 Run 放入折叠列表。
- 跨节点按节点分组折叠。
- 会话跳转、HumanGate、完成证据和现有工作流节点详情继续复用。

失败测试：单 Agent 任务、多个 Agent、subagent、跨节点折叠、历史 Run、事件展开收起和现有任务卡回归。

## Task 5：失败节点继续

复用现有 workflow node run continuation 和 Router 检查点硬闸：

- 失败节点提供继续按钮。
- 任务卡顶部提供继续按钮。
- 两个入口使用同一续跑校验。
- 续跑前检查任务状态、活动执行、旧 Run、节点冻结和权限硬门。
- 续跑产生新的 Attempt / Turn 事件，保留原失败事件。
- 续跑结果回到同一个全局 Run 的轨迹聚合中，或按现有 Run 语义生成明确关联的新 Run。

失败测试：重复点击、并发继续、失败节点已被其他 Run 接管、节点有副作用、继续后成功、继续后再次失败和权限拒绝。

## Task 6：成功动态 Workflow 保存

动态 Workflow 只有在 Run 成功完成后才进入保存确认。

- 自动识别项目路径、分支、文件名、环境和输入等变量并参数化。
- 默认保存到当前项目。
- 用户确认后沿用现有 WorkflowStore、编辑器、发布和版本机制。
- 不新增独立版本历史或回滚产品。
- 保存记录来源 Run、节点、Agent 组合、权限要求和必要的 artifact 引用。
- 失败、取消和未完成 Run 不自动保存，也不自动生成可复用 Workflow。
- 保存动作沿用普通 Workflow 的现有作用域、发布提案和用户确认行为，不新增动态 Workflow 专用确认路径。

失败测试：成功保存、失败不保存、取消不保存、参数化、项目作用域、现有 Workflow 编辑、发布确认和重复确认幂等。

## Task 7：调度和回归门禁

- 定时任务只运行已保存 Workflow。
- 定时任务不触发动态 Workflow 生成。
- 验证旧任务、旧 Workflow、旧 router_events、跨节点合并、任务卡和恢复逻辑。
- 跑针对性 Go 测试、前端测试和全量门禁。
- 更新 upstream customization 登记和计划历史。

## 需要在实现前确认的产品决策

以下产品决策已经完成并写入收敛稿：

- 动态 Workflow 取代独立 Team 编排。
- 动态 Workflow 按需自动生成并立即执行。
- 任务卡即时显示计划和轨迹。
- 节点级固定 `harness + model`。
- 成功后询问并直接保存到现有 Workflow 系统。
- 失败节点和任务卡提供继续。
- 仅成功 Run 可保存。
- 定时任务只复用已保存 Workflow。
- 暂不做技能、记忆、远程展示和远程操作。

进入实现前仍需处理一个设计一致性问题：现有 `router_save_workflow` 对项目级新条目允许直接生效，而产品决定要求成功 Run 后用户确认。实现计划必须明确动态保存路径走现有批准卡，还是为动态成功保存定义一次性的确认动作，同时不改变手工编辑 Workflow 的既有行为。

## 产品决定补充：动态 Workflow 沿用普通 Workflow 保存逻辑

动态 Workflow 成功后不新增特殊保存确认路径，直接复用普通 Workflow 现有的 `router_save_workflow`、作用域、发布提案、编辑和版本行为：

- 项目级新条目沿用现有项目 Workflow 行为。
- 全局条目和修改已有条目沿用现有发布提案与确认行为。
- 动态 Workflow 只在成功 Run 后允许进入保存动作，失败、取消和未完成 Run 不进入保存动作。
- 不改变手工创建、编辑和发布普通 Workflow 的既有行为。
