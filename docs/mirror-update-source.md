# 内网更新源（不派发 GitHub release 的升级路线）

> Scope IDs: G-ZZ（claimed 2026-12-16T03:37Z）

> 一条发布链路，两个上游：GitHub release 与内网镜像目录。分岔只在「产物送到哪」，
> 校验、签名、落地完全相同。节点侧靠 `update.release_base` / `update.raw_base` 选上游
> （G-ZY）；镜像的产出由 `make mirror` 完成（本文件）。

## 为什么一条路就够

更新检查**不依赖 GitHub API**：版本号取自 `release-notes.md` 的首行
（`# MindFS <version> ...`），产物名按约定合成。所以镜像只需要提供三样东西：

```
<root>/raw/release-notes.md                        ← 版本指针，只看首行
<root>/rel/releases/download/<TAG>/mindfs_<TAG>_*  ← 产物 + 签名 manifest
```

只要路径形状与 GitHub 发布同形，**同一份签名 manifest 照旧验签**——换源不等于降安全性。
镜像必须是 HTTP(S) 而非 UNC 共享：更新跑在 S4U 下，服务令牌访问别机共享缺网络凭据。

## 发布一版

```bash
make mirror TAG=v1.2.3                                    # 默认 ~/.local/share/mindfs-mirror
MIRROR_BASE_URL=http://192.168.1.6:7335 make mirror TAG=v1.2.3   # 顺带打出可粘贴的节点配置
```

`make mirror` 与 `make release` 共用 `make dist-signed`：校验环境 → 全平台构建 →
签 manifest → 验签。区别只在最后一步——`release` 走 `gh`，`mirror` 走
`scripts/publish-mirror.sh` 摆目录。

签名环境与 `make release` 相同：`MINDFS_RELEASE_PUBLIC_KEY` 与
`MINDFS_RELEASE_PRIVATE_KEY_FILE`。缺签名环境时 `dist-signed` 直接报错，不会产出未签名产物。

**旧版本目录不删**：回滚要把指针改回去，得还能取到旧产物。

## 节点侧

```json
{
  "update": {
    "release_base": "http://192.168.1.6:7335/rel",
    "raw_base": "http://192.168.1.6:7335/raw"
  }
}
```

改完配置重启服务生效。留空即维持 GitHub 缺省。

## 装机器与升级是两条路线（刻意不统一）

| | 路线 | 说明 |
|---|---|---|
| 首次装机 | NSIS 安装器 | 交互式向导（含主控配对页）给人在用；`setup.exe /S` 给脚本用。`RequestExecutionLevel user`，静默跑不弹 UAC |
| 日常升级 | 签名自更新 | UI 手动 / `auto_install` 自动 / `mindfs -update` 命令行，都不需要开浏览器 |
| ssh 快速分发 | 包目录通道 | `scripts/deploy-win.sh`，带备份、回滚、哈希对账；不是第二条升级路线，是运维通道 |

Windows 装机布局的节点，升级取的是 `mindfs_<TAG>_windows_amd64-setup.exe`：
落地到 `<prefix>\update\mindfs-setup.exe`（任务 XML 里写死的固定路径），再
`schtasks /run /tn mindfs-update` 让**独立任务实例**跑静默安装器。安装器是另一个进程，
所以它能替换正在运行的 exe——这就是「自替换」在 Windows 上的正解，不需要停机改名。
便携布局与 Linux 走 tar/zip 换字节。

## 已验证到什么程度

2026-12-16 在 pc 上实测（线上服务全程未动，事后 `/mindfs/health` 与 `/mindfs/` 均 200）：

- Windows 文件语义：改名正在运行的 exe **可行**；原地覆盖**被拒**（「文件正在由另一进程使用」）；
  把旧的挪走后往原路径写新字节**可行**。
- 隔离实例（临时 APPDATA/USERPROFILE、端口 17331）指向内网镜像，读到镜像上的版本号并回报
  `release_url` 指向镜像基址——`release_base` / `raw_base` 真的落到了实际请求上。
- 镜像布局与节点请求的路径逐条对得上：`release-notes.md`、签名 manifest、
  `mindfs_<TAG>_windows_amd64-setup.exe`（14 MB）从 pc 拉全部 200。
- 探针构建没有内嵌发布公钥，`auto_update_supported=false`，签名门正确拒绝自动安装。
  **未验的是「从镜像取到产物并完成静默安装」这一步**——它需要生产构建的内嵌公钥。

UNC 未测，代码里没为它留入口。