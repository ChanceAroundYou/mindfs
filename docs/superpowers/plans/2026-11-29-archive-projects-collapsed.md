# 归档会话列表项目默认折叠

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TB（claimed 2026-11-29T13:24Z）

## 目标

打开「已归档对话」视图时，里面的所有项目分组无条件默认折叠；用户仍可手动展开某个项目。主会话列表的展开态与持久化不受影响。

## 范围

- `ProjectSessionListProps` / `useMultiProjectSessionList`：增加归档视图专用的默认折叠选项，关闭时读写主列表持久化展开态，打开时每次复位为空。
- `ArchivedSessionsPanel`：传入默认折叠选项，并以 `isOpen` 作为复位键，保证每次打开都是全折叠。
- `web/tests/archived-panel.test.mjs`：钉住归档视图传参与 hook 的折叠/持久化边界。
- `docs/upstream-customizations.yaml`：登记本组定制、边界与针对性测试。

## 验收

- 归档面板打开时所有项目分组折叠；手动展开后关闭再打开，重新回到全折叠。
- 主列表的项目展开态照旧持久化，归档视图的手动展开不写回主列表。
- 前端类型检查、目标测试与 `make check-upstream` 通过。