# MindFS 任务/工作流派发与交互优化 handoff 核实报告（2026-12-15）

> **ARCHIVED — 历史记录**：本文是一次性核实/进度记录，保留作证据，不再作为当前指令或状态来源；归档约定见 [docs/archive/README.md](docs/archive/README.md)。

> Scope IDs: G-ZS / G-ZT / G-ZU / G-ZV / G-ZW（claimed 2026-12-15T23:16Z）

> 范围与方法：只读调查，未改任何代码。基线 HEAD `6659c39d`（`feat(kanban): G-ZL`）。
> 证据来源：本仓库代码/测试/计划文档与 `--help` 只读输出；子代理四组回传齐全（#1#2、#3#7#9、#4#5#6、#8）。
> 结论口径：属实=代码可证；部分属实=现象存在但范围/形态与 handoff 描述不一致；
> 无法核实=仓库内证据不足以判定，需额外证据（已注明需要什么）。

## 逐项速览表

| # | 结论 | 严重度 | 修复方向（一句话） |
|---|---|---|---|
| 1 投递 FIFO/运行期拒绝 | 部分属实 | 高 | steer 端口已装但无适配器实现，实际仍纯 FIFO；给停止类留言加优先级车道并实现至少一个 SteerCapability |
| 2 节点级取消缺失 | 部分属实 | 高 | 执行实现完备，但被 supervision 块门控且默认 off；把 cancel 三档摘出为核心节点管理动作 |
| 3 重试并行重复会话 | 部分属实 | 高 | DB 行不会双开（唯一键+claim+CAS），但误判死后新会话写同一远端目录的链路真实存在且无围栏 |
| 4 证据门路径冲突 | 部分属实（主冲突已修，剩硬点） | 中 | 四级允许根已落地；剩无 NodeID 绝对路径直拒、相对路径只拼主根两处硬点 |
| 5 活动流回显/字段为空 | 部分属实 | 低-中 | status 按设计 omitempty + 遗留写路径缺列；前端只按 class 分流，补 role 过滤与 status 落库 |
| 6 Router 汇报准确性 | 部分属实（机制层）/ 具体事件无法核实 | 中 | 结算摘要=Router 自述原文无核验关卡，无进程实时查询工具，有 #78 个案记录 |
| 7 SQLITE_BUSY | 部分属实 | 高 | kanban 库是全仓唯一未配 WAL/busy_timeout 的生产库，触发面真实但非「cli 与 server 互锁」 |
| 8 CLI 一致性 | 部分属实（逐小项不同） | 低 | 信封/双路径不一、缺 workflow-run、--help 四种行为均已证；nodes 存在，编号为 per-root 展示序号 |
| 9 startup_ambiguous 对账缺失 | 部分属实 | 中-高 | 对账机制存在且上线，但生产探针恒 resumable=false 使「会话存在」分支成死路 |

修复优先级建议：**#3 与 #1/#2 同为 P0**（一个是双写风险、一个是叫不停车道），
#7 的最小修复成本最低可先行；其次 #9（与 #3 同根，建议最小修复同批做）；#4 残余硬点收尾；
#5/#8/#6 为体验与长期项。依赖关系：#1 的停止车道与 #2 的 cancel 解绑互为前置——
单独修一个只恢复一半叫停能力，应同批设计。

---

## #1 消息投递 FIFO 无抢占、长回合停止指令无法及时送达；运行期事件回合拒绝投递

**结论：部分属实。**

- 「FIFO 无抢占」属实且仍是实际默认行为：投递工具描述明示「由运行层在该节点回合结束后按 FIFO 投递」
  （`server/internal/kanban/router_tools_specs.go:346`）；FIFO 只在节点终态回调消费
  （`workflow_executor.go:439-445`、`workflow_comments.go:32`）。
- G-WS（`a01207cb`）已装 steer 端口（`activity_route_deliver.go:72` `trySteerComment`，10s 超时注入
  `:81-83`），但 rejected 无条件退回 FIFO（`:98-99`），且**全仓没有任何 agent 适配器实现
  `SteerCapability`**（接口 `server/internal/agent/types/session_type.go:180-184`，注释自认
  first-generation adapters do not implement it；池层 `pool_sessions.go:41-44` 默认 false）。
  端口在、落点空，回滚行为与纯 FIFO 一致。
- 「运行期事件回合拒绝投递」属实，但是 G-ZN（`60888408`）之后的有意设计：校验层白名单
  （`router_coordinate_evidence.go:14,25-34,78-79`）与应用层守卫
  （`service_turn_settled.go:382,392-397`、`activity_route_apply.go:188-196`）双双排除 deliver；
  此前放行会在启动重放时解引用 nil `userAct` SIGSEGV 每 5s 崩溃重启，现改为明确报错
  （`activity_route_deliver.go:30-31,131-132`，测试 `router_worker_request_deliver_test.go:13,25,62`）。
- 「停止指令无法及时送达」只对留言通道成立：操作员「终止」按钮走同步打断路径
  （`service_terminate.go:12,22-33`、`activity_terminate.go:15`、`claude/session.go:247-276`
  `CancelCurrentTurn`），不等队列。

根因：直接原因是 steer 适配器零实现；架构原因是投递体与 `activity_id` 强绑定
（`DeliverActivityToActiveNodes` 以之为外键读正文），运行期回合没有留言实体，
只能用白名单整体拒绝而非抽象出「任意文本投递」。

影响：长回合中「停下」类留言积压到回合结束才被消费；运行期巡检回合无法用留言表达停机，
只能依赖 #2 的 cancel 三档。

修复：最小——停止意图留言走优先级车道直达节点中断（复用 `interruptWorkflowNodeRuns`）；
彻底——实现至少一个适配器的 SteerCapability + 投递体与 activity_id 解耦 + 优先级车道。
改动文件：`activity_route_deliver.go`、`router_coordinate_evidence.go`、`service_turn_settled.go`、
`workflow_comments*.go` 及适配器层。验收：长回合运行中投递停止，断言回合结束前节点收敛 cancelled。

## #2 节点级取消缺失（brief 未带 supervision 时不可用）

**结论：部分属实。**「brief 无 supervision 时 cancel_node 不可用」完全属实；
「节点级取消缺失」不成立——执行实现完备，只是被 supervision 子系统门控。

证据（三重门控）：默认 off（`server/cmd/mindfs-server/main_config.go:153`、
`router_supervision.go:60-67` 零值归一 off、`:171` off 时 `supervisionObservation` 返回 nil）；
off 时工具不暴露（`router_supervision_tools.go:19-21` 仅 on/shadow 返回工具表）；
brief 挂块条件（`router_brief.go:246,273-280` 仅 mode!=off 且有最新 Run 才挂）；
handler 与校验双拒（`router_supervision_tools.go:127`、`router_coordinate_evidence.go:70-76`、
`router_supervision_actions.go:77-83,195-214`）。
执行实现：`workflow_runtime_router_cancel.go:17` `CancelWorkflowNodeForRouter`
（先打断 `workflow_runtime_cancel.go:59`、同事务落 cancelled+投影、唤醒 driver 按跳过收敛），
测试 `router_supervision_cancel_test.go:15,121,208` 齐全。
操作员侧只有任务级 cancel（`http_tasks.go:176-178`）与整轮 terminate（`:380`），无节点粒度入口，
CLI 亦无节点级取消命令（全范围搜索无命中）。
复核补充（shadow 语义已核）：shadow 时 cancel 只记录不执行——`router_supervision_actions.go:269-283`
`supervisionActionSplit` 把监管写入分到 shadowed 侧，注释明言「只留在决策里，不产生任何副作用」；
工具层 on/shadow 都暴露（`router_supervision_tools.go:20`），差别只在 apply 分流。

根因：取消能力寄生在监督子系统（观测块+预算）上，与缺省 off 耦合后结构性不可达；
对比 skip_node 只需 LatestRun 即可用，取消本应同级。

修复：最小——把 cancel 三档摘出 supervision 门控，与 skip_node 同级，brief 轻量算 open 节点即可用；
彻底——Observation 恒挂只读水位，mode 只控自动巡检与预算。验收：mode=off 时用户留言回合与
运行期回合各一条 cancel 成功用例；HumanGate 节点仍被拒；预算拒绝语义回归不变。

## #3 重试产生并行重复会话（同节点多 attempt 并发、写同一远端目录、控制面误判进程已死）

**结论：部分属实。** DB 行层面「多 attempt 并行建行」不成立；
「误判死后新旧两会话写同一物理目录」这条链路成立且无围栏。

不属实的部分：唯一约束 `UNIQUE(run_id,node_id,loop_path,iteration,attempt)`
（`schema.go:409`）、确定性 ID（`task_store_workflow_runtime.go:175`）、原子 claim
`INSERT ... ON CONFLICT DO NOTHING`（`task_store_workflow_node_runs.go:146,151-169`）、
Begin 的 queued→running CAS（`:195-210`）。同 attempt 号双跑不可能。

属实的部分：
- `createWorkflowNodeAttempt` 的 open 检查（`workflow_runtime.go:378-386`）与建行（`:410`）
  非同一事务；`CreateRetryWorkflowNodeRun` 丢弃 `claimed` 布尔（`task_store_workflow_runtime.go:189-193`），
  并发双击会刷两条 node_retried 事件并双 Wake（副作用重复、行不重复）。
- 预算只在决策校验读快照（`router_supervision_actions.go:73`），建行路径不原子扣减，
  双监管回合并发可超预算一次；注释自认（`workflow_node_supervision_retry.go:58-60`）。
- `unknown` 可重试且不查原会话死活（`workflow_runtime.go:373-376`）；监管路径只要求「读过转录」
  （`router_supervision_actions.go:66-69`）——读过只证明写过什么，不证明已停。
- 新 attempt 不续原会话（`task_store_workflow_runtime.go:174-188` 不带 SessionKey，
  对比答复路径 `:228`），在同一物理 workspace 另起新会话；`prevAttemptProgress`
  （`workflow_node_supervision_retry.go:24-26`）只靠自然语言提示新会话避让在途工具。
- 停滞判死看水位不看探针（`router_task_health.go:95-97,121-122`，静默 ≥10 分钟即 stalled），
  `SessionLive` 是本进程 StreamHub 本地读数（`service_task_runtime_status.go:47-72`），
  跨节点恒假。写互斥是进程内软锁，注释明言无 durable 语义（`writer_gate.go:21-27,34-41`）。

根因：去重粒度是 attempt 号而非节点 open 唯一性；存活判定全是控制面本地视图，无租约/围栏令牌。

修复：最小——透传 claimed、claimed=false 直接返回跳过事件/Wake；unknown 重试前加
`sessionRunningProbe` 硬门。彻底——DB 部分唯一索引
`WHERE status IN ('queued','running')` + 预算同事务扣减 + fencing token/租约。
验收：20 并发建 attempt 断言 1 行 1 事件 1 次 turn 启动；unknown 且探针在跑时拒绝重试。

## #4 完成合同证据门与工作树路径冲突

**结论：部分属实——主冲突已修，剩两处硬点；handoff 描述的形态已过时。**

已修部分（G-ZM `52a9dc65`，有计划落盘）：`completionResolvePath`
（`workflow_completion_rules.go:410-437`）走四级根——节点自身 worktree path → 任务 worktree →
`git worktree list` 枚举的真实工作树（`:368-401`）→ 项目根；相对路径根外逃逸被拒（`:417-422`）；
逐根 symlink 守卫（`:426,452-459`，`filepath.EvalSymlinks` 后 containment，根集合每次重算随 worktree
增删自适应）。#77/#78/#79 三个真实案例已在计划中记录闭环
（`docs/plans/2026-12-15-mann-chain-failure-analysis.md:141`：#79 用方案 A 在生产副本重算通过）。

仍存在的硬点（子代理复核补充）：
1. **提示词与代码语义脱节**：`router_prompt.md:74` 仍教「evidence_ref 用工作区内的相对路径（不要绝对路径）」，
   而相对路径恰是最容易落错根的那条；代码接受绝对路径但提示词禁止它。`workflow_completion.go:43` 注释同样过时。
2. 相对路径只拼 primary 根（`:428` 起），产物写在兄弟工作树用相对路径仍判不存在/越界
   （计划 R5.2 未启动项）。
3. 无 NodeID 的绝对路径直拒（`:418-420`）。
4. 非 git 项目时第四来源静默缺失（`:374` 注释自述），行为回落 G-ZM 前。
5. `worker-output/` 规则全仓仅一处命中测试构造（`workflow_evidence_abs_path_test.go:124`）——
   brief/prompt 里找不到该规则，即该约定在仓外，冲突的仓外一半无法在仓内核实。

**暂缺**：频次无仓库内统计（仅三链个案记录 `mann-chain-failure-analysis.md:141` 与人工确认通道
`service_completion.go:212-215` ConfirmCompletion；频次需生产任务库统计，本轮未查库）。

修复：最小——提示词与注释对齐（`router_prompt.md:74`、`workflow_completion.go:43`，成本最低）；
彻底——相对路径走多根命中 + 把持久工作树输出目录约定端进仓（brief 渲染或 router_prompt）。
验收：补相对路径写兄弟工作树通过用例；`go test ./server/internal/kanban/ -run 'TestCompletion|TestEvidence'`。

## #5 活动流包含 user_message 回显、role/status 多为 null

**结论：部分属实（子代理复核，两条子主张拆开看）。**

- 「活动流包含 user_message」属实，但是设计而非缺陷：`ActivityTypeUserMessage`
  （`types.go:204`）就是对话时间线的一员，创建任务首条即落此类型；`ActivityStore.List`
  （`activity_store.go:256-283`）只排除 hidden，user_message 不在排除之列。
- 「role/status 多为 null」部分属实：主路径 role 有写（`activity_service.go:238,243`、
  `activity_service_turns.go:27-33`），但 Status 对 user/system 类活动按设计不写
  （`types.go:296-297`「不写 Status/Summary」+ `json:"status,omitempty"`），
  序列化为字段缺失；且遗留写路径 `AppendTaskActivity`（`task_store_comments.go:241`）
  INSERT 列完全没有 status/summary attention 行经该路径落库恒为空串。
  主列表已切 ActivityStore（`service_activities.go:187` 注释自述保 status），遗留行仍露。
- 「无法按 agent 产出过滤」属实，缺在呈现层：数据层 role/type 齐全，前端
  `splitConversationActivities`（`activityModel.ts:352` 起）只按 class 分流，不看 role/type；
  `run-view-graph.test.ts` 测的是 run 投影，与活动流可过滤性无关。

根因：直接是 status omitempty 与遗留双写路径；架构是单流对话模型无按作者切分维度。

影响：可观测性/易用性缺口，不影响功能正确性（role 分组对脚本消费方基本可行）。

修复：最小——user_message 落库 Status 显式 completed、遗留路径补 Status、前端分流加可选 role 过滤；
彻底——查询 API 支持服务端 `?role=&type=` 过滤、遗留写并入 ActivityStore、存量回填。
验收：`go test -run Activity` 断言新行 status 非空；前端 activityModel 新增过滤单测。

## #6 Router 汇报与磁盘/进程事实不符

**结论：部分属实（机制层可证，有个案记录）/ 具体事件无法核实。**

机制证据（子代理复核）：
- Router 事实输入全是本进程 DB 快照：提示词明示「看不到文件内容、shell 输出、agent 转录」
  （`router_prompt.md:6`），brief 回合开始时一次性构建（`router_brief.go:210-212,253-280` supervisionObservation），
  执行期间不刷新。
- 结算摘要 = Router say 自述原文直接充当（`activity_route_reply.go:92-95` 选定、
  `activity_route_say.go:52` 落库标 summary），落库前无磁盘/进程核对；存在性核验只在 complete_task 的证据门，
  不覆盖普通汇报回合。
- 无进程实时查询工具：`router_inspect_process` 全仓代码侧无实现（仅计划文档的 R5.2 规划）；
  探针未装配时 `Replying=false` 恒假且会被当事实读（`service_ports.go:224-247` 注释自述风险）。
- 个案：#78「长跑进程与投影脱钩，unknown/cancelled 与远端 PID 一直跑对不上」
  （`mann-chain-failure-analysis.md:40`），R5.1/R5.2 长期改进未启动（`:143`）。

具体某次汇报与事实不符的事件无逐次对照记录，**无法核实**——需当次 run 的 brief/decision 快照
与磁盘/进程实测对照。代码不能证实任何一次汇报造假，问题是缺少核验机制 + 输入可能陈旧。
复核补充（`evidence_failed_nodes` 字段语义已核）：定义在 `router_supervision.go:156-159`，
「只出现在 completion_blocked 事件回合」，由 `supervisionEvidenceFailedNodes`
（`service_completion_event.go:100-160`）构造——只收最新 attempt 停在 fail/unknown/waiting_user
且证据缺口未过的节点，FailureKind=evidence_failed；值源于 DB 节点行+完成报告，无磁盘复核，
且刻意不并入 FailedNodes 以免误读为运行失败。即该字段本身映射准确，风险在它之外的汇报自述层。

修复：最小——摘要落库前用证据门存在性检查核验摘要中的产物路径，未通过则标记「未经核验」降级；
探针未装配显式暴露 `replying_unknown` 而非 false；
彻底——落地 R5.2 `router_inspect_process` 只读工具，结算/重试决策前自动附带进程事实。
验收：探针未装配时 brief 输出 unknown 单测；#78 场景形态回归（远端进程存活时不盲目 retry）。

## #7 并发查询 database is locked (SQLITE_BUSY)

**结论：部分属实。**

- 属实面：kanban 任务库是全仓唯一未配 WAL/busy_timeout 的生产 SQLite 库——
  `task_store_migrate.go:89-93` 裸 `sql.Open("sqlite", path)` + `SetMaxOpenConns(1)`，全包无
  `PRAGMA journal_mode/busy_timeout`（默认回滚日志+busy_timeout=0，冲突立即报错）。
  G-ZL 后为设备单库（`task_store_migrate.go:25-38`），但 `taskStore(rootID)` 按 root 缓存 handle
  （`service_state_moves.go:214-238`），多 root 时进程内 N 个 handle 互撞且各跑一遍迁移。
- 不属实面：「cli 与 server 同库互锁」——cli 全包无 sqlite 打开，kanban 操作走 HTTP 网关
  （如 `agent_cli_schedule.go:55`）。进程内单 handle 靠 MaxOpenConns(1) 串行化不直接报 BUSY，
  故现象间歇。
- 对照组（做对的库）：session 库 `manager_sqlite.go:95-105`、controlsync `store.go:179-186`
  与 `store_migrate.go:14,47`、agentgw 审批库 `approvals_store.go:86-96` 均为 WAL+busy 5000。
- 已知门禁 flaky 记录（`kanban-gate-flaky-sqlite-io`）经核与 BUSY 无关（TempDir 清理竞态），
  无 kanban 生产库 locked 的记录登记。

根因：直接原因零 PRAGMA；架构原因是单库化后 handle 缓存键未收敛，且打开方式与仓内其余三库范式不一致。

修复：照 controlsync 范式——DSN 加 `_pragma=busy_timeout(5000)&_txlock=immediate`，
WAL 在 migrate 首步退避重试设置，handle 缓存改按文件路径单例。注意测试模板拷贝假设回滚模式
（`testutil/kanbantemplate.go:68-76`）。验收：双 handle 同文件并发写 500 次断言零 BUSY；
独占锁注入 2s 断言 5s 内排队成功。

## #8 CLI 一致性

**结论：部分属实（逐小项结论不同，子代理实测复核）。**

| 小项 | 结论 | 证据 |
|---|---|---|
| task get/list JSON 形状不一 | 部分属实 | DTO 同一（`kanban.TaskDetail{Task,Events}`，`task_store.go:134-146`），但信封不一（list `{"items":[…]}` `http_tasks.go:58` vs get 裸详情）且取数双路径（get-id 全表扫上限 500 `http_local_agent_tasks.go:38-42,112-155`、get-#N 按编号过滤 `agent_cli_task.go:159-166`）。根因：服务端无 `GET /api/tasks/{id}` 路由（`http_routes.go:161-186`），网关回退拼详情 |
| 无 task show | 属实 | 无 show 子命令，只有 get（`agent_cli_task.go:142` switch；实测退 2） |
| 无 workflow-run | 属实 | 顶层动词表 `agentCLIVerbs` 无此项（`agent_cli_core.go:19-22`），但服务端有全套路由 `GET/PUT …/workflow-run`（`http_routes.go:161-170`），CLI 未接 |
| 无 nodes | 不属实 | `nodes` 与 `node list|info` 都存在且同义（`agent_cli_core.go:200-275`）。handoff 此条不成立 |
| --help 不统一 | 属实 | 实测四种行为：根/task/session 等打印 usage 退 0；node/nodes/skill 把 `--help` 当子命令退 2；whoami/status 忽略 --help 直接执行；`mcp --help` 静默启动 stdio。根因：无统一 help 约定，`consumeLeadingGlobalFlag`（`agent_cli_core.go:95-114`）只剥部分全局标志 |
| 编号不单调 | 部分属实 | 按 root 独立取号（`task_store.go:40-57` 事务内 MAX+1 + `schema.go:142-144` 唯一约束），同 root 内严格递增不重号；但删最高号后可复用回退、跨 root 可同号（G-ZL 设备单库化有意为之，`task_store.go:47` 注释）。attempt 概念在 kanban/cli 非测试代码零命中，该子项无法核实（无此概念） |

能力面门禁：`TestSurfaceInventoryMatchesGolden` 实测通过（`ok`）；但 `cli_verbs` 段是硬编码
切片互比（`surface_inventory_test.go:23-42`），抓不到漏登漂移——加新 verb 必须同时改
`agentCLIVerbs`、golden 与文档，否则门禁红；漏登本身不会被检出。

修复：最小——服务端补 `GET /api/tasks/{id}`（`service_tasks.go:152` GetTask 已有，直接挂路由），
网关删 500 全扫；分发层统一拦截 `--help` 输出域 usage；补 `task show` 同源投影与 `workflow-run` 只读动词
（须同步 golden 与文档）；彻底——每 verb usage 表统一查表。编号若要全局单调需持久序列表，
按 G-ZL 的 per-root 设计属产品决策（最小修复是删尾保留墓碑或文档钉死语义）。

## #9 重启后 startup_ambiguous_side_effect 对账缺失

**结论：部分属实。**「完全缺失」不属实，对账机制存在且已上线；但有一条结构性空洞。

机制存在：启动同步对账（`workspace_build.go:220-221` 在 KickPending 前、
`service_recover_startup.go:39,46`），五类安全重排（`workflow_recovery.go:219-251`：
queued 未发、running 无会话、agent-done 只续 merge 不重发 `:198-217`、
写入扫描无写入 `:229-234`），不安全一律 unknown（`:253-265`），投影补齐与回填（`:317-332,420-466`），
`startup_reconcile` 事件按 RunID 幂等（`:291-301`）。

空洞（属实面）：
- 生产探针恒 `resumable=false`（`http_tasks_finish_teardown.go:231-237,267`），
  使 `workflow_recovery.go:226-234` 的 found&&resumable 分支生产不可达；found 时连写入扫描
  （只在 !found 子分支）都不进入——无存活复核（`WireSessionRunningProbe` 已挂但 recovery 不调用）、
  无转录尾帧对账。结果：重启后凡绑定过会话的 running 节点（最常见情形）一律
  unknown+waiting_user，人工看转录放行。该保守选择有计划背书
  （`docs/superpowers/plans/2026-12-08-restart-write-evidence.md:22-23` 不变量 2），非遗漏。
  复核补充：`sessionRunningProbe` 生产装配确实被挂上（`server/app/workspace.go:444`、
  `workspace_build.go:202`），读 StreamHub 活跃位——故 #3/#6 所述「探针恒假」只适用于
  recovery 的 SessionStateProbe 压两态，运行期巡检探针是真挂的；#9 最小修复
  （found 分支调 `sessionRunningProbe`）只是接线问题，不需新造探针。
- 终态任务跳过对账（`workflow_recovery.go:181-182`），终态下残留 open 行永不进本轮，
  回填只反查已有 unknown 行的 Run（`:321`），救不到。
- 写证据仅本机文件系统 mtime（`workflow_recovery_write_evidence.go:20-72`），远端不可达即 unknown。

与 #3 的耦合：#9 把一切带会话重启打成 unknown → #3 的 unknown 重试门（只读转录）放行 →
旧回合在远端未死透即双写。两项同根：控制面用本地视图冒充全局真相，无围栏令牌。

修复：最小——found 分支补中间档（探针在跑→跳过留巡检收口；不在跑且无写入→
`startup_no_write_evidence` 重排），终态任务 open 行至少标 unknown 触发回填；
彻底——turn 意图日志 + 探针三态化（不存在/已结束/仍在跑）+ 跨进程租约复核。
验收：表驱动重启场景五类各一例（在跑不断言 unknown、无写入重排、终态残留行被标、
远端不可达维持 unknown）。

## 「已确认不属于 MindFS」的 3 项——归因确认

**无法核实具体三条。** 原因如实说明：本轮任务留言只给了概括（「已确认不属于 MindFS 的 3 项」），
三条的具体内容不在当前会话输入中，仓库内也未找到对应的 handoff 原文文件
（`docs/plans/2026-12-15-*` 四份当日计划均无此清单）。因此无法逐条表态同意/不同意，
需要 handoff 原文补齐后再确认。

在补齐之前只能给出判定框架，供原文到达后速判：凡症状在上游 CLI 本体
（claude/codex 进程行为、SDK 回包语义）、操作系统/网络层（ssh、WSL 保活、磁盘挂载）、
或外部中转（llmux usage、模型上游）可由本机 Lite 实测复现且 MindFS 代码路径不经过该环节的，
归「不属于 MindFS」成立；凡症状要经过 kanban 的投递/对账/证据门/DB 层，
则与本报告 #1/#3/#4/#7/#9 的代码事实相关，不能整体排除。
如需我现在判定，请把三条原文贴入或指明其在仓库中的文件路径。

## 建议修复顺序汇总

1. **P0-a #3 最小修复 + #9 最小修复同批**：同根（探针恒假→unknown→双写），
   先透传 claimed 与 unknown 硬门，再补 found 分支中间档；test 模板注意 WAL 切换影响。
2. **P0-b #1+#2 同批**：停止车道与 cancel 解绑是同一条叫停链路的两半，拆开修只恢复一半。
3. **P1 #7**：成本最低、全仓唯一裸奔库，照 controlsync 范式即可，建议随第一批带上。
4. **P1 #4 残余硬点**：承接 mann-chain 计划 R5.1/R5.2，两处小改。
5. **P2 #5（待核实）/#8/#6**：体验面与长期项；#6 依赖 #9 探针三态化，应排在 #9 彻底修复之后。

> 本报告为只读分析，不含已执行修复。等审批后按上述顺序执行，每批附对应测试。

---

## 增量勘误（2026-12-16 用户裁决后深查）

> 基线仍为 HEAD `6659c39d`（含当日三提交 G-ZL×2、G-ZI 等）。本节只记
> 「深查后结论变更」与「新增裁决落点」，原逐项结论不回改，便于对照。

### A. pause/stop 现状与统一口径（用户裁决：统一一种，在途立刻停）

现状实测（`service_terminate.go:1-33`、`workflow_runtime.go:149-175`、
`service_run_moves.go:14-85`、`types.go:17-23`）：

- 任务状态枚举：pending/running/waiting_user/paused/success/fail/cancelled 共七个。
  其中 `paused` 与「终止后回 waiting_user」是**两个语义相近的停靠态**并存，这是
  handoff「暂停后还在跑」与「终止能停但回不到暂停」双困惑的根。
- Pause：置 paused + pending=false 停新领取，注释明言「deliberately lets the in-flight
  node reach its terminal state… killing a turn here would turn a pause into a lost attempt」。
- Terminate：走 `stopWorkflowRunToWaitingUser`（`workflow_runtime_router_cancel.go:98-120`：
  cancelOpenWorkflowNodeRuns 两扫一停 driver）停掉在跑回合，最终态 waiting_user，
  不经 paused。与 Cancel 的区别只在「终态 cancelled vs 回 waiting_user」
  （`service_terminate.go:9` 注释自述），停活实现已共用。
- 直连任务（无 Run）只有 pause-paused 一条可停路径：Pause 置 paused 不打断直连回合；
  Terminate 才走 `TerminateDirectTurn`（`activity_terminate.go:15`）软中断回合。
- Router 侧已有 cancel_node/cancel_run 动作（`router_types.go:260,283`），但门控在
  supervision（前 #2 已核），off 时不可用——用户裁决的「Router 停止 worker/node」
  能力=把此既有动作下放为常开，不需新造。

统一方案要点（建议，等审批执行）：
1. **操作面统一为「停止（Stop）」一个状态**：paused 与 terminate 落点合并——
   Stop=中断在途回合（复用 stopWorkflowRunToWaitingUser/interruptWorkflowNodeRuns）+
   回收进程组（见第二份报告 §1：现行 CancelCurrentTurn 只软中断、不杀进程组、NodeRun 无 pgid，
   需在 agent 池加 TerminateSession(withGroup) 端口并落 pgid）+ 状态回 waiting_user
   （保留可续聊，不变 cancelled；cancelled 终态删除动作保留为独立「取消任务」）。
2. **resume 保留**：Stop 后 Resume=waiting_user 时走现有 RetryWorkflowTask
   （`service_run_moves.go:37-48` 已有路径），直连走 RunNow 派发（`:78-85`），不新增状态。
3. **paused 状态值退役**：枚举删 paused，存量 paused 任务在迁移时改 waiting_user；
   CLI `--help` 与前端按钮同步（pause 动词改名 stop 或保留别名一版）。按「不要过度复杂化」
   不引入 stop_requested 中间态——中断是同步完成的（stopWorkflowRunToWaitingUser 已同步两扫）。
4. **Router 常开 cancel**：cancel_node/cancel_run 摘 supervision 门控（同前报告 #2 最小修复），
   这即用户要的「Router 停止 worker/node」；进程组回收在其下游 agent 层实现。

### B. 「任务消失/编号变化」归因核实（用户判断：单库化临时问题）

**部分属实，拆成四条分别定性：**

1. **任务看起来消失（root not found / 列表为空）——临时表象，非数据丢失。**
   G-ZI（`92345bdf`，2026-12-15 01:32）已定位同类现象主因：登录态丢失时请求不带
   `user=`，服务端回落主账户，主账户注册表无该项目 → GET /api/tasks 回错。
   该类与设备单库无关，修法是补 404+根诊断文案（已上线）。单库化后
   `taskDBPath` 只认设备单文件（`6659c39d` 说明：改走 `MindFSConfigDir()/task-kanban.db`），
   没启动新进程或没重启的旧实例仍指旧 legacy 库路径，看起来像任务消失——重启至新二进制即恢复，
   数据在设备库里。
2. **编号变化（同一任务 #N 变了 / 出现重复号）——结构性变化，不是临时问题。**
   G-ZL 两步（`70a03712` 按 root 取号+唯一索引、`6659c39d` 设备单库）把编号从
   「per-DB 取号」改成「per-root 取号」（`task_store.go:39-57` MAX+1 WHERE root_id、
   `task_store_migrate.go:292-333` backfill 同口径、唯一索引 `(root_id,task_number)`）。
   合并前各 root 库各有 #1..#N，合并后按 root 独立编号必然出现「同一用户界面里
   不同项目同号、或合并后某 root 的号段整体平移」。这将**长期存在**，不是迁移残留——
   报告前版 #8「编号非单调」结论维持，但归因修正为「G-ZL 设备单库化的有意设计」，
   不必再按缺陷修复；仅需 UI/CLI 明示作用域（#N 必须带 root 才唯一）。
3. **合并脚本本身的完备性——已闭环，非缺口。** 一次性合并脚本
   （`70a03712` 引入、按表 ATTACH、tasks 按 (root_id,task_number) 预检冲突、冲突整批回滚、
   提交说明「数据已合并」后于 `6659c39d` 删除脚本），数据已进设备单库。
   残留：旧实例未重启指向旧库属部署时序问题，收尾靠统一重启。
4. **后续真实风险（与单库化无关，维持前版结论）**：设备单库单文件被多 root handle 共用
   是前 #7 的触发面之一；编号 MAX+1 在多 handle 下靠 MaxOpenConns(1) 串行单进程，
   跨进程（双开实例）靠唯一索引兜底、撞号即报错而非静默——此部分前 #7 结论不变。

### C. 其余「缺口/暂缺」深查更新表

| 报告原结论项 | 深查结果 | 定性 |
|---|---|---|
| 前#8「无 nodes」 | `nodes`/`node list|info` 存在（`agent_cli_core.go:20,200,257`），handoff 该条不成立 | 已实现（勘误） |
| 前#8「无 workflow-run」 | CLI 仍无，服务端路由齐（`http_routes.go:161-170`） | 真缺口 |
| 前#8「get/list 形状」 | 仍信封不一+双路径全扫 500，未变 | 真缺口 |
| 前#8「--help 四行为」 | 仍属实（nodes 无 help 分支 `agent_cli_core.go:259-275`） | 真缺口 |
| 报告2 §4.1「无 gate CLI」 | 仍无（全 CLI 搜 human-gate 零命中），后端两套端点并存 | 真缺口 |
| 报告2 §2「无 delivered 态」 | 仍无独立 delivered；状态推进无 CAS 单调约束维持 | 真缺口 |
| 报告2 §3「无 graph hash」 | 仍无（GraphHash/content_hash grep 零命中） | 真缺口 |
| 报告2 §5.3「无 finding 状态机」 | 仍缺（Finding 类型/accepted_risk 零命中），验收项 open/met 近似维持 | 真缺口 |
| 报告2 §6「safe_to_delete 不存在」 | 仍不存在（grep 零命中） | 真缺口 |
| 报告2 §6「cancel 不关 worktree」 | 维持（明文 leave alone） | 真缺口（与统一 Stop 同批） |

「最近是否已实现」的总判断：除 nodes 与编号设计变更外，两份报告的主要缺口在
G-ZL/G-ZM/G-ZN 三日高强度迭代后**无一被顺带修复**——这三批提交聚焦投递崩溃、
证据门路径与单库化，未触及 gate/CLI/hash/finding 面。故报告结论仅需上述勘误，
无需推翻。

### D. 统一 pause/stop 后仍需用户拍板的决策点（建议版）

1. **paused 存量与 UI 入口**：A) 状态枚举直接删 paused（存量→waiting_user），
   CLI/前端 pause 按钮改名「停止」，旧 pause 命令一版别名后退役【建议】；
   B) 保留 paused 值但语义改成 stopped（改名不改值）——省迁移、留旧名误导；
   C) paused 与 stop 双留仅改 pause 行为——与「统一一种」裁决冲突，不推荐。
2. **Stop 时在途回合的收尾形态**：A) 落 cancelled 行（可审计、与现 cancel_open 一致）【建议】；
   B) 落 unknown（须再对账）——无谓增加对账负担，不推荐；
   C) 落 waiting_user 节点行——语义混乱（节点不是等用户、是被停），不推荐。
3. **进程组回收的强度**：A) 软中断 10s 超时→SIGTERM 进程组→SIGKILL（NodeRun 落 pgid+回收事件）【建议】；
   B) 只软中断不杀（维持现状）——与裁决「回收在途进程组」不符；
   C) 立即 SIGKILL——可能丢最后写盘与 flush，不推荐。
4. **Router cancel 常开的预算**：A) 摘门控但保留「一轮至多一个 cancel」互斥（现校验已有）【建议】；
   B) 完全无预算——一次误判回合可连停多节点，不推荐；
   C) 维持 supervision 预算整套——与常开冲突，回到原门控，不可行。

---

## 最终收敛方案 FINAL_PLAN（2026-12-16，用户五点反馈后）

> 本节取代上文 D 节四项决策的「建议版」口径：决策 2（停止）与决策 4（cancel 预算）
> 按用户反馈放宽/降级；新增 HumanGate CLI 批准需求。仍为方案，等用户拍板范围后开工。

### 0. paused 存量迁移是什么意思（决策 1 说明）

paused 是 `tasks.status` 列的枚举值之一（七态：pending/running/waiting_user/paused/
success/fail/cancelled）。「存量迁移」指：库里现有 status='paused' 的任务行（以及运行时
投影里把 Run 状态读成 paused 的路径）在新语义下改写成 waiting_user；`workflow_node_runs`
本身没有 paused 这个状态值（节点状态是 queued/running/waiting_user/…），所以不涉及节点行，
只涉及 tasks 一张表的 status 列与读该列的代码（投影、brief 注入、driver 步首闸）。
为什么需要：paused 退役后若库里还留着 paused 值，driver 与列表会读到一个不存在的语义，
必须一次对齐；量级极小——2026-12-16 只读实测本机真实库（mode=ro）：tasks 共 246 行，
status 分布 success 237 / cancelled 7 / running 1 / waiting_user 1，**paused 0 行**，
全库当前没有一行需要搬；迁移代码仍要写（其他节点/账户库可能有），做成启动期一次性
`UPDATE tasks SET status='waiting_user' WHERE status='paused'`，幂等、量再大也只扫一列。
可逆性：问题——paused 的原始意图（停领取、在途跑完）若统一后被改成 waiting_user+已停，
数据上无法区分「旧 paused」与「新 Stop 落点」，语义上也无需区分（两者在新模型是同一物）；
Rollback 路径是把枚举值加回并按 update 影响行反改，实践上不需要。故迁移=删枚举值+
启动 UPDATE+存量行自然落 waiting_user 三行事，无数据风险。

### 1. 停止方案降级：最简实现（决策 2 修订，撤三级回收）

用户口径：只要停止 agent 运行，不要进程组回收复杂度。现有 cancel_open 链已覆盖到哪：
`stopWorkflowRunToWaitingUser`（`workflow_runtime_router_cancel.go:98-120`）里
`cancelWorkflowNodeRuns(includeWaitingUser=true)` → `interruptWorkflowNodeRuns`
（`workflow_runtime_cancel.go:59`，行级 10s 超时）→ api 层 `CancelWorkflowNode`
（`appcontext_workflow.go:247-255`）→ `CancelSessionTurn` → 适配器 `CancelCurrentTurn`
（发 Interrupt/turn.Cancel，Claude/Codex/ACP 三后端均有）。到此为止 agent 回合已停、
NodeRun 落 cancelled、投影同事务、driver 两扫停 claims——**agent 层面停止已完备**。
缺的只有两点，均不在进程组：①pause 入口不走这条链（见下统一方案）；②agent 若无视
Interrupt（个别 CLI 卡在工具子进程），现行只有回合看门狗兜底收口账本，进程可能还活着——
一句话风险：残留子进程继续写盘的窗口存在，接受（用户已裁定可接受，不做 pgid 登记与 SIGKILL）。

最简统一方案（决策 1+2 合并）：
- `Service.Pause` 改名为 Stop，内部直接调 `stopWorkflowRunToWaitingUser`
  （workflow 任务）或 `TerminateDirectTurn`（直连任务），删 paused 落点；
  CLI `mindfs task pause` 改名 stop（保留一版别名），前端按钮同改。
- `StatusPaused` 枚举删除（见 §0 迁移），读 paused 的投影点统一改 waiting_user。
- 不加 pgid 列、不加进程组回收、不加中间态。验收：running 任务 Stop 后在途回合
  即时收敛 cancelled（10s 内）、任务回 waiting_user、Resume 可续；直连任务同理。

### 2. Router cancel 预算放宽（决策 4 修订）

现状约束在 `router_supervision_actions.go:140-152`：每轮至多一个 cancel 动作，
且 cancel 不得与其它非 say/notify 动作混排。放宽口径（最简）：
- 去掉「至多一个 cancel」上限：删除计数校验，允许一轮 cancel 多个节点
  （cancel_node 对多个 node_run_id 逐个执行，apply 层已有逐行 interrupt+落行，去循环即可）。
- 保留防误触的最小保护：仍require supervision 块或 open 节点清单非空（validateCancelAction
  的归属/人门校验不变）；cancel 与其它写动作混排禁令保留（防一轮里又停又改模型），
  say/notify 仍可同轮。这一条不引入新状态。
- 仍与决策「摘门控」合并做：cancel 三档从 supervision 块要求下放为「brief 有
  LatestRun/open 节点即可用」，预算只剩混排禁令。

### 3. Router 对 worker 观测能力评估（#1 排队状态、#6 汇报准确性）

能看的（已有，2026-12-07 后三档注入）：
- brief 决策时注入 open/failed/unknown/evidence_failed 节点状态行（supervision）+
  三档进度（最近正文 600 字、最近工具调用 3 条、在途工具名，
  `router_progress_inject.go:17-25` 挂进节点状态，读不到留空不冒充，挂上非空置 TranscriptEvidence）；
- 可按需调 `router_read_session` 读本任务会话转录（`router_read_session.go:97`，offset 翻页）；
- `router_inspect_run` 看 Run 节点终态与输出摘要（上限 4000 字/节点，`router_tools_inspect.go:11-12,58-79`）；
- `router_inspect_run_graph` 看图与节点 prompt。
看不到/限制（具体缺口）：
1. **无结构化排队状态**：留言队列状态（queued/consumed/failed）Router 无视图——
   brief 不带交付回执，续聊何时被节点消费只能靠下轮 brief 的节点状态行间接猜（对应送达回执缺口）。
2. **进度是快照不是流**：注入只在 turnBrief 决策时取一次（`router_progress_inject.go` 注释明言
   不进 supervisionObservation、8KiB 事件信封上限），回合执行期间不刷新；决策时若节点刚起工具调用，
   brief 里是上一拍的正文。
3. **worker 进程存活无探针**：Replying 来自本进程 StreamHub 活跃位（`router_supervision.go:230`），
   远端 worker 进程活/死 Router 看不到（无 inspect_process 工具，全仓零命中）；
   只能读转录尾帧猜——#6 汇报不符的机制根还在这一层。
4. **看不到文件/目录实况**：brief 无 worktree 文件清单、commit 存在性；Router 断言「已提交/已写文件」
   无核对通道（#6 的另一半）。inspect 类工具上限 4000 字、只给摘要。
5. **转录深度靠自觉**：router_read_session 存在但模型常不调（#78 复盘：63% 决策不调），
   校验层只据 TranscriptEvidence 判「读没读过」，不判读对没读全。
6. **延迟**：事件触发→决策最短一拍事件扫描间隔；turn_heartbeat 是 30 分钟级事件
   （`router_task_health.go:31-32`），长回合无帧输出时 Router 的在途工具行可能 stale 数分钟。

对 handoff 条目的影响：§2 的排队状态机缺口在 Router 侧表现为「不知留言是否已消费」，
最小补法是 brief 注入本任务近 N 条留言的 delivery 状态行（复用 continue_requests 表，
不新增表）；#6 的不符根因在进程存活与文件实况两块缺口，brief 注入进度已缓解正文侧，
剩余需 inspect_process 探针（第二份报告 §8 已登记为长期项 R5.2），本档不做。
本轮建议的最小观测改进（并入本批）：
- brief 新增 `pending_deliveries` 字段：本任务 queued 留言数 + 最近一条的 node_run_id/状态
  （让 Router 汇报「留言已送达/在排队」有据）；
- inspect_node 输出摘要上限 4000→单节点详情已够（`router_tools_inspect.go:11`），暂不动。

### 4. HumanGate 外部 CLI 批准/拒绝（新增需求）

现状（深查）：后端双链——工作流门 `POST /api/tasks/{id}/human-gate`
（`http_task_human_gate.go:17-52`，入参 root_id/node_id/decision/comment_id/note，
已决/未等待回 409、未找到 404、参数错 400）与 agentgw 审批卡
`POST /api/approvals/{id}/decide`（`http_approvals.go`，带 browserToolSurfaceDenied：
有 caller token 或 X-MindFS-Local 写头即 403 防自批，`:132-142`）。
CLI 侧无任何 decide 子命令（`agent_cli_task.go:17-40` 动词表无 approve/reject；
pending_approval 只打印 approval_id 提示等待 `agent_cli.go:385-386`）。
鉴权边界深查结论：HumanGate 端点**无**工具面检查、无身份参数透传，决定落库 actor 硬编码
`"user"`（`task_store_workflow_human_gate.go:163`）；agentgw 面有工具面拒+真实 userID
（`approvals_types.go:53,70-72`）。两套面不对称是既有事实。

方案要点（最小实现路径，默认权限口径供确认）：
- CLI 新增 `mindfs task gate approve|reject <task_ref> --node <node_id>
  [--note <文本>] [--confirm] [--reason <原因>]`，直调现成 human-gate 端点
  （POST + root_id/node_id/decision/note），响应含 node_run 投影；退出码分
  0=已决、409=已决过、404=无门，与 HTTP 对齐。
- **默认权限口径（请用户确认，这是权限类变更）**：CLI 调用必须走本地 CLI 写头通道
  （X-MindFS-Local），与 agentgw 同口径——即「人工在主控机执行的 CLI 命令」可批，
  **带 caller-token 的 agent 面调用禁批**（复用 browserToolSurfaceDenied 同款判断，
  403 自批拒绝）；本地单用户部署下主控即本人。
- 落库 actor 改记调用方身份：CLI 通道记 `cli:<user>`（取 RuntimeUserID 或本地账户名），
  不再硬编码 "user"；note 进 Payload。证据哈希不进本档（§4.2 彻底项另行）。
- 验收：CLI approve→下游 claim 执行、reject→cancelled 终态；带 caller token 调同端点 403；
  重复决定 409；无门节点调用 404。无浏览器环境可闭环（现行不能）。

### 5. 最终收敛方案：范围档位与实施

按「不要过度复杂化」分三档，建议用户拍板取哪档：

**A 档（最小闭环，建议本批）**：§1 Stop 统一（含删 paused 枚举与启动迁移）；
§2 Router cancel 摘门控+去每轮一个上限（混排禁令保留）；§4 gate CLI approve/reject
（默认口径见上、需确认）；§3 brief 加 pending_deliveries。改动面：
`service_run_moves.go`、`workflow_runtime.go`（Pause 删除）、`types.go`（枚举）、
`task_store_migrate.go`（一次性 UPDATE）、`router_supervision_actions.go`（门控+计数）、
`router_brief.go`/进度注入（pending_deliveries）、`cli/cmd/agent_cli_task.go`（stop 别名+gate 子命令）、
`http_task_human_gate.go`（身份透传+工具面拒）、`types.go`（brief 字段）。
测试：Stop 三条验收（在途收敛/直连收敛/Resume 续跑）；cancel 多节点一轮；
gate CLI 三态（approve 推进/reject 终态/403 自批）；存量 paused 迁移单测
（造 paused 行启动后断言 waiting_user）；brief pending_deliveries 快照断言；
`go test ./internal/kanban -run 'Pause|Stop|Cancel|HumanGate|Brief' -count=1` +
CLI `--help` 与 gate 子命令 smoke。

**B 档（A + 证据门残余）**：加前报告 #4 的提示词对齐（`router_prompt.md:74` 改文案，
零代码风险）与相对路径多根命中（`workflow_completion_rules.go` 相对分支试全部允许根）。
验收：兄弟工作树相对路径证据通过用例。

**C 档（下批，非本轮）**：#7 WAL/busy_timeout 照 controlsync 范式、#9 found 分支接
sessionRunningProbe、§3 GraphHash 与节点级 lease、§5 finding 对象化、§2 CAS 状态机。
理由：均有独立验收场景，与本批无耦合，不捆绑。

实施顺序（A 档内）：
1. Stop 统一（含枚举迁移与 CLI 改名）——先行，面最大、其余项都依赖其落点；
2. Router cancel 放宽——依赖 1 的停活语义对齐；
3. gate CLI——独立链，可与 2 并行，但鉴权口径须先确认；
4. brief pending_deliveries——最后，纯只读加字段，回归面最小。

> 仍为方案，未写代码。等用户拍板：取 A/B 哪档、gate 默认权限口径是否接受、paused 退役方式。

## FINAL_PLAN 修订 v2（2026-12-16，用户两点修正后）

> 本节改写 §0、§1、§2、§3 的部分结论与 §5 的档位/顺序中与「cancel 终态 / pause 中间态」
> 及「worker 探针」冲突的部分；§4 HumanGate 外部 CLI 批准保持不变。仍为方案，未写代码。

### 6. cancel / pause：概念边界、状态机与命名

#### 6.1 三个状态不许混用

| 概念 | 含义 | 状态值 | 谁能推进 | 是否可逆 |
|---|---|---|---|---|
| **cancel** | 整个任务不要了，**终态** | `cancelled` | `task cancel`（需确认） | 否 |
| **pause** | 执行全停，**中间态**，现场保留 | `paused` | `task resume` | 是 |
| **waiting_user** | 等用户回答/审批，不是操作员暂停 | `waiting_user` | 用户留言、gate 决定 | 是（但语义不同） |

现状代码里 `paused` 已经天然是「操作员闸」，与新模型同向，不需要改枚举：

- driver 两道硬闸：`workflow_driver.go:46`、`workflow_driver_loop.go:269` 都明确
  「paused/terminal 不再认领节点，在飞节点允许自己收尾」；
- 状态投影不覆盖操作员状态：`activity_service_task_status.go:18` 在 `previous == StatusPaused`
  时直接返回；
- 用户留言不复活 paused：`service_user_turn.go:50-53` 返回 `ErrTaskPaused`，
  必须显式 resume；
- `isTerminalStatus` 不含 paused（终态集合是 success/fail/cancelled），任务查询照常可见。

这四条一起决定了：**paused 保留并重定义为「可恢复中间态」，此前「删枚举 + 存量迁移」的方案作废。**

#### 6.2 状态机（只列操作员动作，不含 agent 结果）

```
pending ──start──▶ running ──pause──▶ paused ──resume──▶ running
                     │  ▲                  │
                     │  └────resume────────┘
                     ├──finish──▶ success
                     ├──fail────▶ fail（可 retry/resume）
                     ├──cancel──▶ cancelled（终态，不可逆）
                     └──wait───▶ waiting_user ──pause──▶ paused
waiting_user ──cancel──▶ cancelled
paused ──cancel──▶ cancelled
```

规则：
1. `pause` 只从 `running` / `waiting_user` 进入；`paused` 幂等。
2. `resume` 只从 `paused` 进入；`resume` 对非 paused 返回明确的 `ErrTaskNotPaused`（不静默）。
3. `cancelled` 是唯一终态 cancel；不得从 paused 之外的路径被「stop」误写。
4. `terminate` 不再有独立落点：现状是「停活 → waiting_user」（`service_terminate.go:5-8`），
   与新 `pause` 只差落点状态。收敛为 `pause` 的**弃用别名**（API 路由保留、转发 Pause、
   返回弃用提示；CLI usage 改写；前端「终止」改「暂停」），一版后删除。
   `waiting_user` 只由 agent 提问、HumanGate、审批链产生。

#### 6.3 pause 的「立刻停活」实现（沿用现有机制，不碰进程组）

现有可复用件：
- 工作流中断：`interruptWorkflowNodeRuns`（`workflow_runtime_cancel.go:59`，有界取消，默认 10s）；
- 直连中断：`sessionTurnCanceller` 端口（`service.go:87-89`，装配在 `workspace_build.go:205`），
  `Terminate` 已经用它打断直连回合；
- 状态粘滞：先写 paused 再打断，晚到的失败回调改不动任务状态（`activity_service_task_status.go:18`）。

Pause 算法（两态各一条，均为现有调用组合）：

**工作流任务**
1. CAS `running|waiting_user → paused`；
2. 取出 open node runs，`interruptWorkflowNodeRuns` 有界打断；
3. 在节点收尾锁内，把仍为 `running` 的行落成 `unknown`（事件 `node_interrupted`，
   原因 `operator_paused`）——`unknown` 是既有可重试状态，且语义正确（副作用不明）。
   已被回调先写成 success/fail 的行不覆盖。

**直连任务**
1. CAS → `paused`；
2. `sessionTurnCanceller(ctx, rootID, mainSessionKey)` 打断当前回合。

不引入进程组/PGID 回收；残余风险只有一条：adapter 忽略 Cancel 时回合会自己跑完并落结果，
但任务仍是 paused，driver 不再认领，不会扩散。

#### 6.4 resume 的续跑语义

`Resume`（`service_run_moves.go:33-78`）已有骨架：工作流任务无条件走 `ResumeWorkflowRun`
（`service_run_moves.go:59-65`；后者置 running、唤醒同一 run，`workflow_runtime.go:177-190`），
非工作流置 running 并派发排队留言（`:67-76`）。缺的是唤醒前为暂停打断的行补 attempt：

1. **工作流**：resume 前，对最新 run 的最新 attempt 中状态为 `fail|unknown` 的节点
   **逐个** `CreateWorkflowNodeAttempt`（暂停打断的 parallel 批次可能多于一个；
   `RetryWorkflowTask` 只处理第一个且要求 task=fail/waiting_user，不能直接复用）；
   `waiting_user` / `queued` 行不动（不吞掉用户问题、不重发未发车节点），然后 wake driver。
2. **直连**：只置 running；有排队留言就派发，没有就等用户下一条消息。
   **不合成「继续」假留言**——避免污染转录与身份链；代价是直连 resume 在无新消息时是空转，
   这是有意选择。

#### 6.5 存量行怎么处理

- 只读实测（`~/.config/mindfs/task-kanban.db`，mode=ro）：tasks 246 行，`paused = 0`；
  workflow_node_runs 无 paused 状态（success 287 / waiting_user 28 / fail 23 / cancelled 21 /
  unknown 13 / skipped 1）。
- 因此：**无存量迁移、无回填脚本、无枚举转换**。唯一 1 条 waiting_user 任务保持等待语义。
- 历史迁移注释里「paused 归入 running」属于旧库一次性转换（`types.go` 注释），当前迁移代码
  已不再折叠 paused（`task_store_migrate*.go` 无 paused 分支），新 paused 不会被下次启动改掉。

#### 6.6 命名与动作映射

| 层 | 现状 | v2 |
|---|---|---|
| HTTP | `POST /api/tasks/{id}/pause`、`/resume`、`/terminate`（`http_routes.go:190-195`） | pause/resume 语义升级；terminate 转发 pause + 弃用头 |
| CLI | `task start\|pause\|resume\|complete\|cancel\|terminate`（`agent_cli_task.go:23`） | terminate 标 deprecated；usage 与 golden 同步 |
| Router | `cancel_run`（停活→waiting_user）、`resume_run`、`cancel_node`、`cancel_task`（`router_types.go:239-292`） | `cancel_run` → `pause_task` / `pause_run`（旧名一版别名）；`resume_run` 保留并承接 pause；`cancel_node` 保留为「放弃本次尝试」（attempt 级，不是任务 cancel）；`cancel_task` 仍是唯一任务终态动作 |
| 事件 | `run_cancelled_by_router`（`workflow_runtime_router_cancel.go:90-93`） | 新事件 `run_paused_by_router`；旧事件继续按 pause 处理，避免历史队列报错 |
| 前端 | 「终止」按钮 | 「暂停」；paused 卡片提供「恢复」 |

预算修订（承接 §2）：`pause/resume/skip/set_node_model/set_node_session` 是**可逆且强校验**的
执行层动作，**不计入**「一轮一次 cancel」预算；保留的硬约束只有 `cancel_task`（终态）与
`finish_worktree`（合并）一轮各一次。改动点就是 `router_supervision_actions.go:146-152`
把计数对象从 `cancel_node/cancel_run/cancel_task` 收缩到终态动作。

### 7. worker 探针与实时进度

#### 7.1 现状（为什么 Router 现在「看不清 worker」）

| 已有件 | 事实 | 局限 |
|---|---|---|
| `sessionRunningProbe`（`service_ports.go:204-210`，`http_tasks_finish_teardown.go:278-282`） | StreamHub 活跃位，能答「会话此刻是否在回复」 | 只有 bool，无水位/工具/排队数；且只用于 worktree 收尾 |
| 健康巡检（`router_task_health.go:27-35`） | 停滞 10 分钟、心跳 30 分钟、同现场 5 分钟一桶；只读非终态任务 | 是**报警节拍**，不是实时视图；一拍一次，不能给 brief 提供秒级状态 |
| `nodeProgressView`（`router_progress_inject.go:69+`） | 读磁盘转录得到最近正文/工具/在途工具 | 依赖 `Supervision` 块：`router_brief.go:246-286` 只在 `mode != off` 时挂，`attachNodeProgress` 否则空转（行 283-286 注释明说） |
| Router 动作闸 | `validateSupervisionActions`：retry/resume 等无监督块直接拒绝（`router_supervision_actions.go:55-86`；`router_coordinate_evidence.go:67-75`） | 「看不见」与「不能动」被绑成同一个开关 |

结论：#1 的「排队不可见」和 #6 的「汇报与事实不符」有一半是**观测面缺失**，不是决策错误。

#### 7.2 ExecutionProbe（只读端口，装配期注入）

```
ProbeExecution(rootID, taskID) ExecutionSnapshot
  task_status, run_id
  nodes[]: node_id, attempt, status, session_key, model,
           alive(bool), replying(bool),
           last_output_at, idle_seconds, stale(bool),
           queued_deliveries(int)
```

实现只用现有事实源，不新增进程探测：
- `alive` / `replying`：`sessionRunningProbe` + 会话 turn 活跃位；
- `last_output_at`：`routerTranscriptReader` 的**元数据**水位（最近块时间），不读正文；
- `queued_deliveries`：`continue_requests` 中 `queued` 计数；
- `model` / `session_key` / `attempt`：node run 行本身。

`stale` 的判据显式化：水位缺失或超过 2× 心跳窗口 → `stale=true`，brief 里必须写成
「未见回包」，禁止推断成功或失败。

#### 7.3 实时进度怎么进 brief

- **事实与决策分离**：每次 Router 回合都挂 `ExecutionSnapshot`（新 brief 块，例如
  `execution`），**不再以 supervision=on 为前提**；`Supervision` 继续只表达调度水位与
  「是否允许 Router 决策」。这是把 `router_brief.go:283-286` 的依赖倒过来。
- **刷新节拍**：健康巡检对 `running` 任务的活跃水位刷新缩到 30–60s（一次 row 查询 +
  内存水位，成本可忽略）；**事件节拍不变**（停滞 10min、心跳 30min、5min 桶），
  避免每 30 秒唤醒一次 Router 烧 token。
- **不新增推送通道**：前端进度继续走现有 activity/WS 事件流；Router 侧是「回合快照 +
  事件唤醒」，不追求帧级同步。
- **cap 约束**：brief 8KiB/24KB（`router_brief_cap.go`）下只带水位、空闲秒、排队数、
  模型/会话键；转录正文仍只走 `router_read_session` 显式读取。

#### 7.4 Router 的 worker 控制面：动作集与边界

| 动作 | 层 | 状态 | 校验/边界 |
|---|---|---|---|
| `retry_node` | node/attempt | 已有 | supervision 块 + open 节点 |
| `skip_node` | node | 已有 | 图合法性（不绕过后置依赖检查） |
| `set_node_model` / `set_node_session` | node | 已有 | 只改下一次 attempt 的配置，不动在飞回合 |
| `cancel_node` | attempt | 已有 | 放弃本次尝试 → 行 cancelled；不是任务 cancel |
| `pause_task` / `pause_run` | task/run | **新** | 只对 running/waiting_user；走 Service.Pause（先停活后落状态） |
| `resume_task` / `resume_run` | task/run | 已有/扩展 | 只对 paused；走 Service.Resume（补 attempt 后 wake） |
| `cancel_task` | task | 已有 | **终态**，一轮一次 + 明确理由，与 pause 分开确认 |
| `complete_task` / `record_acceptance` / `create_approval` / `finish_worktree` | 任务/验收层 | 已有 | 受证据门约束，不经 worker |
| `patch_run` | run 定义 | 已有 | 只改 spec/参数，不改执行状态 |

边界规则（写成代码注释 + 测试）：
1. Router 只能调用 kanban Service 的具名动作，**不得直接写 tasks/node_runs/continue_requests**；
2. 执行层动作必须以 `ExecutionSnapshot` 为前提校验（pause 要求有活跃回合，resume 要求 paused，
   set_model 要求有 open attempt）；
3. 「不越过 worker」= 先由执行层停活，再由任务层写状态（顺序固定：interrupt → 落状态），
   任务级字段不因 Router 意图被直接改写；
4. 终态动作（cancel_task）是唯一 destructive 任务动作，保留一轮一次；可逆动作不限次。

#### 7.5 与 #1、#6 的关系

- **#1（排队/长回合）**：`queued_deliveries` 与 `replying/alive` 进 brief 后，Router 第一次
  「看见」排队中的留言；在 steer 适配器缺失（`SteerCapability` 零实现）期间，正确动作是
  `pause_task → 答话/投递 → resume_task`，而不是反复 deliver 撞 FIFO。pause 的可逆性正是
  这条路径成立的前提。
- **#6（汇报准确性）**：`say` 之前先对 snapshot；`stale` 时用「未见回包/可能仍在跑」，
  不得断言完成；`evidence_failed_nodes` 继续只作证据，不因为 Router 汇报而改写。
- **#3（并行重复 attempt）**：探针的 `alive+attempt` 让 Router 能识别「同节点多 attempt」，
  但修复仍在 #3 的并发守卫，探针只负责暴露。

#### 7.6 修订后的档位与顺序

| 档 | 内容 | 依赖 | 风险 |
|---|---|---|---|
| **A（最小闭环）** | pause 语义（6.3）+ resume 补 attempt（6.4）+ CLI/API 命名收口（6.6）+ Router pause/resume 动作与预算 + brief 挂现有事实（复用 sessionRunningProbe/水位，不新建端口） | 无 | 中：暂停语义改变 terminate 行为 |
| **B（观测面）** | ExecutionProbe 端口 + 巡检 30–60s 水位刷新 + supervision 与事实解耦 + `queued_deliveries` + golden/文档同步 + §4 gate CLI | A | 低 |
| **C（深水区）** | #1 steer 适配器、#3 并行 attempt 守卫、#7 SQLITE_BUSY、#9 startup 对账加固 | A/B | 高 |

A 档内顺序：
1. `Service.Pause` 停活语义 + 工作流 unknown 落行 + 直连中断（先立状态机，其他都依赖它）；
2. `Service.Resume` 补 attempt + 直连行为；
3. HTTP/CLI/Router 命名与别名 + 事件兼容；
4. Router 动作预算收缩 + brief 挂现有事实。

B 档内顺序：Probe 端口 → 巡检刷新 → brief 解耦/排队可见 → 文档与 `surface_inventory` 同步。

### 8. 仍需用户拍板的点（只列影响实现的）

1. **terminate 的处理**：建议一版弃用别名 → pause（推荐）；备选是保留「terminate=交还用户」，
   但会增加一个与 pause 近似的状态。
2. **直连 resume 无新消息**：建议只置 running 空转（推荐，不造假留言）；备选是合成「继续」系统留言。
3. **`cancel_node` 命名**：建议保留旧名 + 文档改写为「放弃本次尝试」（推荐，避免动作面 churn）；
   备选改名 `stop_node` 并保留别名。
4. **Router 控制权与 supervision 开关**：建议事实始终可见、控制仍需 `supervision.mode=on`
   （推荐，保留一个总闸）；备选是控制动作也脱离 supervision（权限面更大）。
5. **探针刷新频率**：建议 running 任务 30s、其他 60s（推荐）；备选统一 60s 或沿用 5min 桶。

> 仍为方案，未写代码。等用户拍板：A/B/C 取到哪一档、上面 5 个点、以及是否按 A 档顺序开工。