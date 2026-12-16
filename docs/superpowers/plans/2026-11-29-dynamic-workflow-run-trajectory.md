# Dynamic Workflow Run / Step 轨迹计划

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

- 日期：2026-11-29
- 状态：已完成（Task 0–11 实现与门禁；Task 11 提交 `55a2be74`；未 push、未部署、未重启）
- 阶段口径：阶段 A 已有实现基础但仍需补齐 exactly-once 集成证据与串行全量门禁；阶段 B 继续完成真实 Step 生产、确定性重建和能力兼容回退；阶段 C 把 Team 落为动态 Workflow 的 Leader/Teammate 运行时权限；阶段 D 复用现有 Workflow 保存/发布/版本与已提交的 cron+固定版本调度，不新增技能、长期记忆或独立调度平台。
- 前置设计：`docs/superpowers/specs/2026-11-28-router-task-owner-design.md`
- 前置实现计划：`docs/superpowers/plans/2026-11-28-router-message-and-advancement.md`
- 产品收敛：`docs/superpowers/specs/2026-11-28-router-raven-aionui-convergence.md`
- 外部调研：`docs/research/raven-aionui-mindfs.md`

## 2026-11-30 进度对账（提交事实与未完成项）

- Task 0：范围与现有能力对账已写入计划，Scope: G-TB 已认领，登记提交 `b8d77d5f`。
- Task 1：事件信封 `2c7d41bc`；事件来源运行轨迹元数据 `4c5a0ba0`；`parent_turn_id` 的 schema / 迁移 / 投影透传 / 前端类型与定向测试已由 `d8981d0e` 提交（旧事件读空串、未知父 Turn 只保留关系）。早期审计把它记为缺失，现已落地，仍待独立 reviewer 与全量门禁复核。
- Task 2：Run / Agent Turn 投影 `9da45192`、`8936eea9`、`070d44d1`；Step 存储/投影/顺序与 Gate waiting 生产、任务卡展示由 `ce3753da`、`43685481`、`aeab6aae`、`9e04fc4a` 补齐。当前只证明 Gate waiting，仍缺 HumanGate 决定、Reply/Tool/File 真实生产者及全来源重建证据。
- Task 3：只有「现有能力核验」，没有独立实现提交；节点 `harness + model` 可以逐节点配置，但能力兼容选择 / 回退（规格 §319–321、本计划 Task 3）未实现，B2 等动作仍走现有硬门。
- Task 4：任务卡与轨迹展示 `070d44d1`、投影字段 parity `e12fc70c`；跨触发进度去重与同文总结补测 `5ee957b6`（该用例同时登记在 G-TA / G-TB，消除 Scope 归属冲突）。
- Task 5：失败节点 / 任务卡续跑统一 `03cf3264`，进度标记 `a544dce6`；未见与 Step 身份绑定的证据。
- Task 6：成功门槛 `a3c48928`、来源记录与持久化 `d1ae145a` / `8ed0a96a`、状态标记 `63a34a10`；变量参数化、artifact 引用与权限沿用仅见代码路径，缺独立验收记录。
- Task 7：定时任务只跑已保存 Workflow 版本 `8600fb17`、前端绑定已发布版本 `4591f6cb`、派发成功不再标记 Workflow 完成 `5c5fb6fc`；本轮完成注册表精确路径 / 测试登记与索引、历史同步。最终门禁、fresh final reviewer 与计划验收仍未完成，不宣称 Task 7 通过。
- 阻塞：全量 Go / 前端门禁未取得整体绿灯证据；阶段 A 尚缺 checkpoint/runtime event 重放只启动一次 Agent/Workflow 的直接集成测试。Task 0–6 未见全员 reviewer clean 记录。阶段 C 的 Leader/Teammate runtime 与 Connector capability profile 尚无实现；阶段 D 的成功 Run 参数化/来源/artifact/权限验收尚未闭环。技能、长期记忆、远程轨迹/操作通知和独立调度平台仍按边界排除。

## 2026-12-01 验收对账（Task 0–11 完成）

- 门禁：串行 `GOMAXPROCS=1 go test -p 1 -count=1 ./...` exit 0（470s，FAIL_MARKERS=0，CACHED=0；kanban 343.917s、api 43.469s）；`make test-web` exit 0（`tsc --noEmit` 0 error；299 files passed / 5 skipped，1089 tests passed / 6 skipped）；`gofmt -l server/internal/kanban` 空，`go build ./...` 与 `go vet ./server/internal/kanban` 通过；`go run ./scripts/check-upstream` 提交后全绿（442 组覆盖 2929 个 delta 文件）。
- 阶段 A 的 exactly-once 重放证据已由 Task 8 补齐：`TestRuntimeRouteMessageAgentReplayStartsOnlyOnce`、`TestRuntimeRouteWorkflowReplayStartsOnlyOnce`、`TestWorkflowNodeAttemptDispatchesExactlyOnceAcrossRetries` 等已提交并随全量门禁通过。
- 阶段 B/C/D：HumanGate / Reply / Tool / File Step 与确定性重建 `48da0c89`、`37836476`、`0343abc0`；节点 profile 冻结、Connector 能力兼容回退与 Leader/Teammate 运行时权限 `8efe0eba`；成功 Run 参数化保存与总验收 `55a2be74`。Task 11 由 fresh 独立审查给出 ACCEPT-WITH-FINDINGS（F1–F10），按 D-12-A…G 修复后复验通过。
- 两个已知偶发 kanban 用例在三次全量中各出现一次，单测重跑均 PASS 且未改测试：`TestRouterShadowDoesNotMutateAndSnapshotsBriefBeforeDispatch`、`TestSuccessfulDirectTurnStillWritesDigestSummary`。
- 遗留：无。F10 已关闭（`38101637`，`ApplyVersionForSync` 对新增版本校验、已存版本重放保持幂等）；四个无消费者会话计划字段已删除（`0716a382`、`cbae3b9f`）。push / merge / 部署 / 服务重启不在本计划范围内，需用户另行授权（本机重启仅用户执行）。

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

对账结果（2026-11-30，基线 `upstream/main`）：

- `router_events` 已是可租约消费的 append-only 账本：`router_event_store.go` 建表并维护
  `id/root_id/task_id/run_id/kind/instance_key/unique_key/user_activity_id/turn_id/attempt/payload/status`
  和 claim/retry/complete/prune 路径；`router_event_types.go` 当前 Kind 包括
  `run_settled`、`run_failed`、`gate_waiting`、`run_stalled`、`startup_reconcile`、
  `direct_stalled`。旧事件按 Kind 扫描，重复由 `unique_key` 约束，租约过期和失败事件可回队；事件
  目前还没有统一的 `category/subtype/parent_event_id/execution_segment` 信封。
- `workflow_runs` 是任务库中的不可变 Graph 快照加可 CAS 更新的投影（`version` 可为空，表示
  ad-hoc run），保留 `triggered_by/activity_id/session_key`、节点状态/输出、路由和 loop 状态；
  `workflow_node_runs` 保存每个节点的 `attempt/agent/harness/model/session/worktree/status/input/output`
  和时间戳，节点冻结由已触发状态计算。`workflow_run_events` 已按 `(run_id, seq)` append-only 记录
  节点、Run、HumanGate、loop、retry/requeue/cancel 事件，投影更新与事件在同一事务内；已有恢复、
  startup reconcile、失败节点 retry/续跑和配额挂起唤醒，不能改变这些旧语义。
- 临时 graph 入口已存在：Router 工具把 `graph` 解码并交给现有 Workflow 执行器，运行时将 Graph
  内联写入 `WorkflowRun`，没有独立 Team/动态图表持久化。当前校验只覆盖 Graph 结构、节点/边计数
  和执行硬闸；动态图需要在此入口上增加 segment、能力选择和未启动节点可编辑语义。
- `router_save_workflow` 已复用普通 WorkflowStore：项目级新条目可直接发布，全局条目或修改已有条目
  生成 publish proposal，详情页批准卡处理确认、revision CAS 和过期提案。`applyRouteSaveWorkflow`
  是唯一保存路由；Task 6 只能在成功 Run 后调用它，不得新增动态 Workflow 专用版本/确认路径。
- 前端 `TaskInspectEntries` 在留言流中挂载 `RunViewEntry`；`useRunViewEntry` 只对 workflow engine
  拉取当前 run/nodeRuns，`RunViewEntry` 负责折叠入口和 run 状态，`RunTimeline` 以节点为单位展示
  status/input/output/error、session 跳转和 HumanGate 决策。现有入口是单一当前 Run 的只读下钻，
  没有 execution segment、Agent Turn/subagent、历史 Run 列表或统一子事件投影；现有测试钉住入口
  位置、session 回调和 workflow-only 条件。

保留行为、扩展文件和针对性测试登记在 Scope `G-UJ`（原 G-TB；2026-12-02 合回 main 时 main 已占用 G-TB，按先例分支侧改号，历史提交信息保持原文；Task 11 起改用 G-UC），见 `docs/upstream-customizations.yaml`。
Task 0 只改计划和登记表；既有 Task 1→7 已按历史提交推进，新增闭环任务必须按 Task 8→11 的依赖顺序执行，不能以 Task 7 局部验收替代完整 A–D。

验收：计划写清保留的现有行为、需要扩展的文件、Scope 组和针对性测试，且
`go run ./scripts/check-upstream` 通过。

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

进入实现前需要确认实现直接复用 `router_save_workflow` 的现有作用域、发布提案和用户确认行为，不改变手工编辑 Workflow 的既有行为。

## 产品决定补充：动态 Workflow 沿用普通 Workflow 保存逻辑

动态 Workflow 成功后不新增特殊保存确认路径，直接复用普通 Workflow 现有的 `router_save_workflow`、作用域、发布提案、编辑和版本行为：

- 项目级新条目沿用现有项目 Workflow 行为。
- 全局条目和修改已有条目沿用现有发布提案与确认行为。
- 动态 Workflow 只在成功 Run 后允许进入保存动作，失败、取消和未完成 Run 不进入保存动作。
- 不改变手工创建、编辑和发布普通 Workflow 的既有行为。

## Task 8：真实 Step 来源与确定性重建

在 `router_events` 唯一账本上补齐 HumanGate 决定、Reply、Tool 与 File Step：

- HumanGate 决定必须与 `workflow_node_runs`、`workflow_runs` 和 `workflow_run_events` 在同一 `TaskStore` 事务提交；重复同一决定不新增 Step，竞争或相反决定不留下孤立事件。
- Reply 使用权威节点回答/Agent 回复身份；Tool 使用权威 `ToolCall.CallID`；File 使用权威 affected-path/artifact 证据，不从时间戳、展示文案或常量 block step 推导身份。
- retry/continue 保留失败 Step，并以新 attempt/Turn 关联后续执行；重启后只从 `router_events` 可重建相同 Run → Agent Turn → Step。
- 补阶段 A 的端到端 exactly-once 测试：同一 checkpoint/runtime event 重放不能重复启动 Agent 或 Workflow。

失败测试：审批事务回滚、重复决定、Reply/Tool/File 身份与顺序、重启重建、retry/continue 关联、checkpoint 重放只启动一次。

## Task 9：节点 profile 冻结与 Connector 能力回退

沿用 `WorkflowDefinition.AgentProfileFor` 和现有 Agent 配置入口，不新增能力管理 UI：

- 节点开始前按任务契约检查取消、流式输出、MCP、会话恢复、附件和无人值守能力。
- 首选 Connector 不兼容时确定性选择兼容组合；无兼容组合时 fail closed，不静默降级。
- claim/start 时把实际 agent/harness/model/Connector 与能力依据冻结到 NodeRun 和轨迹；已启动节点不可改，未启动节点保持既有可编辑语义。

失败测试：首选兼容、兼容回退、无兼容项、重试保持冻结、不同节点使用不同固定组合、轨迹显示实际选择。

## Task 10：Team 运行时角色与权限

Team 只作为动态 Workflow Run 的协作语义，不新建 Team 编排器、数据模型或 mailbox：

- Leader 是 Router：唯一可生成/修改未启动计划、选择 Connector、聚合报告和推进 Run。
- Teammate 是 Agent 节点：只执行分配节点并报告结果/产物，不得修改计划、创建 Teammate 或递归委派。
- 复用现有工作区、审批和节点执行权限；越权操作 fail closed 并进入可诊断轨迹。
- 多节点报告按 DAG 汇总，节点失败按现有失败续跑语义传播，不建立第二套协调状态。

失败测试：Leader/Teammate 职责、计划修改权限、递归委派拒绝、产物汇总、失败传播与续跑。

## Task 11：成功 Run 参数化保存与 A–D 总验收

复用现有 `router_save_workflow`、WorkflowStore、编辑器、发布提案与版本机制：

- 只有成功动态 Run 可进入保存；失败、取消、未完成 Run 永不自动保存。
- 保存普通 Workflow 时参数化 paths、branch、files、environment 和 inputs，并保留来源 Run、节点实际执行组合、artifact refs 与权限要求。
- 保存后继续使用普通 Workflow 的编辑/发布/版本语义；不建立动态 Workflow 专用版本系统。
- 已提交的定时任务只跑 cron + 已发布 Workflow 固定版本；旧 Agent/Prompt 任务只做可见/可维护/不可运行验收，不迁移、不重复实现。
- 更新计划历史与 Scope 登记，运行所有定向测试和串行全量 Go/前端门禁，最后由 fresh reviewer 核对事件、Run、Workflow、任务卡、Scope、测试、计划历史与工作区。

失败测试：参数提取与重绑定、来源/artifact/权限保存、成功门、失败/取消/未完成拒绝、普通编辑发布兼容、固定版本调度与旧格式回归。

## 执行编排：Native 前置阶段 + Subagent-driven 第二阶段

### 阶段 A：执行已批准的 Router 消息计划

使用 Native。该计划的 Task 0–4 共享 Router 接口、检查点状态、summary/progress 语义和去重实现，拆给多个实现代理会重复读取和修改同一组接口。主线按计划顺序完成每个任务，任务之间独立提交，完成后运行该计划规定的测试和门禁。

完成条件：

- 原计划 5 个任务全部完成并逐任务提交。
- Task 0 的 Scope 登记和 `check-upstream` 通过。
- Router 相关 Go 测试和计划指定的前端测试通过。
- 独立 fresh reviewer 检查整个阶段的 diff。

### 阶段 B：执行本计划的动态 Workflow 与轨迹

使用 `subagent-driven-development`。每个任务由一个 fresh implementer 完成，随后由独立 task reviewer 做规格和代码质量复核。实现代理不再派生代理，reviewer 不替代实现代理。每个任务完成后才进入下一个任务。

任务顺序和代理边界：

| 顺序 | 任务 | 代理方式 | 依赖 | 允许修改的主要范围 |
|---|---|---|---|---|
| 0 | 范围与现有能力对账 | 主线预检 | 阶段 A | 计划、Scope、ledger、只读审计 |
| 1 | `router_events` 事件信封 | fresh implementer + reviewer | Task 0 | event types、store、迁移、兼容测试 |
| 2 | Run / Agent Turn 投影 | fresh implementer + reviewer | Task 1 | projection、聚合查询、轨迹 API、Go 测试 |
| 3 | 动态 Workflow 生成与执行边界 | fresh implementer + reviewer | Task 2 | Router 动态 graph、节点选择、冻结和兼容选择 |
| 4 | 任务卡与轨迹展示 | fresh implementer + reviewer | Task 2、可与 Task 3 设计并行但实现顺序串行 | TaskCardRows、TaskInspectEntries、RunViewEntry、RunTimeline、前端测试 |
| 5 | 失败节点继续 | fresh implementer + reviewer | Task 3、4 | continuation API、任务卡按钮、幂等和权限测试 |
| 6 | 成功动态 Workflow 保存 | fresh implementer + reviewer | Task 3、5 | 参数化、router_save_workflow 复用、现有发布行为测试 |
| 7 | 调度底座与回归门禁 | 主线 + fresh final reviewer | Task 6 | 固定版本调度回归、旧格式兼容、upstream 登记 |
| 8 | 真实 Step 来源与重建 | fresh implementer + reviewer | Task 1、2、5 | gate decision/reply/tool/file producers、事务写入、重建与 exactly-once 测试 |
| 9 | profile 冻结与能力回退 | fresh implementer + reviewer | Task 3、8 | capability profile、Connector fallback、NodeRun 冻结与轨迹测试 |
| 10 | Team 运行时权限 | fresh implementer + reviewer | Task 8、9 | Leader/Teammate contract、权限拒绝、汇总与失败传播 |
| 11 | 参数化保存与总验收 | 主线 + fresh final reviewer | Task 6–10 | 参数化/来源/权限验收、串行全量门禁、计划历史与工作区核对 |

实现代理的统一要求：

- 只读取它收到的 task brief、绑定设计文档和必要的代码路径。
- 不修改其他任务的文件边界，不自行派生子代理或 reviewer。
- 先写失败测试，再实现，再运行计划指定命令。
- 一个任务可以产生多个逻辑提交，但必须在报告中列出提交、测试和未决问题。
- 不执行部署、推送、合并、服务重启或修改主分支。

控制器的每个任务循环：

1. 记录任务 BASE commit。
2. 生成该任务 brief 文件。
3. 派发一个 fresh implementer。
4. 读取 implementer report，生成 review package。
5. 派发 task reviewer。
6. 若规格或质量不通过，按 fix-loop 让原 implementer 修复并重新 review。
7. review clean 后写入 SDD ledger，再进入下一个任务。

### 阶段 B 的合并规则

- 不并行运行实现代理，避免共享 worktree 和 Router 接口发生冲突。
- Task 3 和 Task 4 虽然代码域部分独立，仍按 Task 3 先、Task 4 后执行，保证前端绑定到已稳定的轨迹 API。
- Task 5 不得提前实现临时续跑逻辑，必须复用 Task 3 的节点冻结和 Task 1/2 的事件关联。
- Task 6 不得创建新的 Workflow 保存协议，必须复用现有 `router_save_workflow`。
- Task 7 只验证已提交的调度底座，不重做 cron/固定版本/旧格式语义；完整全量门禁延后到 Task 11。
- Task 8 先冻结真实 Step 来源与事务边界，Task 9–10 不得并行修改共享运行时接口。
- Task 9 完成实际执行组合与能力回退后，Task 10 才能在该组合上定义 Leader/Teammate 权限。
- Task 11 复用 Task 6 保存路径和 Task 7 调度底座，只补参数化与总验收，不建立新保存/版本/调度协议。

### 评审层级

- 每个实现任务一次 task reviewer，检查规格符合性和代码质量。
- 阶段 B 全部任务完成后一次 fresh final reviewer，检查跨任务事件、Run、Workflow 和前端契约。
- 全量门禁通过后再决定是否进入 `worktree-finish`，本计划本身不包含 merge、push 或部署。