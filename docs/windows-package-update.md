# Windows 包目录更新（通用方案）

> 取代「临时往家目录塞编号脚本 + tgz」：一版一个版本化包目录、一个 manifest、
> 一个常驻更新器。本文是操作手册；链路细节与不变式见
> `docs/plans/2026-12-16-windows-package-updater.md`（Scope: G-ZO）。

## 概念

| 角色 | 位置 | 职责 |
|---|---|---|
| 发布者 | Linux 侧 `scripts/windows-package-build.sh` | 从构建产物生成 `<version>/` 包条目 + `current.json`（哈希由 `sha256sum` 回填） |
| 包目录 | 节点侧 `%LOCALAPPDATA%\mindfs\packages\`（缺省值由 `$env:LOCALAPPDATA` 推导，不写死盘符；可用 `-PackageRoot` 或 `$env:MINDFS_PACKAGE_ROOT` 覆盖） | 规范副本：`packages\<version>\mindfs.exe` + `web.tgz`；`manifest\current.json` 是唯一入口 |
| 常驻更新器 | `mindfs-updater.ps1`（仓库 `scripts/win/`，装入包目录根） | 读 manifest → 验哈希 → 备份 → 替换 → 健康检查，失败自动回滚 |
| 首次装机 | NSIS 安装器 `scripts/windows-installer/mindfs.nsi` | 拷贝、注册表、`\mindfs` S4U 任务、配对页——本方案不改动它 |
| Linux 驱动 | `scripts/deploy-win.sh` | 默认走包目录通道（推包 + manifest + 触发更新器）；`MINDFS_WIN_LEGACY=1` 回退旧内联替换通道（对账/排障用） |

脚本正文零版本、零哈希、零节点名硬编码。manifest 解析一律 `Get-Content -Raw`；
所有 `.ps1` 正文纯 ASCII（Windows 按 ANSI 代码页读脚本，非 ASCII 会吃掉换行）。

## 包目录布局

```
%LOCALAPPDATA%\mindfs\packages\
  mindfs-updater.ps1
  manifest\current.json
  packages\<version>\mindfs.exe
  packages\<version>\web.tgz
  backups\<yyyyMMdd-HHmmss>\    ← 每次更新前的线上备份（exe + web + backup.json）
  logs\updater-<yyyyMMdd>.log
```

`current.json` 字段（`scripts/win/current.json.template` 是种子模板）：

| 字段 | 说明 |
|---|---|
| `version` | 展示标签 |
| `exe_file` / `web_file` | 包目录内相对路径（含越界拦截，`../` 会被拒） |
| `exe_sha256` / `web_sha256` | 包内文件哈希（小写 hex） |
| `live_exe_sha256` | 期望的线上 exe 字节哈希；为空跳过对账 |
| `expected_prefix` | 可选，健康检查 URL 前缀（如 `/mindfs`） |

## 更新器三模式

```powershell
# 完整更新（无参即更新）：验包哈希 → 时间戳备份 → 停 \mindfs → 替换 exe+web
# → 验线上哈希 → schtasks /run → /health。任一步失败自动回滚到本次备份。
powershell -NoProfile -ExecutionPolicy Bypass -File %LOCALAPPDATA%\mindfs\packages\mindfs-updater.ps1

# 只读对账（三方哈希比对，不停服务、不写文件；退出码 0=一致 1=漂移）
powershell -NoProfile -ExecutionPolicy Bypass -File %LOCALAPPDATA%\mindfs\packages\mindfs-updater.ps1 -VerifyOnly

# 回滚到最近一次时间戳备份（manifest 损坏时仍可用）
powershell -NoProfile -ExecutionPolicy Bypass -File %LOCALAPPDATA%\mindfs\packages\mindfs-updater.ps1 -Rollback
```

参数：`-PackageRoot`（先取 `$env:MINDFS_PACKAGE_ROOT`，再缺省 `%LOCALAPPDATA%\mindfs\packages`；
`deploy-win.sh` 总是向节点现取该路径并显式传入，不在 Linux 侧写死）、
`-TaskName`（默认 `mindfs`）。经 ssh/EncodedCommand 触发时必须带
`-ExecutionPolicy Bypass` 并用 `-File`（stdin 的 `-Command -` 在 PS 5.1 上静默不执行）。

关键不变式（沿袭 `scripts/deploy-win.sh` 的实测教训，分别由
`web/tests/win-package-updater.test.mjs` 钉住）：

- 停占用只走 `schtasks /end`；Session 1 托盘实例按**精确路径**停，不按进程名全杀；
- 先删目标再搬，搬完 `Test-Path -Leaf`——`Move-Item -Force` 对占用文件会静默失败，
  对目录目标会把新 exe 搬进目录里；
- 「装对没有」用字节哈希，不用 `mindfs.exe --version` 的 stdout（GUI 子系统恒空）；
- 监听端口从进程实读（`Get-NetTCPConnection`），不写死（pc 7332 / hasee 7331）；
- 包内 exe 只**复制**不移动，`packages\` 保持规范副本供对账与回滚；
- 安装目录读注册表 `HKCU\Software\MindFS` 的 `InstallDir`，读不到回落
  `%LOCALAPPDATA%\Programs\mindfs`，绝不凭空拼第三种写法。

## 维护者更新一版（发布者侧，四步）

```bash
make build-web                                   # 前端（缺了打包脚本会先 die）
bash scripts/windows-package-build.sh <VERSION>  # 构建 exe + web.tgz + current.json
                                                 # → dist/windows-packages/<VERSION>/ + current.json
bash scripts/deploy-win.sh <VERSION> pc          # 默认通道：推包条目 + manifest，触发更新器
bash scripts/deploy-win.sh <VERSION> hasee       # 同理；两台共用同一份包、同一支脚本
```

`deploy-all.sh` 仍是全流程入口（`MINDFS_WIN_NODES=pc bash scripts/deploy-all.sh`
只发一台）。部署完成后对账：`ssh <node>` 跑更新器 `-VerifyOnly`，全 PASS 即三方一致
（包内 exe / 包内 web / 线上 exe）。

包目录在节点上累积历史版本（`packages\` 不自动清理）；磁盘吃紧时按版本号手工删
旧条目，`manifest\current.json` 不要指向已删条目（更新器会在验哈希阶段就报错退出）。

## 首次安装（全新机器）

1. 跑 NSIS 安装器 `scripts/windows-installer/mindfs.nsi`（或其构建产物
   `mindfs-setup.exe`）：完成拷贝、注册表、计划任务与配对页配置。
2. 把 `scripts/win/mindfs-updater.ps1`、`scripts/win/install-first.ps1`、
   `scripts/win/current.json.template` 推到节点，执行：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\install-first.ps1 `
  -UpdaterSource .\mindfs-updater.ps1 `
  -ManifestSource .\current.json.template
```

   它建包目录、从注册表读 `InstallDir`（读不到直接报错，不猜路径）、落更新器与
   manifest 种子，然后跑 `-VerifyOnly` 自检。种子 manifest 是占位哈希，自检会报
   漂移（退出码 1）——这是预期：下一步用真实包覆盖。
3. 发布者侧跑 `windows-package-build.sh` 生成真实包 + `current.json`，
   `deploy-win.sh` 推上去触发无参更新，完成首次落地。

从此该节点只走包目录通道。旧的家目录暂存文件
（`mindfs-<node>.exe.new`、`mindfs-<node>-web.tgz`、`activate-*` 编号脚本）
不再产生；存量残留可手工删除（本方案不自动清理，避免误删正在被引用的副本）。

## 故障分流

| 症状 | 先看哪 | 处置 |
|---|---|---|
| 更新器报 `package exe hash mismatch` | `packages\<version>\mindfs.exe` 是否完整传完 | 重新 `scp` 该条目，`-VerifyOnly` 复核；不要绕哈希直接更新 |
| `still holds ... after stop` | 托盘进程按路径没停掉（可能另一安装目录在跑） | 确认占用者路径；不要按名全杀 |
| 更新后健康检查不过 | 更新器日志 `logs\` + 是否已自动回滚 | 自动回滚已恢复旧版且健康即完成；日志里两次失败才是真故障，看 `backup.json` 版本 |
| `-VerifyOnly` 报 `live exe` FAIL | 线上被旁路改过（NSIS 重装、手工替换） | 以包目录为准跑一次无参更新收敛，或 `-Rollback` 回最近备份 |
| `manifest not found` | `manifest\current.json` 没落或 `PackageRoot` 传错 | 重跑 `install-first.ps1` 种子，或核对 `-PackageRoot`（支持 `$env:MINDFS_PACKAGE_ROOT`） |
| `path escapes the package root` | manifest 里写了 `../` 或绝对路径 | 修正 `exe_file`/`web_file` 为包内相对路径后重试 |
| 部署日志说「部署完成」但服务没起 | `deploy-win.sh` 末尾的「服务状态核对」 | 见下节；哈希一致不等于在跑 |

## 服务状态核对（部署收尾）

更新器重启服务用 `schtasks /run /tn mindfs`，而 `\mindfs` 的
`MultipleInstancesPolicy` 是 `IgnoreNew`：上一个实例还没退出时这次触发会被
**静默吞掉，退出码仍是 0**。所以 `-VerifyOnly` 通过只证明字节装对了，不证明
服务在跑。`deploy-win.sh` 因此在两条通道末尾都做同一件事（共用
`win_wait_pid` / `win_probe_health`）：轮询实读进程 PID，再从进程实读监听端口
探 `$PREFIX/health` 与首页；取不到进程就明写「未确认在跑」，不报成功。

端口必须从进程实读、不能写死：pc 的计划任务还带 `--addr 0.0.0.0:7332`，
hasee 用 config 的 7331，写死一个必然探错另一台。

## 回滚

- 自动：无参更新任一步失败 → 恢复本次时间戳备份并拉起，日志记
  `update failed ... rolling back` 与结果；回滚后仍不健康会显式记
  `ROLLBACK WARNING` 并以非零退出，禁止「假装成功」。
- 手动：`-Rollback` 恢复最近一次备份（exe + web）；manifest 损坏不影响回滚
  （健康前缀读不到时按 `/mindfs`、根路径依次探测）。
- 历史版本包仍在 `packages\<version>\` 里时，把 `current.json` 的
  `exe_file`/`web_file`/三组哈希改回该版本，再跑无参更新即可——不需要手改线上文件。
