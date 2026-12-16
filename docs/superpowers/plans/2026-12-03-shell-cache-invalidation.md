# 前端壳缓存失效与手动强刷

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-VK（claimed 2026-12-03T14:36Z）

> Plan 2026-12-03。用户选定「先彻底清缓存再看一眼」，本轮不做磁盘层清理，只解决
> 「装了新版前端但客户端仍跑旧壳」。

## 背景与取证

用户手机端（原生壳 / 长驻 WebView）看到的是旧界面：标题栏 `⋯ → 会话维护` 里
没有「上下文救援」，会话体检仍显示 `0B` 假数据。服务端已安装新 bundle。

只读排查结论：

- `SHELL_CACHE = mindfs-shell-<hash>` 由 Vite 插件按 precache URL 列表计算；
  每个 JS chunk 都注入随机构建戳，文件名随内容哈希变化，因此每次构建 SW 缓存名
  与 `service-worker.js` 字节都会变，激活后清掉旧缓存。这一环没有缺陷。
- `index.html` / `service-worker.js` 已是 `Cache-Control: no-cache`；带哈希的
  `assets/*` 为 immutable。`Service-Worker-Allowed` 不需要：SW 位于部署根、作用域
  是 `./`。
- 真正的缺口有两处：
  1. `manifest.webmanifest` 没有 `Cache-Control`，且被 Go 静态服务当成
     `text/plain` 返回 —— 浏览器/PWA 侧可能长期吃旧 manifest。
  2. 原生 Capacitor 壳不注册 Service Worker（`shouldRegisterServiceWorker()`
     对原生壳返回 false），长驻 WebView 不会自行重新导航；没有「发现服务端换了
     壳就重载」的路径，也没有用户可点的强制刷新入口。

## 改动

1. **manifest 响应头**：`manifest.webmanifest` / `manifest-light.webmanifest`
   加 `no-cache`，并返回 `application/manifest+json; charset=utf-8`。
2. **构建戳进 HTML**：`index.html` 增加 `mindfs-build-stamp` meta，占位符由
   Vite 插件注入与 JS chunk 相同的 `buildStampValue`。
3. **服务端戳查询**：新增 `GET /api/app/shell-version`（`no-store`），读取当前
   静态目录 `index.html` 的构建戳。走 `/api/` 是为了绕开 SW 的 cache-first。
4. **运行中页面自检**：`installShellUpdateGuard()` 在回到前台 / 重新联网 / 每
   10 分钟比对服务端戳，变化后整页 reload；同一目标戳只尝试一次（sessionStorage），
   存储不可用则不动作，避免刷新循环。
5. **手动强刷**：`forceRefreshShell()` 注销全部 SW、删除 `mindfs-*` Cache Storage、
   清掉防循环键后 reload；「关于」对话框增加当前 bundle 名与「强制刷新界面」按钮。

## 验证

- `npm run typecheck` 通过。
- `npx vitest run tests/shell-update.test.mjs tests/about-client-updates.test.mjs tests/session-maintenance.test.mjs`：24/24 通过。
- `npm run build` 通过；产物 HTML meta 与 JS 构建戳一致，SW 缓存名随构建变化。
- `go test ./server/internal/api/ -run 'TestManifest|TestShellVersion|TestServingStaticDir'` 通过。
- 已知无关红：`TestAllGoFilesStayBelowTheHardLine`（`cli/cmd/mindfs.go` 501 行，
  属并行会话的 task-148 重构，不在本轮范围）。

## 手机端操作路径

1. 确认连的是主节点地址：`https://home.xiaokubao.space/mindfs/`（relay 地址则用
   `https://home.xiaokubao.space/mindfs/relay/<edge-name>/`）。
2. 完全杀掉 App（从最近任务里划掉），重新打开；进入任意会话，点标题栏 `⋯`：
   - 能看到「上下文救援」= 新壳已生效；
   - 仍只有旧项 = 继续第 3 步。
3. 在「关于」对话框记录 `界面 <bundle>` 行；若本轮版本已包含该行，点
   「强制刷新界面」。若「关于」里没有这一行（说明壳太旧），则在系统设置里清除
   MindFS / 浏览器的站点数据（存储与缓存），或换用浏览器打开同一 URL 并硬刷新。
4. 仍未生效时回报：节点名（home / wsl / fn / pc）、完整 URL（含 `/mindfs/` 或
   relay 前缀）、`关于` 里的 bundle 名（或截图）、以及 `⋯` 菜单实际可见项。

## 执行记录

- 2026-12-03：实现并验证，未 push、未部署、未重启任何节点；10 条已完成的
  rescue 保持原样，未运行 `purge_empty` / `strip_images` / `clean_locks` / `restore`。