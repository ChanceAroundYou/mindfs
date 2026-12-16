# 带顶部徽标的会话行固定高度

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TC（claimed 2026-11-29T13:52Z）

## 目标

侧栏会话卡片顶部带状态徽标（worktree / 问号 / error / plan / todo / task / 完成未读）时，当前只有 hover 或选中才把底色向上拓 6px，用户看到行高跳变。改为把这 6px 永久计入这类行的高度；不带徽标的行保持原有高度。

## 范围

- `SessionCard.tsx`：去掉依赖 `selected`/`hovered` 的临时 lift 与负外边距；徽标存在时固定增加顶部内边距，行高恒定。
- `SessionCardTopBadges.tsx`：更新常量语义注释（从「悬停拓位」改为「常驻顶部留白」）。
- 更新原有源码守卫测试与清单锚点，新增针对「带 icon 行高恒定、无 icon 行高不变」的测试。
- `docs/upstream-customizations.yaml`：登记本组定制、边界与针对性测试。

## 验收

- 带顶部徽标的会话行在未 hover / hover / 选中三种状态下高度逐像素一致。
- 无顶部徽标的会话行高度与改动前一致。
- 悬停/选中底色仍覆盖徽标区域，但不再靠状态切换负边距实现。
- 类型检查、目标测试、前端全量测试、`make check-upstream` 通过。