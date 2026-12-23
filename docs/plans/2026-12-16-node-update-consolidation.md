# 节点升级收敛：一条路 + 上游可插拔（含 Linux 端备份/回滚/对账）

> **当前状态：** 本计划的实现以代码和部署记录为准；未完成项需迁入对应 Active 计划后再执行，不作为 Project Router 本轮实施入口。

> Scope IDs: G-ZY（claimed 2026-12-16T02:45Z）

用户裁决（2026-12-16）：**最好是一条路，但上游可以不同**；不每次派发 GitHub release；
升级不经过 UI；安装路径不变、数据不丢。Linux worker 这一轮一并加备份+回滚+哈希对账。

## 本轮已落地

### 1. 包目录不再写死盘符

`D:\AI\mindfs-packages` 的问题不是难看，是假设目标机有 D 盘（hasee 只有 C:），
且边控端是 per-user 安装。缺省改为由 `$env:LOCALAPPDATA` 推导的
`%LOCALAPPDATA%\mindfs\packages`，与安装前缀同源；`deploy-win.sh` 一律向节点现取该路径，
不在 Linux 侧写死。原先的「探测 D: 再选路径」分支整段删除——不再需要。

### 2. Linux worker（pc-wsl / fn）备份、回滚、字节对账

安全逻辑抽到 `scripts/deploy-node-lib.sh`，两脚本共用（两脚本本就近重复，
安全逻辑复制两份必然漂移）。三条不变式：

- **替换前备份**：装前把现有二进制复制成 `~/.mindfs-backups/<时间戳>/mindfs`；
  新增 `--rollback` 动词一条命令恢复最近一份。原先装坏只能回到上个 tag 重新构建部署。
- **字节对账**：本机产物 `sha256sum` 必须等于节点落盘的 `sha256sum`。
  `--version` 保留作辅助，但它只是编译期 ldflag，证明的是「自认为 vX」而非「字节就是构建产物」。
- **健康探 HTTP 而非只看 `is-active`**：fn 的家目录在晚挂载卷上，user 单元
  `enabled but inactive` 时实际由系统级 `mindfs-ensure` 兜底，`is-active mindfs`
  探的不是在跑的那个进程。`/health` 不通只报警不改判（避免误杀正常部署），
  报错信息里直接给出回滚命令。

`$HOME` 在远端 heredoc 里一律转义：未转义会在**本机**展开成部署者家目录，
节点上就装到别人的路径。契约测试钉住这条。

### 3. Windows 部署收尾核对服务状态

`\mindfs` 的 `MultipleInstancesPolicy` 是 `IgnoreNew`：上一个实例还没退出时
`mindfs-updater.ps1` 的 `schtasks /run /tn mindfs` 被**静默吞掉、退出码仍是 0**。
于是包通道原先只跑 `-VerifyOnly` 就报「部署完成」——字节装对了，服务却可能没起。

`deploy-win.sh` 现在两条通道共用 `win_wait_pid` / `win_probe_health`：轮询实读
进程 PID，再从进程实读监听端口探 `/health` 与首页；取不到进程明写「未确认在跑」。
端口仍从进程实读，不写死（pc 带 `--addr 7332`，hasee 用 config 的 7331）。

## 下一步：把「一条路」收进二进制（部分完成）

现状有两条触发：Windows 的 `mindfs-updater.ps1`（局域网包目录）与二进制内的
签名自更新（GitHub release）。要收敛成一条路，且上游可插拔：

- **共享的尾部**已经存在：`server/internal/update/install.go` 的 `installPackage` /
  `installWebAssets` / `replaceFile` 本就是跨平台的文件级安装。
- **✅ 上游可配置已落地**：三处写死的 GitHub URL 收成两个基址（`server/internal/update/source.go`），
  `config.json` 的 `update.release_base` / `update.raw_base` 可覆盖，留空维持今天的 GitHub 行为。
  镜像只要按同样的路径形状发布产物，签名 manifest 原样可用——换源不等于降安全性。
  镜像必须是 HTTP(S) 而非 UNC：更新跑在 S4U 下，令牌访问别机共享缺网络凭据。
- **⬜ 本地包目录上游**：`file://` / 本地路径形态的源尚未接。尾部已就绪，缺的是
  源适配与 manifest 本地读取。
- **⬜ 无 UI 入口**：需要一个 headless 动词（如 `mindfs --update-package <source>`），
  由 ssh 直接触发，不经过前端更新对话框。
- **签名约束**：PowerShell 5.1 的 .NET Framework 没有 Ed25519，PS 侧最多校验 sha256。
  所以签名校验只能留在二进制里——这正是「收到一处」应当落在那里的理由。
- **路径与数据**：安装目录读注册表 / 配置不变，`config.json`、会话与任务库不在替换范围内。

实现前需要先定：边控端的 Windows 服务重启仍由计划任务接管（Session 0），
Go 侧 `restartInstalledBinary` 从 ssh 会话 re-exec 起的是会话内进程，不是计划任务实例。
这条约束决定 verb 的形态，不能凭猜。

## 更新源配置（运维口径）

```json
{
  "update": {
    "auto_install": false,
    "release_base": "http://192.168.1.6:8080/mindfs",
    "raw_base": "http://192.168.1.6:8080/mindfs/raw"
  }
}
```

| 键 | 缺省 | 作用 |
|---|---|---|
| `update.release_base` | `https://github.com/<repo>` | 产物下载与**签名 manifest** 的基址 |
| `update.raw_base` | `https://raw.githubusercontent.com/<repo>/main` | `release-notes.md` 的基址 |

镜像侧需保持的路径形状（与 GitHub 发布同形，只换基址）：

```
<release_base>/releases/download/<version>/mindfs_<version>_<os>_<arch>[.exe]
<release_base>/releases/download/<version>/mindfs_<version>_manifest.json
<raw_base>/release-notes.md
```

只配一个键时另一个仍是 GitHub 缺省；空串等同没配。改完配置需重启服务生效。
