# 会话体检收口到当前会话

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VM（claimed 2026-12-03T18:43Z）

> Plan 2026-12-04。用户明确产品决定：维护/体检永远只针对当前会话，不扫描其他会话；
> 同时修复体检面板内容贴边与复制按钮位置。本轮不执行任何删除类动作。

## 背景

2026-12-03 的会话体检面板按「全库扫描 + 其他 N 个会话」设计：侧栏入口不要求会话身份，
诊断 rootless 遍历所有项目，客户端再按项目合并运行时问题、排序、筛选。用户确认这个
模型不对：体检应只看当前会话。

同时截图显示面板正文贴着左右边缘：`PanelShell` 的 `mindfs-panel-body` 不带 padding，
各面板需自己给内容内边距；会话体检与会话维护面板都漏了这一层。

## 改动

1. **后端单会话诊断**：新增 `SessionMaintenanceDiagnoseSession(ctx, rootID, sessionKey)`，
   用 `manager.GetMeta` 只读一条会话；`GET /api/sessions/maintenance/diagnose?session=`
   走单会话路径。批量 `SessionMaintenanceDiagnose` 保留给看板 Router 工具与 sweeper。
   `sessionMaintenanceAdapterFor` 同步改用单会话定位，救援/清理不再遍历项目会话。
2. **前端只处理当前会话**：hook 去掉 `rootIds`、运行时问题清单、全库 sweep 与
   `healthOpen`；两个入口都必须带 `sessionKey`，否则不打开。诊断请求固定带 `session`。
3. **撤掉跨会话界面**：删除会话体检的「其他 N 个会话」折叠清单、排序/筛选、全库
   sweep 与清锁按钮；会话维护面板删除其他会话列表与全局陈旧锁入口。
4. **边距**：两个面板正文统一 `padding: 12px 14px 16px`，与 header/footer 的 14px
   对齐；窄屏面板宽度 100% 时同样生效。
5. **复制按钮**：会话信息菜单的复制按钮改为纯图标，钉在整个菜单容器右上角
   （`position: absolute; top: 8; right: 8`），保留 `title` 与 `aria-label`。

## 验收

- `npm run typecheck`
- `npm run build`
- `npx vitest run`（全量）
- `go test ./server/internal/api/... ./server/internal/sessionmaintenance/...`
- 不执行 `purge_empty` / `strip_images` / `clean_locks` / `restore`，不新增磁盘删除通路；
  已产生的 10 条 rescue 保持不变。