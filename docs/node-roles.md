# 节点与角色口径

> 根 [`AGENTS.md`](../AGENTS.md) 是项目指令入口；重启权限、构建/分发分工和硬边界以那里为准。
> 本文件只收**三角色口径**，避免各文档继续把旧 `role=control` / `control_sync.role=edge`
> 当成第二条轴。代码判据见 [`agent/rules/backend/roles.md`](agent/rules/backend/roles.md)。

## 三角色

| 角色 | 中文标签 | 能力要点 | 本机实例 |
|---|---|---|---|
| `controller` | 主控 | 权威控制面 + 前端 + 数据面 + relay hub + 节点登记 | **本机**（`home`，127.0.0.1:7331） |
| `worker` | 运行节点 | 仅数据面、可拨出 relay；控制面与静态资源一律 403 | **pc-wsl / fn**（7331）；**hasee-wsl**（7341，本地运行，待登记） |
| `edge` | 边控 | 前端 + 控制面副本/代理 + 数据面、可拨出 relay、可被提升 | **pc / hasee**（Windows 边控端，缺省 0.0.0.0:7331） |

一个账户最多一台 controller。worker 可拨 relay 收任务，但不因此获得控制面；edge 的副本
不是第二份真相。前端只读 `/health.role` 判角色，不能用 `GET /` 403 推断。

## 节点表（角色列以本文为准）

| 代号 | 实际是 | 主机名 / 节点名 | 角色 | 单元 | 监听 | 重启 |
|---|---|---|---|---|---|---|
| **本机** | Proxmox VM Ubuntu 26.04 | `home.xiaokubao.space` (192.168.1.6) / `home` | `controller` | 迁移后为 user `~/.config/systemd/user/mindfs.service` | `127.0.0.1:7331` | 迁移后用 `systemctl --user restart mindfs` |
| **pc-wsl** | WSL Ubuntu 24.04 | `pc.xiaokubao.space` / `pc-wsl` | `worker` | user `~/.config/systemd/user/mindfs.service` | `127.0.0.1:7331` | `ssh pc-wsl 'systemctl --user restart mindfs'`，Agent 可执行 |
| **hasee-wsl** | hasee 上的 WSL | `hasee-wsl` | `worker`（待主控登记） | user `~/.config/systemd/user/mindfs.service` | `127.0.0.1:7341` | `ssh hasee-wsl 'systemctl --user restart mindfs'`（需授权） |
| **fn** | fnOS | `fn.xiaokubao.space` / `fn` | `worker` | user `~/.config/systemd/user/mindfs.service` | `0.0.0.0:7331` | `ssh fn 'systemctl --user restart mindfs'`，Agent 可执行 |
| **pc** | 同台物理 PC 的 Windows 边控端 | `ssh pc` → 宿主 `小哭包` / `pc`（旧直连前缀 `/mindfs-win`） | `edge` | 计划任务 `\mindfs`（S4U + Boot/Logon 触发，Session 0） | `config.addr`（`0.0.0.0:7332`） | `schtasks /end` → 停 Session 1 同名 `mindfs.exe` → `schtasks /run`；完整序列见 `scripts/deploy-win.sh` |
| **hasee** | 另一台 Windows 边控端（2026-12-07 装机） | `ssh hasee` → `粘粘包` / `hasee` | `edge` | 计划任务 `\mindfs`（S4U，Session 0） | `config.addr`（`0.0.0.0:7331`） | 同上；`scripts/deploy-win.sh <VERSION> hasee` |

「本机」不是 PC：**PC = WSL 所在的 Windows 物理机**（`ssh pc` → 宿主；`ssh pc-wsl` → WSL）。
`/home/nnb/...` 是 WSL 家目录，本机是 `/home/xiaokubao`。
pc 与 hasee 是边控端，不是 worker：控制面请求经配对通道到主控，但分发路径与两个 worker
相同（本机编译产物 + ssh 安装），Windows 上没有源码库。「装上了」与「在跑」是两件事，
`deploy-win.sh` 取不到 PID 就明写「未确认」。

### Windows 边控端的部署参数化

`scripts/deploy-win.sh [VERSION] [NODE]` 由 pc 与 hasee 共用（旧名 `deploy-pcwin.sh`，
2026-12-07 改名并参数化）。脚本里**刻意不登记任何节点专属常量**：

- 安装目录从节点自己读 —— `HKCU\Software\MindFS` 的 `InstallDir`（安装器写的），
  读不到才回落到 `%LOCALAPPDATA%\Programs\mindfs`。pc 装的是 `...\Programs\MindFS`、
  hasee 是 `...\Programs\mindfs`，拼出来的第三种拼法谁都不认识。
- 监听端口从进程实读（`Get-NetTCPConnection -State Listen`），不写死。pc 的
  `config.addr` 是 `0.0.0.0:7332`（2026-12-13 起计划任务不再带 `--addr`，旧安装的
  `--addr 0.0.0.0:7332` 已被提权重注册清掉）；写死 7331 就永远探错端口、
  打出假的「首页 unreachable」。
- 节点表只登记 ssh 别名（`MINDFS_PC_HOST` / `MINDFS_HASEE_HOST` 可覆盖），
  `deploy-all.sh` 按 `MINDFS_WIN_NODES`（缺省 `pc hasee`）逐台部署。

新增一台 Windows 边控端：先用 `scripts/windows-installer/` 装机并配对，再在
`deploy-win.sh` 的 `win_node_host` 里加一行别名。`web/tests/win-helper.test.mjs`
钉住「脚本里没有节点专属常量」这条，加常量会红。

日常更新默认走**包目录通道**（G-ZO，[windows-package-update.md](windows-package-update.md)）：
产物打进包目录 `%LOCALAPPDATA%\mindfs\packages\packages\<version>\` + `manifest\current.json`，
由常驻 `mindfs-updater.ps1` 三模式（无参更新 / `-VerifyOnly` / `-Rollback`）落地；
`scripts/windows-package-build.sh` 是发布者侧生成包与 manifest 的入口。
`deploy-win.sh` 的旧内联替换保留为 `MINDFS_WIN_LEGACY=1` 回退。首次上机除 NSIS 外，
还需跑 `scripts/win/install-first.ps1` 初始化包目录并自检。

## 旧配置兼容映射

配置归一由 `nodeinfo.EffectiveRole(nodeRole, controlSyncRole)` 完成，服务端向外只报新值。

| 旧 `role` | 旧 `control_sync.role` | 归一为 | 说明 |
|---|---|---|---|
| `""` / `control` / `controller` | 空 / `primary` | `controller` | 不配置就是改造前的行为 |
| `""` / `control` / `controller` | `edge` | `edge` | pc 的存量写法 |
| `worker` | 任意 | `worker` | 执行节点 |
| `edge` | 任意 | `edge` | 新写法直接标边控 |

`/health.role` 与 `/api/node-info.role` 输出 `controller|worker|edge`；controller 额外带
`legacyRole: "control"`，供一个发布周期内仍按旧字符串判断的脚本过渡。未知字符串不要
猜角色。

## 运维要点（未改硬边界）

- 回环身份控制台在 `http://127.0.0.1:<port>/local/`；带部署前缀的构建（生产四端都是 `/mindfs`）是 `http://127.0.0.1:<port>/<prefix>/local/`。worker 也提供，与静态 UI 无关。
- 主控先分别运行 `systemctl show mindfs -p ActiveState,UnitFileState,MainPID` 和 `systemctl --user show mindfs -p ActiveState,UnitFileState,MainPID`。用户级应为 active/enabled，系统级应为 inactive/disabled。用 `ss -lntp 'sport = :7331'` 核对监听 PID 与用户级 MainPID 一致。仅 linked 表示还没有完成迁移。
- 若仍由系统级 `/etc/systemd/system/mindfs.service` 运行，首次迁移由用户在仓库根目录的独立终端运行 `bash scripts/controller-service.sh migrate`。迁移会中断托管会话，等待端口接管最多 240 秒，失败时尝试恢复系统服务。不要同时启动两个单元。
- 迁移后从独立终端重启用 `systemctl --user restart mindfs`。正常部署会在末尾独立重启并核验，查看 `journalctl --user -u mindfs-deploy-restart.service`。如需保留当前会话，使用 `--no-restart`。
- WSL 与 fn 没有源码库，永远别在 worker 上编译；唯一分发路径是 `bash scripts/deploy-all.sh`，不推 `web/dist`。
- 本机是否真的跑着新二进制：`/proc/$(pgrep -x mindfs)/exe` 与 `~/.local/bin/mindfs` 同 inode，且 `/mindfs/api/app/update` 的 `current_version` 一致。
- 更新源有两条上游：GitHub release（缺省）与内网镜像（`make mirror TAG=<版本>`，home 的 nginx 经 `/mindfs/mirror/` 只读暴露）。节点侧靠 `update.release_base` / `update.raw_base` 选上游，`release_base` 必须带 `/rel`；同一条 Ed25519 签名链路，换源不降安全性。当前指针与「哪些节点已切过去」见 [`mirror-update-source.md`](mirror-update-source.md)。
- 完整能力矩阵、控制面路由、交接状态机与 profile 切换见 [`multi-node-control-plane.md`](multi-node-control-plane.md)。
