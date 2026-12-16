# Windows 通用包目录更新：`mindfs-updater.ps1` + `current.json` manifest

> Scope IDs: G-ZO（claimed 2026-12-15T16:16Z）

> 目标：把 Windows 边控端（pc / hasee）「往家目录塞编号脚本 + tgz」的临时更新方式，
> 收敛为一套与具体版本、与具体节点无关的通用方案：固定包目录、manifest 驱动、
> 常驻更新器三种模式。本工作区只做仓库内落地，不触碰线上 pc 宿主机。

## 现状（2026-12-16 代码面）

仓库里**没有**编号激活脚本的实现，也没有 `mindfs-updater.ps1`；交接基线里只有
`%LOCALAPPDATA%\mindfs\packages\` + 端点 `/exe` 路径约定。本次按该基线实现，现状链路为三条：

| 环节 | 实现 | 问题 |
|---|---|---|
| 首次装机 | NSIS 安装器 `scripts/windows-installer/mindfs.nsi`（per-user、弹窗配对页） | 完整，保留 |
| 日常更新 | `scripts/deploy-win.sh`（Linux 驱动；内联 PowerShell 停任务→替换 exe→校验→拉起；exe/web 分两次 scp 落家目录暂存） | 内联 heredoc 难维护、失败无回滚、每次更新换一套脚本名 |
| 自更新 | `server/internal/update/`（GitHub release + Ed25519 签名 manifest） | 只认 GitHub release，不认局域网包目录 |

## 设计（通用版）

### 包目录布局（节点侧，默认 `%LOCALAPPDATA%\mindfs\packages\`）

```
%LOCALAPPDATA%\mindfs\packages\          （默认；可用 -PackageRoot 覆盖，或 $env:MINDFS_PACKAGE_ROOT）
  mindfs-updater.ps1            ← 常驻更新器（整机一份，版本无关）
  manifest\current.json         ← 当前应装版本（唯一入口，更新器只认它）
  packages\<version>\mindfs.exe
  packages\<version>\web.tgz    ← web 静态资源压缩包（tar -czf 的 dist 内容）
```

`-PackageRoot` 缺省 `%LOCALAPPDATA%\mindfs\packages`，这是**部署参数**而非版本常量，允许每台机器不同。

### `current.json`（manifest）字段

| 字段 | 含义 |
|---|---|
| `version` | 版本标签（仅展示与日志） |
| `exe_file` | exe 在包目录内的相对路径（如 `packages\v37\mindfs.exe`） |
| `web_file` | web tgz 的相对路径 |
| `exe_sha256` / `web_sha256` | 包内文件哈希（小写 hex） |
| `live_exe_sha256` | 期望的线上 exe 哈希；为空表示不校验线上态 |
| `expected_prefix`（可选） | 期望的 URL 前缀（健康检查用；缺省不校验） |

所有版本号、哈希、路径都从 manifest 读，脚本正文零硬编码；解析用 `Get-Content -Raw`。

### 更新器三模式（`scripts/win/mindfs-updater.ps1`）

| 模式 | 行为 |
|---|---|
| （无参）Update | 读 manifest → 验包哈希 → 停 `\mindfs` → 时间戳备份 live exe → 替换 exe+web → 验线上哈希 → `schtasks /run` → 健康检查；任一步失败自动回滚并写日志 |
| `-VerifyOnly` | 只读：manifest/包哈希/live 哈希三方对账后退出码 0/1，不动任何文件、不停服务 |
| `-Rollback` | 恢复最近一次时间戳备份（exe + web），校验后拉起计划任务 |

关键不变式（全部来自既有链路的实测教训）：

- 停占用只走 `schtasks /end`；文件被占用时按**目标路径**处理，与进程名无关；
- 替换前先删目标（目录递归删、文件删除），`Move-Item` 搬完再 `Test-Path -Leaf`；
- 验「装对没有」用字节哈希，不用 `mindfs.exe --version` 的 stdout（GUI 子系统下恒空）；
- 监听端口从进程实读（`Get-NetTCPConnection`），不写死；
- 脚本正文纯 ASCII（Windows 按 ANSI 代码页读 .ps1）；日志与错误信息可以走 UTF-8 输出。

### 首次安装（全新机器）

新链路**不改动 NSIS 安装器**，只补一个初始化脚本 `scripts/win/install-first.ps1`，
它做 NSIS 覆盖不到的三件事：

1. 建包目录（默认 `%LOCALAPPDATA%\mindfs\packages\`）、放好更新器与 `current.json`；
2. 从节点注册表 `HKCU\Software\MindFS` 读 `InstallDir`（读不到报错退出，不猜路径）；
3. 调用更新器（无参模式）完成首次落地并跑 `-VerifyOnly` 自检。

NSIS 仍负责：拷贝文件、写注册表、注册 `\mindfs` 计划任务、配对页写 `config.json`。
本脚本只在 NSIS 装完、或包目录首次建立时运行，二者不互斥。

## 落地清单

- `scripts/win/mindfs-updater.ps1` — 常驻更新器（三模式）
- `scripts/win/install-first.ps1` — 首次安装初始化（包目录 + manifest 落点 + 自检）
- `scripts/win/current.json.template` — manifest 模板（占位哈希，注明生成方式）
- `scripts/windows-package-build.sh` — Linux 侧从构建产物生成包目录条目并回填 manifest（exe 哈希、web tgz 哈希、live_exe_sha256）
- `scripts/deploy-win.sh` — 新增默认通道：只推一次 exe + manifest 并触发 `-VerifyOnly`\`-Update`；旧内联替换通道保留为 env 回退（`MINDFS_WIN_LEGACY=1`），默认不变行为供对账
- `docs/windows-package-update.md` — 操作手册（包目录、三种模式、回滚、故障分流）
- `web/tests/win-package-updater.test.mjs` — 契约测试（ASCII、manifest 字段、无节点常量、无版本硬编码、回滚结构）
- `docs/upstream-customizations.yaml` — 登记本组（Scope 见头部戳记）

## 验收

- `web/tests/win-package-updater.test.mjs` 通过；
- `go run ./scripts/check-upstream` 全绿；
- `bash -n scripts/deploy-win.sh`、`scripts/windows-package-build.sh` 语法通过；
- 发布者侧在本机即可生成 `current.json`（字段完整、哈希可由 `sha256sum` 复核），
  不连任何 Windows 节点。
