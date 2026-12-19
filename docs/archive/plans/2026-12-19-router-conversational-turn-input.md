# Router 对话式回合输入

> Scope IDs: G-WTP（claimed 2026-12-19T05:35Z）

> 状态：Done

## 背景

Router 会话按任务持久，历史与最近变化本来就在上下文里；此前每轮 input 都是整份
`SituationBrief` JSON（最长 24 KiB、均值约 6 KB），既重复又把正常对话搞成机器协议。
审计记录见 [2026-12-19-kanban-router-lifecycle-audit.md](../analysis/2026-12-19-kanban-router-lifecycle-audit.md)。

## 改动

- 模型侧输入改为普通对话消息：用户留言轮只发原文；事件轮发简短事件通知（事件 ID、类型、
  载荷、产出摘录、节点证据摘要）；首轮附任务信息与可用 workflow；每轮附一小段当前现场变化
  （投递建议、待答提问卡、节点水位与进度、执行层实测）。
- 完整 `SituationBrief`（`decision.BriefJSON`）继续落库用于校验、审计与完成判定。
- `router_inspect_runflow` 返回当前现场块（task/delivery/execution/supervision/
  pending_question/active_execution/latest_run + run/nodes）；`router_inspect_workflow`
  允许省略 `workflow_id` 列出可用 workflow。
- 修复回合只发独立的校验失败提示，不再重发 brief。

## 验收

- `go test ./server/internal/kanban/ ./server/internal/api/ ./cli/cmd/` 全绿。
- `make check-upstream` 全绿，新增 Scope 组登记在 `docs/upstream-customizations.yaml`。
