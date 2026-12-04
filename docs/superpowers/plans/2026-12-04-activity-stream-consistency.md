# 活动流一致性：回复展示稳定、排序统一、结算与体检修正

> Scope IDs: G-VO / G-VP / G-VQ / G-VR / G-VS（claimed 2026-12-04T02:19Z）

> Plan 2026-12-04。用户批准范围 3：一并处理只读核查列出的五项问题。

## 背景与取证

本轮只读核查（本机 `task-kanban.db` 快照 + 当前源码）确认了五条独立机制：

1. **直连回复内容跳变**：直连回合完成时活动 `summary` 为空、`body` 为原文，超过
   240 字后异步压缩，CAS 同时改写活动 `summary` 与任务 `ResultSummary`；前端完成态
   读 `summary || body`，同一气泡由长原文变短。用户明确不要这种机制。
2. **排序分叉**：服务端 `activityOrderBy` 对已完成 `agent_reply` 用 `updated_at`、
   其余用 `created_at`；前端 WS 只追加/原位更新，不重排。摘要 CAS 又推进
   `updated_at`，造成完成后再移动一次。#148–153 六个样本按创建时间与服务端顺序
   逐位比较均有差异。
3. **直连结算失败**：`applyRouteRecordAcceptance` 只忽略 `sql.ErrNoRows`，而
   `WorkflowRunForTask`/`WorkflowRunByID` 返回 `ErrWorkflowRunNotFound`；#152/#153
   各有一条 `apply record_acceptance(seq=0): workflow run not found on this task node`
   失败记录。
4. **健康提示误导**：巡检把「10 分钟没有新 stream frame」写成「可能卡住」；#152
   随后完成 198 次工具调用，证明空窗不等于停摆。
5. **step_observed 账本噪声**：`routerTriggerForEvent` 无映射，`ConsumeRouterEvents`
   以 `unknown router event kind step_observed` 跳过（2026-12-03 以来 875 条）。
   事件本身有真实消费者（投影/文件步骤参数），不能删除。

## 目标

- 直连完成回复的对话正文固定为原文；压缩摘要只服务任务卡预览。
- 活动顺序只有一份合同：服务端返回顺序 = 前端实时顺序 = 刷新后顺序。
- 直连任务无 Run 是合法状态，不再记为结算失败；显式绑定的 Run 丢失仍报错。
- 健康提示只陈述「未观察到新输出」，不推断执行已停止。
- 已知非调度的 Router 事件显式终态消费，不再以 unknown kind 跳过。

## 改动

### 1. 直连回复展示合同（对话正文固定为原文）

- `service_activities_summary.go`：直连路径只写任务 `ResultSummary`，不再
  `ReplaceSummaryIfUnchanged` 写活动 `summary`；`broadcastActivityUpdated` 只广播
  任务卡关心的字段或不广播活动变更（活动内容未变）。移除 `wantSummary` 的直连用法，
  保留工作流路径现状。
- `activity_direct_summary_test.go`：`TestDirectReplyGetsCompressedSummary` 改为断言
  活动 `summary` 仍为空、`body` 为原文、任务 `ResultSummary` 为压缩文本；其余三个
  用例（短文本跳过、失败保留原文、不重复压缩）语义不变。
- 前端 `activityDisplayText` 的完成态回退规则保留（历史工作流回复仍可能只有
  summary），但直连回复将永远不会走到「完成态有 summary」分支。

### 2. 统一活动排序合同

- 新增 `task_activities.completed_at`（终态时间）：
  - `types.go` 的 `TaskActivity` 增加 `CompletedAt time.Time` + `json:"completed_at,omitempty"`；
  - `activity_store.go` 幂等 ALTER 迁移，回填已完成/失败/取消行（取 `updated_at`，
    空则 `created_at`）；`activitySelectColumns`、`scanActivity`、`Insert` 同步；
  - `finishActivityByID`/`UpdateStatus`/失败结算写入 `completed_at`；摘要、正文 CAS
    不再影响排序键。
  - `activityOrderBy` 改为：已完成 `agent_reply` 用 `COALESCE(NULLIF(completed_at,''), created_at)`，
    其余 `created_at`，rowid 决胜。
- 前端：
  - `TaskActivity` 增加 `completed_at?: string`；
  - `activityModel.ts` 新增 `activitySortTime` 与稳定排序 `sortTaskActivities`，
    与后端同一语义；
  - `useTaskActivities.ts` 首拉与每次 WS/HTTP 合并后统一排序；
  - `ActivityMessage.tsx` 已完成回复的时间标签用 `completed_at || created_at`，
    `title` 同时给出创建与完成时间。
- 测试：Go 排序合同（摘要更新不改变顺序、completed_at 缺失回退）、前端
  「实时事件流与全量重载同一顺序」「摘要更新不移动位置」。

### 3. 修复直连 record_acceptance

- `activity_route_acceptance.go`：`errors.Is(err, sql.ErrNoRows) ||
  errors.Is(err, ErrWorkflowRunNotFound)` 都视为合法无 Run。
- 测试：直连任务无 Run 不报错；显式绑定 Run 丢失（`WorkflowRunByID` 返回
  `ErrWorkflowRunNotFound`）仍报错；其他存储错误原样上抛。

### 4. 健康提示改为证据表述

- `router_task_health.go::routerEventHealthUnverified`：`turn_stalled` 改为
  「no new stream output for X while the turn is still marked running; output
  watermark idle is not evidence that execution stopped」；保留「探针仍回包」说明。
- `router_prompt.md` 规则 11/12：运行期事件只能按 brief 事实汇报；`turn_stalled`
  与 `run_stalled`/`direct_stalled` 一样，不得写「卡住 / 卡死 / 已停止」。
- 测试：`router_task_health_test.go` 断言新文案关键词与禁止词。

### 5. step_observed 作为已知非调度事件消费

- `router_coordinate.go`：新增 `routerEventNonScheduling(kind)`（`step_observed`、
  `gate_decided`），`ConsumeRouterEvents` 对它们写明确 reason
  （`non-scheduling event: <kind>`）并终态 skip，不触发 Router、不重试。
- 不删除事件，不改投影与参数读取消费者；已 skip 的历史记录不迁移。
- 测试：`step_observed`/`gate_decided` 幂等消费且 reason 不含 `unknown`；真正未知
  kind 仍走 unknown 分支。

## 针对性测试

| 测试 | 钉住什么 |
|---|---|
| `activity_direct_summary_test.go::TestDirectReplyGetsCompressedSummary` | 直连完成正文=原文，摘要只进任务卡 |
| `activity_store_test.go::TestActivityOrderUsesCompletedAt` | 摘要/正文更新不改变已完成回复位置 |
| `activity_store_test.go::TestActivityOrderFallsBackWhenCompletedAtMissing` | 历史行 completed_at 为空时回退 created_at |
| `activity-model-order.test.mjs` | 实时流与重载同序、摘要更新不移动 |
| `activity_route_acceptance_test.go` | 无 Run 合法、绑定 Run 丢失报错、其他错误上抛 |
| `router_task_health_test.go::TestTurnStalledWording` | 只陈述无新输出，不含“卡住/停止”断言 |
| `router_coordinate_step_event_test.go` | step_observed/gate_decided 已知非调度、未知仍 unknown |

## 验证

- `go test ./server/internal/kanban/`
- `cd web && npm test`
- `make check-upstream`
- 隔离实例（`XDG_CONFIG_HOME` + 独立端口）发一条 >240 字直连留言：完成后气泡正文
  不变；刷新、重连、摘要落地前后顺序一致；结算无 `workflow run not found`。

## 风险与边界

- **迁移**：新增列与回填在打开库时执行一次；旧库 `completed_at` 为空时排序回退，
  不会因迁移失败改变顺序。迁移只加列，不重建表。
- **历史数据**：已 skip 的 `step_observed` 保留原状态，不重放、不删除。
- **前端排序**：稳定排序按服务端同一时间键；相同时间仍按原数组顺序（对应 rowid）。
- 不做：push、部署、重启服务、清理数据库；不改工作流路径的摘要语义。

## 实施顺序

1. 直连回复展示合同 + 测试。
2. completed_at 迁移、排序合同、前端排序与时间标签 + 测试。
3. record_acceptance 修复 + 测试。
4. 健康提示文案 + prompt + 测试。
5. 非调度事件消费 + 测试，跑整体门禁。

每步是独立逻辑单元，完成后按 Conventional Commits（中文）显式 pathspec 提交，
提交信息标对应 `Scope: G-XX`，并登记 `docs/upstream-customizations.yaml`。