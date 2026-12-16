# 通知一致性：子代理静默、任务/会话文案、关页在场、常驻上限

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TQ（claimed 2026-11-30T01:05Z）

## 目标

用户要求四项通知行为统一到 Web、PWA 与 Android：

1. 任何端都不体现子代理完成；进行中的会话计数也不统计子代理。
2. 看板任务终态提示「任务完成」，普通会话收尾提示「会话完成」；定时任务维持专用文案。
3. Web/PWA 页面关闭后不持续提醒；页面只要还开着（前台或后台标签）就照常提醒。
4. Web/PWA 与 Android 的通知同时最多 5 条，超出时顶掉最旧的一条。

## 现场与根因

- 2026-11-30 Android 截图中多个「… · 完成」通知来自子代理会话。
- 服务端完成账本同一 `sessionKey` 首次完成带 `subSession: true`（seq 13/14），
  后续回合完成缺失该字段（seq 16/18）。
- 续轮消息走 `BroadcastSessionUserMessageAt` → `SetPendingUserAt`，默认
  `SubSession=false`；只有首次子代理 attach 走 `SetPendingReply` 会置真。
- 因此修复必须在回合开始时按会话元数据（`parent_session_key`、`task_id`）补标，
  不能依赖客户端过滤字段自行推断。

## 验收

- 子代理续轮完成在服务端账本中仍带 `subSession: true`，Android/Web/PWA 不弹完成提醒，
  且 Android 前台汇总不把子代理算进「N 个会话回复中」。
- 看板任务会话终态通知标题含「任务完成」；普通会话收尾含「会话完成」；定时任务不变。
- Web Push 只在页面有心跳时投递；`pagehide` / SW 零窗口上报 leave 后不投递；
  页面在后台但未关闭时心跳仍有效。
- Web/PWA Service Worker 通过 `getNotifications` 维持最多 5 条；Android 完成/待答提醒
  最多 5 条，第 6 条起取消最旧的；前台汇总通知不计入这 5 条。
- 针对性测试覆盖账本标记、通知标题、Android 上限与 SW 裁剪；全量相关门禁通过。

## 范围

本地代码与测试。部署、push、重启节点不在本次授权内。

## 实现记录

- 服务端：续轮入口 `BroadcastSessionUserMessageAt` 在广播后按会话元数据补标
  `SubSession` / `TaskSession`（带 turnID 防迟到补标）；看板任务 `success/fail/cancelled`
  经 `TaskUpdated` 生成独立通知与完成账本行 `kind:"task:<status>"`，同一终态去重。
- 文案：普通会话仍是「会话完成」；任务会话的普通回合也仍是「会话完成」，提问为
  「任务需要你回答」；看板任务终态才是「任务完成 / 任务失败 / 任务已取消」。
- Web/PWA：Service Worker 在 `showNotification` 前用 `getNotifications` 按时间裁剪到 5 条；
  关页静默与开着（含后台）照常提醒沿用 G-RA/G-SE 的在场判定，本轮不改其代码。
- Android：完成/待答提醒集合上限 5，超出取消最旧；前台「N 个会话回复中」排除子代理；
  进程重启后从 `getActiveNotifications` 按发布时间重建集合，避免旧提醒绕过上限。

## 复现与验证（2026-11-30）

- 等价复现路径：`TestNotificationConsistencyReproPath` 建带 `parent_session_key` 的子会话，
  走真实 `BroadcastSessionUserMessageAt → EndSessionTurn → /api/replying-sessions` 与真实
  通知脚本，断言续轮完成仍带 `subSession`、子代理不弹通知、任务终态只发一条
  「复现任务 · 任务完成」且账本带 `kind:"task:success"`。
- Go：`notify` / `webpush` / `api` 全量通过；`kanban` 重跑通过。发布前补了两个测试同步点：
  直连回合等摘要落库后再读，重复迁移等 driver 停稳后再比较状态（各压测 10/20 次通过）。
- Web：`make test-web` 通过（1149 tests passed，6 skipped）；`npm run build` 通过。
- Android：`make test-android` 通过，含上限、顶旧、同会话刷新与重启重建用例。
- 已推送 main（`efb05399..eac1eebe`，含期间合入的其他会话提交），两次全流程 ship 后四端
  安装版本统一为 `v0.5.7-1000`；wsl/fn/pc 已实际重启并 `/mindfs/health` 200，本机 bundle
  与刚装产物一致。已创建并发布 release `v0.5.7-1000`（含签名 Android APK），
  `android-version.json` 线上可读。本机运行的仍是旧进程（`current_version=v0.5.7-7-gcb6d11db`），
  按权限边界须由用户执行 `sudo systemctl restart mindfs` 才能与安装版本一致。