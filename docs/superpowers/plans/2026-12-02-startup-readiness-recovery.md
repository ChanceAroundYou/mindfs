# 启动就绪超时与 Router 回放的预算冲突

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-UL（claimed 2026-12-01T23:45Z）

## Context

2026-12-02 重启后本机 systemd 单元连续失败：`mindfs did not become ready at 127.0.0.1:7331 within 8s`，nginx 502。SIGQUIT 栈显示主 goroutine 在 `waitForStartup` 等待，builder goroutine 停在
`workspaceManager.build → Kanban.RecoverOnStartupForRoot → replayCompletedToolSteps → recordRouterActivityStepForRun → InsertEvent`（SQLite）。
`/api/app/update` 的旧进程版本为 `9e37f5ad`，新装版本包含 Router A–D 与动态 Workflow 的合并；看板库已有 2481 条 router_events（2155 条 Step），启动回放要重扫全部任务/运行/会话再逐条查重写入。

回放本身幂等（`ON CONFLICT(unique_key) DO NOTHING`），但每次启动都在 `net.Listen` 之前同步完成；8s 预算在数据增长后被击穿，进程被 CLI 主动退出，回放永远没有机会跑完，形成重启死循环。启动回放与 KickPending 的顺序保证仍然重要（注释所引用的 KickPending 已不存在，但同一轮恢复还要把不可确定的运行置为 waiting_user），所以本轮不把恢复挪到后台。

## 范围

- 只调整 foreground（systemd 服务）启动的就绪超时，给同步恢复留出预算；交互式启动仍保持 8s 快速失败。
- 不改回放语义、不改数据库、不改 systemd 单元、不重启服务。
- 回放性能优化（预载已存在 Step、批量写入）作为后续独立项，不在本轮混入。

## 实施

1. `cli/cmd/mindfs.go` 提取 `startupReadyTimeout(foreground bool) time.Duration`：foreground 120s，其它 8s。
2. 新增 `cli/cmd/startup_timeout_test.go` 钉住两条返回值。
3. 在 `docs/upstream-customizations.yaml` 登记新组，提交信息带 `Scope: G-XX`。

## 验证

- `go test ./cli/cmd/...`
- `go build ./cli/cmd`、`make build && make install`
- 用户重启本机服务后：`/mindfs/api/hello` 可访问，`/api/app/update` 的 `current_version` 等于安装版本。
- 若 120s 仍不够，日志会再次报同一错误；届时改为优化回放而不是继续加时间。