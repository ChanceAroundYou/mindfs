# 任务卡待审批角标与看板提示音

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WO（claimed 2026-12-07T09:42Z）

## 背景

用户反馈（2026-12-07）：审批等模块在任务卡上没有任何提示，也没有声音提醒。看板上的
`human_gate` 审批（`type=human_gate`）完全不可见——卡片已有的 `RouterAsk` 派生字段只认
`type=question`；会话侧的提示音也只在会话内 `ask_user_waiting` 从无到有时响，看板前用户
收不到任何信号。

## 范围

本组（批次 1）只做两件事，批次 2–5 另行排期：

1. **服务端派生字段**：`Task.PendingApproval` 把「工作流 human_gate 等待审批」与「Router
   自己派发的提问」合成一个卡片口径（gate 优先），随卡片下发。
2. **前端可见与可听**：任务卡出现审批角标；`task.updated` 推送里待审批 `activity_id`
   从无到有（或换成新审批）时，播放既有 `intervene` 提示音——与「需要介入」共用一个
   声音开关，不新增设置项。

不做：worker 原文隔离（批次 2）、ask 固定到本消息底部（批次 3）、派发时序与引擎兜底
硬失败（批次 4）、重启分类与证据门（批次 5）。

## 验收

- `TestTaskStorePendingApprovalCoversHumanGate` 通过：gate 等待行 → `PendingApproval` 为
  gate 且带 node_name；普通任务为 nil；`GetTask` 单条路径同口径。
- `task-card-pending-approval.test.mjs` 通过：纯函数映射、卡片 gate 文案、无审批无角标、
  `task.updated` 从无到有响 `intervene`、同 `activity_id` 重复不重响、换新审批再响、审批
  消失不响。
- `go test ./server/internal/kanban/ -count=1` 全绿；`cd web && npx tsc --noEmit` 干净；
  `cd web && npx vitest run --config ./vitest.config.ts` 全绿。