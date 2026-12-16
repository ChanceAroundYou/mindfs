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
MIRROR_BASE_URL=https://home.xiaokubao.space/mindfs/mirror make mirror TAG=v1.2.3   # 顺带打出可粘贴的节点配置
```

`make mirror` 与 `make release` 共用 `make dist-signed`：校验环境 → 全平台构建 →
签 manifest → 验签。区别只在最后一步——`release` 走 `gh`，`mirror` 走
`scripts/publish-mirror.sh` 摆目录。

签名环境与 `make release` 相同：`MINDFS_RELEASE_PUBLIC_KEY` 与
`MINDFS_RELEASE_PRIVATE_KEY_FILE`。缺签名环境时 `dist-signed` 直接报错，不会产出未签名产物。

**旧版本目录不删**：回滚要把指针改回去，得还能取到旧产物。

## 对外暴露（home 上的 nginx）

镜像目录在 home 宿主机的 `~/.local/share/mindfs-mirror`，由 nginx 容器以静态文件对外服务。
**这份配置不在仓库里**（与 `mindfs-locations.inc` 其余部分一样），两处都要改：

1. `~/docker/nginx/docker-compose.yml` 加只读挂载
   `/home/xiaokubao/.local/share/mindfs-mirror:/data/mindfs-mirror:ro` —— 容器看不见宿主目录，
   这步不能省，而且**要重建容器**（`docker compose up -d`），不是 reload。
2. `~/docker/nginx/conf.d/home/mindfs-locations.inc` 末尾加：

```nginx
location ^~ /mindfs/mirror/ {
    alias /data/mindfs-mirror/;
    default_type application/octet-stream;
    autoindex off;
    access_log off;
    add_header Cache-Control "no-store" always;
    expires off;
}
```

`^~` 让这条前缀命中后不再看正则 location；当前 inc 里没有正则会撞上这些路径，但别靠这个巧合。
`no-store` 不是省带宽的取舍：`release-notes.md` 首行是唯一告诉节点「有没有新版」的地方，
被缓存住的症状是「服务端明明发了新版却永远提示不了更新」。

nginx 重建会短暂断掉这台机上所有走 nginx 的服务，动手前先记基线（`/mindfs/`、`/mindfs/health`
各 200），事后逐条复核。

## 节点侧

```json
{
  "update": {
    "release_base": "https://home.xiaokubao.space/mindfs/mirror/rel",
    "raw_base": "https://home.xiaokubao.space/mindfs/mirror/raw"
  }
}
```

`release_base` 必须带 `/rel`：镜像根下是 `rel/` 与 `raw/` 两棵，GitHub 那侧的
`https://github.com/<repo>` 之所以不带，是因为它的路径直接从 `releases/` 起。
写漏 `/rel` 的表现是每个请求 404，而版本检查失败是静默的——只会显示「无更新」。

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
- 那一轮的探针构建没有内嵌发布公钥，`auto_update_supported=false`，签名门正确拒绝自动安装；
  「从镜像取到产物并完成安装」当时还没验。后来用内嵌公钥的生产构建补上了，见下面「端到端」。

2026-12-16 nginx 暴露已落地并实测：

- 容器重建后 `/mindfs/`、`/mindfs/health`、`/schedule/`、`/dsh/`、`/hermes/` 全部 200，
  与动手前基线一致。
- 挂载生效（容器内可见 `/data/mindfs-mirror`），且 `/mindfs/mirror/` 确实**不**走应用代理：
  该前缀下的 `/api/app/update` 返回 404 而不是应用的回答。
- 真实产物走 nginx 全部 200：签名 manifest（2339 B）、`mindfs_v0.5.7-5000_windows_amd64-setup.exe`
  （14020012 B）、`raw/release-notes.md`（40202 B）。
- **字节同一性**：镜像经 nginx 取回的 manifest 与 GitHub 上那份 sha256 相同
  （`04427837…f78e`）。线上节点已经在用内嵌公钥验 GitHub 那份，所以镜像那份验签结果相同。
- 镜像已用现成的 `dist/`（9 个产物 sha256 全部与签名 manifest 相符，且 manifest 与 GitHub 上
  那份字节相同）经 `scripts/publish-mirror.sh` 发布 v0.5.7-5000 作为基线。

### 端到端（从干净工作区构建后实测）

构建在隔离工作区 `~/projects/worktrees/mindfs/mirror-v057-5001`（detached 于 `7c80a1ed`，
起始 `git status` 干净）跑 `make mirror TAG=v0.5.7-5001`，只在**工作区内**把
`release-notes.md` 首行推到 5001，让版本指针真的前进一格。产物 9 个、签名 manifest 过
`make verify-release`、内嵌公钥在二进制里（`grep` 命中）。

**Linux 全跑通**：用一个标 `v0.5.7-5000`、带 G-ZY、内嵌公钥的二进制当「当前版本」，
portable 布局跑 `-update` 指镜像 —— `latest version: 0.5.7-5001` → 下载
`mindfs_v0.5.7-5001_linux_amd64.tar.gz` → 验 sha256 → 解包 → 落地，装完的 exe
sha256 与本机构建**逐字节相同**，`--version` 报 `v0.5.7-5001`。

**Windows 跑到自替换前一步**：同一套探针在 pc 的 portable 临时目录里跑，
镜像上的 15 MB zip 下载、验签、解包都过了，新 exe 已按 `dst + ".tmp"` 落到
`mindfs.exe.tmp`，sha256 `fbe64c11…3037` 与本机构建相同。卡在最后一步
`os.Remove(正在运行的自己)` → 拒绝访问。**这与镜像无关**，见下面第二条。

线上服务全程未动：pc `/mindfs/health` 事后仍 200，安装目录 exe 哈希未变。

## 两个必须知道的前提

**1. 节点必须已经带 G-ZY 才认镜像。** `release_base` / `raw_base` 是 G-ZY 才有的配置，
更早的二进制根本不读这两个键，会照旧打 GitHub。症状是「配了镜像但永远提示不了更新」：
`latest_version` 停在旧值、`has_update: false`，而且**退出码 0、没有任何报错**。
判断方法：看 `/mindfs/api/app/update` 的 `release_url` 是指向镜像还是 GitHub。
pc 与 hasee 已于 2026-12-16 升到带 G-ZY 的版本，这条前提对它们已满足；
更早的 `v0.5.7-5000-82-g4e5a5088` 那类二进制仍会撞上。

**2. Windows 便携布局的自替换——已修（G-WSY）。** `installUpdate` 对 `.zip` 产物走
`replaceFile`，其中 `os.Remove(dst)` 删的是**正在运行的自己**，Windows 拒绝。
现在的回退是错误驱动：删不掉就把旧文件改名挪走（Windows 允许改名正在运行的映像），
再把已写完的临时文件改名到位；残留的 `.old` 由下次 `replaceFile` 开头的清理带走，最多一份。
不按 `runtime.GOOS` 分支，因为按平台分支的回退在 Linux 上永远走不到、等于没有覆盖。

安装布局本来就不受影响：`isInstallerAsset` 命中后走 `stageInstallerUpdate`，由独立的
`mindfs-update` 计划任务跑静默安装包，替换发生在进程之外。所以只有把 exe 放在非 `bin`
目录下当便携版跑（发布产物里的 `.zip` 正是这种跑法）才会走到这条路。

真护栏在 Windows 上：带 G-ZY、内嵌公钥、标旧版本号的便携二进制跑 `-update` 指镜像，
exe 真被换掉且与本机构建逐字节相同。单测只能证明分支走到，证明不了 Windows 的锁语义。

## 镜像当前指向

`raw/release-notes.md` 指向 **v0.5.7-6000**，那是 2026-12-16 打的正式发布
（tag `v0.5.7-6000`，代码 `587d4acc`），**GitHub 与镜像现在同源**：两边 manifest
sha256 相同，9 个产物（含 APK）sha256 逐条相符。

镜像产物曾与 GitHub 不同源（镜像那版是发布前一轮构建、无 APK），已用发布产物的
`dist/` 重跑 `publish-mirror.sh` 对齐。**`make release` 之后要重跑 `make mirror`**，
否则两条上游指向不同字节 —— 节点从哪条上游取都会验签通过，但拿到的不是同一份。

旧版本目录都保留（`v0.5.7-5000` / `v0.5.7-5001`），可回滚：把节点的 `release_base`
指向保留的版本目录，或改回 GitHub。

`v0.5.7-5001` 是链路验证构建，**没有对应 tag**，代码停在 `7c80a1ed`（不含 G-WSY）。
它只是留在镜像里，指针已经走过它；不要把它当发布。

端到端（2026-12-16 实测）：标 `v0.5.7-5000`、内嵌公钥、带 G-ZY 的便携二进制指镜像，
报 `latest version: 0.5.7-6000`，下载 → 验签 → sha256 → 解压 → 装完，
装出来的 exe sha256 `49f8e678…ea35` 与镜像 tarball 内那份逐字节相同，`--version` 报 `v0.5.7-6000`。

UNC 未测，代码里没为它留入口。