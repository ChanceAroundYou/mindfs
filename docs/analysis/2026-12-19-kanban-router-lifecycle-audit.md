# 看板 Router / Workflow 运行审计（2026-12-17 15:30Z – 2026-12-19 00:30Z）

> 状态：观察与证据记录，供下一轮修复排期使用。**本轮只读，未改任何库、未修代码。**
> Scope: G-A

## 0. 口径与部署基线

- **窗口**：2026-12-17 15:30Z → 2026-12-19 00:30Z（部署后观察段 2026-12-19 00:04–00:32Z 单列）。
- **数据源**：
  - home：`/home/xiaokubao/.config/mindfs/task-kanban.db`（`file:...?mode=ro` + `PRAGMA query_only=ON`）
  - pc-wsl：`scp/ssh pc-wsl` → `/home/nnb/.config/mindfs/task-kanban.db`（同只读方式）
  - router 转录：`~/.config/mindfs/router/claude/projects/-home-*--config-mindfs-router-tasks-task_<id>/*.jsonl`
  - 日志：home `journalctl -u mindfs`；pc-wsl `journalctl --user -u mindfs`
  - 代理会话转录未展开（只看 DB 投影与 router 转录）。
- **审计时的运行版本**：两节点都是 `v0.5.7-6000-72-ge82cc172`（比当时 main 落后 20 个提交）。
- **2026-12-19 08:04 CST 部署**：`82cade83 Merge branch 'fix/router-session-authority'` → `v0.5.7-6000-119-g82cade83`，pc-wsl / fn / pc / hasee 已重启，**home 待手动重启**（`sudo systemctl restart mindfs`）。
  下文标 **[部署已带]** 的条目在 `82cade83` 里已有对应修复；标 **[未修]** 的是仍然开放的问题。

## 1. 总览

| 节点 | 24h 触达任务 | 状态分布 | 备注 |
|---|---|---|---|
| home | 18 | 17 success（旧归档，事件噪声）+ 1 running（#35 卡死 6h+） | 5503 条 `step_observed` skipped |
| pc-wsl | 52 | 26 success、21 cancelled、3 running（后 #144/#145 完成，#72 被取消） | 21 个 cancelled 多为「用户取消→新建任务」 |

pc-wsl 24h 决策统计：applied 256、failed 23、rejected 6、fallback 3；动作 kind：`say` 202、`message_agent` 45、`silent` 34、`deliver_to_active_run` 28、`answer_waiting_node` 20、`ask_user` 19、`complete_task` 17、`resume_run` 14、`retry_node` 8、`run_workflow` 5、`finish_worktree` 4。

节点行（pc-wsl 24h 更新）：success 74、fail 44、cancelled 36、waiting_user 8、unknown 2、queued 1、running 3。fail 的 40 条是 `agent required`。

**部署后观察段（00:04–00:32Z，pc-wsl）**：重启恢复把 8 个原 success/cancelled 任务翻成 `waiting_user`（详见 §3.7）；9 条决策全部是 `turn_interrupted` 的重复投递；之后安静。

## 2. 用户报告的症状 → 定位到的根因

### 2.1 工具找不到 / 工具不可用
- **`DeferredToolPlaceholder` 调用**：30h 内 pc-wsl 107 次、home 7 次（#35 首回合）。模型先去调这个不存在的占位名，报 `No such tool available: DeferredToolPlaceholder`。#142 里模型据此直接下结论「`router_answer_waiting_node` 在本会话不可用」，节点停在 `waiting_user`，用户取消重建。模型侧行为，但产品后果是「router 有工具却宣称没有」。
- **改名后的旧工具名**：部署前一次改名（`b6e34eee` 等）把 `router_say`/`router_silent`/`router_read_session`/`router_resume_run` 等改掉；长寿命 router 会话（每任务一条 `router-task-<id>`，一直 resume）带着旧历史，部署后仍偶发调旧名，得 `MCP server connected but does not offer this tool here`。没留别名。
- **「no router tools are registered for this turn」**（home #35 在 11:34Z、14:36Z）**[未修]**：事件/心跳回合走 `router_coordinate_turn.go` 直接调 `agent.RunRouterTurn`，**不拿 `RouterService.turnGate`**；`router_service_sessions.go:127` 的 `sweepIdleOnce` 用 `TryLock` 认为没回合 → 在回合开头把会话按 idle timeout 关掉 → `router_runtime.go:213` `dropRouterToolBindings` 删掉刚 Set 的绑定表 → 同回合工具调用全被拒。日志逐秒吻合：`19:33:59 session/model open` → `19:34:00 [router] session.closed reason=idle timeout` → `19:34:11 rejected: no router tools are registered`。心跳间隔 ≈ `router-idle-close` 30min，几乎必踩。
- **[部署已带]** 主线工具面缺的 `router_reconcile_node_state`、`router_withdraw_comment` 已随 `82cade83` 上线。

### 2.2 节点「明明完成」却显示未知/未开始/运行中；Router 无法修正
- **live 投影滞后**：#144 的 `lane-ai` / `lane-cai` 行 `status=running` 而 run 投影 `node_states=pending`。24h 扫描：`proj=pending row=running` 1、`proj=pending row=queued` 1、`proj=cancelled row=success` 2（#59 `start`、#69 `experiment-implement`）、`proj=cancelled row=unknown` 1（#128 `train-g01`）。
- **终态任务挂非终态节点**：24h 内 5 个 success 任务仍带非终态节点 —— #140/#130/#138 `waiting_user`、#135 `fail`、#113 `fail,waiting_user`。#130/#138/#140 是训练节点「执行者说训练还在跑，需等完成后再验收」（outcome `blocked`）。
- **waiting_user 语义失真**：24h 的 9 条 `waiting_user` 节点 outcome 是 `blocked` 7 / `silent` 2，**没有一条是真正的用户提问**。#134 `protocol` attempt 4/5 各跑了 35 次工具调用但没交出最终文本 → `outcome: silent` → 挂 `waiting_user`。
- **unknown 来源**：`startup_ambiguous_side_effect`（#59 `start`、#71 `eval-mannrs` 等，重启批量结算）；`startup_terminal_task_open_node`（#128 `train-g01`，节点 11 分钟无 session 无输出 → 取消 → 重启后被标 unknown，从未执行过）。
- **修不了的原因** **[部署已带 reconcile]**：部署前工具面没有 `router_reconcile_node_state`；`set_node_status` 被状态机拒（`targets node "" … resolvable nodes: regime-model-eval`、`not an unverified/cancelled/unknown/failed node of this run`）；`restore_node` 得 `task is cancelled` 或 `restorable nodes: none`；`cancel_node` 得 `node start is waiting for the user`。

### 2.3 Router 永远开新 session 覆盖
- **`always_new` 策略**：#134 的 `protocol` 节点在 run 图里就是 `session_reuse_policy: always_new`（24h 内 run 里 95 个节点 `always_new`、98 默认 per_node、56 `task_main`）。用户 05:0x 明确「不要开新的轮次、不要新建会话，在绑定的会话上直接继续」，答案路径建的 attempt 5、6 仍是**新 session**（6 次尝试 6 个 session）。
- **`retry_node` 建新 attempt + 新 session**：#69 `experiment-implement` 3 attempts 3 sessions（重跑把冻结预算 108 次/1800s 跑到 216 次/2526s，独立复核判 NO-GO）；#141 5/5；#47 `review` 5/5；#135 3/3。用户 05:11Z 原话：「这个节点有产出！他在工作，它有5个历史会话了，每个都有在运行…你只会粗暴重试整个工作流」。
- 对照：#144 `lane-ai` 通过 `answer_waiting_node` 的 attempt 2 沿用了 attempt 1 的 `session_key`；#134 的 attempt 5/6 也是 answer 路径却换了 session（= `always_new` 生效）。

### 2.4 不能正常和节点通信
- 错误聚簇：`无法转交：当前没有正在执行的 Agent 节点，留言没有投递目标` ×6；`节点 X 还没有会话，留言暂时投不出去` ×2；`deliver_to_active_run rejected: not an active agent node run` ×2；`无法答复：当前没有停住等待你答复的 Agent 节点` ×2。
- outbox 状态：24h 内 `steer_sent` 22 条、`consumed` 只有 1 条；历史死信见 §3.7。

### 2.5 不能切换 workflow / runflow —— 条件节点死局
- 4 个任务（#68 diagnose-verdict、#69 experiment-verdict、#70 route-verdict、#72 route-gate）的终点条件节点评估报错后停在 `waiting_user`：
  - `field "summary_review.output.decision" not found in node outputs`（#40 summary_gate）
  - `condition node "mismatch_decision_gate": route "pass" not declared`（#37）
  - route-gate「条件表达式非法导致 run 停在 waiting_user」
- `EvaluateWorkflowCondition`（`workflow_driver_loop.go:329`）「缺字段是错误不是 false」是设计，但错误落成 `waiting_user`：没有会话不能 answer；router 想 cancel 被拒（「条件节点停在 waiting_user 时只能由用户在 CLI/UI 上批准或驳回，Router 不能取消它」）；触发即冻结改不了图。最后都是人手工取消整条 run、另开新 workflow。
- #134 attempt 1：`create_without_start_immediately is unknown field`（router 写的 runflow 字段不存在）→ failed to start。`run_workflow` 在 paused 任务上被拒 ×2（"当前任务还在执行中，请等这一轮结束后再发" / "not allowed on a paused task"，#121/#122）。
- #141 用户原话：「那你能不能彻底关掉现在正在运行的run，用一个新的workflow开新run？」→ 实际只能取消任务重建。

### 2.6 任务卡死 / 不能收尾
- **home #35（仍 running，6h+）**：10:32Z 建「修复llmux调用Astra」。首回合 router `say + rename_task + message_agent` 直接扔给 worker；10:33:08 起 `agent_reply running` 但**从未有 session**（sess=-；`wf-builtin-single-agent` run 下 0 个 node run）；9 次心跳全是「状态完全相同、无工具可用、静默」。
- **收尾循环**：#47 `finish_turn_failed` 13 次（「收尾回合没有回报完成标记…没有已跟踪文件的改动，唯一未跟踪项是 `.review-p2a…`」）、`finish_auto_failed` 10 次；#59 `finish_turn_failed` 11 次（「旧任务已完成、取消归档，避免自动 merge/reopen」）+ `task_error` 17 次「终止旧线，不再调度」；#67 同 #47 型；#65「主分支工作区有未提交改动，任务 worktree 暂不能合并」；#141「上下文已满，compaction failed，不会自动重试」。
- **`agent required`** **[部署已带 83f68d9a]**：24h fail 40/44 是该错；#47 `start` 18 次、#113 `start` 24 次 instant fail（`{"error":"agent required"}`）；`agent_session_error` 46 条；#56/#59 同源。

### 2.7 Router「偷懒」直接交 worker
- 24h 里 `user_message` 触发下的 `message_agent` 仅 2 次（`deliver_to_active_run` 25 次——那是推进已在跑的节点）；不是普遍模式。但 home #35 是典型：对「查并修 llmux Astra」零诊断直接 `message_agent`，起了孤儿回合。
- `run_failed` 触发时 `message_agent` 27 次——节点失败后 router 倾向直接转给 worker 而非自己判断。

## 3. 补充观察（用户症状清单之外）

### 3.1 Router token 消耗失控
- pc-wsl 24h **339 次决策 / 49.4M prompt tokens**（均 146k/次，单次最高 609,579；completion 380k；总耗时 8,371s）。
  按触发：turn_settled 21.3M、user_message 16.1M、run_failed 3.5M、heartbeat 3.45M、run_settled 1.66M、turn_interrupted 1.56M、worker_request 0.80M、completion_blocked 0.54M、startup_reconcile 0.26M、task_orphaned 0.23M。
  按任务：#113 9.17M（50 次）、#47 6.12M（30）、#46 3.87M（25）、#59 3.55M、#144 3.44M、#121 3.26M、#141 2.31M、#68 1.72M。
- home #35：28 次决策 2.99M prompt tokens（27 次心跳 2.80M，单次最高 412,532）。
- 增长形态（#113，62 次决策累计 9.9M）：第 0 次 71k → 第 10 次 64k → 第 20 次 247k → 后段 84k–164k（有压缩回落）。根因见 §4。

### 3.2 事件与日志空转堆积
- `step_observed`：全库 **37,125 行**；24h 新增 pc-wsl 6,433 + home 5,503，**全部 skipped**（`last_error='non-scheduling event: step_observed'`）；1,780 条 `attempt>1`；home 17 个几个月前的归档任务仍在被扫（5503/24h）。
- `[router] record tool Step failed`（`server/internal/api/usecase/session_agent_events.go:131`）24h **4,601 条**，其中 2,879 条来自已完成任务 #113 的同一 session（`workflow node run not found on this task node` 2,463、`workflow run not found` 1,391、`context canceled` 747）；重启后 08:31 仍在刷。
- `git command.error`：pc-wsl 每几分钟十几条，对非 git 目录（`/home/nnb/projects/AIS/docs`、worktree 子目录等）反复 `rev-parse --show-toplevel`。

### 3.3 Router 回合失败 / 超时 / 空决策 / 乱参
24h `router_decisions` failed 23 的细分：
- 6× `apply message_agent: 当前任务还在执行中，请等这一轮结束后再发`
- 3× `router turn timed out after 3m0s: context deadline exceeded`
- 3× `router produced no decision: empty final text and no tool calls`
- 2× `run_workflow is not allowed on a paused task`
- 2× `apply deliver_to_active_run: comment target is not an active agent node run`
- 2× `任务已结束，要开始新一轮请新建任务`
- 2× `apply finish_worktree: 合并已成功，但 worktree 里还有没提交的东西`
- 另：rejected 6、fallback 3；4 次模型发出无法解析的 JSON 工具参数（`InputValidationError`）；3 次 `too many actions: 本回合动作数已达上限（6）`。

### 3.4 结算回合被打满 / 状态校验拒绝
- 11× `turn_settled skipped: settlement turn budget exhausted (20/hour), skipped` —— 结算额度用光直接丢。
- 14× `turn_settled failed`：主体是 router 对状态不允许的节点发动作 —— `set_node_status targets node which is not an unverified/cancelled/unknown/failed node of this run; resolvable nodes: …`、`set_node_status targets node ""`、`cancel_node: node start is waiting for the user`、`restore_node: task is cancelled`、`node X is not a cancelled/unknown node of this run; restorable nodes: none`、`deliver_to_active_run: comment already bound to a different node run`。
- `run_settled failed`：`message_agent is not allowed on a success task` ×2。

### 3.5 `agent_reply` 失败 67 条 / 24h（另 cancelled 30、running 1）
细分：32 `agent required`；14 `当前任务还在执行中，请等这一轮结束后再发`；8 `workflow version not found`（来自 §3.12 探针任务）；4 `任务已结束，要开始新一轮请新建任务`；3 `任务已暂停，请先点「继续」`；3 `task already migrated to workflow run`；1 `本轮停投：同一错误已连续 N 次（agent required）`；1 超时。

### 3.6 同一决策内动作重复
24h 有 4 个决策带完全相同的重复动作：#113 19:15:38 / 19:16:45 同一决策里 3 个 `message_agent`（body 都是「（无需动作）」）；#134 05:03:20 同一决策里 `say` ×2 + `answer_waiting_node` ×2（同 `node_run_id`，第二份被拒/去重）。应用层未去重。

### 3.7 Outbox 死信只进不出 → 重启翻 task
- 全库：`unknown` 56（12-13 → 12-18）、`blocked` 21（12-07→12-15）、`needs_user` 9（12-06→12-15）、`delivery_failed` 1（12-14），长期终态不清。
- 24h 滚动观察：`steer_sent` 22 条、`consumed` 1 条。
- 重启时恢复逻辑把 unknown 重标并置任务 `waiting_user`（`service_recover_startup.go:70-78`）：**8 个原 success/cancelled 任务被翻**（59、65、66、67、68、69、134、144），`completed_at` 被清空；#144 19:09:04Z 刚完成。重启后 `turn_interrupted` 重复投递（#146 attempt 1..4，9 条决策全是它），`router-task_37e634f6` 两次 `turn.send.error: context deadline exceeded`（00:07:48）。

### 3.8 收尾 / worktree 的其它错误
- `finish_worktree` 2 次「合并已成功，但 worktree 里还有没提交的东西」；
- #65「主分支工作区有未提交改动，任务 worktree 暂不能合并」；#23「合并撞上冲突，需人工处理」；#20「agent not configured: implement」；
- #67/#26「收尾回合没有回报完成标记…（API 502 Bad Gateway 所致）」；
- `aux_session_error` 长期残留在多个 success/waiting 任务上（#67/#65/#59/#47/#56/#26/#23/#29/#20/#46）。

### 3.9 部署前执行期的几类错（`82cade83` 已带修复）
- #47 `reference` 节点：`workflow node "reference" model "gpt-6.1-terra" rejected` —— 到执行期才拒（部署前无写入期枚举校验；`20abb96e` + `f6cc938b` 已补）。另有 1 条 `上下文已满…automatic compaction failed`（#70），2 条 `response stream ended unexpectedly`（#134 att 2 等），#68 曾遇 `429 GoUsageLimitError`。
- `startup_ambiguous_side_effect`（#59 `start`、#71 `eval-mannrs`）与 `startup_terminal_task_open_node`（#128 `train-g01`）。

### 3.10 其它零散
- `gate_decided skipped` ×1、`gate_waiting skipped: missing originating user activity` ×1。
- `worker_request` 6 次（约 0.8M prompt tokens）。
- `direct_stalled` 全库 39 条（最近 12-17 13:57Z）。
- `router_sessions`（pc-wsl）：161 closed / 3 active。
- 任务数重号：`task_number` 按 root 各自编号（home #35 与 llmux #35、pc-wsl 多个 root 都有 #35/#69/#72 等）；所有按编号的查询必须带 root 或改用 `task_<id>`。

### 3.11 线上库被探针任务污染
pc-wsl 上 #123–#127 五个 stray 任务（#125/#126 名字 `flag probe should fail`）12-17 21:29–21:39Z 创建、21:39 取消，reason「stray workflow syntax probe task; never executed」；连同 8 次 `workflow version not found` 的 `agent_reply failed`。疑似另一会话跑了 e2e/探针直接写进生产库，来源待确认。

### 3.12 「无法答复 / 无法转交」与节点状态机的口径差
`router_tools_delivery.go:84-86` 文案把「工作流停在等你答复的节点」与「没有正在执行的节点」区分开，但运行时出现「无法转交：当前没有正在执行的 Agent 节点」×6 时 router 仍尝试转交；`deliver_to_active_run` 与 `answer_waiting_node` 的选择需要 router 先读准 projection（与 §2.2 的投影滞后叠加）。

## 4. Router 会话每轮消息冗余（用户提出）

**观察**：router 会话（`router-task-<taskID>`）每轮都被 resume，然后发送一条新的 user 消息 = 整个 `SituationBrief` JSON。这条消息里 `recent_activities` 永远取「全部活动里最后 10 条」（`router_brief_views.go:62-86`：`start := len(items) - 10`），**不带「只发上次之后新增」的过滤**；同一批活动会被一轮轮重发。同时 router 会话延续保存全部历史，所以每轮请求的 prompt 是「之前所有轮次 × 相似的 5–24KB brief」线性累积。

**证据**：
- 代码：`router_brief.go:24-26` 常量 `routerBriefMaxBytes = 24 KiB`、`routerBriefMaxActivities = 10`、`routerBriefActivityExcerptRunes = 2000`；`router_service.go:330` / `router_coordinate_turn.go:109` 把 `decision.BriefJSON` 作为 `RouterAgentRequest.Prompt`；`router_runtime.go:295` 把它作为 `Content` 发给同一会话（`ensureRouterSession` 复用 `router-task-<id>`）；`router_brief_cap.go` 超 24 KiB 时先砍 workflows、再按最旧顺序丢 recent_activities、再缩 excerpt 到 200 runes。
- 转录实测（`recent_activities` 条目按 id 跨轮去重统计）：

  | 任务 | 轮数 | brief 总字节 | 平均/轮 | recent_activities 条目 | 重复条目 | 重复率 |
  |---|---|---|---|---|---|---|
  | #113 `task_a4c4d0c2…` | 63 | 373,549 | 5,929 | 602 | 523 | **86%** |
  | #47 `task_f1a0c6e0…` | 34 | 190,254 | 5,595 | 327 | 268 | **81%** |
  | #134 `task_24710d90…` | 11 | 59,317 | 5,392 | 85 | 61 | **71%** |

  典型例子：home #35 心跳 27 轮、每轮 2–4KB，其中连续多轮 `repeat=5..10`（10/10 原样重复）；#47 第 16–20 轮连续 5 条 5,022 字节的消息携带完全相同的 10 条活动。
- 与之吻合的 token 曲线：pc-wsl 平均 146k prompt tokens/决策、单次最高 609,579；home #35 平均约 104k/次心跳；#113 从首轮 71k 涨到第 20 轮 247k。

**结论**：用户直觉对——每轮新消息把之前内容（至少整窗 10 条活动）又带了一遍，没有必要；而且会话本身还保留全部历史，等于双重叠加（每轮 brief 重发一遍旧活动 + 整个会话重放）。24 KiB 的 cap 只限制单条消息上限，不限制「同一个任务 60 轮重复 24 KiB」。

**修复方向（待排期，未实现）**：
1. brief 改成**增量**：只带「上次决策之后新增或变化」的活动/节点状态 + 触发原因；引用上一轮已确认的结论 id 而不是重复正文。
2. 或不 resume 整个会话、每轮给短窗口新会话（但要保留必要上下文，与 1 配套）；或者在 brief 里显式给 `seen_activity_ids` 让 prompt 不重发。
3. 心跳回合无变化时不发完整 brief（短 ping / 本地判定静默）。
4. 对长任务加「相邻轮 brief 去重/哈希」与「单任务累计 token 配额」。

> 2026-12-19 已按用户决定落地为「正常对话消息」方向（Scope G-WTP，见 `docs/archive/plans/2026-12-19-router-conversational-turn-input.md`）：不再重发整份 brief，用户留言轮只发原文、事件轮发简短通知，完整 brief 仅服务端落库用于校验审计。

## 5. 已修 / 已部署 vs 未修

**[部署已带，82cade83]**
- `agent required`（83f68d9a）；`router_reconcile_node_state` / `router_withdraw_comment`（e8bca381）；harness 列删改（6b9cb9ee）；写入期模型校验（20abb96e + f6cc938b）；完成守卫按轮（e478d87d）；事件回合保留点名答复目标（358fe229 + bcc2558f）；留言投到回执会话（1b5e2751）；会话反查拆窄/宽（39bf5693）；会话删除清理 Router 绑定（dd141838）；冻结行 agent 回退（36fe5814）；能力不兼容节点落失败终态（5e5348ae）；排队留言撤回（b2c24c81）；审批执行闭环（c2283cb6/8bf4fb7e）。
- 部署后 pc-wsl 的 `no such column: harness` 每 30 秒 scan.error 已消失；home 待重启后同样消失。

**未修（本轮观察）**
- 心跳/事件回合与 idle sweep 的 toolGate 竞态（§2.1）
- 投影 `node_states` 不随行实时更新（§2.2）
- 条件节点评估错误落 `waiting_user` 死局 + router 不能 cancel/answer 条件节点（§2.5）
- `always_new` 下 `answer_waiting_node` 换会话 / retry 换会话（§2.3）
- waiting_user 语义混杂（blocked/silent 都挂 waiting_user）（§2.2）
- 终态任务带非终态节点（success + waiting_user/fail）（§2.2）
- 孤儿 agent 回合（无 session 的 running `agent_reply`）无自动判定（§2.6）
- 收尾回合「无完成标记」循环 + finish 重复失败（§2.6）
- Router 会话每轮重发整套 brief + 会话全量重放（§4）
- step_observed 事件/日志洪流；step 记录失败重刷（§3.2）
- outbox 死信堆积、重启恢复翻已完成任务（§3.7）
- 同一决策重复动作（§3.6）
- settlement 预算 20/h 丢弃（§3.4）
- 模型输出无法解析的 JSON / 调占位符 / 旧工具名（§2.1、§3.3）
- 3 分钟 router 超时与空决策（§3.3）
- 探针任务污染生产库（§3.11）
- `step_observed` 继续给旧归档任务产生（home 17 个）（§3.2）

## 6. 待裁决（需产品决定，未动手）

1. 条件节点评估错误的终态应该是什么（fail 而非 waiting_user？），以及是否允许 router `cancel_node`/改表达式后重算。
2. `always_new` 与「用户答复」冲突时的策略：answer 必须沿用会话，还是尊重 `always_new`？`retry_node` 默认新建还是续用？
3. 节点 `outcome: blocked`（「要等训练完成后再验收」）该挂 `waiting_user` 还是别的态？
4. 重启恢复遇到 `outbox unknown` 时是否应跳过已终态（success/cancelled）任务。
5. 心跳/settlement 的 token 预算与频率上限。
6. 探针任务（e2e/live）能否写生产库、怎么隔离。

## 7. 下一轮优先级建议（待确认）

1. **Router 通信瘦身**（§4）：brief 增量 + 心跳静默短路 —— 直接影响 49M tokens/日与超时率。
2. **状态机与投影一致性**（§2.2、§2.5、§3.4）：条件节点死局、waiting_user 语义、投影实时派生、terminal-vs-node 不一致、set/cancel/restore 拒绝。
3. **心跳 gate 竞态**（§2.1）：coordinate 回合也拿 `turnGate` 或 sweep 检查在跑回合。
4. **会话策略**（§2.3）：answer 保留会话；`always_new` 与用户指令的优先级。
5. **收尾与终态恢复**（§2.6、§3.7）：finish 循环上限、outbox 死信清理、重启恢复不翻已完成任务。
6. **事件/日志噪声治理**（§3.2）：step_observed 保留期与旧任务停扫；record tool Step 对已收尾任务静默。
7. 小项：决策内动作去重、3 分钟超时细分、探针污染隔离。

## 8. 附：证据复算方式

- 只读打开：`python3 -I -c "import sqlite3; c=sqlite3.connect('file:/path/task-kanban.db?mode=ro', uri=True); c.execute('PRAGMA query_only=ON')"`（非 UTF-8 列加 `text_factory=lambda b: b.decode('utf-8','replace')`）。
- 关键表：`tasks`（status/completed_at/updated_at）、`task_events`、`task_activities`、`workflow_runs`（`node_states_json`/`graph_json`）、`workflow_node_runs`（status/output_json/session_key/attempt/input_json）、`router_decisions`（status/error/actions_json/brief_json/prompt_tokens）、`router_events`（kind/status/last_error/attempt）、`router_sessions`、`outbox_items`、`workflow_node_parks`、`task_completion`。
- 例：统计 brief 重复率用转录 jsonl 的 user 消息（text 以 `{"version"` 开头）解析 `recent_activities[].id` 跨轮去重；token 统计直接 `SUM(prompt_tokens)` by `trigger_kind` / `task_id`。
- 观察窗口外的现场（#47/#56/#59/#134/#135）见已归档的 `docs/archive/plans/2026-12-18-router-workflow-lifecycle-convergence.md`；部署经过见 `docs/plans/PLAN_HISTORY.md` 与 2026-12-19 08:04 CST 的 deploy-all 记录。