# Router 运行时事实与投递合同

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VZ / G-WA / G-WC / G-WD / G-WE / G-KT

Done. 2026-12-05 实施，2026-12-06 验收。

## 验收记录

- 全量 `go test ./server/internal/kanban -count=1` 通过（324.9s）；`go test ./server/internal/api ./server/internal/gitview -count=1` 通过（37.8s / 3.4s）。
- `make check-upstream` 通过（531 组，3295 个 delta 文件）。
- #158 数据修复：备份后清扫，`remaining applying: 0`、`dangling refs: 0`。
- 实施提交：G-VZ 工具层、G-WA 完成门、G-VZ brief 事实、G-WC worktree 重建、G-WD 启动清扫、G-WE 投递结算与 worker 会话；文件拆分 `d22d7363`。
- 收尾提交 `9571a1bd`（G-KT G-WE）：
  - 投递失败区分「未发送」与「结果未知」：未发送整批 `needs_user`（重试节点可带走）；结果未知仅该条 `delivery_failed`、绝不自动重发，其后留言 `needs_user`。测试 `workflow_comments_test.go`、`workflow_review_fixes_test.go`。
  - 删除无生产调用且会与 workflow_executor 双发的 `OutboxService` 写/投递引擎，只保留恢复所需读取；旧路径造数下沉到 `service_outbox_legacy_test.go`，生产写入口唯一为 `TaskStore.PostComment`（`service_outbox_test.go`）。
  - 进度抑制复核：`duplicate_inspection`、`duplicate_recent_report` 已有行为与回归测试（`route_say_repetition_test.go`），无代码改动。

## 背景

Router 的 Situation Brief 把「每个节点所有历史尝试」当成等待列表、把没有会话的运行中节点
报成「没有活动执行」，而留言投递（`deliver_to_active_run` / `answer_waiting_node`）只在
节点本轮结束后才结算：成功转成下一轮，失败/取消变成 `blocked` 且不再通知。结果是
Router 看到的事实互相矛盾，模型据此选错动作，用户留言被静默丢掉。

## 范围

1. 工具层约束：`ask_user` 与其他执行动作同轮时立即报错；`max_actions` 写明是每回合预算。
2. 完成门：证据门 `uncertain` + 零缺口时按 `contract_unknown` 收尾，不再输出「还有 0 项」。
3. Brief 事实：等待/失败节点按最新一次尝试；`latest_run.outcome` 与 `task.status` 分开；
   没有会话的运行中节点如实上报；服务端给出 `delivery` 建议。
4. 投递结算走 `continue_requests`/`outbox_items` 的单一写入口（`task_store_workflow_comments`）；
   节点失败/取消转 `needs_user` 并出卡，重试携带已排队留言；pending 阶段的留言绑定下一轮。
   `OutboxService` 的写/投递引擎没有生产调用，且与 workflow_executor 的发送路径重叠，已删除；
   只保留启动恢复所需读取，避免第二套写入口回来。
5. 启动恢复：回收 stale `applying` 决策与悬空引用。
6. worktree 重建：prepare 阶段自动重建已删除的 worktree，并核对登记表。
7. `message_agent` 默认投给最近一轮 workflow 的节点会话，而不是只找任务主会话。

## 非目标

- 不处理 `step_observed` 事件噪声与传输层重试（下一轮）。
- 不改多账户安全边界，不改控制面/数据面划分。