# 设置页浮层层级与后台终端遮挡（2026-12-10）

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-XG（claimed 2026-12-10T03:43Z）

## 目标

设置页是 `document.body` 上的整页浮层（z-index 1100）。由它生成的确认框、提示、toast、更新弹窗必须显示在它**之上**；安装 / 更新 Agent 时打开的终端抽屉在 app 壳内，层级上永远压不过整页浮层，因此命令派发成功后设置页必须收起。

## 根因

1. 设置页 overlay 的 1100 高过 `DialogHost` 的 1001、`ApkUpdatePrompt` 的 1000、`FileTreeAboutDialog` 的 1000，确认框被设置页整页盖住；用户必须关掉设置页才能看到弹窗。
2. `ToastContainer` 没有 portal，受 `#root { isolation: isolate }` 约束，无法与 body 上的设置页比较层级。
3. Agent 生命周期命令派发后打开终端抽屉，但没人收起设置页；抽屉在 `#root` 内，永远不可能压过 body 上的设置页。

## 方案

- 新增 `web/src/shared/layers.ts` 作为 body 级浮层唯一层级表：`panel 1000 < settings 1100 < dialog 1200 ≤ notice 1250 ≤ toast 1300 < popover 10000`。
- `DialogHost` / `ApkUpdatePrompt` / `FileTreeAboutDialog` 改用 `Z_LAYER.dialog`，`ControlModeNotices` 改用 `Z_LAYER.notice`；`ToastContainer` portal 到 `document.body` 并使用 `Z_LAYER.toast`。
- `useAgentLifecycleActions` 改为返回是否已派发命令；`AgentSettingsSection` 在成功派发后调用 `onClose?.()` 收起设置页，露出后台终端抽屉。

## 验收

- 新增 `web/tests/overlay-layers.test.mjs` 钉住层级顺序、CSS/常量一致性、各浮层 portal 到 body、安装成功收起设置页。
- 新增 `e2e/test_settings_overlay_layers.py`：桌面与移动两种视口下用 Playwright 的 actionability 命中测试证明确认框按钮可点；安装 Agent 时拦掉真实 command 帧并断言设置页 detach、终端抽屉出现。
- 变异验证：把 `dialog` 临时改成 1001 时桌面 / 移动两例都红（`settings-page-overlay subtree intercepts pointer events`）。
- `npm run typecheck`、`npm test`、`make check-upstream` 通过。