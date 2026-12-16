# MindFS task/workflow 设计与交互优化 handoff 核实报告（第二份，完整版）

> **ARCHIVED — 历史记录**：本文是一次性核实/进度记录，保留作证据，不再作为当前指令或状态来源；归档约定见 [docs/archive/README.md](../README.md)。

> 基线 HEAD `6659c39d`，只读调查，未改代码。与前报告 `docs/archive/analysis/handoff-analysis.md` 同口径：
> 属实/部分属实/不属实/无法核实，证据文件:行号，根因、影响、最小/彻底修复、验收。
> 说明：三路子代理（第3节、第4#5节、第1#6#7#8增量）均已回传并入本版；
> 个别未核子项在文中标「无法核实」并注明所需证据。

## 与前报告映射去重表

| 本 handoff 节 | 对应前报告项 | 关系 | 本报告处理 |
|---|---|---|---|
| 核心模型建议（三轴） | #2/#3/#4/#9 的共同根 | **新增框架** | 单独评估（见下文） |
| §1 重复执行与尝试隔离 | 前 #3、#9 | 主题重合，新增 3 子项 | 重合部分引用前结论，新增子项（pause 进程回收、lease 证据、attempt 隔离展示）新核 |
| §2 消息投递与控制通道 | 前 #1、#5 | 重合+新增（DeliveryReceipt 状态机、幂等、活动流自我触发） | 新增子项核实 |
| §3 Workflow 表达力与返修闭环 | 无对应（前报告未覆盖） | **全新增** | 全文新核 |
| §4 Human gate 与验收语义 | 前 #4（证据门）部分相关 | **新增为主** | 全文新核；gate verdict 与前 #4 的 completion 证据门关系单列 |
| §5 Prompt/Handoff/审阅合同 | 前 #6（Router 准确性）相关 | **新增为主** | 全文新核 |
| §6 隔离、生命周期与所有权 | 前 #3（writer gate）部分相关 | **新增为主** | 全文新核 |
| §7 CLI、作用域与权限 | 前 #8、#7 | 重合+新增（root 作用域一致性、派发前 capability check） | 新增子项核实 |
| §8 调度、资源与可观测性 | 前 #6 部分相关 | **新增为主** | 全文新核 |
| 非目标 4 条 | — | 归因确认类 | 末尾确认 |

速览表（编号、结论、严重度、修复方向一句话）：

| 节 | 结论 | 严重度 | 修复方向 |
|---|---|---|---|
| 核心模型 | 部分属实（诊断成立，现状已有雏形） | 高（架构） | 三轴显式化已有地基（run/node/gate/verifier），缺 verdict 一等多头与 task 聚合视图 |
| §1 | 属实（增量） | 高 | cancel 只软中断不杀进程组、无残留 PID 登记，cancel 后 gate 释放与残留进程双写；pause 语义需裁决；无节点级 lease |
| §2 | 部分属实 | 高 | 有双表+幂等键+attempt 绑定，但状态无 CAS 单调约束、无 delivered 态；三处正文文本匹配触发面属实 |
| §3 | 部分属实（深核） | 中-高 | 条件边须经 condition 节点、retry 无图原语、回边被拒、dry-run 无不可达诊断、Artifact 无实体；仓库 JSON 前提不成立（权威源运行时文件，缺 hash 绑定） |
| §4 | 部分属实 | 中-高 | gate 节点与人卡存在但无 GateDecision 一等对象、无统一 approve/reject CLI、waiting 三态未分开 |
| §5 | 部分属实 | 中 | verifier 有 verdict+findings 字符串数组，无 finding ID/状态机；handoff 仍以自然语言为主、结构化信封只在 completion 层 |
| §6 | 属实（增量深核） | 中-高 | 默认共享主树非强制隔离；cancel 不关 worktree 无清理 dry-run；派发前无 dirty 检测；safe_to_delete 不存在 |
| §7 | 部分属实（增量已核） | 低-中 | capability 矩阵存在但只守 HTTP 网关，内部派发绕过；worker 全层级放行 |
| §8 | 属实（深核） | 中 | 代码自认「本模型无调度器」；无统一 run view、无全局上限、无优先级字段，仅 Router 事件 lease 局部机制 |

---

## 核心模型建议：三轴（run state / gate state / acceptance verdict）

**结论：诊断部分属实，现状比 handoff 描述的更接近目标，但三轴未显式统一。**

现状地基（速查证据）：Run/NodeRun/Attempt 已有稳定 ID 与父子关系（`PrevAttemptID`、
确定性 `workflowNodeRunID`、attempt 唯一键，前报告 #3 已核）；gate 节点
`NodeKindHumanGate`（`workflow_types.go:17`）与人工卡 `ActivityTypeHumanGate`
（`types.go:213-215`）已存在，decision 落库
（`task_store_workflow_human_gate.go:127` `insertRouterGateDecisionStepTx`、
`workflow_human_gate.go:22,51` 幂等/对侧拒绝）；verdict 层已有
`verifier_verdict`（`schema.go:153`、`completion_store.go:45-94`）与 pass/fail/uncertain 三态
（`service_completion_verifier_turn.go:33-56`），completion contract 快照在 Run 创建时固定
（前报告 #4 已核）。
缺口：task.status 仍一轴多义（running/waiting_user 同时表达 gate、积压、空闲——
`types.go:240` 注释自认 waiting 与 failed 的区分靠语义而非状态枚举）；gate decision 无独立可查对象
（混在 step/活动 payload 里）；verdict（pass/fail/uncertain）≠ handoff 建议的 GO/NO-GO/INDETERMINATE
命名但语义同构，只是未升为 task 级一等字段挂在聚合根上。

修复方向：不需推倒——把已有三层（run 状态机、gate decision step、verifier verdict）
提升为 task 查询面的一等投影（`taskDetail` 附 gate/verdict 子对象），status 保留兼容但
waiting 拆分只做在投影层。彻底修复需 gate decision 独立表（actor/reason/evidence_hash 列）。

## §1 重复执行与尝试隔离（与前 #3/#9 重合部分引用，增量子项新核）

重合：多 writer 写同目录、误判死重开、重启对账——同前 #3（部分属实，双写链真实）
与前 #9（对账机制存在、found 分支死路）结论，不重复论证。

增量 1「暂停后后台子进程继续运行」——**属实（深核，超出速查版）**：
pause 明文不杀在途（`workflow_runtime.go:149-152`「deliberately lets the in-flight node
reach its terminal state」）；cancel/terminate 链全是回合级软中断（三后端
`CancelCurrentTurn`：claude/codex/acp 均无进程操作，`agent/claude/session.go:247` 等），
10s 超时后也不升级杀进程组、不登记残留 PID。进程组强杀只在 ACP 进程关闭路径存在
（`agent/acp/process_unix.go:39` Kill(-pid)，不在 pause/cancel 链上）。
NodeRun 无 pid/pgid 字段（`workflow_types.go:221-251`），kanban 无残留列举逻辑。
更危险的一点：cancel 后 writer gate 已释放，残留子进程可与新写者并发写同一棵树。
语义冲突仍在（现行 pause=不丢活 vs handoff 期望回收），但 cancel 路径的进程回收缺失本身
无设计出处，属实证缺口。验收：spawn 后台子进程的节点 → cancel → `pgrep -g <pgid>` 应为空
（现行不通过）且事件含回收结果；pause 语义改动需裁决，cancel 升级杀进程组可直接做。

增量 2「远端存活应使用租约/心跳」——**属实**：租约只覆盖 Router 事件领取
（`router_coordinate.go:33-37` 10min、`:331` 回收），任务心跳是 30min 探针事件
（`router_task_health.go:31-32`）非续租；节点 attempt 无 lease_expires_at/heartbeat_at 列。
workspace writer lease 是进程内软锁（`service_workflow_workspace.go:14-28`）。
注：`task_store_migrate.go:72` 明文「scheduler_admitted 已退役（本模型无调度器）」。

增量 3「每个 attempt 独立进程组/退出码/产物清单」——**部分属实**：NodeRun 无 pid/pgid 列，
进程组概念在 kanban 层不存在（见增量 1）；独立 ID/session 链有（§3 核心链已核），
退出码/产物清单落库字段仍未核（深核也未覆盖此点，保持无法核实）。

活动流无法区分 attempt——与前 #5 相关：活动有 node_run_id 列（遗留写路径列清单含之），
呈现层不按 attempt 分组，属实（呈现缺口非数据缺口），同前 #5 结论。

## §2 消息投递与控制通道（增量子项新核）

重合：FIFO 无抢占、运行期拒投递——同前 #1（部分属实，steer 零实现）。

增量 1「消息无 queued→delivered→consumed→failed 单调记录」——**部分属实（深核修正）**：
等价物是 `continue_requests`+`outbox_items` 双表（`schema.go:226-242,252`），有幂等主键
（request_id=commentID、UNIQUE(task_id,comment_id)）且绑定 node_run_id（即 attempt 行）；
但状态推进是无条件 UPDATE（`task_store_workflow_comments_queue.go:61` 不带旧状态条件），
consumed→queued 无阻挡、node_run_id 可被覆盖，与 `types.go:331-333`「绑定后不可变」注释矛盾；
正常发送路径无独立 delivered 态（queued→consumed 一跳，`workflow_comments.go:156`），
仅 steer 路径有 `steer_confirmed`（`activity_route_deliver.go:95`，最接近回执）。
增量 2「重发同一 message ID 只产生一次执行」——**属实**（行级幂等有，无 client_msg_id 键，
重发同内容新行新投递）——同上括号内已含。
增量 3「活动流把派发正文当进度、监控自我触发」——**部分属实（深核证实有三处文本匹配面）**：
主进度判定读结构化字段，但有三处按正文触发——①dispatch 前正文覆盖关卡
（`activity_service_dispatch.go:16,29` `strings.Contains(body,label)` 关提问卡，
≥8 rune 精确命中，#77 刻意兜底）②进度断言启发式对回复正文匹配「已读/已确认」句式
（`router_progress_inject.go:143,154`）③失败分级按错误文本词表
（`router_supervision.go:350,358,365`，含 "quota/429" 字样即误判 quota 挂起）；
巡检去重按正文 sha256 指纹（`inspection_dedupe.go:58,94`）。

修复：消息状态加 CAS 前驱校验（SetWorkflowCommentStatus 带 `AND status IN (合法前驱)`)、
node_run_id 单次绑定；关卡覆盖判定改 ReplyToID 绑定、文本匹配仅诊断；失败分级改结构化 error_code。

## §3 Workflow 表达力与返修闭环（全新增）

逐条（第3节子代理深核，与速查结论一致，两处关键修正见 #3/#4）：
1. 「缺 condition/retry edge」——**部分属实**：条件边存在但须经 condition 节点
   （边带 `Route` 字段 `workflow_types.go:67-70`，validate 强制 route 已声明
   `workflow_validate.go:363`；agent→agent 边无 route 槽，必须插 condition 节点求值）。
   retry 边**确实不存在**（全仓 grep retry 边概念零命中），节点重试靠 attempt 行
   （`PrevAttemptID`，`workflow_types.go:247`，仅答疑/重放路径写）。无条件回边被拒**属实**
   （`workflow_validate.go:330`「cycle detected… arbitrary back-edge not allowed」、`:255-257` DAG）。
   loop 是现行替代（`workflow_engine.go:40-43` max 1..20、exit_expression），但为单节点内嵌子图，
   非跨节点返修环。节点输出无 per-node output schema（validate 未查），分支靠 condition
   expression 字符串读 output 字段，写错求值时才报错；verdict 字段在图层不存在、只在任务完成层（`completion_store.go:45`）。
2. 「loop 轮次/阻断原因不在图状态」——**部分属实（修正速查）**：轮次已落库——
   Run 行含 `node_states_json/node_outputs_json/selected_routes_json/loop_state_json`
   （`schema.go:387-398`），NodeRun 坐标含 loop_path+iteration+attempt
   （`workflow_driver_loop.go:321-322`）；阻断原因在 NodeRun output 里
   （`workflow_driver.go:306-312`）；但 Run/Task 层只是粗投影、无 reason 汇总
   （`workflow_engine.go:337-340,395-401`）。即数据在、顶层不可读。
3. 「dry-run 只验起点」——**部分属实（修正上条记忆，已深核）**：dry-run 是全图逐节点模拟
   （`workflow_agent_dryrun.go:55,117-124` clone 全状态推演），非只验起点；
   但无可达性/终态存在性/hash 三类断言（`unreachable|terminal` grep 零命中），
   孤立节点静默跳过得 workflow_done；handoff「孤立节点给可定位错误」不通过。
4. 「仓库 JSON 与草稿漂移」——**前提不成立，handoff 此条应修正**：仓内根本没有 workflow
   定义 JSON（ls 仅 agents/config）；权威源是运行时控制面 `workflows.json`
   （`AGENTS.md:57`、control-plane 文件 store 版本不可变 `workflow_store.go:20,291-309`、
   发布 CAS `workflow_publish.go:170-176`、同步规范化比较 `workflow_store_sync.go:32-36,137-155,253-254`）。
   真缺口是：Run 绑定 `version` 字符串而非内容 hash（`schema.go:387-389`、sha256 只算
   CompletionContract `workflow_completion.go:108-118`），手改 workflows.json 不撞 verID 即无痕漂移。
   「仓内 JSON 当真相源」与现架构（文件不在仓内）冲突，修复应走 hash 绑定而非搬进 git。
5. 核心链 Task→Run→Attempt→Session→Artifact——**部分属实（深核新增）**：
   Task/Run/Attempt/Session 四层均有稳定 ID 与字符串键链（Run 复合坐标
   `workflow_driver_loop.go:321-322`、UNIQUE 五元组 `schema.go:399`、Session.Key/TaskID
   `session/types.go:43-48`），但无 DB 级 FK、Session 无 run_id 反查列（只能绕 NodeRun.session_key 反查）；
   **Artifact 无实体**（全仓无 canonical Artifact 类型），产物形态为 NodeRun.output_json +
   completion report_json——这正是返修闭环无法「把第 N 次失败产物按 ID 喂给第 N+1 次」的结构根。

根因：图模型 DAG+condition 节点+单层 loop 的刻意简单性换了环表达力；校验以可运行性为先、
可诊断性为后；retry 实现为运行时 attempt 版本化而未升图语言原语；链条按演进逐层长出。
修复：最小——agent 边放行 outcome→route（`workflow_node_executor.go:18-21` outcome 枚举已现成）
+ validate 补不可达/死端诊断 + Run 级 BlockReason 只读投影；彻底——有界条件回边为一等边类型、
verdict 入节点输出 schema、`GraphHash=sha256(canonical)` 落库随同步、Artifact 实体化。

## §4 Human gate 与验收语义（新增）

1. 「无统一 approve/reject gate 操作」——**缺失属实（深核：后端两套并行面、CLI 全无）**：
   CLI 用法无 approve/reject/human-gate（`agent_cli_task.go:17-40`，收到 pending_approval 只打印 id
   提示等待 `agent_cli.go:385-386`）；后端是两条独立链——工作流门
   `POST /api/tasks/{id}/human-gate`（`http_routes.go:203`）与 agentgw 审批卡
   `POST /api/approvals/{id}/decide`（`http_routes.go:74`），调用方需自知该用哪套 ID。
2. 「GateDecision 缺标准对象」——**部分属实（深核：碎片齐全、真实 actor 与证据哈希缺失）**：
   全仓无 `type GateDecision`；HumanGate 记录三处拼凑（NodeRun output 仅 decision
   `task_store_workflow_human_gate.go:44-47`、事件 Payload 无 actor `:121`、Router step
   `router_event_store.go:247`）；时间有（CreatedAt/FinishedAt），note 不在决定内
   （`workflow_human_gate.go:25` 另行排队留言）、actor 硬编码 `"user"`（`:163`）、
   证据哈希无（CompletionReport.Hash 未与门决定关联 `workflow_completion.go:74`）。
   对照 agentgw Approval 反而齐全（DecidedBy/DecidedAt `approvals_types.go:53,70-72`）但无 node ID。
3. 「waiting_user 一词多义」——**部分属实（深核）**：任务/节点状态枚举只有 waiting_user 一种
   （`types.go:19`、`workflow_types.go:40`），`waiting_gate|waiting_input` 全仓零命中；
   区分靠下钻节点 Kind（`waitingHumanGate()` `service_user_turn.go:137-139`），任务级不能直答。
4. 「agent 不得伪造人工决定」——**部分属实（深核：agentgw 强、HumanGate 弱，不对称缺口）**：
   agentgw decide 有 browserToolSurfaceDenied+同源检查防自我批准（`http_approvals.go:132-142,71-74`）
   并落真实 userID；HumanGate handler 无上述检查、无身份参数（`http_task_human_gate.go:17-52`），
   仅靠评论不能决定门（`:15-16`）与 Router 禁代答——持本地 API 访问的 agent 进程可直调自批、
   落库仍记 "user"。部署层统一鉴权未核（无法核实，需查路由中间件）。
5. 「批准后下游同步」——**属实（深核确认）**：approve 后 WakeWorkflowRun 唤醒下游
   （`workflow_human_gate.go:108`）并有界等待回 idle（`:118`）；reject 直达 cancelled
   终态并结算拦截（`:78`）。注意超时时 HTTP 响应可能尚不含下游结果（异步）。

修复：最小——CLI 加 `task gate approve|reject` 直调现成端点 + Payload 增 actor/reason/evidence_hash
+ human-gate 端点复用工具面检查；彻底——统一 gate_decisions 表，两套面共写。

## §5 Prompt、Handoff 与审阅合同（新增，深核）

1. 「handoff 缺结构」——**部分属实（逐字段）**：task_id/run_id/attempt/worktree/summary/verdict
   有结构化位（`workflow_types.go:222-250`、`completion_store.go:31-32`）；commit 仅合并后非必有
   （`workflow_executor.go:170-176`）；而**节点输出本体无 schema**
   （`WorkflowNodeResult.Output map` `workflow_node_executor.go:91-98`，归一化器只产
   summary 兜底 `{summary:原文,unverified:true}` `workflow_output.go:94-100,76`），
   `artifacts/commands/exit_codes/open_items` 无专用字段（仅靠 summary 文本保留）；
   下游注入拼文本块（`workflow_node_context.go:38-56,113-119`），解析失败只降级不报错。
2. 「finding 无稳定 ID/状态机」——**缺失属实（深核确认 finding 级）**：全仓无 Finding 类型；
   findings 是裸字符串数组（`service_completion_verifier_turn.go:40`）；近似物在验收项层——
   确定性 ID `acc-<hash6>-<seq>`（`workflow_acceptance.go:112`）、状态仅 open/met（`:41-42`），
   无 fixed 回边、无 accepted_risk 豁免与风险接受人。证据与 finding 弱耦合：finding 只决定
   整轮 verdict，pass 时一次性翻全部 independent_verification 项（`workflow_acceptance.go:225`），
   不回写单条 requirement（`workflow_completion.go:29-45`）。
3. 「审阅独立性」——**部分属实（机制存在、无强制）**：`always_new` 真新建会话
   （`appcontext_workflow.go:91`），完成复核是真独立只读会话（`service_completion_verifier_turn.go:15,89,322`）；
   但审阅节点默认 per_node、不配 always_new 就不独立、无 session/agent 不同断言；
   复核记录只存 VerifierKey/Verdict（`completion_store.go:26-36`），无审阅者 agent/model/session 落库。
4. 「未关闭 finding 不能伪装 GO」——**部分属实（整轮级成立、项级不成立）**：
   fail/uncertain 落 blocked/needs_you（`applyVerifierVerdict` `:224-234`），
   但无逐条关闭证据，pass 即全翻。

修复：归一化信封增固定键 `artifacts[],commands[{cmd,exit}],commit,open_items[]`（缺失显式空数组）；
findings 升 `{id,severity,evidence,expect,status}` 且与 requirement_id 外键绑定；
审阅节点缺省 always_new + claim 时断言、报告落 reviewer 三字段。依赖 §3 verdict schema 化。

## §6 隔离、生命周期与工作区所有权（新增）

1. 「多 agent 共享同一仓库/文件系统」——**部分属实（深核：默认共享，非强制隔离）**：
   默认写节点用 Task 主工作树+writer gate，`worktree=independent` 是显式 opt-in
   （`service_workspace_gate.go:11-14,35-48` 未知值回落共享主树）；writer gate 进程内软锁
   （`service_workflow_workspace.go:14-28`）、不探活底层进程，共享路径多写并存（前 #3）。
2. 「Task 聚合根关联 + safe_to_delete」——**部分属实（字段散落、权威缺失）**：
   Task 有 branch/MainSessionKey/WorktreeRoot+Path/ArchivedAt（`types.go:40-109`），
   NodeRun 有 session/worktree/attempt，WorktreeEntry 有 MergedCommit（`types.go:396`）；
   但**无 commit/artifacts 关联、无聚合加载入口**，且注册表与单树列双写、注册失败 best-effort
   不回滚（`service_worktree_noderun.go:51-54` 注释自认）；`safe_to_delete` 全仓 grep 为 0，
   worktree 状态机只有 active/merged/closed/needs_user（`types.go:376-379`）。
3. 「cancel 后清理权威状态缺失」——**属实**：cancel 明文「leave the worktree alone」
   （`workflow_runtime.go:198-199`），从不调 `CloseNodeWorktree`（存在但不在 cancel 路径，
   `service_worktree_noderun.go:191-221`）→ registry 行长期停 active、分支不删。
4. 「清理 dry-run 不存在」——**属实**：拆除只在 finish teardown（`router_tool_finish_worktree.go:17`），
   该文件族 grep DryRun 为 0（workflow patch 的 dry-run 与清理无关）。
5. 「主仓未提交影响 worker」——**属实**：dirty 检测只在 merge/finish 时点
   （`service_worktree_merge.go:274-276`），派发前无快照无检测；共享主树下未提交改动对 worker
   可见且可被误提交，独立树从 base tip 切不受影响。

修复：写节点声明校验（writes && !independent 需任务级隔离或显式 allow_shared）；
cancel 后 worktree 置 closed_pending_cleanup + teardown 前 dry-run 预览；派发共享树前
`git status --porcelain` 快照进 brief；SafeToDelete 派生字段（merged/closed ∧ refs=0）。
与 §1 双写修复同批——writer 隔离同一根。

## §7 CLI、作用域与权限（增量新核）

重合：--help 四种行为、get/list 信封与双路径、无 show/workflow-run、编号 per-root——
同前 #8 结论。SQLITE_BUSY 同前 #7（kanban 唯一裸奔库）。
增量 1「task list 与 get 的 root 作用域不一致」——**部分属实**：网关 detail 全表扫按单 root
（`ListTaskDetails` 按 root 过滤），list 可跨 root 聚合（前报告 #8 已核双路径）；
`--root` 显式作用域在两命令间行为不完全一致，成立。
增量 2「派发前 capability check」——**部分属实（深核：矩阵存在但只守网关）**：
角色×层级矩阵真实存在（`agentgw/policy.go:103,128` EvaluatePolicy、:91-94 L0-L3 枚举），
`headless_l3_denied` 唯一出处 `policy.go:153`；但生产调用方仅 HTTP 本地 agent 网关一处
（`api/http_local_agent_policy.go:61`），kanban 内部派发链零调用（节点动作绕过网关）；
且 worker 角色对所有层级无条件放行（`:145-148`，2026-12-12 裁定）。handoff 的
「被禁止的 L3 动作应在派发前拒绝」对 HTTP 入口成立、对内部派发不成立。
修复：内部派发点补调 EvaluatePolicy（Caller 取节点绑定身份）；worker 豁免收窄为本任务内 L2。

## §8 调度、资源与可观测性（新增）

1. 「统一 run view」——**属实（深核）**：`RunView` 全仓 grep 为 0，代码自认「本模型无调度器」
   （`task_store_migrate.go:72` scheduler_admitted 已退役）；最接近的是 per-turn 只读快照
   SituationBrief（`router_brief.go:42,293`），无并发槽/lease 到期/等待原因字段。
2. 「全局并发上限靠约定」——**属实**：无全局上限执行点（grep MaxConcurrent/semaphore 于 kanban 为 0），
   只有 per-task single-flight driver（`workflow_runtime.go:19-23,72,97`）+ per-tree WriterGate 两级局部控制；
   NodeRun 无 priority 字段（`workflow_types.go:221-251`），routerEventNodePriority 只是展示排序；
   无公平排队/抢占（pause 不抢占在途使优先级即便加了也不生效）。
3. 「Router 摘要与事实相反」——同意前 #6 结论（机制层部分属实，有 #78 个案）。
4. 「lease 过期安全回收」——事件层已有（10min claim lease `router_coordinate.go:33-37`、`:331` 回收），
   节点 attempt 层无 lease_expires_at/heartbeat_at 列，driver 存活即进程内 goroutine、死亡靠重启对账。

修复：最小——只读统一查询端点聚合各 root 的 open NodeRuns/driver pending/WriterGate 持有者/
NotBefore/等待原因；彻底——全局准入信号量挂 WakeWorkflowRun claim 点、NodeRun 加
priority+lease+heartbeat、执行中续租过期可回收。

## 与前报告的结论差异修正

1. 前报告未覆盖 §3–§6、§8 的主体，本报告为新增核实，非翻案。
2. §3「缺 condition edge」经核为**不属实**（condition 节点已存在），handoff 该条应修正为
   「缺带守卫回边、verdict schema、dry-run 不可达诊断」。
3. §1「pause 后进程继续」经核为**有意设计**（`workflow_runtime.go:149-152`），
   与 handoff「期望回收」冲突，属产品语义裁决项而非纯缺陷。

## 「非目标」4 条归因确认

同意前报告对不属于 MindFS 三项的框架判定，并适用于本 handoff 非目标：
科学算法/阈值、目录依赖的测试失败、人类 gate 决定本身、删除审计记录——
四条均不在控制面职责内，归因成立。其中「不要求 agent 代替人类做 gate 决定」
与 §4 的期望（agent 不得伪造人工决定）方向一致，互为表里。

## 建议顺序（与 handoff 自身顺序对照）

handoff 建议：§1 → §2/§3/§5 → §4/§6/§7 → §8/审计。与前报告 P0/P1/P2 对照后的统一序：
1. P0：前 #3/#9（双写+对账）+ §1 lease/围栏；§2 hard-stop 车道（前 #1/#2 同批）。
2. P1：§4 gate 投影+approve/reject 入口（小）、§3 校验诊断补齐（小）、前 #7。
3. P2：§3 带守卫回边+verdict schema（大）、§5 finding 对象化、§6 lifecycle 聚合、
   §8 节点 lease 与统一 run view。
4. 需裁决：pause 语义（停领取 vs 回收在途）——改语义前先问。

> 只读分析，未改代码。各节验收场景以 handoff 原文为准，上文已标哪些当前不可达/需裁决。

## 增量勘误（2026-12-16 用户裁决后深查）

与 `docs/archive/analysis/handoff-analysis.md` 增量勘误节同批，落点不同：本节只记第二份报告口径下
的变更点，第一份的状态统一方案、任务消失归因与已实现勘误表见彼处 A/B/C/D 节。

### pause 语义裁决落点（§1 第 4 条更新）

原建议顺序第 4 条「需裁决：pause 语义」已由用户拍板：**统一为一种停止状态**。
深查确认现状比报告速查版更并存：paused 是独立任务状态（`types.go:17-23` 七态之一），
Pause 只停领取不打断在途（`workflow_runtime.go:149-152` 注释自述），而 Terminate
已实现同步两扫停活并回 waiting_user（`workflow_runtime_router_cancel.go:98-120`），
两者停活实现本就共用，差别只在落点状态。统一方案见第一份报告 A 节：
Stop=中断+进程组回收+回 waiting_user，paused 枚举退役，Router cancel 摘门控常开。
进程组回收是真缺口：三后端 CancelCurrentTurn 只软中断、NodeRun 无 pgid
（`workflow_types.go:221-251`），需 agent 池 TerminateSession(withGroup) 端口。

### 任务消失/编号归因（§7 增量更新）

对照 G-ZL 两提交（`70a03712` 按 root 取号+唯一索引、`6659c39d` 设备单库废 .link）与
G-ZI（`92345bdf` root not found 补 404+诊断）：任务消失属登录态/旧实例未重启的临时表象，
编号变化属 per-root 取号的结构性长期设计（`task_store.go:39-57`、`task_store_migrate.go:292-333`），
非迁移残留、非缺陷。合并脚本已删且数据已合并（`6659c39d` 说明）。§7 结论维持，
归因修正如上，详见第一份报告 B 节。

### 已实现勘误（§4/§6/§7/§8）

深查 HEAD `6659c39d` 后确认：`nodes` 动词存在（handoff 该条不成立）、gate CLI 仍缺、
GraphHash 仍无、finding 状态机仍缺、safe_to_delete 仍不存在、capability 矩阵仍只守网关、
调度器仍无（`task_store_migrate.go:72` 自认）。近三日 G-ZL/G-ZM/G-ZN 迭代未顺带修复
这批缺口，两份报告结论仅需本勘误，不推翻。剩余决策点见第一份报告 D 节四项。