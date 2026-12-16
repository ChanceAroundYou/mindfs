# pc 节点 Claude Code 安装探测失效（2026-11-30）

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-TV（claimed 2026-11-30T08:22Z）

## 复现与取证

- pc `GET /mindfs/api/agents` 只返回 codex；`?all=1` 中 claude 为
  `installed=false, available=false`，错误 `exec: "claude": executable file not found in %PATH%`。
- 远端实机确认 `C:\Users\10178\.local\bin\claude.exe` 存在、`claude.exe --version` 为
  `2.1.332 (Claude Code)`，ACL 正常；该目录只在 HKCU PATH，S4U 计划任务启动的 mindfs
  只继承系统 PATH，因此 `exec.LookPath("claude")` 必然失败。
- 同一台机器上 codex 能用，是因为 `preferWindowsDesktopCodex` 已把默认命令特化为
  WindowsApps 内的绝对 exe 路径。

## 修复

配置 finalize 阶段在 Windows 上把默认 `claude` 命令指向
`%USERPROFILE%\.local\bin\claude.exe`；只在安装器文件确实存在、用户没有显式指定
命令时生效，其它平台保持原行为。加入可测试的 GOOS 缝，让加载→探测路径能在
非 Windows 主机重放。

## 验收

1. 定向测试覆盖：找到安装器、显式命令不被覆盖、未安装保留 PATH 写法、非 Windows
   与其它 agent 不受影响、LoadConfig→probeInstallStatus 完整链路由 false 变 true。
2. `go test ./server/internal/agent/... -count=1` 全绿；`make check-upstream` 在登记后绿。
3. pc 在线实例的重现路径本轮**不重跑**：用户要求不部署、不重启、不对外发布。