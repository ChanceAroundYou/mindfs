# Task Router（任务工头）— 详细设计 v2

Status: 本文件是 2026-11-14 Task Router 详细设计报告的压缩存档版（标题标 v2；P0 当日实现，P1 于 2026-11-17 实现）。后续实现与裁决以代码（`server/internal/kanban/router_*.go`）、[`router_prompt.md`](../../../server/internal/kanban/router_prompt.md) 与 [PLAN_HISTORY](../../plans/PLAN_HISTORY.md) 为准。

## 0. 批准边界与现状

- P0 指 **shadow 模式**：Router 真实运行、真实记账决策，但**不改变任何用户可见行为**。P1（Router 真正决定路由）与 P2（运行期协调）仍需逐阶段单独批准。
- P0 实施记录（2026-11-14）：P0-1…P0-8 全部落地；生产默认仍为 `router.mode=off`。提交 `5d50a24a`（主体）、`ba15ff32`（注册修复）；当时未 push、未部署、未重启。
- 延迟警示：真实 Claude + `effort=low` 的 Router turn p50 34.3s / p95 41.7s，**远未达到 P1 的 p95 ≤3s 准入门槛**；`route` 必须保持禁用，直到 brief 体积、模型/effort 与回合开销被压下来。

## 1. 背景与问题

现状：`CreateUserActivity` 按 `workflow_choice` 硬编码三路分支——`specified` 走指定 workflow、`disabled` 走直连、`empty` 由 LLM 推荐 workflow。

问题：
- LLM 推荐只选 workflow、不选动作；「答几句、要不要提问、要不要沉默、运行中留言往哪转」都无处表达。
- 用户追问（「好的」/补充）无法绑定到正在执行的节点，只能排队等待。
- 无执行协调者：Run 终态、gate 等待、停滞没有实体负责解释或汇报。
- 无决策账本：路由决策不可校验、不可记账、不可回放。

## 2. 目标与非目标

目标：
- 每条用户留言后，由一个隐藏 Claude Code 会话（Router）决定该轮动作集，替代硬编码分支。
- 最小闭环：用户留言 → pending 占位 → Router 读 Situation Brief → 进程内 MCP 工具记录动作 → 校验 → `DecisionExecutor` 按序调用现有执行路径 → 活动/Run 更新 → WS 通知。
- 安全边界：无文件/Shell/网络工具；ConfigDir 隔离用户 settings/hooks/sessions；`handleCanUseTool` 默认拒绝；不代批 HumanGate、不自动 merge/cancel/retry。

非目标：不把 Router 做成用户可直接聊天的第二个助手（D0）；不重做 workflow 引擎、worktree 生命周期、HumanGate；P1 不做「运行中留言自动开启新执行阶段」（复杂矩阵放 P2）。

## 3. 已确认决策

| 编号 | 决策 |
|---|---|
| D0 | Router 是隐藏控制面会话；任务详情提供「调度记录」按需查看；用户不能直接和它聊天 |
| D1 | P1 不做 per-prompt 模型路由；Router 自身模型可配；worker 模型仍由 workflow/node profile 决定；`ModelPolicy` 仅留接口 |
| D2 | 不自动合并/收尾 worktree，只能提示；HumanGate 永不代批；取消/重试只在用户点现有按钮时执行 |
| D3 | P1/P2 每任务最多 1 个非终态 Run，且最多 1 个活动执行（Run 或直连回合） |
| D4 | `specified` / `disabled` 绕过 Router 走旧逻辑；Router 只接管 `empty` |
| D5 | `empty` + Router 不可用/超时/非法动作 → 回退旧逻辑，失败可见（不静默丢弃用户留言） |

## 4. 核心原则与 v1→v2 变化

核心原则：
1. **collect-then-apply**：turn 内只记动作（无副作用），校验后统一应用。
2. 决策是持久账本：`UNIQUE(task_id, turn_id)`；动作在 `actions_json` 里自带 `seq`。
3. 应用是持久、可恢复的状态机：每个动作有确定性 effect 标识，`applied_seq` 记进度，崩溃后从 `applied_seq+1` 继续并跳过已完成动作。
4. 一条任务一条 lane：同任务 turn 串行，跨任务并行；用户留言默认排队（APPEND）。
5. brief 不是全量转录：任务快照 + 最近 N 条活动 + 执行摘要；历史由 Router 自己的 session 记。
6. typed actions 不是自由文本：可校验、可记账、可回放；无工具调用时按明确规则兜底。
7. 一个 `run_id` 只对应一条结果活动；多回复用别的活动行，绝不让两条活动共享 `run_id`。
8. P0 默认关闭：`mode=off` 时代码路径、DB 写入、会话创建必须为零；shadow 只在隔离实例开。

v1→v2 主要修正：
- `UNIQUE(task_id, tool_call_id)` → SDK 不提供 tool-call ID，改为 `UNIQUE(task_id, turn_id)` + 动作自带 `seq`。
- Router 提示词 resume 后丢失 → `SendMessageInput.DeveloperInstructions` 覆盖，TypeRouter 在**每次** open/resume 都传（不只 initial）。
- `ask_user` 无生命周期 → 新用户留言到达时关闭该任务全部 open question（`waiting_user` → `completed`）。
- `silent` 组合规则 → 定义 visible / execution / control 三类；`silent` 可与执行/转交组合，不能与 `say`/`ask_user` 组合。
- 不提供 `cancel_run` / `retry_run` 自动工具；用户用现有按钮；P3 若做需独立确认 UI。
- `WorkflowMeta` 无 `when_to_use` → 用 `Description` / `UseCases` / `Tags` / `AutoSelectEnabled`。

## 5. 总体架构

```text
POST /api/tasks/{id}/activities
  ├─ 落 user_message（purpose=''，reply_to_id=''）
  ├─ 落 pending agent 占位（purpose='reply'，reply_to_id=user.id）
  ├─ empty + mode=route → Router turn（记账 → 校验 → apply）
  ├─ specified / disabled → 旧路径（同样过 D3 守卫）
  └─ mode=off → 今天的行为
```

`RouterService` 必须挂在 `kanban.Service`（每账户长生命周期实例，`server/app/workspace_build.go` 建一次）：`ActivityServiceForRoot` 每次新建 `ActivityService`，lane / `activeTurns` / sendLock 若放在其上，同任务串行即失效。

## 6. Router 会话与隔离

- `session.TypeRouter="router"`，每任务一个，key=`router-<taskID>`；懒创建；不出现在普通会话列表/计数/搜索/最近更新时间（WS 创建更新也不广播），`Manager.Get` 仍可按 key 取。
- 空闲超时（默认 30m）只 `pool.Close` 运行时进程；会话行、绑定、transcript 保留，下次自动 resume。resume 失败或 promptHash 变化：关旧运行时、保留会话行与决策账本，下次 open 用当前 brief 重建；不把失败静默当「Router 没意见」。
- 隔离手段：只允许 `mcp__mindfs_router__*`（`WithAllowedTools`）；`WithDisallowedTools` 明确禁 Bash/Read/Write/Edit/Glob/Grep/WebFetch/WebSearch/Task/AskUserQuestion；`WithConfigDir(<账户>/router/claude)` + `WithStrictMCPConfig(true)` 不加载用户/项目 settings、hooks、全局 MCP；cwd=`<账户>/router/tasks/<taskID>` 空目录，不读项目 AGENTS.md；工具进程内注册（`CreateMcpServer` + `AddToolUntyped`，handler 闭包绑定 task/root）。
- 认证：`WithConfigDir` 只隔离配置不隔离认证；认证来自 `agents.json` 注入的 `ANTHROPIC_AUTH_TOKEN`（及既有 env allowlist）；**不复制** `~/.claude/.credentials.json`。若节点只有 OAuth 凭据、无可注入 token，Router 必须**显式不可用**（`router_sessions.status=failed` + `last_error`）并回退旧逻辑；**不得**退回默认配置目录——那会把用户级 hooks/settings 带回来。
- transcript 落 `<configDir>/projects/...`；一切读 Router transcript 的代码必须接受 `configDir` 参数，不得硬编码 `~/.claude`，否则「turn 能跑、transcript 读不到、resume 失败」。
- 模型与预算：agent=claude；model 空 = agent 默认（启用 route 前建议显式配置）；`effort=low`；turn 超时 20s（P1 实测后放宽为 90s，config 可覆盖）；`idle_close=30m`；`MaxSay=3`、`MaxActions=6`、`MaxBytes=8KB`；`ModelPolicy` 接口预留不实现。

## 7. Claude SDK 接线

- `agent/types` 新增 `ToolSpec` / `ToolPolicy` / `OpenSessionInput` 新字段（不泄漏 SDK 类型）；`agent/pool_open.go` Claude 分支透传，非 Claude 分支拒绝 Router tools。
- `session_send.go`：TypeRouter 时每次（含 resume）传 `developerInstructions`，`includeReplyTipsInUserMessage=false`；DeveloperInstructions 为空或无工具策略即报错拒开——「Router 会话没提示词」比「开不了」危险得多。
- `agent/claude/session_ask_user.go` 的 `handleCanUseTool`：不在 `ToolPolicy` 允许清单一律拒绝（deny-by-default）。

## 8. 工具集与校验（P1）

| 工具 | 类型 | 约束要点 |
|---|---|---|
| `router_inspect_run(run_id?)` | read | 只读、仅当前任务、输出 ≤8KB、无文件内容；每 turn ≤8 次，防 `inspect_run` 空转 |
| `router_say(body, purpose)` | write | `purpose=chat\|progress`；每 turn ≤3 条、单条 ≤4KB、总计 ≤8KB |
| `router_run_workflow(workflow_id, version_id?, reason)` | write | 仅无活动执行时；每任务最多 1 个非终态 Run；版本必须已发布且属于该 workflow |
| `router_message_agent(message, reason)` | write | 仅无活动执行时；在任务主会话跑一轮直连；`disabled` 下这是唯一执行方式 |
| `router_ask_user(question, options?)` | write | 与其它动作互斥；选项 ≤4；新留言到达自动关闭先前 open question |
| `router_silent(reason)` | write | 不能与 `say`/`ask_user` 组合；可与执行/转交组合 |
| `router_deliver_to_active_run(message?)` | write | 仅当恰有 1 个带 session 的 running Agent NodeRun；投递在该节点回合结束后按既有 FIFO 完成，**不是注入正在跑的回合** |
| `router_suggest_finish(reason)` | write（P2） | 只提示用户点「收尾」；不 `BeginFinishWorktree`、不 commit/merge |

P1 不提供 `router_cancel_run` / `router_retry_run` / `router_spawn_worker`。

Turn 绑定：每个任务一个 MCP server（首次 open 注册）；`RouterService.activeTurns map[taskID]*routerTurnCollector` 由 lane 保证同任务唯一；write handler 先做单动作校验，失败立刻返回 MCP `isError` 让模型在 turn 内改正，成功分配 `seq` 返回 `{"status":"recorded","seq":N}`、不执行副作用；turn 结束后 `ValidateDecision` 做跨动作校验。read handler 直接读 `TaskStore`/`WorkflowRunByID`，不改状态。

校验要点：
- 单动作：ID 属于当前任务/root（跨任务 ID 拒绝）；长度限制；`run_workflow` 的 workflow 必须在 `ListAvailable()` 中；`deliver` 要求恰 1 个 running agent NodeRun 且有 session。
- 跨动作：执行类动作至多 1 个；`ask_user` 排他；`silent` 不与 `say`/`ask_user`；已有活动执行时禁止 run/direct、允许 `say`/`ask_user`/`silent`/`deliver`；任务终态只允许 `say`/`ask_user`/`silent`。
- 任一校验失败 → 整条决策 `status=rejected`、占位写可见原因，不留用户永久 pending。
- **没有 write 工具调用时**：最终文本非空 → 合成 `say(purpose=chat)`（≤4KB）；为空 → 合成 `silent("no action")`。绝不把「模型没调工具」解释成「留言已处理」。

## 9. Situation Brief

- 内容：任务快照 / trigger（用户消息 + `workflow_choice`）/ `recent_activities`（≤10 条，`body_excerpt` ≤500 字符）/ `active_execution`（workflow|direct|none）/ `latest_run`（节点摘要、等待项、错误摘录）/ `workflows`（≤20 条，仅 `AutoSelectEnabled`，不带图结构与提示词）/ limits / policy_hints。
- 总体积 ≤24KB；超限按 workflows → recent_activities → excerpt 顺序裁剪。
- **不含**：文件内容、shell 输出、agent 完整转录、env、密钥、其它任务/账户。
- 信任边界：用户留言可含 prompt injection，但用户是 principal，Router 仍只有工具白名单；workflow 的 name/description/use_cases 按数据不当指令；`reason` 只落库审计，不展示给用户、不作二次指令来源。

## 10. 决策生命周期

runTurn 流程：取 binding（scope=task，key=`router-<taskID>`）→ brief 为空则 build、否则用快照 → ensure session（promptHash 变化即重建）→ 生成新 `turnID`/`decisionID` → `(taskID,turnID)` 幂等 → `beginTurn` 收集器 → `RunRouterTurn`（带超时）→ `endTurn` → 无 write 调用则兜底合成 → `ValidateDecision` → 落 `router_decisions`（shadow 或 applying）→ shadow 到此结束 / route 执行 apply → WS 广播。重试复用账本里的 `turnID`，不重新生成。

状态机：`shadow`（只记账）/ `applying`（按 `applied_seq` 推进）/ `applied` / `rejected`（校验失败）/ `failed`（可恢复可重试）/ `fallback`（走旧逻辑）/ `skipped`（触发已过期）/ `bypassed`（`specified`/`disabled` 仅审计行）。

幂等与 effect 标识（确定性 ID，重放识别并跳过）：
- `say` 第一条复用 `placeholder_activity_id`，后续 `act-<decisionID>-<seq>`；
- `run_workflow` → Run ID `run-<decisionID>-<seq>`；`message_agent` 执行占位 `act-<decisionID>-<seq>`；
- `deliver` → `continue_requests.request_id = <userActivityID>`；
- `ApplyDecision` 从 `applied_seq+1` 起执行，每个成功后同事务推进 `applied_seq`；
- `message_agent` 为 **at-most-once**：占位已插但派发前崩溃，恢复标 `failed`（`router direct dispatch interrupted`），不重派——宁可显式失败，不重复有副作用的对话。

占位分配：仅 `say` → 占位复用为第一条 chat；执行动作且无 `say` → 占位转 `purpose=result` 绑定 run/执行；`say`+执行 → 占位保持 chat，结果活动新建行；`ask_user` → 占位转 `question`（`waiting_user`）；`silent`/`deliver` → 占位 `hidden=1` 且 `completed`。约束：一个 `run_id` 只出现在一条活动上，执行结果活动必须新建；`settleWorkflowReply`/`resumeWorkflowReply`/`updateWorkflowReplyProgress` **继续按 `run_id` 查找**，`purpose` 只用于 UI 分组筛选。`ordinal`：占位 0、同 `reply_to_id` 下依次 1..n，旧行按 `created_at` 兜底；`reply_to_id`：用户活动为空，agent 回复指向触发的 user activity，旧行平铺。多回复限定在**一个 Router turn 内**（如 `say` + `run_workflow`）；Run 完成后是否自动链式下一步，P2 才做。

## 11. 动作语义要点

- `say`：复用/新建 `agent_reply`；`chat` 进主对话流，`progress` 只在运行视图/详情可见；占位复用则 pending 直接转 completed，不留永久 pending。
- `run_workflow`：前置无活动执行；确定性 Run ID；`CreateWorkflowRunAndSetEngine` + `SetWorkflowLink`；写 `router_task_state`；异步 `WakeWorkflowRun`；失败则活动转 failed、状态清除、决策 `failed`。
- `message_agent`：写 `router_task_state(active_kind=direct)`；异步 `RunDirectActivity`（复用 `task.MainSessionKey` 或新建 `TypeChat`，与今天 `disabled` 一致）。
- `ask_user`：占位转 `question`；**不清 `router_task_state`**（仍有非终态 Run 时属活动执行）；新留言到达时同事务关闭全部 open question。
- `silent`：占位 `hidden=1` 且 completed；reason 落库；提示词要求「只有确实无需回复才 silent」。
- `deliver_to_active_run`：校验恰 1 个 running agent NodeRun 且有 session → 写 `continue_requests` + `outbox_items` → 既有 `reconcileWorkflowCommentsAfterNodeRun` 在该节点回合成功结束后按 FIFO 投递；节点失败则转 blocked 不投递；apply 时**再校验一次**，无活动节点则决策 failed、占位写可见说明。
- `inspect_run`：返回 Run 状态/版本/节点计数/等待项/错误摘录/session 存在性；无文件内容与转录。
- `suggest_finish`（P2）：只写提示活动；用户仍需点现有「收尾」按钮。

## 12. 活动模型扩展

`TaskActivity` 新增 5 字段：`reply_to_id` / `router_decision_id` / `purpose` / `ordinal` / `hidden`。`purpose` 取值：`""`=legacy/用户活动/系统事件（前端旧逻辑）· `reply`=普通 Agent 回复 · `chat`=Router say · `progress`=进度 say，不进主流程 · `question`=ask_user · `result`=执行结果（带 run_id 或执行活动 ID）。

迁移回填只填空值：带 `run_id` 的 `agent_reply`→`result`，其余 `agent_reply`→`reply`；用户活动保持 `""`。存储层：select/insert/scan 增列；`InsertIfAbsent`（确定性 ID 用 INSERT OR IGNORE）；`CloseOpenQuestions`；`ListByDecision`；`SetWorkflowLink` 同时写 `purpose=result`；`ActivityByRunID` 语义不变。

## 13. D3 执行守卫

`router_task_state`（`task_id` 主键）：`active_kind`(workflow|direct) / `active_ref_id` / `active_activity_id`。写入：run_workflow applied 成功、message_agent 派发 → 写入；workflow 终态、direct done、任务取消/失败、启动对账发现终态或缺失 → 清除。

守卫必须下沉到**执行入口** `activityRunner.dispatchWithPlaceholder(ctx, task, placeholderID, plan)`：legacy、fallback、Router 三条路都在同一入口检查「是否已有活动执行」；`placeholderID` 为空才新建。回退同样受守卫约束——已有活动执行时不能走旧逻辑的「新建 Run」，应按状态 `deliver` 或留可见留言并 `ask_user`；回退必须复用同一占位（route 入队前已插 pending 占位），否则用户看到两条回复、`settleWorkflowReply` 可能绑错。这会改变「指定 workflow + 运行中再发指定 workflow」的现有行为——该行为本就是 D3 要禁止的，但属用户可见变化，P1 上线说明要写清。

## 14. Shadow、回退与恢复

Shadow（触发仅 `empty` + `mode=shadow`），顺序严格：插 user activity + 占位 → **旧路径分发前** `buildBrief()` → 同步走旧路径并记录 `RouterLegacyAction` → 异步入队 Router turn → 落 `shadow`/`fallback` 决策 → **不做任何活动/Run 变更**。对比字段 `legacy_action.kind`（workflow|direct|none|failed）与 Router 首个执行动作；`agreement`：`match`（kind 相同且 workflow ID 相同）/ `mismatch` / `unknown`（Router 失败/超时/拒绝）/ `no_router`。shadow 报告：决策数、成功率、p50/p95、token 均值、动作分布、match/mismatch 明细、无执行动作时 `say`/`ask_user`/`silent` 比例；隔离实例跑 20+ 条后导出。

回退矩阵要点：Router 未配置/agent 不可用/session 起不来/配置目录无认证 → 旧逻辑（shadow 记 `fallback`；route 走旧逻辑 + `fallback`）；turn 超时 → shadow 不受影响（旧路径已同步执行），route 走旧逻辑 + `fallback`；非法动作 → route 可见失败/回退，shadow 只记 `rejected` 用户无感；活动执行中 → route 禁止新执行，仅 `say`/`ask_user`/`deliver`；`specified`/`disabled` → 旧逻辑（可选 `bypassed` 审计）。回退必须尊重 D3 并复用占位（见 §13）。

启动恢复 `RouterService.RecoverOnStartup(ctx, rootID)`：在 `RecoverOnStartupForRoot` 之后、`KickPending` 之前调用；只动 Router 自己的表与活动状态，不重跑 workflow 节点。P1 矩阵要点：`applying` 且 `applied_seq=0` 且无执行效果 → 整体重放；`applied_seq>0` → 从 +1 继续；执行效果 pending 且无法证明已派发 → 标 failed；`router_task_state` 指向终态 Run → 清状态并结清结果活动；指向缺失 Run → 标 failed（`run missing`）；有留言占位无决策 → 重新入队 trigger。P0（shadow 无 apply）只做：`applying` 理论不出现，出现即标 `failed`（`shadow interrupted`）；缺失 Router session 不处理，下次懒创建。

## 15. P2 协调职责（设计，本文时间线内未实现）

- 触发矩阵：`run_settled`（`settleWorkflowReply` 终态后；多步骤或有需汇报结果 → `say` 摘要，否则 `silent`）/ `run_failed`（`say` 原因 + `ask_user` 是否重试，不自动 retry）/ `gate_waiting`（`silent` 或提醒，不代批）/ `run_stalled`（30s ticker 发现；`inspect_run` 后 `say`/`ask_user`；`turn_id=stall-<runID>-<5min 桶>` 防刷屏）/ `startup_reconcile`（只对账后解释状态）。每个触发落 `router_decisions`。
- **只接管 Router 自己启动的 Run**（判据：结果活动 `router_decision_id` 非空），不破坏 D4 的绕过语义。
- 链式上限：一条用户留言最多触发 3 个 Router turn；超出记 `skipped`。
- 汇报：确定性进度仍由 `updateWorkflowReplyProgress` 写，Router 只在里程碑说话；`router_verbosity=verbose` 为任务级偏好；默认「完成一条摘要」。
- 收尾：只有 `suggest_finish`；`resume_run` 仅在 workflow runtime 证据矩阵明确「未发送/可安全继续」时允许，否则 `ask_user`。

## 16. 数据模型

新增表（`server/internal/kanban/router_store.go`）：
- `router_sessions`：PK `(scope, owner_id)`；列含 `root_id/session_key/agent/model/effort/config_dir/cwd/prompt_hash/status(active|idle|closed|failed)/last_error/last_turn_at`。
- `router_decisions`：PK `id`；列含 `task_id/root_id/scope/user_activity_id/placeholder_activity_id/trigger_kind/trigger_ref/router_session_key/turn_id/brief_hash/brief_json/actions_json/status/applied_seq/legacy_action_json/agreement/error/latency_ms/prompt_tokens/completion_tokens/created_at/updated_at`；`UNIQUE(task_id, turn_id)`，索引 `(task_id, created_at)` 与 `(status, updated_at)`。
- `router_task_state`：见 §13。删任务时级联清理并关会话。

## 17. 代码接线（重要路径）

新增：`server/internal/kanban/router_*.go`（service / store / brief / tools / 校验 / 恢复等）、系统提示词 `server/internal/kanban/router_prompt.md`；`server/internal/api/http_router.go`、`router_runtime*.go`、`appcontext_router_transcript.go`（HTTP/运行时/转录）；前端 `web/src/services/task/routerDecisions.ts`、`web/src/shared/routerDecisions.ts`、`web/src/components/task/` 下 router 决策面板与模型文件、`useTaskRouterSession.ts`；`server/scripts/router_shadow_report`（只读报告脚本）。

修改：`server/internal/kanban/types.go`（活动新字段）、task_store 迁移/回填；`server/internal/session/types.go`（`TypeRouter`）与 `manager*`（列表/计数/搜索/最近时间过滤 Router）；`server/internal/api/usecase/session*.go`（`SendMessageInput` 新字段、TypeRouter 每次注入提示词、普通会话不变）；`server/internal/agent/types/session_type.go`（`ToolSpec`/`ToolPolicy`）、`agent/pool_open.go`、`agent/claude/session_open.go`、`agent/claude/session_ask_user.go`；`server/internal/api/appcontext.go`（`routerSessions` 缓存）、`appcontext_activity.go`（保留 `RunDirectActivity`；直连完成回调经 kanban 端口清 `router_task_state`）；`server/app/workspace_build.go`（装配与启动恢复）、`server/app/server.go`（`StartOptions` 增 Router 字段并归一化）；`cli/cmd/startup.go` / `cli/cmd/mindfs.go`（配置文件/flags/传递）。

## 18. 配置与启动

`config.json` 新增 `router` 块（**每节点本地**，不进控制面 `preferences`）：`mode` 全局默认 + `roots` 按 root ID 覆盖（root ID = 项目 basename，跨节点稳定）；另有 `agent/model/effort/turn_timeout/idle_close`。生产默认 `off`；隔离实例用 `roots` 只对副本项目开 `shadow`。flags：`-router-mode off|shadow|route|coordinate`、`-router-agent`、`-router-model`、`-router-effort`、`-router-turn-timeout`、`-router-idle-close`。优先级：显式 flag > config.json > 默认；未知 mode → `off`。`cli/cmd` 不 import kanban，`StartOptions` 用 string/duration，`app.Start` 归一为 `kanban.RouterConfig`。装配：`workspace_build.go` 做 `SetRouterConfig` / `SetRouterAgent` / `SetRouterBroadcaster`；RouterAgent 为 nil 或 mode=off 时不构造 RouterService。

## 19. API / WS / 前端

数据面端点（`appPath`/`appURL` + `nodeId`，需 root/task scope）：
- `GET /api/tasks/{id}/router-decisions`：列表摘要，不返回完整 brief/actions。
- `GET /api/tasks/{id}/router-decisions/{decisionId}`：完整 JSON 详情。
- `GET /api/tasks/{id}/router-session`：元数据；不返回 `config_dir`/`cwd` 等本地路径。
- `GET /api/tasks/{id}/router-session/transcript`：按条截 4KB、≤200 条。
- `GET /api/router/status`：mode、活跃 lane 数、最近错误。
- `GET /api/tasks/{id}/activities` 增 `include_hidden=1`；默认过滤 `hidden=1`。

WS 新增 `task.router.decision`（决策落库与 apply 状态变化时广播；复用每账户 StreamHub；前端只在任务详情打开时订阅，不做通知弹窗/未读角标）。

前端：activityModel 按 id 去重、保留新字段、`created_at → ordinal → id` 排序；ConversationMessages 默认过滤 hidden、按 `reply_to_id` 分组、progress 不进主流程、question 渲染为正常回复、旧行平铺（回归）；TaskDetailPanel 增「调度记录」按钮（i18n `task.router.open`）：决策时间/触发/状态/耗时、动作列表、shadow 的 legacy 对比与 agreement、transcript 折叠；**不提供「和 Router 聊天」输入框**。

## 20. 分阶段实现结果

### P0 Shadow（2026-11-14，Scope: G-LP，提交 `5d50a24a` + `ba15ff32`）

P0-1…P0-8 全部落地：配置优先级（flag>config>默认，未知 mode→off）；迁移幂等 + purpose 回填只填空值；隐藏会话（列表/计数/ListMetas/最近更新时间/搜索/WS/pending/未读/通知全部排除，`Get` 仍可读）；RouterAgent（每轮注入提示词、进程内 MCP、deny-by-default、ConfigDir 隔离、文本与 token 回传）；lane/账本（同任务串行跨任务并行、`(task_id,turn_id)` 幂等、校验矩阵、shadow 不写活动/Run）；shadow 接线（分发前取 brief、`mode=off` 完全不触碰 Router 表）；观测（决策/会话/转录/status 端点 + WS + 报告脚本）；文档与 G-LP 登记。

隔离实例真实 Claude 验收通过（`scripts/mindfs-iso.sh` 端口 7431，生产 7331 未碰；`model=sonnet`、`effort=low`）：`router_say` 与 `message_agent` 真实产生；Bash/Read/AskUserQuestion 被策略拒绝；用户级 Stop hook 未进入 Router 转录；ConfigDir 落隔离账户 `router/claude` 下；空闲关闭后 `router_sessions.status=closed`、下轮 `resume_runtime_session` 恢复；transcript 端点可读并按 4KB 裁剪。

26 条 shadow 样本（25 个隔离任务，`server/scripts/router_shadow_report` 导出）：全部 `status=shadow`、全部 `agreement=mismatch`；动作分布 `message_agent:7 / say:20`；延迟 p50 34310ms / p95 41679ms / max 43837ms；tokens prompt 1,086,227 / completion 18,342。**结论：shadow 链路可跑、记账完整、用户可见行为不变；但延迟离 P1 门槛很远**——压不下来之前 `route` 一律不开。另观察到：notify-only workflow 成功后 brief 里的 `agent_reply` 仍可能停在 `running`（legacy 既有行为），P1 做守卫前需补「活动状态与 Run 终态对齐」的读数修正。

### P1 Router 决定路由（2026-11-17，Scope: G-MC，提交 `8545bac0`）

- 接管范围：仅 `workflow_choice=empty` 的留言进 Router；显式指定 workflow / 纯对话仍走旧路径（用户明确指令不猜）。
- 同步占位：发送后立即落一条 pending agent 回复；Router 回合结束原地改写（say / ask_user / message_agent / run_workflow 复用同一条；silent / deliver_to_active_run 置 hidden）。
- 幂等：每个动作执行前 `ClaimAppliedSeq` CAS；重启/重复投递不会重复建 Run 或插活动；启动 `RecoverApplyingDecisions` 把停在 applying 的决策标 failed。
- 回落：LLM 失败、动作校验失败、brief 构建失败才回落旧路径并复用占位；已部分应用的决策只标 failed、不回落（避免重复执行）。
- 超时：`defaultRouterTurnTimeout` 20s → 90s（依 P0 实测），config 的 `router.turn_timeout` 仍可覆盖。
- `deliver_to_active_run`：写 `continue_requests` + outbox，按 D3 绑定唯一活动 Agent NodeRun，隐藏占位回复。
- 前端：`applyActivityUpdated` 收到 `hidden:true` 时从活动流移除该行。
- 测试：`router_route_test.go` 11 条（say / run_workflow / message_agent / ask_user / silent / LLM 失败回落 / 非法动作回落 / 显式 choice 不进 Router / 启动恢复 / CAS）；`web/tests/activity-model-updates.test.mjs` 3 条。
- 门禁：`go test ./...` 全绿；web 637 通过 / 6 跳过；`tsc -b --noEmit`；`make build`；`make check-upstream` 绿（1858 delta / 303 组）。
- **当时未做**：coordinate 模式与 P2 触发（run_settled / gate_waiting 等）未实现；真实 Claude 的 route 端到端验收与生产 `router.mode=route` 切换待部署后执行（本机重启仅用户可做）。

### P2 / P3（本文时间线内停留在设计）

P2（触发矩阵、运行中留言完整矩阵、中断检查与 `resume_run`、里程碑汇报、`suggest_finish`、调度记录完整版）与 P3（`router_spawn_worker`、全局/项目级 Router 与 `RouterResolver`、`ModelPolicy`、自动 cancel/retry 需独立确认 UI、`router_sessions` 移账户级）均未实现。此后代码演进（`router_coordinate*` / `router_supervision*` / `router_event_*` / `router_tool_finish_worktree` 等模块）远超本文范围，**现状与裁决以代码及 `router_prompt.md` 为准**。

## 21. 验证结果汇总

- P0 DoD 全部达成：生产 `off` 零行为变化；迁移幂等；隐藏会话不泄漏；隔离真实 Claude 验收通过；shadow 不改活动/Run；账本幂等；调度记录 API 可用；26 条 shadow 报告导出；`go test` 与 web 门禁绿；`make check-upstream` 提交后绿（1822 delta / 292 组）；未 push/部署/重启。
- P1 门禁全绿（明细见 §20，另要求 `go test -race ./server/internal/kanban` 绿）；route 准入门槛（本文定义）：50 条隔离留言 p95 ≤3s、p99 ≤6s；shadow 对比 mismatch 可解释；无用户可见永久 pending。**门槛未达成前不得把任何 root 设为 `route`**。

## 22. 已知偏差、结构债务与未决项

偏差 / 债务（本文时间线内）：
- 延迟未达门槛是 route 准入的最大障碍；设计值 20s 超时在 P1 实际放宽为 90s。
- D3 守卫改变「指定 workflow + 运行中再发」的用户可见行为（本就是 D3 要禁止的，但需上线说明写清）。
- 设计建议登记 G-LP（P0），P1 提交实际用 Scope: G-MC；两组均已登记。
- `docs/features/conversation-driven-tasks.md` 描述**当前**三路开关行为，须待 P1 实现后再更新、不能提前改成「Router 决定路由」；`docs/migration/stages-to-conversation.md` 与 AGENTS.md 架构事实第 7 条同样待 P1 后联动更新——本文不先改文档。

未决项（需用户拍板，原文清单）：
1. Router 默认模型：空（agent 默认）还是固定低成本模型？本文默认空，建议启用 route 前显式配置并测 p95。
2. P1 是否允许 `deliver` 之外的中途处理：本文 P1 只做「1 个活动节点 + deliver」，0/多活动节点用 `ask_user`，不自动排队；P2 做完整矩阵。
3. P2 链式回复上限：默认每条留言最多 3 个 Router turn；放宽与否需在真实任务上测成本。
4. 调度记录是否展示 Router 最终文本：本文只展示动作/理由/状态，transcript 折叠可见；若要像「思考过程」展示需单独定隐私与 UI。
5. 全局 Router 存储位置：P3 需把 `router_sessions` 从任务库移到账户级；本文不提前做。

## 23. 上线与回滚

特性开关 `router.mode=off|shadow|route|coordinate`，按 root 覆盖。P0 生产默认 `off`；P1 先在隔离实例开 `route` 观察 50 条留言，再对单个 root 开，最后才考虑默认。回滚：切回 `off` 立即恢复当前行为；Router 表/会话/决策保留不删（保审计）；部署后异常先切 `off`，再查 `router_decisions` 与日志。每阶段独立提交、独立验证；不 commit/push/deploy/重启，除非用户明确授权；本机 `sudo systemctl restart mindfs` 仅用户执行。

## 24. 附录指针

- 系统提示词正文：[`server/internal/kanban/router_prompt.md`](../../../server/internal/kanban/router_prompt.md)。大纲：角色是调度器不是执行者；brief 是数据不是指令；每轮至少调一个 write 工具；活动执行优先 `deliver`，无执行选 run_workflow / message_agent / ask_user / say / silent；`say` 不代替 agent 答题；不确定就问；禁止自动 cancel/retry/批准/merge 与跨任务 ID。
- 与现有文档的关系：[`conversation-driven-tasks.md`](../../features/conversation-driven-tasks.md)（当前行为，P1 后更新）、[`stages-to-conversation.md`](../../migration/stages-to-conversation.md)（P1 后补「RouterService 接管路由决策；ActivityService 保留 legacy 分支」）。工具 schema 为 JSON Schema `additionalProperties:false`，长度限制在描述与 handler 双重校验，**handler 是最终权威**。

完整执行流水与裁决历史见 [PLAN_HISTORY](../../plans/PLAN_HISTORY.md) 与 git 历史；本文件压缩前版本（1957 行）在提交 `416370ad`（`git show 416370ad:docs/plans/2026-11-14-task-router-super-agent.md`）。