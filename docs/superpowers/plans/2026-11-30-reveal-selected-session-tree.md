# 当前会话自动展开到其折叠层级

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TJ（claimed 2026-11-29T18:22Z）

## 目标

侧栏当前显示的会话若是子会话或任务组成员，应在选中会话变化（含首次加载）时自动展开它所在的折叠层级，让它可见：子会话展开从最上层父会话到自身的整条父链，任务组展开到当前成员所在组；两者叠加时都展开。

## 范围

- `useSessionChildTree.ts`：选中会话变化时，基于已加载会话表计算祖先链与 `task_id`，一次性写入子会话三态表和任务组展开表。
- 保持「换会话先复位子会话展开表」的既有语义；复位后再按新会话展开所需层级。
- 列表刷新/数据变化不重新展开；用户手动折叠后不会被强制打开，直到再次切换选中会话。
- 更新 `session-child-tree.test.mjs` 与 `session-task-group.test.mjs` 的源码守卫。
- `docs/upstream-customizations.yaml`：登记本组定制、边界与针对性测试。

## 验收

- 切到子会话时其完整父链可见；切到任务组成员时其任务组展开；嵌套两者叠加时都可见。
- 切换会话/节点后会重新计算；仅数据刷新或用户手动折叠不会重新展开。
- 类型检查、目标测试、前端全量测试、`make check-upstream` 通过。