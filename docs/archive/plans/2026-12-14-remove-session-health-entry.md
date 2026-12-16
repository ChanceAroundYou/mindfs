# 删除「会话体检」菜单入口，只保留「会话维护」

> Scope IDs: G-ZG（claimed 2026-12-14T14:34Z）

## 背景

会话页右上角 ⋯ 菜单里「会话体检」与「会话维护」功能重复：两者都只诊断当前会话、
救援/清图/删空会话的能力也完全一致。用户裁定删除「会话体检」，只保留「会话维护」。

## 改动

1. 删除 `web/src/components/app/SessionHealthPanel.tsx` 组件及 `AppRootView` 的挂载。
2. `SessionHeaderMenu` 移除「会话体检」菜单项与 `SESSION_HEALTH_EVENT` 派发；
   「会话信息」区（节点/项目/会话名/编号 + 复制）保留不动。
3. `useSessionMaintenance` 去掉 `mode` 参数（不再有 health 模式），事件监听只挂
   `SESSION_MAINTENANCE_EVENT`；`SessionMaintenancePanel` 调用同步简化。
4. `shared/sessionMaintenance.ts` 删除 `SESSION_HEALTH_EVENT`。
5. i18n 删除死键 `sessionHealth.{menu,title,reload,runtimeMissing,reclaimable,openMaintenance}`；
   `sessionHealth.identity*` / `copyIdentity` / `copied` 仍被菜单的信息区使用，保留。
6. 后端无独立的体检端点，不动。
7. 登记清单：G-RC / G-UI / G-VM 中与 SessionHealthPanel、SESSION_HEALTH_EVENT、
   `sessionHealth.runtimeMissing` 相关的 files/anchors 同步删除或更新。

## 验收

- `tsc --noEmit` 通过；`vitest` 全量通过。
- 构建产物中不再出现「会话体检」文案与 `sessionHealth.menu` 键。
- `menu` 里只剩「会话维护」一个维护入口。