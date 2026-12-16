# 完成证据可观测性与用户确认

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-YG（claimed 2026-12-11T01:38Z）

> Plan 2026-12-11。只本地提交：不 push、不部署、不重启任何节点。

## 目标

让 Router 与用户能分清「这一轮有没有进展、差哪条证据」，并给只能由人判断的完成缺口一个持久化确认入口；系统故障不能再被投影成「等你决定是否完成」。

## 范围

- Router `read_session` 增加 progress 摘要：完成工具调用数、最后输出时间；读取失败显式暴露，不再与「没有进展」混为一谈。
- 新增 `user_confirmed` 验收证据类：登记后一直算 needs_user，直到有用户确认覆盖。
- 用户确认落库到 `task_completion_confirmations`；完成报告与完成状态视图叠加确认记录，硬失败不可被确认放行；读取确认失败记为系统故障。
- 任务进入终态时刷新 `ResultSummary`，避免卡片继续显示上一轮的「等你决定」。
- 复核超时/不可用的系统行改述为系统故障，不再要求用户判断完成状态。

## 不做

- 不改前端交互与 API 路由。
- 不改发布版本、部署与服务重启。
- 不重构完成门既有的判定顺序。

## 验证

```bash
go test ./server/internal/kanban/
```