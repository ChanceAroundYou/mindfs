# 看板任务失败复盘：#182 / #183

> 记录时间：2026-12-11
> 数据来源：主节点 `<repo>/.mindfs/tasks/task-kanban.db`（`tasks` / `task_activities` / `router_decisions` / `router_events` / `workflow_runs` / `workflow_node_runs`）
> 时间口径：数据库存 UTC；下文全部换算为本地 UTC+8。
> 代码基线：`main` @ `731c6139`（task-182 已合入，分支与 worktree 已删除，工作区干净）。

## 结论

#182 的“垃圾问题”不是话术问题，而是三个机制缺口被一次错误启动放大：

1. **选错计划**：18:17 用户选的是“重新起草同样的 T0→后端/前端→独立审查图”，Router 决策却因 `cancel_run` 校验失败被整条拒绝，随后**回落路径用 recommender 从留言里挑了一个已发布 workflow** 起跑；实际执行的是 `worker-local-workflow-authoring:v2`（G-WJ/WK/WL 旧计划），快 2 小时后才由 worker 自己发现指令错位。
2. **取消假成功**：20:11 用户拍板“收掉”，系统记“已取消本轮执行”，但 `waiting_user` 的 p3 节点没被取消；20:24 一句“继续骑”把它拉起，后续节点又跑了约 2 小时 52 分。
3. **证据门结构性死锁**：5 次完成宣告、0 次可通过。唯一缺口是“收尾节点自称完成但未验证”，而系统没有任何“用户确认”入口；用户确认 3 次都不生效，最后由用户选择放弃宣告。

## 量级对比

| | #183 页面闪烁 | #182 Router 闭环 |
|---|---|---|
| 用户留言 | 8 | **21** |
| Router 提问 | 7 | **12** |
| Agent 回复 | 5 reply + 19 progress，8 条空正文/仅摘要 | 52 条，**7 条空正文** |
| 系统提醒 | 8 条仅有摘要的行、6 条“暂无新产出”心跳 | **21 条 attention**（8 条是模型档修改） |
| 完成宣告 | — | **5 次，全部失败** |
| 时长 | — | **12:48 → 次日 01:52，13 小时** |

#182 的 12 个问题里，至少 10 个是系统故障、worktree 并发或证据门逼出来的“选一种绕法”，真正的产品决策只有 23:47 的收尾选择（23:14 的合并冲突解法算半个）。

## #182 的六个问题

### 1. 启动校验缺失 + 决策被拒后的静默替换（代价最大）

- 12:48 首条留言指定 `workflow-new-feature:r4`。这不是 `:draft-rN` 也不是 `:vN`，落库时只校验非空（`service_tasks.go:100`），真正解析在首轮 dispatch 才失败，活动行 `status=failed`、正文为空，原因只在 summary：`workflow version not found`。
- 18:17 用户选择“重新起草同样的图”。Router 同一决策里先试 `cancel_run` 清掉失败 Run，被校验拒绝：`cancel_run is not allowed: this run has no open nodes left`（失败节点不算 open）。**整条决策因此 rejected**。
- 拒绝后走 `FallbackRoute`（`router_service.go:431`）→ `dispatchLegacyActivity`（`activity_service_dispatch.go:162`）→ `beginWorkflowRun`，由 recommender 按留言文本挑版本；18:17:29 的占位活动已带上 `worker-local-workflow-authoring:v2`，18:18:38 Run 落库。
- 用户看到的下一句只是“新一轮 workflow 执行已在推进”，没有任何地方说明这张图是目录里的旧计划。20:10 p3 worker 自己指出：节点指令来自 G-WJ/WK/WL，本任务应是 G-XI/G-XJ/G-XK/G-XM。

**机制问题**：Router 回合被拒 → 旧路径接管并**主动启动一个未计划的工作流**；用户选项文本不绑定图，选择被静默替换。

### 2. `cancel_run` 只取消 queued/running，不取消 waiting_user

- 20:11:59 attention 写“已取消本轮执行”；`cancelOpenWorkflowNodeRuns` 取的是 `ListOpenWorkflowNodeRuns`，SQL 只查 `status IN (queued, running)`（`task_store_workflow_runtime.go:35`），p3 的 `waiting_user` 行原样保留。
- 监督观测的 `OpenNodes` 却把 `waiting_user` 算作 open（`router_supervision.go:212`），所以校验放行——**校验与执行口径不一致**。
- 20:24 用户“继续骑” → `answer_waiting_node` → p3 attempt 2（20:25:40）→ review_fix（20:26–21:43）→ 人工门（21:43）→ handoff（23:03 才成功）。
- Router 在 20:24 自己说“p3 处于等待确认状态、不能由我代取消”，与 20:11 的“已取消”直接矛盾。

这个问题在当前 main 上仍然存在。

### 3. 模型档空转

- 17:50 的 4 节点 Run 在 T0 报“节点无显式模型，harness 不允许默认档”；17:55 改 `claude-sonnet-5`、18:11 再改 `sonnet`，两次都提示“下一次重跑生效”，Run 仍失败。
- 8 条 attention（4 节点 × 2 次）+ 18:08、18:11 两个间隔 3 分钟的同题提问；用户只能自己补一句“请直接换成 sonnet”。
- 机制：当前 main 已允许空/`default` 模型（`workflow_model_guard.go:22-25`），原始错误类别已消失；但“改图上的 model 不能救活失败的 attempt，只能新开 Run”这个事实当时没有进入 Router 的 brief，导致它把无效动作当成修复路径反复提议。

### 4. 重启后的“状态不明”

- 22:01:39 handoff attempt 1 变 `unknown`；22:02 Router 说“只有任务指令，没有产出记录”。
- 22:04 用户原话：“你能不能不要老是说状态不明？worker 没到最后输出，但是明明有一大堆中间过程啊……分析清楚后，尽可能继续旧节点。”
- Router 承认：“我能读的只有文本段，工具调用明细看不到。”
- 代价：handoff 重跑三次（22:05 → 22:47 waiting → 22:54 → 23:03），约 1 小时。
- 机制：`router_read_session` 返回的是文本块（`router_read_session.go:33-41`）；工具调用的 replay reader 存在，但服务于证据核对，不进 Router 的进展视图；`last_output_at` 有水位，但 `unknown` 节点没有把它转成“做到哪一步”。

### 5. 完成证据门死锁（用户被耗了 1.5 小时）

时间线：

| 时间 | 事件 |
|---|---|
| 23:47 | 第 1 次 `complete_task` |
| 23:52 | 驳回：3 项证据不成立 |
| 00:12 | 第 2 次宣告 |
| 00:14 | 同样 3 项驳回 |
| 00:27 | 第 3 次宣告 |
| 00:28 | 自动补做 2 次耗尽，转“需要你介入” |
| 00:44 | 用户：“我都批准了怎么还不行？” |
| 00:53 | 第 4 次宣告 |
| 00:54 | 只剩 1 项：“节点自称完成但标记为未验证，需要你确认” |
| 01:11 | 第 5 次宣告（用户已在详情页确认） |
| 01:12 | 同一条提醒原样再来一遍 |
| 01:14 | 用户选择“停止宣告循环” |

机制：

- 缺口来自 `workflow_completion_rules.go:239`：节点状态是 success，但产出被标为 unverified，于是固定要求“人确认”。
- `parkCompletionNeedsUser`（`service_completion.go:214-246`）只写一条 needs_you 记录并 `parkForUser`，**没有落地任何“已确认”状态**；`CompletionStatusNeedsYou` 只用于去重（`:223`）。
- 前端 `TaskCompletionChecklist.tsx` 是只读清单，没有确认按钮；验收项只有 `self_report / artifact / independent_verification` 三类（`workflow_acceptance.go:85`），**没有 user-confirm 类别**。
- 重新宣告会重新机检同一节点，结果必然相同——这是结构性死锁，不是模型不努力。
- 独立复核会话两次“产出中途断掉”，断掉后的兜底又转成 needs_user（`service_completion_verifier.go:90`），产生第二类无法关闭的缺口。

### 6. 输出噪声与陈旧摘要

- 52 条回复里 7 条空正文；8 条模型档修改各占一行；00:54 与 01:12 的提醒一字不差。
- 01:51 的 `result_summary` 仍写“分支剩 10 个未合入提交、`docs/plans/README.md` 会冲突、主 checkout 有 2 个未提交改动，待你决定 cherry-pick 还是 merge”。事实是：01:48 已全部合入 main（`731c6139`），task-182 分支和 worktree 都已不存在，`git status` 干净，main 领先 origin 27 个提交。**摘要把一个已经不存在的决策摆在任务卡最显眼的位置。**

## 与 #183 的共同根因

| 根因 | #182 表现 | #183 表现 |
|---|---|---|
| 失败回合不“停世界”，回落路径继续动作 | 决策 rejected → 旧路径起错计划 | 直连结算失败后占位行残留、跨会话污染 |
| 把内部错误转成“需要你拍板” | 12 个问题里 10 个是系统故障的绕法 | 3 个纯垃圾问题（本地重启、agent 池内部失败、跨会话占位） |
| 用户确认不是状态 | 3 次“我确认”都不进证据门 | 确认后占位未清 |
| 观测面不足 | 看不到工具调用，只能报“状态不明” | 只有摘要，没有阶段/产出，只能报“暂无新产出” |

## pc-wsl #29 / #30 现场

| 任务 | id | 状态 | 窗口 | 活动 / 决策 / 事件 / runs |
|---|---|---|---|---|
| #29 CAI smoke 最终状态核验与管理 | `task_59a3460d55894046` | `success` | 12-09 00:37 → 12-10 12:03 | 183 / 90 / 2227 / 5 |
| #30 生产数据 | `task_f3fcbb385fa65ea8` | `running` | 12-10 12:51 → 12-11 03:17 | 108 / 71 / 786 / 3 |

库里所有时间戳是 UTC，下文已换成 UTC+8。

### #29：四个问题

1. **180 秒超时后由 recommender 起了别的 workflow**。12-09 23:04:40 的用户留言决策 `fallback`，`context deadline exceeded`，耗时 180019ms；随后实际在跑的是 `wind-diff-structural-fidelity:v11`（S2-14→S3-02→S4-02→S6-02），不是用户 15:04 要的图。23:19:29 Router 自己承认“当前实际在跑的最新一轮不是你要的图”。23:21:05 又一次 `fallback`（`response stream ended unexpectedly`，3923ms）。与 #182 的启动替换是同一个入口：`router_service.go:431` → `activity_service_dispatch.go:162`。
2. **模型档改不动**。12-09 09:20:43 `preflight_audit` attempt 1 用 `gpt-6.1-luna` 失败（codex 支持列表只有 `gpt-6.2-sol/gpt-6.2-astra/gpt-6.1-terra/...`）；13:32:35 改为 `gpt-6-luna` 并声称“下一次 attempt 生效”；13:53:22 attempt 2 记录的仍是 `gpt-6.1-luna`。三重锁：`SetWorkflowNodeModelForRouter` 只改 `run.Graph`（`workflow_runtime_node_admin.go:56`）；`CreateRetryWorkflowNodeRun`/`CreateAnsweredWorkflowNodeRun` 复制 `original.Model`（`task_store_workflow_runtime.go:137-141、180-184`）；执行时 `workflow_node_capability.go:198` 又用 `nodeRun.Model` 覆盖节点档。改图、复制旧行、冻结行覆盖，任何一环都让修改变成空操作。
3. **回合类型死锁的两半都出现了**。12-10 07:38 用户留言回合要重试被拒（“用户留言回合没有监管观察，不允许直接触发重试”），12-10 08:15 的 `d93576b0` 修好，08:37 部署后 08:38 重试成功；12-10 09:42:51 反过来，事件回合要答复 waiting 节点被拒（“答复只允许在用户留言回合投递”）。后半在 HEAD 仍未修：`validateRuntimeEventActions` 白名单没有 `answer_waiting_node`（`router_tool_repoint_session_test.go:116`）。
4. **终态来回翻**。12-10 09:53 卡片已显示“任务已结束”并拒绝留言 → 11:05 用户留言又把任务拉活 → 11:29 “任务现已被取消” → 12:03 `success`。竞争写入者至少两个：12-09 23:47 的 `startup_reconcile` 和 12-10 09:43:56 的 `run_settled`；没有“终态只由一处裁决、且不可被后续扫描覆盖”的规则。

### #30：五个问题（外加一个观察）

1. **部署重启打断在飞回合，且只在下次启动才结算**。13:56/16:05/17:10/17:37 起的四个直连回复，直到 18:22 重启才统一变成“进程重启时这一轮还在执行…”，中间挂了 1–4 小时；18:23 的汇报里又写成 05:56/08:05/09:10/09:37，转录口径和活动行对不上。12-10 重启：08:37、18:22、20:28、22:15、23:03；12-11：03:11、03:16、03:17。结算只发生在启动扫描（`service_recover_startup.go:58`），重启前的空窗没有后台对账。
2. **19:09:15 run-4394 失败**：`workflow node "cai_main" has no explicit model; harness defaults are not allowed`。`71bee8de`（12-10 23:32）修了空/`default`，但当时 pc-wsl 的构建（18:22 的 `2ad89659`）不含它，03:17 的 `32079bd9` 才包含。这是“已修但没落地”的典型。
3. **19:52 run-5424 失败**：`model "claude-opus-5-5" is not supported by agent "claude" (supported models: default, opus, fable, sonnet, haiku)`。`318779fe`（全 ID 支持）已在 18:22 的构建里，但它只改 `internal/dispatch` 的 manifest；真正拦住执行的是 `server/internal/api/usecase/session_model_validation.go:172`，模型目录来自 Claude CLI 的 `ListModels`，HEAD 上仍只报别名。**结论：全 ID 在 workflow 执行路径上仍被拒，这项“修复”没有用户可见效果。**
4. **20:10:48 的决策确实包含 `set_node_model cai_main=haiku` 且状态 `applied`**，但 20:12:15 attempt 3、20:23:19 attempt 4 记录仍是 `claude-opus-5-5`——三重锁的第 3 条生效。20:12:30 想换新 workflow 被拒（`run_workflow is not allowed for runtime event turns`）；20:23 想 `skip_node` 被拒（`ai_diag` 正在运行）。两条出路同时被回合类型和运行中保护堵死。
5. **留言未送达只有提示**。22:07:12、23:36:32 两个 `waiting_user` 节点各挂 1 条留言，系统提示“重试该节点会把它们一起带过去”，但没有自动重试，节点就一直停着。
6. **观察项**：pc-wsl 的 journal 有大量 `[relay] tunnel.error ... websocket: bad handshake (status 429)`，与上述失败没有直接因果，但会污染排查。

#30 当前停在 03:04:21 的“要不要放行三设备派发方案”，是在等用户决定，不是死锁；03:16 静默、03:17 重启。

### 版本与部署时间线（pc-wsl）

| 时间 | 版本串 | 相对修复 |
|---|---|---|
| 12-10 18:22 | `v0.5.7-4000-198-g2ad89659` | 含 `d93576b0`、`318779fe`；**不含** `71bee8de` |
| 12-11 03:16 | `v0.5.7-4000-212-gbca507fb` | 同上 |
| 12-11 03:17 | `v0.5.7-4000-241-g32079bd9` | 含 `71bee8de`，即 current HEAD |

## 修复状态（三任务合并）

| 问题 | 关键证据 | 状态 |
|---|---|---|
| 空/`default` 模型 fail-closed | `71bee8de`，`workflow_model_guard.go:22` | 已修；12-11 03:17 才部署，pc-wsl 19:09 的失败在部署前 |
| 用户留言回合可 retry / 监管 | `d93576b0`，`router_brief.go:246` | 已修已部署（12-10 18:22 起） |
| 全模型 ID（`claude-opus-5-5`） | `session_model_validation.go:172` 仍按 CLI 目录拒绝 | **未真正修复**：只覆盖 dispatch manifest，执行前校验没改 |
| `set_node_model` 对下一次 attempt 生效 | 图 / retry 行 / 冻结行三重锁 | **未修**，且无测试覆盖 |
| `cancel_run` 覆盖 `waiting_user` | `task_store_workflow_runtime.go:35` 与 `router_supervision.go:212` 口径不一致 | **未修**（#182 有直接证据；#30 只有 UI 叙述，证据较弱） |
| rejected / 超时后静默起 workflow | `router_service.go:431` → `activity_service_dispatch.go:162` | **未修**（#182、#29 各一次） |
| runtime-event 回合答复等待节点 | `validateRuntimeEventActions` 白名单 | **未修** |
| 终态单一裁决、不可被复活 | `startup_reconcile` / `run_settled` / 用户留言竞争写 | **未修** |
| 重启后持续对账 | 仅 `service_recover_startup.go:58` 启动扫一次 | **未修** |
| `needs_user` 用户确认入口 | `workflow_completion_rules.go:239` | **未修** |
| 工具调用 / 水位可视 | Router 只有文本摘要 | **未修** |
| `result_summary` 随回合刷新 | `tasks.result_summary` 写入路径 | **未修** |
| 并行只读分支 | `9a4f368f`，默认关；写节点仍串行 | 已实现，默认关闭 |
| 留言未送达 | `workflow_comments.go:279` 只提示 | 未修，需产品决定 |

## 合并建议

**P0（一个改动面解决三类现场）**

1. **回合失败后不许“换个办法继续干”**：用户留言决策 rejected / 超时后不进入 `FallbackRoute`；runtime-event 回合只允许观测与取消，`run_workflow`、`patch_run`、`answer_waiting_node`、重试都放到用户留言回合。这条同时消掉 #182 的错计划、#29 的结构保真替换、#30 的 `run_workflow` 拒绝。
2. **模型档只留一个真值**：`set_node_model` 同步更新该节点尚未启动的最新 attempt（或 retry/answer 建行时从图重解析），执行时不再无条件用 `nodeRun.Model` 覆盖；补“改档后下一次 attempt 真的换了模型”的回归测试。顺带解决 `claude-opus-5-5`：要么在 session 校验里把家族全 ID 归一到别名，要么让 prober 目录包含全 ID；只改 dispatch manifest 没有用。
3. **取消语义对齐**：`cancel_run` / `cancel_task` 把 `waiting_user` 算作开放节点并真正关闭，取消后立刻清执行态；否则 UI 报成功、任务继续挂着。
4. **终态只由一处裁决**：`run_settled` / `startup_reconcile` / `turn_settled` 按优先级合并，终态不可被更晚的恢复扫描覆盖。用户留言是否允许复活终态任务要产品决定；建议明确拒绝并提示新建任务，而不是静默复活。

**P1**

5. 重启后做持续对账（不只启动一次），部署前把节点标 draining 并等待在飞回合收口，避免回合挂几小时。
6. `needs_user` 增加 `user_confirmed` 证据类与确认入口，让“我确认”成为状态而不是聊天记录。
7. Router 观测面补 `last_output_at` 与工具调用计数；`result_summary` 随回合刷新，避免陈旧收口文案。

**P2**

8. 留言未送达：自动重试，或在任务卡上给“带回留言重试”的按钮。
9. 单独排查 pc-wsl relay 429 洪泛。

## 待裁决

1. **#182 的摘要与状态**。建议先把 `result_summary` 改成事实（全部已合入 `731c6139`、分支/worktree 已清理、main 领先 origin 27），是否从 `waiting_user` 改成成功由你定；你 01:14 明确选过“留在待审核”，我默认不改状态，只修摘要。改生产任务库需要你授权。
2. **push 27 个提交**。未授权，本轮不动。建议等你确认是否连同 #183 那条线一起推。
3. **部署/重启**。未授权；本机 `sudo systemctl restart mindfs` 仍只由你执行。
4. **是否排期修上面四项 P0**。建议按 P0→P1 出实施计划（TDD、Scope 登记、不改生产数据）；P0 里第 2 项还要你定“全 ID 归一”还是“目录补全”。
5. **#183 仍在跑**（`task_fc50072bf9e90081`），本轮不介入。
6. **#30 是否放行三设备派发方案**（03:04:21 在等你）；#29 的 `result_summary` 也还是 12-10 的旧文案，是否一并修需要授权。

本文件由只读排查整理，没有改生产数据、没有部署或重启。按编号回复，或直接说“全按建议”。