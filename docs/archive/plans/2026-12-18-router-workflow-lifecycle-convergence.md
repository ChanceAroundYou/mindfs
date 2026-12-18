# Router / Workflow 生命周期职责收敛

> Scope IDs: G-WTO（claimed 2026-12-18T10:09Z）

> 状态：Completed（2026-12-18，本地提交，未 push / 未部署）

## 目标

针对 pc-wsl 上两个项目近期 task 暴露的 Router 控制、节点重试、会话续跑、完成验证和 worktree 收尾失配，先还原实际写入链与状态所有权，再在现有事件账本、workflow driver、恢复、completion verifier 和 finish 流程上消除已证实的重复决策与重复副作用。

本计划的目标是同一条事实只有一个权威写入者、各读侧使用一致的派生规则；保留 workflow 的合法并行节点、任务级 Router 回合和受保护授权语义。

## 既有实现与证据

- [看板节点状态、执行档与 Router 会话执行契约收敛](../archive/plans/2026-12-18-kanban-node-state-and-exec-profile.md) 记录 G-WTN 的 NodeRun 优先状态派生、参数校验、会话选择和会话引用清理。
- [Router 自主任务管理计划](../archive/plans/2026-12-10-router-autonomous-task-management.md) 已规定复用 coordinate/event lifecycle、恢复后先 reconcile、unknown 副作用不重放、监督预算与业务 ask 分开。本计划将这些约束作为现有设计输入。
- [关键架构约束](../architecture.md) 与 [多节点控制面边界](../multi-node-control-plane.md) 规定单读派发、控制面归属及 worker 数据面边界，本文不重定义这些规则。

## 现场证据与范围

2026-12-18 对 pc-wsl 的只读核查发现：

- 只有一个 MindFS systemd 主进程；“多个 daemon 同时写同一实例”没有证据。
- #134、#135 的用户要求指定节点会话续跑，但 Router 工具、动作与执行器之间会话选择契约不完整。retry 可创建新 attempt，用户要求的继续语义无法可靠到达执行器。
- #47 的节点模型 `gpt-6.1-terra` 与 Claude manifest 不兼容，模型值曾被写入后才在执行期失败。其历史收尾还多次遇到 `agent required` 和缺少完成标记。
- #59 删除关联会话后仅能看到任务解绑错误，历史代码按主会话反查，workflow Run / NodeRun 的 session 引用可能残留；同一任务还出现 `task already migrated to workflow run` 与 worktree 合并前置条件失败。
- #136、#137 随后均收敛到 success；#138 检查时仍运行。此类瞬时 waiting_user / running 观察必须按当前事件和任务状态复核，不能作为长期故障结论。
- 已有近期代码分别实现 NodeRun 优先读侧、Router event 生命周期账本、workflow per-task single-flight、启动恢复、任务健康巡检、supervision 重试预算、completion evidence gate、worktree finish 幂等路径。计划先判定这些路径的边界和重叠，再决定是否需要改造。

## 状态与写入边界

实现前维护下表，并用调用点、事务和事件证明每个格子的结论。不要把不同生命周期事实压成一个 task status。

| 事实 | 权威记录 | 读侧/派生 | 需核对的写入入口 |
|---|---|---|---|
| 用户目标、审批与任务终态 | task、activities、approval/gate | 工作台 task 卡、Router brief | user activity、Router action、gate/approval API、complete/cancel/pause |
| 一轮计划和图版本 | workflow_runs graph/revision 与 workflow events | Router brief、Run timeline | start/patch/edit/resume/recovery |
| 节点一次尝试及执行结果 | workflow_node_runs 与 workflow events | brief node card、Run graph UI、completion evidence | driver claim/start/finish、retry/answer/cancel/restore、recovery |
| Router 决策及副作用游标 | router events、decision/action 记录 | Router transcript、event health | user turn、settled/heartbeat/reconcile、lease reclaim |
| 会话资源绑定 | session manager + task/run/node/activity 引用 | session list、node card、replying probes | create/retry/answer/send/repoint/delete |
| completion / worktree 收尾 | completion evidence 与 finish 状态记录 | task result、attention、worktree status | completion verifier、finish turn、mechanical teardown |

Task status、Run status、NodeRun status、session 是否活跃、approval 是否等待、worktree 是否可清理分别表达不同事实。`running` 不推导为 session live；`replying=false` 不推导为进程死亡；attempt 失败不证明外部副作用没有发生。

## 固定设计约束

1. 先复用现有 coordinate/event lifecycle、workflow driver、recovery、completion verifier 和 worktree finish 接口。只有 Stage 0 的调用图证明现有持久记录无法表达某项事实时，才增加新实体或队列。
2. 同一 task 的 workflow driver 单飞，不限制同一 Run 中不同节点合法并行。
3. NodeRun 行记录实际 attempt。`node_states_json`、task status、attention 和 UI 卡片作为投影时要给出明确派生规则，不能反向覆盖更强的执行事实。
4. 在一个 SQLite 事务内可原子提交的数据库变更使用现有事务、CAS 和稳定 effect ID。agent session、git、worktree 文件操作无法与 SQLite 原子提交，必须记录意图与结果并可 reconcile，不能宣称由一个数据库事务包住。
5. 未知副作用保持 unknown。只在证据证明上次动作未开始或可幂等重放，且任务授权仍允许时重试。超时、事件重复、预算耗尽和用户继续留言都不自动证明可安全重试。
6. Router 是不可信执行决策输入。会话归属、模型/agent 兼容、节点当前状态、审批绑定和任务终态由服务端重新校验。
7. task、Run、NodeRun、sessions 和本地 workflow 草稿是节点数据面。主控发布 workflow 仍是控制面唯一真值；本计划不新增跨节点共享 SQLite 或跨节点原子事务。
8. 用户输入中的任意自然语言不能被本计划假设成已机器解析的权限规则。先审计现有 gate、approval、workflow choice 与 task 输入的强制边界，再提出有限结构化约束和更新规则供实现。
9. 禁止仅以文本相似度合并待办，禁止把普通 question、human_gate 与受保护 approval 合并成同一种授权。

## 执行阶段

### Stage 0 — 只读写入图与故障回放

- 为 task / Run / NodeRun / Router event / session / completion / finish 标出生产写入函数、事务边界、稳定 ID、重放行为、并发 claim、进程重启恢复与所有读侧投影。
- 追踪 `router_retry_node`、`answer_waiting_node`、`send_to_node` 从工具 schema 到 action、apply、NodeRun、adapter 和 session manager 的完整调用链。
- 追踪 `finish_auto_queued`、finish turn、completion verifier、task complete 与 worktree teardown 的完整先后顺序和失败补偿。
- 对 #47、#59、#134、#135 的事件 / decision / NodeRun / session transcript / worktree 记录做只读回放。对历史 #56、#113 等 `agent required` 和 `startup_ambiguous_side_effect` 只作为分类样本，复核最新证据后再定性。
- 输出逐入口矩阵、时序图、重复写入候选及证据链接。仅有重复读或多个专责组件不判为重复控制器。

验收条件是每项高严重度发现至少由一条权威事件或写入路径支持，并写清复现条件、状态权威、实际副作用、修复归属和未知项。`one daemon` 只排除多 daemon 抢同一实例的假设，不证明同一进程内部没有重复动作。

### Stage 1 — 收敛已证实的重复决策与副作用

- 把每个动作的幂等键、数据库提交点、外部副作用点、事件游标推进点和重启补偿规则列为契约。
- 对同一 task/Run 重复 trigger 验证 single-flight 与持久 event claim 是否互补；如存在缺口，在现有账本或 NodeRun 状态上补 CAS/effect ID，不再旁建一套队列。
- 对 `task already migrated to workflow run` 追出可达旧入口与迁移后状态；若旧入口仍被正常路由调用，建立单一兼容跳转并返回既有 Run 结果，否则删除已证实不可达的 writer。保留历史数据读取。
- 对 `agent required` 沿真实执行配置追根因，区分调用时缺 agent、默认 agent 丢失和 completion/finish runner 未装配。启动前验证所需 capability，失败时产生一个明确终态/可恢复事件，不启动空转 session。
- 修复 completion 与 finish 失败后的恢复链，使已完成证据不重复结算，缺证据时只调用已有可执行验证/补做入口；不另造 CompletionJob / FinishJob，除非 Stage 0 证明当前持久状态不能恢复。

每个修复必须有真实入口回归测试，覆盖 duplicate delivery、并发 trigger、进程恢复、外部副作用结果不明和已有历史行。不得仅测 helper 函数。

### Stage 2 — 收敛权限与执行能力契约

- 保持 session `new` / `continue` / 历史 session 选择在 tool schema、action、apply、NodeRun、adapter 中语义一致；执行器使用的 session 必须等于回执所报告的 session。
- retry、answer、send、interrupt 的状态前置条件必须基于最新 NodeRun + live session probe，清楚区分“投递现有回合”和“创建新 attempt”。
- 模型改档、workflow edit、agent 选择都通过同一执行器能力校验。优先使用 NodeRun 冻结的 executor profile；未冻结时按 Run graph/default 解析。
- 核实 gate / approval / ask 的权限来源、批准者、目标 task/action 绑定、过期或撤销行为及服务端校验。不把 Router 的说明文字作为授权证明。
- 如果需要新的 task-level policy 字段，先定义有限 schema、创建/更新时的用户来源记录、允许更新它的动作、旧任务缺省值和拒绝记录，再实施代码；不声称可以可靠解析任意历史自然语言权限。
- Router 的动作权限按动作声明，而不是按回合类型或自然语言说明临时拼接。当前任务内、可逆且状态可核对的管理动作允许巡检回合自主执行；`deliver_to_active_run` 与 `answer_waiting_node` 继续要求真实用户留言作为正文与关联来源。事件只能使用事件绑定的 Run，不能借用任务最新 Run。
- 不可逆清理和高风险写入只允许 Router 创建带有动作、任务、目标与参数绑定的审批请求；批准后的执行由审批账本唯一执行器完成。没有匹配批准执行器的动作 fail-closed，不能把 `confirm:true` 当成人工授权。
- 2026-12-12 已有产品裁定撤销了 workflow 发布审批，项目级与全局发布当前都直接固化；这项决定不在本轮重开。若要把全局发布纳入审批，须单独取得产品裁决并定义批准后的唯一执行路径。

验收条件包括跨 harness 错误在写入期被拒，指定历史会话实际被 adapter 使用，越权动作无法经普通 message 或 Router 自述绕过，真实 approval 仍必须由绑定审批入口处理。

### 本轮已实施的权限收敛

- `router_action_authority.go` 是动作级权限表；执行层、工具校验和巡检回合的门禁共享它，未知动作默认拒绝。
- 事件入口只接受有真实任务事实或该事件绑定 Run 的巡检事件；事件 brief 单独挂 `event_run`，管理工具按本回合目标 Run 工作，不能串到最新 Run。
- `session_maintenance` 与 `finish_worktree` 的不可逆分支走审批交接。Router 不直接执行这些动作；前置版本只有 `session.delete` 具备批准执行器，本轮已在下方补齐其余分支。
- 审批账本以 `decision_id` 去重，重复应用同一 Router 决策不会生成第二张待批准卡。

### 本轮只读回放与写入边界结论

- 任务运行在任务所属节点的数据面 SQLite，Router 与审批账本在同一账户下各自持久化；跨节点动作没有共享事务，必须由审批记录固化目标节点、任务、root 和参数后由唯一执行器调用现有 HTTP 入口。
- 任务、Run、NodeRun 分别由 `tasks`、`workflow_runs`、`workflow_node_runs` 表达；`node_states_json`、任务卡和 Router brief 是派生投影，不能反向覆盖 NodeRun 事实。
- `workflowDrive` 的 per-task single-flight 与 `router_events` 的持久 claim 互补；`finish_worktree` 由 `taskFinish` 与 FinishPlan 幂等状态机保护，completion verifier 只结算已完成证据。
- 本机只读回放确认 #47、#56、#59 的旧 Run/NodeRun 结果和会话键仍在，历史记录不需要迁移；#134、#135 没有 workflow Run/NodeRun，也没有 `task_execution_engines` 行，属于未迁移的历史任务。历史 `agent required` 只作为分类样本，不能从文本反推长期故障。
- 同一任务进入 `success` 后，另一条 `complete_task` 决策在原实现中仍会重新求值并写新的 `completion-evidence:<decision>` 行，随后才被任务终态状态机挡住；`74340f17` 在完成应用入口按任务终态 + 已有 completed 记录短路，并覆盖真实 `turn_settled`/`run_settled` 双决策现场。

#### 逐入口写入矩阵

| 事实/入口 | 权威写入与事务边界 | 稳定身份/幂等 | 重放与并发证据 | 重启恢复与读侧 |
|---|---|---|---|---|
| 用户目标、创建 task | `TaskStore.CreateTask` 在一个事务内写 `tasks` + `task_events` | `task_id`、`event.id` | 用户 activity 是来源；重复消息由 activity/turn 链路去重 | task detail、task list、Router brief 都从 `tasks`/activity 投影；进程重启不重放已落库创建 |
| task 状态迁移 | `Service.setTaskStatus` / `finishWorkflowRunByOperator` 写 `tasks` 与 `task_events` | task ID + 终态守卫 | 终态任务直接返回现状；`finishWorkflowRunByOperator` 先挡终态；调用 `UpdateTaskStatus` 只改 status/摘要/归档字段 | task card 与 task list 读 task 行；不使用 NodeRun 反推终态 |
| 用户请求一轮 Run | `ActivityService` + `Service.PrepareNewUserTurn`，随后 `CreateWorkflowRunAndSetEngine` | activity/run ID；任务级活动执行守卫 | `PrepareNewUserTurn` 挡终态、暂停、活动回合、waiting approval；`CreateWorkflowRunAndSetEngine` 对同一 task 的活动绑定返回 `ErrTaskAlreadyWorkflow` | `workflow_runs` / `tasks` 同库；启动恢复只 reconcile，不自动重放 prompt |
| Run 推进 driver | `WakeWorkflowRun` 的 per-task `workflowDrive` 单飞；driver 读最新 Run | `root+task` key 与 Run revision | 同一任务只允许一个推进 driver；不同 DAG 节点可并行；Run 终态/取消会落 DB 后再停止驱动 | `RecoverOnStartupForRoot` 与 `workflowDrive` 重新读库；不复制 goroutine 状态 |
| NodeRun 一次尝试 | `ClaimWorkflowNodeRun` CAS → `BeginWorkflowNodeRun` 的事务写 NodeRun + `node_started` 事件；终止结果由 `transitionWorkflowNodeRun` 写行与事件 | `node_run_id`、`(run,node,attempt,loop_path,iteration)`；NodeRun CAS | 同一行只能从 queued 领取一次；running/finished 行不可重派；失败后新操作创建新 attempt | `RecoverOnStartupForRoot` 对 running/unknown 节点按 session probe 决定 unknown/resume；UI/Router brief/completion gate 均以 NodeRun 行优先 |
| NodeRun 会话绑定 | `BindWorkflowNodeSession` 事务写 `session_key` + `node_session_bound` 事件 | NodeRun ID；只有 running 行可绑定 | 绑定前会话创建失败不会把节点写成 running；绑定后执行器必须使用同一 key | 重启时由 NodeRun 的 `session_key` + session probe 恢复；不按当前最新 Run 猜会话 |
| Router 决策/事件消费 | `router_decisions` 与 `router_events` 由 TaskStore/RouterStore 持久化；事件 claim 记 claim 时间 | decision ID、event ID、`instance_key`、effect/action ID；`decision_id` 审批去重 | `ClaimRouterEvent` 租约 + 过期 reclaim 管跨进程重放；同 decision 重复 apply 不产生第二个外部动作；不是按自然语言文本去重 | Router transcript、event health、router brief 读同一事件账本；服务重启后 pending 可 reclaim，claimed 过期可 reclaim，unknown side effect 不自动重放 |
| retry/answer/send/interrupt | `RouterAction` 经 activity apply 到 NodeRun 状态/事件或 session adapter | action/activity ID 与目标 NodeRun/round | retry 只从允许的失败/unknown 节点创建新 attempt；answer/send 绑定最新 NodeRun 与 live session；未满足前置条件 fail-closed | 回执报告 `session_key`/attempt；恢复只读 NodeRun 与 session probe，不能从旧 task status 推断 |
| completion 判定 | `EvaluateCompletion` 写报告；`commitCompletion`/`blockCompletion` 写 `task_completion`、`task_events`/attention；verifier 只在异步复核时写 verifying/blocked | `decision_id`、completion evidence `completion-evidence:<decision>`、blocked event `instance_key` | 同一 decision 重放短路；`74340f17` 再按终态 + completed 防跨决策重结算；证据不足只写 blocked/补做事件，不改任务成功 | `reconcileVerifyingCompletions` 启动收口 verifying；`SweepStaleCompletionVerifications` 定期收口，只调用已有验证/补做入口 |
| worktree finish / teardown | `taskFinish` 状态机 + `RecordFinishOutcome` 写 `finish_*` 事件；`FinishTaskWorktree` 以 worktree 归属与 git 状态为前置 | task ID、finish state/token；`finish_auto_queued` 事件 | `PlanFinishWorktree` 判定可机械推进；`Finishing` 防止并行；终态任务仍可记录成功事件；重复清理空 worktree 只结算不再次拆目录 | 启动/回合结算走 `ResumeBlockedWorktreeFinish`；失败有 `finish_turn_failed` / `finish_teardown_failed`，超过 `finishRetryLimit` 停手留手工入口 |
| 跨节点审批动作 | `ApprovalStore.Create` 持久化 pending；浏览器 `Decide` 只写批准决定；`ExecuteApproved` 以 `approved → executing` CAS 后再调用目标 HTTP | approval ID、`decision_id`、动作 payload/precondition、目标节点 | 同一 approval 的进程内 `execSet` + SQLite 状态 CAS 防止并发；目标外部副作用不在 SQLite 事务内，故成功后写终态失败也不能宣称回滚 | 审批装配时 `RecoverInterruptedExecutions` 将遗留 executing 落 `failed` + “外部结果未知”；`Get/List/Wait` 读同一状态，绝不自动重放 |

#### 重复写入候选与判定

1. `node_states_json`、task status、Router brief、task card、completion gate 都从 NodeRun/任务行派生；核验为多读侧投影，不构成第二写入者。
2. `workflowDrive` 单飞与 `router_events` claim 负责不同层次：前者串行化同任务推进，后者负责持久事件租约和重放；保留两者。
3. `finish_worktree` 的 HTTP 手动入口与自动 finish turn 都会改 worktree，但共享 `FinishPlan`/taskFinish 幂等状态机；保留为同一生命周期的不同触发入口，不新增队列。
4. 真正的重复副作用是跨 `decision_id` 的 `complete_task`：已在 `74340f17` 以任务终态 + completed 记录短路；同一 decision 的重复仍由 evidence ID 和 blocked instance key 幂等。
5. 审批执行器曾只有 `approved` 守卫，外部动作成功后崩溃会留下 `approved` 并允许再次执行；现以持久化 `executing` claim + 启动收口修复，结果未知明确落 `failed`，不自动重放。

#### 入口追踪摘要（工具 → 动作 → 执行器）

- `router_retry_node`：Router tool schema → `RouterAction{RouterActionRetryNode}` → `ActivityService.applyRouteRetryNode` → `TaskStore` 校验顶层 NodeRun 可重试状态并创建新 attempt/事件 → `WorkflowNodeRunner.EnsureWorkflowNodeSession`/`RunWorkflowNode`；connector/capability 解析失败在领取运行前落 `fail` NodeRun + `node_failed` 事件（`5e5348ae`），不创建空会话，随后仍可由 Router 重试。
- `answer_waiting_node`：工具 schema → `RouterActionAnswerWaitingNode` → question/gate 入口校验真实用户来源与绑定 NodeRun → session continuation → 结果回执保留实际 session key；事件回合的 brief 即使只有 `event_run`，模型显式给出的 `node_id` 也保留到 action（`358fe229`），普通 Router 文案不能代替用户授权。
- `send_to_node`：工具 schema → `RouterActionSendToNode` → 解析目标活动 Run/NodeRun → session adapter 投递到现有会话；`event_run` 绑定决定目标，绝不回落到任务最新 Run。
- `complete_task`：工具 schema → `RouterActionCompleteTask` → `Service.applyCompleteTask` → 证据求值 → `commitCompletion`/`blockCompletion`/verifier；真实入口测试覆盖跨决策重复、证据不足和恢复。

#### 时序与失败补偿

用户留言/事件驱动：`router event claim → Router decision → action apply → NodeRun claim/start → session bind → adapter turn → NodeRun terminal + event → Router event/decision settle`。进程在 SQLite 提交前崩溃，恢复按事件 claim/NodeRun 读回；在外部 turn 成功后崩溃，session/NodeRun unknown 由启动 probe 区分，绝不自动重放未知副作用。

收尾链：`complete_task → EvaluateCompletion → commitCompletion → finishWorkflowRunByOperator/task status success → acceptance met → completion record`；若证据不足，进入 `blockCompletion → completion_blocked event/attention → repair budget`，证据可通过已有 retry/answer 入口补做，不创建新 Job。worktree 收尾独立由 `finish_auto_queued`/finish turn → `FinishPlan` → `FinishTaskWorktree` → `RecordFinishOutcome`，失败事件可由 `ResumeBlockedWorktreeFinish` 在后续回合补做，超过预算停手交给手工入口。

### 本轮补齐的审批执行闭环

- 受保护动作统一映射为明确的审批种类：`session.maintenance.purge_empty`、`session.maintenance.rescue`、`session.maintenance.restore`、`task.worktree.teardown`。
- 审批账本执行器补齐以上四个分支，分别调用会话维护与 worktree finish 的现有 HTTP 入口；同一张审批卡通过进程内领取去重，不能并发执行两次。
- Router 创建审批卡时写入本机执行节点，并保留任务、root、动作参数；批准后由审批账本唯一执行器按记录转发，Router 不直接执行。
- `router_session_maintenance` 的工具校验与 schema 对齐，完整接受 `rescue`、`restore`、`purge_empty` 及其确认要求。
- 审批执行现在先原子领取 `executing`；进程在外部动作期间崩溃时，审批账本装配的 `RecoverInterruptedExecutions` 会把遗留行收口为 `failed` 并记录“外部结果未知”，重启后不会再次调用目标。

### Stage 1 / Stage 3 复核结论

- `task already migrated to workflow run`：`ErrTaskAlreadyWorkflow` 只在显式迁移/再次创建活动 Run 入口出现；普通用户留言先走 `PrepareNewUserTurn`，统一返回任务活动/终态语义，因此没有可达的旧普通消息路径需要新兼容队列。保留 `ErrTaskAlreadyWorkflow` 作为显式迁移的幂等拒绝和历史读取兼容，不删除 writer。
- `agent required`：普通内置图和 Router workflow 草稿在写入/发布时补齐默认 agent；冻结行没有点名 agent 时保留图上选定的档（`36fe5814`），不把历史空值回写成 `agent required`；节点执行前的 `ResolveWorkflowNodeConnector` 解析 capability/model，解析失败持久化为 `fail/node_failed`（`5e5348ae`），`validateWorkflowNodeModel` fail-closed，空 agent 不再被解释为可启动 session。历史文本只作分类证据，不作为重新推定当前故障的依据。
- completion/finish 恢复：`SweepStaleCompletionVerifications`、`RecoverOnStartupForRoot`、`ResumeBlockedWorktreeFinish` 已有独立测试覆盖，verifying 超时会落 blocked，finish pending 在空 worktree/机械可做时可续跑，失败计数和手工入口保留。
- Stage 3 删除评估：未发现无引用且不影响历史读取的已证实死 writer；因此本轮不删除 schema、历史 NodeRun/Router decision 或 legacy 读取，保留已证明不可达的旧写入分支并在未来有引用证据时再切。

### Stage 3 — 去除已证明无用的旧路径

- 每个删除项需有引用扫描、运行路径证据、旧数据兼容说明和独立测试。
- 迁移前确认备份、schema version、回滚/向前修复步骤。历史 NodeRun、Router decision、活动、会话转录可读性必须保留。
- 不双写新旧状态。读侧影子比对只读且有结束条件。切换一个 writer 后先重放现场，再删确认不可达的旧 writer。
- 一次只切一个生命周期边界。完成一个边界后更新计划状态和登记，再进入下一个边界。

## 全局验收

- 任意 task/revision 下同时最多一个推进该 Run 的 workflow driver；不同节点按 graph 并行度合法并行。
- 同一 Router effect ID、activity ID、NodeRun identity 重放不会生成第二个外部动作或第二条 attempt。
- 数据库提交前崩溃、外部调用成功后崩溃、结果未知、服务重启、relay 中断、lease 到期均有明确定义的下一步。
- UI、Router brief、task list 和 completion gate 对同一 NodeRun 事实给出一致结论，并保留各自不同的状态维度。
- retry/session/model/worktree/approval 实际执行结果与 Router 用户回执一致。
- 旧任务、legacy engine、历史 workflow schema 和已删除会话均有明确兼容行为。
- 门禁至少覆盖 `go test ./server/internal/kanban -count=1`、`go test ./server/internal/api ./internal/dispatch`、`make check-upstream`。若改前端状态投影，再增加 `npx tsc --noEmit` 与相关 vitest。
- 验收报告注明实际分支基点、路径、测试命令和结果、未验证的现场、迁移状态。仅本地提交，不在本计划授权 push、deploy、数据库迁移或服务重启。

## 本轮验收记录

- **工作树与分支**：`/home/xiaokubao/projects/worktrees/mindfs/router-session-authority`，分支 `fix/router-session-authority`，沿用既有 worktree；本轮基线 HEAD 为 `74340f17`，代码收口提交包括 `e003d3c8`、`358fe229`、`5e5348ae`、`1b5e2751`、`fcd2b8a8`、`36fe5814`。
- **本轮覆盖的消费者与数据**：pc-wsl 任务库和审批库均只读回放，未打开写模式、未重启服务、未迁移真实数据库；覆盖任务状态/Run/NodeRun/Router event/session/completion/finish 的写入与恢复边界。
- **单元与入口验证**：
  - `go test ./server/internal/kanban -count=1` — PASS，覆盖完成跨决策不重结算、证据门、completion/finish 恢复、NodeRun claim/recovery 与权限动作。
  - `go test ./server/internal/kanban -run 'TestRouterAnswerWaitingNode' -count=1` — PASS，覆盖事件回合显式 `node_id` 的目标消歧。
  - `go test ./server/internal/kanban -run 'TestWorkflowNodeAttemptCapabilityFailurePersistsTerminalNodeRun|TestWorkflowAdvanceCapabilityFailurePersistsNodeAndStopsWithoutSession' -count=1` — PASS，覆盖能力失败无 session、无 `node_started`、重启不重派。
  - `go test ./server/internal/kanban -run 'TestWorkflowCommentDeliversToTheSessionTheReceiptReports|TestTaskIDForSession|TestClearSessionRefs' -count=1` — PASS，覆盖留言回执 session 与实际投递一致、Router 会话反查和删除清理（`1b5e2751`、`fcd2b8a8`）。
  - `go test ./server/internal/agentgw -count=1 -race` — PASS，覆盖审批 CAS、领取执行中、启动恢复、并发执行不重放与目标调用。
  - `go test ./server/internal/api ./server/internal/dispatch -count=1` — PASS，覆盖审批 HTTP 入口、`approval_execution_unknown` 409 与会话/模型校验。
  - `go test ./server/app -count=1` — PASS，覆盖审批账本装配、恢复调用与 Router wiring。
  - `web/node_modules/.bin/vitest run tests/action-approval-card.test.mjs` — PASS（6 tests），覆盖 `executing` 不可再点与 executing 状态投影。
  - `web/node_modules/.bin/tsc --noEmit -p web/tsconfig.json` — PASS。
  - `go run ./scripts/scope-id check` — PASS，640 组唯一且计划引用均已登记。
- **提交后 final gate**：`make check-upstream` — PASS，3851 个 delta 文件由 640 组完整覆盖；`go run ./scripts/scope-id check` — PASS。
- **已观察的非本计划竞态**：`go test ./server/internal/api -race` 仍出现既有旁支 `session_turn_identity_persist.go` 与测试读取的 data race；非竞态 package 门禁通过，该项不归本计划生命周期路径，未在本计划中修改。
- **未验证现场**：未对真实 pc-wsl 运行实例执行部署、重启或数据库写迁移；#136/#137/#138 的瞬时状态只能作为样本，不能替代实时运行观测。
- **迁移状态**：#47/#56/#59 的历史 Run/NodeRun/session 数据保持可读且无需迁移；#134/#135 仍为未迁移历史任务；审批库的 `decision_id` 迁移继续由 store 打开时惰性执行。

## 修复轮补记（2026-12-18 晚）

上方验收记录写完之后又做了一轮修复，提交在其后：

- `bcc2558f` 点名答复不再被别条 lane 的审批门禁挡掉：`resolveAnswerTarget` 的审批否决收窄到没点名时才生效（候选集只收 Agent 节点，点名目标不可能是门禁）。
- `39bf5693` Router 会话反查拆成窄/宽两入口：`TaskIDForSession` 保持「这个会话在替任务执行」的原语义，宽入口只给收尾续跑。
- `e478d87d` 完成守卫按轮判定：`task_completion` 以 `task_id` 为键、换轮不重置，光看 `status=completed` 会把上一轮记录当成本轮已收口，新一轮永远收不了尾。
- `dd141838` 会话删除清理连 Router 绑定一起认：`DetachFromSession` 原先用窄反查，只挂 Router 绑定的会话被整条跳过，`ClearSessionRefs` 里清 `router_sessions` 的语句在这条路径上执行不到 —— #59 的引用残留仍在。宽入口改名 `TaskIDForSessionOrRouter`，收尾续跑与删除清理共用。

前两条来自最终评审（新上下文，全分支），后两条来自本轮自查。定向测试每条先红后绿：`TestRouterAnswerWaitingNodeNamesTargetEvenWhileAGateWaits`、`TestTaskIDForSessionDoesNotCountRouterSessions`、`TestTaskIDForSessionOrRouterPrefersExecutionBindingOverRouter`、`TestCompletionGuardOnlyBlocksTheSameRound`、`TestDetachFromSessionClearsTheRouterBindingWhenNoExecutionSideRefers`。

- **修复轮门禁（本人实跑）**：`go test ./server/internal/kanban -count=1` PASS；`make test`（全仓 52 个包）PASS —— 首跑红 1 例 `TestCoordinatorCrashReplayCompletesWithoutModelCall`（`sql: database is closed`，既有 TempDir 清理竞态），单跑 ×3 与整仓重跑均绿；`go test ./server/internal/api ./internal/dispatch -count=1` PASS；`make check-upstream` PASS（3853 delta / 640 组）；`go run ./scripts/scope-id check` PASS。
- **订正**：上方「验证」里写的 `./server/internal/dispatch` 不存在，实际是仓库根的 `./internal/dispatch`（按原写法跑会报目录不存在）。
- **未修（裁决）**：并发重复结算的 CAS（实证的重复是顺序重放，已修）；收尾/finish-run 不查引擎绑定、`taskRunsOnWorkflow` 零调用方、哨兵文案逐字进用户可见位置（需产品决策）；`SetNodeModel` 现按图上 agent 的白名单校验，存量节点改模型可能被拒。
- **现场环境**：`server/internal/testutil/kanbantemplate.go:21` 的 `os.MkdirTemp` 不清理，每次 `go test` 泄漏约 500MB（本轮曾把根分区撑满到 100%）。已按授权清理缓存与两小时前的夹具目录，泄漏本身未修。
- `f6cc938b` 「改 workflow」的图在写入期判模型兼容性：`EditWorkflowRunGraph` 原先只跑结构性校验，与 harness 不兼容的模型能直接落库，等下一个 attempt 起来才炸（#47 那一类），而 `set_node_model` 与 `patch_run` 早就判了。这条补上 Stage 2「跨 harness 错误在写入期被拒」的缺口。
- **逐条核对现场问题后的复查**（读代码，非转述）：#59 的会话引用残留在「删除会话」路径上仍成立（已修，见 `dd141838`）；#47 的写入期拒现已覆盖全部改档入口；`ErrTaskAlreadyWorkflow` 只从显式迁移入口可达，与计划结论一致。
- **查到的三处，未修（裁决）**：`run_workflow` 带 `continue` 时，`per_node` 策略的节点不读 `Run.SessionKey`，历史会话不被 adapter 复用（代码注释写的是有意行为，与 Stage 2 验收措辞不符；改它是会话复用策略的产品决策）；跑完后的自动合并失败只落日志（`workflow_driver_loop.go:299`），用户面只看到通用「收尾清场失败」，加哨兵文案要定文案；收尾回合建 Run 时会把 `task already migrated to workflow run` 原文透出（`worktree_finish_run.go:81`）。
- 仍为仅本地提交，未 push、未部署、未迁移真实实例数据库。

## 停止条件

若只读 Stage 0 证明两条路径只是对不同状态域分别负责，则保留两者并收窄后续改动。若发现真实权限策略需要产品决策、schema migration 会删除现场数据、或部署需要触及真实数据库/服务，则把具体冲突和可选方案写回本计划对应条目，等待相应裁决后继续独立可做部分。
