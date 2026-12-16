# 任务分组图标固定为宽态

> **ARCHIVED — 历史执行记录**：本文只作执行/设计证据，不是当前指令或状态来源。Active 计划由 `docs/plans/` 目录内容决定，完成台账见 [PLAN_HISTORY.md](../../plans/PLAN_HISTORY.md)。

> Scope IDs: G-SZ（claimed 2026-11-29T12:39Z）

## 目标

任务分组头（`TaskSessionGroupHeader`）左侧的堆叠卡片图标当前只在鼠标悬停时放大到 `scale(1.08)`，移开后缩回 `none`。用户要求去掉这个动态变化，直接固定为较宽的样式。

## 范围

- `web/src/components/session/TaskSessionGroupHeader.tsx`：图标的 `opacity` / `transform` / `transition` 固定为宽态；保留整行悬停底色作为可点击反馈。
- `web/tests/session-task-group.test.mjs`：加一条源码契约测试，钉住图标恒定放大、不再依赖 hover。
- `docs/upstream-customizations.yaml`：登记本组定制、边界与针对性测试。

## 验收

- 图标不再随鼠标进入/离开改变尺寸或透明度；宽态恒为 `scale(1.08)`。
- 整行悬停底色与三点菜单行为不变。
- `web` 类型检查、目标测试与 `make check-upstream` 通过。