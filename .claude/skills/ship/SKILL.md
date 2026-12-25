---
name: ship
description: 代码变更后的收尾闭环：门禁测试 → 提交推送 → 本机编译 → 推送产物到两个 worker（pc-wsl / fn）与两台 Windows 边控端（pc / hasee，edge）安装重启 → 版本与 bundle 对账。触发词：收尾/部署/发布/上线/deploy/推上去/更新过去/更新 worker/多端部署
---

# Ship — 代码变更收尾闭环

> 把 AGENTS.md「部署与提交闭环」那段散文固化成一条命令。**默认直接跑 `bash scripts/deploy-all.sh`**，别再手搓一串 make/ssh。

## 一句话

```bash
bash scripts/deploy-all.sh                  # 提交已在 main：走推送 + pc-wsl/fn/pc/hasee 部署
bash scripts/deploy-all.sh -m "fix: 说明"   # 顺便把工作区改动提交了
bash scripts/deploy-all.sh --no-restart     # 只推产物+安装，不重启 worker
bash scripts/deploy-all.sh --no-local-restart # 本机安装但不重启，远端设备照常重启
```

## 铁律（违反=部署了坏代码）

1. **门禁不过不推**：`go test` / `tsc --noEmit` / `web npm test` 三项全绿才允许 push。脚本已内置，不要 `--skip`。
   前端测试统一由 Vitest 执行；`npm test` 覆盖 `.test.ts` 与 `.test.mjs`，源码契约用共享逻辑路径读取器。
2. **主控按实际服务归属处理**。系统级仍在运行时只安装，由用户在独立终端执行 `bash scripts/controller-service.sh migrate`。用户级接管后，默认部署会中断托管会话，先确认已获停服授权。要保留会话用 `--no-restart`。
3. **worker 侧可以直接重启**。`ssh pc-wsl 'systemctl --user restart mindfs'` 与 `ssh fn 'systemctl --user restart mindfs'` 都是 user 单元，Agent 可直接执行。
4. **WSL 与 fn 都没有源码库，永远别在 worker 上编译**。WSL 的 `~/projects/mindfs` 只剩 `.mindfs/` 数据目录；两个 worker 都只接收本机构建好的产物。去 worker 上 `make build` / `git pull` = 走错路了。
5. **不在 main 上不部署**。脚本会直接拒绝 —— 先走 `/worktree-finish` 合回 main。
6. **对账要真的看**：版本号是**逐字比对**（推过去的就是本机那个二进制文件，必须完全相同，脚本不一致即停）。bundle **哈希不同是正常的**（每次构建注入随机戳 `buildStamp()`，见 `vite.config.ts:30`），**字节数相同才说明内容一致**。
7. **pc / hasee 要认 PID，不认「已重启」这句话**。计划任务 `\mindfs` 的登录类型自 2026-11-07 起是 **S4U**（原 `InteractiveToken` —— 那种从 ssh 触发 `schtasks /run` 根本起不了进程，而脚本照样打「已重启」），并补了 `BootTrigger`，所以进程落在 Session 0、不需要有人登录。`scripts/deploy-win.sh` 会轮询取回进程 PID 与实际监听端口，取不到就打印「未确认在跑」。看到那条警告别当成成功；自己核对：`ssh pc "netstat -ano | findstr :7332"`。
8. **Windows 边控端是两台，共用一支脚本**。`scripts/deploy-win.sh [VERSION] [NODE]`，NODE 取 `pc` / `hasee`；`deploy-all.sh` 按 `MINDFS_WIN_NODES`（缺省 `pc hasee`）逐台部署，任一台失败即停。脚本里没有节点专属常量：安装目录从节点的 `HKCU\Software\MindFS` 读，监听端口从进程实读 —— 别照抄某一台的路径或端口去手工 scp，那正是 2026-12-07 之前 hasee 装不上的原因。

## 脚本做了什么

| 步 | 动作 | 失败即停 |
|---|---|---|
| 0 | 查 `MERGE_HEAD`、确认在 `main` | ✓ 半截合并/错分支直接拒 |
| 1 | （可选）`git add` 指定目录 + commit | ✓ |
| 2 | `go test ./...` / `tsc --noEmit` / `npm test`（Vitest） | ✓ 日志留 `/tmp/mindfs-*.log` |
| 3 | `git push origin main` | ✓ |
| 4 | 本机 `make build && make install` | ✓ |
| 5 | `tar` 打包产物 → `ssh pc-wsl`、`ssh fn` 解包 → `install` → （默认）重启 → 回报版本号；交叉编译 Windows 二进制 → `scripts/deploy-win.sh` 装到 pc 与 hasee（`schtasks /end` → 换二进制 → `schtasks /run`） | ✓ 版本号不一致直接停（任一台 Windows 失败也 `die`） |
| 6 | 核对本机 `/` 引用的 bundle 就是刚装进去的那版 | 只警告不中断 |
| 7 | `scripts/controller-service.sh` 检查服务归属，迁移后通过独立用户单元重启并核验 | 查 `journalctl --user -u mindfs-deploy-restart.service` |

**第 5 步推的是什么**：`mindfs` 二进制 + `agents.json` —— `make install` 装的东西里**去掉 `web/dist`**（worker 不服务静态资源）。打一条 tar 流走 ssh，分别落在 worker 的 `~/.mindfs-deploy/` 暂存目录，装完即删。

> **不推 `web/dist`**：WSL 与 fn 都是纯 worker 节点，按设计不服务静态资源（`GET /` 是 403），前端只装在本机。

## 各机器别叫错

| 代号 | 实际是 | 单元 | 监听 | 源码库 | 脚本怎么处理 |
|---|---|---|---|---|---|
| **本机** | Proxmox VM，Ubuntu 26.04 | 迁移后 user | `127.0.0.1:7331` | 有（`~/projects/mindfs`） | 先按 docs/node-roles.md 核对服务归属 |
| **pc-wsl** | PC 上的 WSL，Ubuntu 24.04 | **user** | `127.0.0.1:7331` | **无** | 收产物 + 安装 + 直接重启 |
| **fn** | fnOS，`fn.xiaokubao.space` | **user** | `0.0.0.0:7331` | **无** | 收产物 + 安装 + 直接重启 |
| **pc** | 同台物理 PC 上的 Windows 边控端（`ssh pc` → 宿主 `小哭包`；旧配置写 `role=control` + `control_sync.role=edge`，启动时归一） | **无 systemd**（计划任务 `\mindfs`，登录类型 S4U → Session 0） | `config.addr`（`0.0.0.0:7332`；2026-12-13 前任务里还硬编码 `--addr 0.0.0.0:7332`，已提权重注册清掉） | **无** | `scripts/deploy-win.sh <V> pc`：换二进制 + web + 辅助脚本 + `schtasks /run`；轮询 **PID + health** 并回报，取不到写「未确认在跑」（见铁律 7） |
| **hasee** | 另一台 Windows 边控端（`ssh hasee` → `粘粘包`；2026-12-07 装机） | **无 systemd**（计划任务 `\mindfs`，S4U → Session 0） | `config.addr`（`0.0.0.0:7331`） | **无** | `scripts/deploy-win.sh <V> hasee`，同上 |

ssh 别名是 `pc-wsl`（→ `pc.xiaokubao.space`，user `nnb`）、`fn`（→ `fn.xiaokubao.space`，user `xiaokubao`）、`pc` 与 `hasee`（两台 Windows 边控端）。分别用 `MINDFS_PCWSL_HOST`（默认 `pc-wsl`，兼容旧 `MINDFS_WSL_HOST`）、`MINDFS_FN_HOST`、`MINDFS_PC_HOST`、`MINDFS_HASEE_HOST` 覆盖；要改部署哪几台 Windows 用 `MINDFS_WIN_NODES`。

## 走完要报什么

别只说「部署完成」。要给出**可核对的事实**：

- 本机、两个 worker（pc-wsl / fn）与两台边控端（pc / hasee）的版本号（**必须逐字相同**；脚本已经把不一致当失败处理）
- **pc 与 hasee 要各自说清**：逐台引用脚本回报的 **PID 与 health**（那是唯一有效证据）。脚本打「未确认在跑」时照原样转述，别美化成「已重启」；要自己确认就 `ssh pc "netstat -ano | findstr :7332"`。脚本还会在计划任务仍带 `--addr` 时告警 —— 那说明端口迁移没做，别当成已完成
- 门禁三项的实际结果（web 报告 Vitest 测试通过与跳过数）
- 主控实际服务归属、监听 PID 和运行版本。用户级接管后手动重启用 `systemctl --user restart mindfs`。

## 常见后续

- **要发版本 / 出安卓 APK**：那是 `/apk-release` 的活（tag → 发布说明 → `make release` → 验签名与线上清单），不在本脚本里做。顺序是**先 ship 后发版**。
- **纯前端改动**：`make build-web && make install` 即可，dist 由静态服务直接生效，**本机刷新页面就行**。脚本走全套是安全的，只是多花几分钟。
- **worktree 里的改动**：`/worktree-finish` 合回 main → 再跑本脚本。
- **只想重新部署当前 main**：直接跑，不带 `-m`。
- **要去 worker 上查东西**：worker 没有源码 —— `git log`、`go build`、`make` 在那边都不存在，别去找；WSL 还保留会话库与项目数据（`~/.config/mindfs/`、各项目的 `.mindfs/`）。
- **脚本卡在某步**：日志都在 `/tmp/mindfs-go-test.log`、`/tmp/mindfs-tsc.log`、`/tmp/mindfs-web-test.log`、`/tmp/mindfs-build.log`，直接看，不要重跑一遍盲猜。
