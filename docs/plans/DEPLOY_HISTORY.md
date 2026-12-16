# 部署 / 发布历史（从 plans 索引移出）

> 原文搬移，未改写事实。plans 索引不再自动注入这段历史；按需读取本文件即可。本文件是历史记录，当前状态看下方「2026-12-04 只读复核」。

## 2026-12-11 本机 nginx：relay 数据面保留 Origin（修 PC 边控端「hasee 连不上」）

- 现象：PC 边控端镜像（页面 origin `https://pc.xiaokubao.space`）的工作台一直显示「节点「hasee」暂时连不上」，同时 hasee 在线、主控 web 端正常。
- 根因：hasee 是节点表里唯一只有 relay、没有直连 `url` 的节点，浏览器只能走 `https://home.xiaokubao.space/mindfs/relay/hasee/...`。home vhost 的通用 `location /mindfs/` 里有 `proxy_set_header Origin ""`（为 WS 升级而设），relay 数据请求也落进这条，Origin 被清掉 → hasee 的 CORS 中间件不回 `Access-Control-Allow-Origin` → 浏览器拒读响应 → 前端把 hasee 判为不可达。主控页面与 relay 同源，所以从 web 端看不出问题。
- 证据：Chromium 在 PC 边控端 origin 下 fetch `…/relay/hasee/api/tasks/overview`，改前 `TypeError: Failed to fetch`、改后 200；同一请求从 `https://home.xiaokubao.space` 一直 200。绕过 nginx 直连 `127.0.0.1:7331/mindfs/relay/hasee/...` 并带 Origin，GET 与 OPTIONS 都正常回 ACAO，说明 relay 链路与 hasee 本身没问题。
- 变更：`/home/xiaokubao/docker/nginx/conf.d/home/mindfs-locations.inc` 新增 `location ~* ^/mindfs/relay/`（不写 `proxy_set_header Origin ""`，其余与通用 `/mindfs/` 一致），`nginx -t` 通过后 `nginx -s reload`。备份在 `backups/mindfs-locations.inc.bak-20261211`。
- 影响面：只覆盖 `/mindfs/relay/<name>/...`；`/mindfs/ws` 与 control-sync 隧道的 Origin 仍然清空。
- 重装容器 / 换机器：这条 location 不在 mindfs 仓库里，重建 nginx 容器后按本条目重新应用。

## 2026-12-13 pc 计划任务去掉 `--addr`；hasee「不在线」证据

- 变更：在 pc 上用已提权的 ssh 会话执行 `mindfs.exe --register-service`，`\mindfs` / `\mindfs-update` / `\mindfs-tray` 三个任务就地重注册。任务动作从 `--internal-autostart --addr 0.0.0.0:7332` 变为 `--internal-autostart`，S4U、`BootTrigger`、`LogonTrigger` 不变；`%APPDATA%\mindfs\config.json` 的 `addr` 本来就是 `0.0.0.0:7332`，端口不变。
- 之前为什么一直没迁：安装器的 `EnsureServiceTask` 只在**非静默**安装里检测旧 `--addr` 并提权重注册；`\mindfs-update` 走的是 `mindfs-setup.exe /S`（静默），按设计跳过这一步，所以每次自动更新后旧参数都还在。
- 验证：重启后 PID 24592 监听 `0.0.0.0:7332`；`/mindfs/health` 返回 `{"instanceId":"pc","ok":true,"role":"edge","version":"v0.5.7-5000"}`（10:55 自动更新到最新 release 后任务 XML 仍是 `--internal-autostart`，说明迁移能扛住静默更新）。顺带发现：静默更新用 `taskkill /f /im mindfs.exe` 会连同托盘一起杀掉，托盘要等下次登录由 `\mindfs-tray` 拉起。
- hasee「安卓端一直提示不在线」：不是 relay 或主控问题。统计主控日志，hasee 的 relay 请求在 2026-12-09 全天、12-10 上午、12-12 17:00–22:00、12-13 08:00–09:56 出现成片 503（`relay: edge offline`）。hasee 自己日志同段时间全是 `tunnel dial: dial tcp: lookup home.xiaokubao.space: ... no such host`（局域网 DNS `192.168.1.2` 解析失败），而同一时段主控能正常访问 hasee（433 条 `remote=192.168.1.6` 请求），说明本机网络可达、只是出站域名解析坏了；DNS 恢复后隧道在 ≤30 秒内自动重连（12-13 09:56:44）。
- 结论：这是 hasee 笔记本侧的 DNS/Wi-Fi 抖动，不是代码缺陷；每次 Windows 自动更新重启还会有约 15 秒的 relay 空窗。可选改进（未做）：在 hasee 的 hosts 里把 `home.xiaokubao.space` 钉到 `192.168.1.6`，让隧道不依赖域名解析。

## 2026-12-16 home nginx 暴露内网更新镜像 `/mindfs/mirror/`

- 变更两处（**都不在 mindfs 仓库里**）：`~/docker/nginx/docker-compose.yml` 加只读挂载
  `/home/xiaokubao/.local/share/mindfs-mirror:/data/mindfs-mirror:ro`；
  `~/docker/nginx/conf.d/home/mindfs-locations.inc` 末尾加 `location ^~ /mindfs/mirror/`
  （`alias /data/mindfs-mirror/`，`autoindex off`，一律 `no-store`）。
  备份：`backups/docker-compose.yml.bak-20261216`、`backups/mindfs-locations.inc.bak-20261216`。
- 为什么要重建容器：新增卷不是 reload 能覆盖的，`docker compose up -d` 重建了 nginx 容器。
  动手前基线 `/mindfs/`、`/mindfs/health`、`/schedule/` 均 200；重建后连同 `/`、`/dsh/`、`/hermes/`
  一起复核仍全部 200。
- 镜像内容：用现成的 `dist/`（9 个产物 sha256 全部与签名 manifest 相符，manifest 与 GitHub 上
  那份字节相同）经 `scripts/publish-mirror.sh` 发布 v0.5.7-5000 作基线，目录 118 MB。
  发布流程见仓库 `docs/mirror-update-source.md`。
- 同日又从隔离工作区 `~/projects/worktrees/mindfs/mirror-v057-5001`（detached 于 `7c80a1ed`）
  `make mirror TAG=v0.5.7-5001`，把指针推到 5001 做端到端验证。**5001 不是正式发布**，
  代码 = `7c80a1ed`，只比 5000 新；下一次 `make mirror` 会把指针带走。旧版本目录都保留。
- 端到端结论：Linux 全跑通（下载→验签→解包→落地，装完 exe 与本机构建逐字节相同）；
  Windows 跑到自替换前一步就停（`os.Remove` 删正在运行的自己，拒绝访问）——那是便携布局
  的既有限制，与镜像无关，安装布局走 `mindfs-update` 计划任务不受影响。
  **节点必须已带 G-ZY 才认镜像**：pc 现在的 `v0.5.7-5000-82-g4e5a5088` 不读 `release_base`，
  配了也照旧打 GitHub，而且退出码 0 无报错。
- 验证：`/mindfs/mirror/rel/releases/download/v0.5.7-5000/` 下签名 manifest（2339 B）与
  `mindfs_v0.5.7-5000_windows_amd64-setup.exe`（14020012 B）、`/mindfs/mirror/raw/release-notes.md`
  （40202 B）走 nginx 全部 200；镜像取回的 manifest 与 GitHub 那份 sha256 相同，
  所以线上节点用内嵌公钥的验签结果不变。该前缀不走应用代理（`/mindfs/mirror/api/app/update` 回 404）。
- 节点侧配置（要升级的节点才配，留空即维持 GitHub）：
  `"update": {"release_base": "https://home.xiaokubao.space/mindfs/mirror/rel", "raw_base": "https://home.xiaokubao.space/mindfs/mirror/raw"}`。
  `release_base` 漏 `/rel` 会每条请求 404，而版本检查失败是静默的（只显示「无更新」）。
- 重装容器 / 换机器：挂载与 location 都要按本条目重新应用。

## 2026-12-16 pc / hasee 边控端升到带 G-ZY + G-WSY 的版本

- 通道：`bash scripts/deploy-win.sh "" <node>`，默认包目录通道（G-ZO）。脚本只换二进制 /
  web / 辅助脚本并重启计划任务，**不改 config**，所以两台仍打 GitHub。
- pc → `v0.5.7-5000-96-g876a9aac`，exe sha256 `9a016958bafbf5149de811f6f6a8ef141c3156468c41e2e850a4577aea999cd0`；
  hasee → `v0.5.7-5000-97-ge989e378`，exe sha256 `f2783d73847d1ff08ed4892e08fd42c1b82fbe38f64e3f2ba6ba80562f3e2621`。
  两者字节不同是因为 `VERSION` 进了 `-X main.version` ldflags，属预期。
- 独立核对（不信退出码）：更新器 `-VerifyOnly` 三方哈希一致（包 exe / 包 web / 线上 exe），
  线上 exe 哈希与本机构建产物相同；health 报同一版本；pc PID 7084（7332）、hasee PID 40888（7331），首页 200。
- 两个修复确实在二进制里：`release_base` / `raw_base` 字符串各命中 1 次（G-ZY），
  G-WSY 的新回退错误串命中 1 次。
- 配置未动：两台 `/mindfs/api/app/update` 的 `release_url` 仍指 GitHub，
  `update` 段没有 `release_base` / `raw_base`。**切镜像是另一步，尚未做。**
- 副作用：两台自己的版本号（`5000-96` / `5000-97`）已高于 GitHub 最新 release `0.5.7-5000`，
  所以它们不会自更新到任何东西，除非出现高于 `5000-97` 的版本。

## 2026-12-16 v0.5.7-6000 正式发布（GitHub）与镜像对齐

- tag `v0.5.7-6000` 已推 origin（指向 `587d4acc`）；GitHub release 已发布
  （`publishedAt 2026-12-16T05:43:49Z`，非 draft），9 个产物 + `android-version.json`。
- 发布走 `apk-release` 流程：`GH_REPO=ChanceAroundYou/mindfs`、公钥/私钥只走环境变量与
  `MINDFS_RELEASE_PRIVATE_KEY_FILE`、`RELEASE_ANDROID=1`。构建在隔离工作区
  `~/projects/worktrees/mindfs/release-v057-6000`（detached 于 tag）。
- 第一轮 `make release` 死在 Android gradle：worktree 缺 `web/android/keystore.properties`
  （被 gitignore），且 `cap sync` 会把 `capacitor.settings.gradle` 的 node_modules 相对路径
  改写成跨 worktree 路径。修法：还原该文件 + 从主仓拷 `keystore.properties`
  （`storeFile` 本来就是绝对路径 `~/.android/keys/mindfs-release.jks`），重跑即过。
  **在干净 worktree 里发 Android 版要先补这两样。**
- APK：`apksigner` 证书 `CN=MindFS, OU=Dev, O=MindFS`，sha256 `3cc92298…29729`；
  线上 `android-version.json` 的版本字段 == TAG 且带 `.apk` 直链。
- **镜像与 GitHub 曾不同源**：镜像那版是发布前一轮构建（无 APK、字节不同），
  manifest sha256 对不上。已用发布产物的 `dist/` 重跑 `publish-mirror.sh` 对齐：
  现在两边 manifest sha256 相同（`b8aaacfb…6da826`），镜像 9 个产物 sha256 逐条过验。
  **教训：`make release` 之后要重跑 `make mirror`，否则两条上游指向不同字节。**
- 端到端复验：标 `v0.5.7-5000` 的便携二进制指镜像 → `latest 0.5.7-6000` → 下载安装，
  装出的 exe sha256 `49f8e678…ea35` 与镜像 tarball 内那份相同。
- 本机已重启到 `v0.5.7-6000-2-geb0faa4e`，`has_update=false`（dev 构建高于 release，
  且 `auto_update_supported=false`，不会自更新）。**pc 也已是同一版本**（relay `/health` 实读），
  两台边控端此前是 `5000-96` / `5000-97`。

## 2026-12-16 内网镜像指针前移到正式发布 v0.5.7-6000

- 背景：指针此前停在 `v0.5.7-5001`，那是链路验证构建，**没有对应 git tag**，
  代码停在 `7c80a1ed`（不含 G-WSY）。指它等于让节点升到一个不可追溯的版本。
- 做法：写 `release-notes.md` 的 6000 段 → `check-tag` 通过 → **本地**打 tag `v0.5.7-6000`
  （代码 `587d4acc`，**未推送**：`make tag` 会 `git push origin main` 与 tag，那步要单独授权）
  → 从隔离工作区 `~/projects/worktrees/mindfs/release-v057-6000`（detached 于该 tag）
  跑 `make dist-signed` + `make mirror`。
- 产物 9 个，sha256 与签名 manifest 逐条相符，manifest 用内嵌公钥验签通过；
  `RELEASE_ANDROID` 未开，所以不含 APK（安卓分发仍走 GitHub）。
- nginx 侧核对：`/mindfs/mirror/raw/release-notes.md` 首行 `# MindFS v0.5.7-6000`，
  manifest / windows zip / setup.exe / linux tarball 全部 200 且大小相符；`/mindfs/health` 仍 200。
- 端到端：标 `v0.5.7-5000`、内嵌公钥、带 G-ZY 的便携二进制指镜像 → 报 `latest version: 0.5.7-6000`
  → 下载验签解压装完，装出的 exe sha256 `49f8e6784a59b0b0b6e6e92ed46124a68864a7ac7031dac06aa9baaa6017ea35`
  与镜像 tarball 内那份逐字节相同，`--version` 报 `v0.5.7-6000`。
- 镜像现有三个版本目录（5000 / 5001 / 6000，339 MB），旧版保留可回滚。
  **仍没有任何节点的 config 指向镜像**，切过去是另一步。

## 当前部署状态（2026-12-04 只读复核）

本轮只做只读核对，未部署、未重启、未 push。

| 节点 | 节点名 | `/mindfs/health` role | version |
|---|---|---|---|
| 本机 | `home` | `controller` | `v0.5.7-2000-25-g8419bb6c` |
| wsl | `pc-wsl` | `worker` | `v0.5.7-2000-25-g8419bb6c` |
| fn | `fn` | `worker` | `v0.5.7-2000-25-g8419bb6c` |
| pc | `pc` | `edge` | `v0.5.7-2000-25-g8419bb6c` |

- 本机 `/mindfs/api/app/update` 的 `current_version` 与 `~/.local/bin/mindfs --version` 同为 `v0.5.7-2000-25-g8419bb6c`；运行进程 2026-12-03 18:18 启动，晚于 17:34 的安装时间，没有「装完待用户重启」的积压。
- 最新 tag `v0.5.7-2000` → `90a37e46`（2026-12-02）；线上 `release-notes.md` 首行是 `# MindFS v0.5.7-2000`。
- 复核时仓库 HEAD 为 `v0.5.7-2000-43-gca2c2f8a`；四端运行的是 `v0.5.7-2000-25-g8419bb6c`，比 HEAD 少 18 个提交。

### v0.5.5-1500 → v0.5.7-2000 发布 / 部署记录

| 版本 | tag 日期 | 可核对的事实 |
|---|---|---|
| `v0.5.5-1500` | 2026-11-24 | GitHub release 已发布，见下方 2026-11-24 条目 |
| `v0.5.5-1600` | 2026-11-25 | Web Push 修复随该版本进入生产；本机 11-25 12:22 起运行该版本（`2026-11-24-web-push-presence-close-page.md` 的验证记录） |
| `v0.5.5-1700` | 2026-11-25 | tag 与发布说明提交 `a0024d60`；本文件未记录该次四端核对 |
| `v0.5.6` | 2026-11-27 | 发布计划记录「四端已装同一版本」（`2026-11-27-release-v056-nsis-payload.md`） |
| `v0.5.7` | 2026-11-29 | tag 与发布说明提交 `c252e0cd` |
| `v0.5.7-1000` | 2026-11-30 | 通知一致性计划记录：四端安装统一为 `v0.5.7-1000`，wsl/fn/pc 已实际重启并 health 200；本机当时仍是旧进程，待用户重启；已发布含签名 APK 的 release |
| `v0.5.7-2000` | 2026-12-02 | tag `90a37e46`；2026-12-04 只读复核四端均运行其后的 `v0.5.7-2000-25-g8419bb6c` |

> 上表只写有 tag、计划记录或本次只读探针支撑的事实；本文件没有逐次记录 v0.5.5-1500 之后的每次四端核对。

### 2026-12-05 v0.5.7-4000 发布与四端部署

- tag `v0.5.7-4000` 与发布说明提交 `f44538b7`；GitHub release 已发布（非 draft），产物含 11 个附件：APK、Windows setup.exe、darwin/linux/windows 各架构包、`android-version.json` 与签名清单。
- 线上 `releases/latest/download/android-version.json` 的 `version` 为 `v0.5.7-4000`；APK 签名 `CN=MindFS`，sha256 `c63fa88c7ffcfc2782ca1697f04eaac04d749b157f757a3f344cecfde858662d`。
- `deploy-all.sh` 门禁：`go test`、`tsc`、Vitest 1279 项、`check-upstream` 全绿。wsl 与 fn 安装 `v0.5.7-3000-16-g2801a8cd` 并已重启（health 200 `role=worker`）；pc 边控端同版本，PID 14264，`role=edge`，health 200。
- pc 的计划任务仍带 `--addr 0.0.0.0:7332`（flag 优先于 `config.addr=7331`），实际监听 7332；Windows 上的 7331 是 WSL 端口转发，`deploy-pcwin.sh` 对 7331 的 health/页面检查因此会命中 pc-wsl，输出 `role=worker` 与首页不可达告警，不代表 pc 故障。
- 本机已安装同版本二进制但**未重启**服务；运行进程仍是 `v0.5.7-3000-5-g24c40908-dirty`，待用户执行 `sudo systemctl restart mindfs` 后版本一致。

## 历史快照：2026-11-24 部署状态（原文，不再代表当前状态）

> 原「部署状态（权威…）」块降级为历史快照；其中的「未部署 / 待重启 / `role=worker`」只适用于 2026-11-24 当次。pc 的 `/health` 现报 `role=edge`。

**2026-11-24 四端部署 `v0.5.5-1400-25-g74ceff29`**（`origin/main` `f1304dbe..74ceff29`
共 13 个提交，本批内容：G-QR `8f2ebd9c` 折叠 `target_tokens` 并入 `keep_tail_tokens`；
G-QS `e6558be8`/`ccf050d0` 超长会话阈值改「距上次压缩累计活跃 1 小时 + 窗口 70% + 连续
3 个过线回合」并恢复胶囊活跃时间行；G-QT `851c455b`/`a9404d50`/`74ceff29` 上下文溢出压缩
成功后自动重发原消息；G-QJ 三份文档补记）。`bash scripts/deploy-all.sh` 退出 0，门禁：
`go test ./...` 全绿、`tsc --noEmit` clean、Vitest 274 文件 / 968 通过 / 6 跳过、
`make check-upstream` 2692 delta / 398 组全绿。四端版本逐字一致：wsl PID 1568191、
fn PID 1066652，均 `user` 单元 `is-active` + `/mindfs/health` 200 `role=worker` +
`--version` 同串；pc-win 计划任务 PID **28128**、`:7332` LISTENING 由 28128 持有、
health 200 `role=worker`（2026-11-24 当时口径；现报 `role=edge`）、`bin/mindfs.exe --version` 同串；本机 `make install` 已装同一
二进制（`--version` 同串），7331 服务的 bundle `assets/index-C0rskU_s.js` 与安装目录一致，
**运行进程仍是旧版 `v0.5.5-1300-66-g6d1b174e`（PID 1179794，`/proc/<pid>/exe` 带
`(deleted)`，`/api/node-info` 报旧版本、`/api/app/update` 报 `has_update=true`），
待用户 `sudo systemctl restart mindfs`。**

**2026-11-24 真实发布 `v0.5.5-1500`（GitHub release）**：tag `v0.5.5-1500` →
`d82179c3`，地址 https://github.com/ChanceAroundYou/mindfs/releases/tag/v0.5.5-1500，
公开、非预发布，11 个产物（7 平台二进制 + Windows setup.exe + APK + 签名 manifest +
android-version.json）与本机 `dist/` 的大小与 sha256 逐项一致（APK sha256 `307bdb85…`、
`apksigner` 证书 `CN=MindFS`）。线上 `release-notes.md` 首行已是 `# MindFS v0.5.5-1500`，
`releases/latest/download/android-version.json` 报 `version=v0.5.5-1500` 且下载项指向
`mindfs_v0.5.5-1500_android.apk`。发布说明覆盖 G-QO/G-QP/G-QQ/G-QS/G-QT。**发布不等于
本机运行进程已升级**：本机仍是旧二进制，需用户重启。

**2026-11-24 四端部署 `v0.5.5-1400-12-ge2be3c18`**（`origin/main` `040c9043..e2be3c18` 共 12 个
提交：G-QQ 三条 —— 巡检判活覆盖 Run 与节点会话 `61375412`、显式 Run 的启动对账写 Router 事件
`058be3d6`、会话结算携带绑定 Run 与节点证据 `22b01f25`；G-QO 两条上下文溢出修复
`626a787c`/`e2be3c18`；G-QP 移动端两级弹层避让 `0666db09`；`task-112` 合并与发布记录）。
`bash scripts/deploy-all.sh` 退出 0，门禁：`go test ./...` 全绿、`tsc` clean、Vitest 274 文件 /
967 通过 / 6 跳过、`check-upstream` 绿。四端版本逐字一致：wsl / fn user 单元 `active` + health 200
`role=worker` + `--version` 同串（PID 612031 / 639806）；pc-win 计划任务 PID **10072**、
`:7332` LISTENING 由 10072 持有、进程 `StartTime` 10:14:55 晚于安装、health 200 `role=worker`、
`--version` 同串；本机 `make install` 已装同一二进制且 7331 服务的就是这版 bundle
`assets/index-DsKaVt7P.js`，**运行进程仍是旧版 `v0.5.5-1300-66-g6d1b174e`（PID 1179794，09:56:40
起、exe 已 deleted、md5 `85b40a40…`），需用户再执行一次 `sudo systemctl restart mindfs`** ——
用户 09:56 的那次重启早于本次安装，不算覆盖。
  10:15 独立只读复核：`/mindfs/health` 200 `control`、`/api/app/update` 报
  `current_version=v0.5.5-1300-66-g6d1b174e / latest=0.5.5-1400 / has_update=true`，
  PID 1179794 的 `/proc/<pid>/exe` 仍带 `(deleted)`；wsl PID 612031 / fn PID 639806 报
  `v0.5.5-1400-12-ge2be3c18` 且 health 200 `role=worker`，pc-win PID 10072、`:7332`
  LISTENING、health 200 `role=worker`；7331 服务的 `assets/index-DsKaVt7P.js` sha256
  与安装目录那份逐字一致（`37041f48…`）。

**2026-11-24 真实发布 `v0.5.5-1400`（GitHub release；不等于四端部署）**：tag
`v0.5.5-1400` → `040c904325aa30ad6374a024d9bbaf94c5960a45`（`origin/main` 同点），
地址 https://github.com/ChanceAroundYou/mindfs/releases/tag/v0.5.5-1400，公开、非预发布。
9 个产物全部上传，远端与本机 `dist/` 的大小与 sha256 逐项一致（完整清单与校验和见
[边控端计划](../archive/superpowers/plans/2026-11-23-edge-controller-handshake-and-installer.md)）。
本轮**没有**分发到 wsl / fn / pc-win，也没有重启本机；只有 hasee 边控端经过下述真实验证升到
`v0.5.5-1400`：`update.auto_install` 从旧版 `v0.5.5-1300-66-g6d1b174e` 的
`auto_install.skip reason=unsupported`（缺发布公钥），换成内嵌公钥的降级构建
`v0.5.5-1300-71-g040c9043` 后，日志依次出现 `check.result latest=0.5.5-1400 has_update=true` →
`auto_install.begin` → 签名 manifest 与 zip 内 `mindfs.exe` sha256 校验 → `restart.begin`；
新进程 PID 30448 报 `current=v0.5.5-1400`、`has_update=false`，安装文件 sha256 `F2BEEB27…B102`
等于 release zip 内容，控制面仍 `online / base_rev=62 / pending=0 / conflict=0`。另用 release 的
setup.exe 在 hasee 真跑安装器：`installer_exit=0`、PID 668 Session 0、`/mindfs/health` 200
`role=control`、`/api/node-info version=v0.5.5-1400`，config 中 `primary_url` / `token_file` /
`instance_id` 保留，UI bundle `build_version=v0.5.5-1400`（289 文件），计划任务仍 S4U +
BootTrigger；临时文件与备份已清。**非 Windows 自动安装已在隔离 Linux 实例真跑（2026-11-24
10:38）**：独立 `XDG_CONFIG_HOME` + 端口 7483 + 内嵌发布公钥的旧版 `v0.5.5-1300` 二进制，
`config.json` 显式 `auto_install:true`；日志 `check.result latest=0.5.5-1400 has_update=true` →
`auto_install.begin` → `restart.begin` → 新进程 `current=v0.5.5-1400 has_update=false`，health 200、
`/api/node-info version=v0.5.5-1400`，安装文件 sha256 `69ac9aef…1a0cf` 等于 release
`mindfs_v0.5.5-1400_linux_amd64.tar.gz` 内 `mindfs`，`auto_install:true` 安装后保留；
隔离进程 / 端口 / 临时 worktree 已清，生产 7331 全程只读且运行进程仍是旧版。**补验（2026-11-24）**：
busy 闸门用干净 worktree + overlay 注入测试、本地提供真实签名 release 资产、真实
`agent.Pool.HasAnyActiveUse` 作 probe：有会话时 `(false,busy)` / trigger 0，释放后 `(true,install)` /
trigger 1 且真的安装 22,220,962 B；去掉 probe 的变异让测试红，详见
[边控端计划](../archive/superpowers/plans/2026-11-23-edge-controller-handshake-and-installer.md)。
hasee 经用户授权整机重启：PID 668 → 4084（均 Session 0），新进程 StartTime
`2026-11-24T10:58:41.7356307+08:00` 晚于开机，BootTrigger `True`、`:7332` LISTENING 由 4084 持有、
health 200 `role=control`、version `v0.5.5-1400`、同步 `online / base_rev=92 / pending=0 / conflict=0`，
整机重启自启已验。**GUI 结论分级（2026-11-24）**：SSH 直跑脚本落 Session 0、无交互桌面，
不能双击；但 hasee 确有 Session 1 交互桌面，`LogonType Interactive` 的临时任务可进 Session 1
（`UserInteractive=True`、1707×1067）。Highest 交互任务里
`Shell.Application...InvokeVerb('open')` 打开 release setup.exe 实测通过：安装器 PID 3040
启动后正常退出、无失败弹窗，新 mindfs PID 18008 / Session 0，health 200 `role=control`、
version `v0.5.5-1400`；直接 `Start-Process` 的 Highest 重跑也通过（PID 20080）。
Limited token 的 UIA 启动、默认 Explorer 里的真实 `mouse_event` 双击都仍失败在
`setup.ps1 failed: exit status 1`（先后是 `Stop-Process` Session 0 进程被拒与
`schtasks /create /f` 被拒）。**人工桌面双击未验**，不把 shell verb 启动升级成人工双击；
临时任务与文件已清，正式 `mindfs` 任务仍 `Running`、health 200。详见
[边控端计划](../archive/superpowers/plans/2026-11-23-edge-controller-handshake-and-installer.md)。

**2026-11-23 四端发布 `v0.5.5-1300`**（新 tag `v0.5.5-1300` → `904c682e`，origin/main 同点；
含 `f79a0e5a..904c682e` 共 13 个提交：G-PX 七条 —— 摘要 600 字截断 `b73d8781`、失败回合不写兜底
文案 `6d0bf607`、错误行后跟长正文仍判失败 `d31f3aae`、`turn_settled` 带失败标记 `76ddd367`、
结算回合不重复渲染进度 `104f89e4`、巡检回合放开 `say/ask_user` `593760db`、OOB 回合跨重启恢复
`fdff1e25`；G-PY 块流读取流式化 `baca9439`；G-PU 每个 agent 子进程单独一个 job object
`3e6b7475`；G-PW 两条文档提交）。`bash scripts/deploy-all.sh` 退出 0。四端版本逐字一致：
wsl `user` 单元 `is-active` + health 200 `role=worker` + `--version` `v0.5.5-1300`
（PID 426242，`/proc/<pid>/exe` 与安装文件同 md5）；fn 同上（PID 2986515，同 md5）；
pc-win 计划任务 PID **34228**（`StartTime` 10:02:08 晚于二进制写入 10:01）、`:7332` LISTENING
由 34228 持有、health 200 `role=worker`、`bin/mindfs.exe --version` `v0.5.5-1300`；本机已由用户
**10:29:32 重启完成**（system 单元 `active`、`NRestarts=0`）：PID **505751**、`/proc/<pid>/exe`
与 `~/.local/bin/mindfs` 同 md5 `882a9aa3…` 且不再带 deleted、`/api/node-info` `version=v0.5.5-1300`、
health 200 `role=control`、bundle `assets/index-zj48uj_q.js` 即安装目录那份、
`/api/router/status` 报 `mode=coordinate` + `supervision_mode=on`。
门禁：`go test ./...` 全绿、`tsc --noEmit` clean、Vitest 271 文件 / 943 通过 / 6 跳过、
`make check-upstream` 2590 delta / 377 组全绿（baseline `9ab95722`）。

**2026-11-23 四端发布 `v0.5.5-1201-220-gf79a0e5a`**（origin/main `f79a0e5a`，含
`0b060ede..f79a0e5a` 全部提交，本批只有 G-PW）。四端版本逐字一致：wsl `is-active` + health 200、
fn `user` 单元 `is-active` + health 200（`/proc/<pid>/exe` 与安装文件 md5 同为 `f4ad9194…`）、
pc-win 部署后经历一次 Windows 更新重启（02:15:10 TrustedInstaller 发起的计划内重启），**BootTrigger
在无快照状态下用新二进制把服务拉起来**（02:15:55 任务事件 118 → 进程 4504、Session 0），随后
02:22:03 有人以交互账户终止任务、02:22:24 重启（事件 330/110 → 100），当前 PID 7072、`:7332`
LISTENING、health 200 `role=worker`、日志 `checker.start current=v0.5.5-1201-220-gf79a0e5a`，
HKCU Run 键与快照仍为 `ABSENT`；本机已安装同一二进制（`--version` `v0.5.5-1201-220-gf79a0e5a`，
`/mindfs/health` 200 `role=control`，bundle `assets/index-BOTUDlWQ.js` 与安装目录一致），
**运行进程仍是旧二进制（`v0.5.5-1201-149-g881a94bd`，22:56:52 起），待用户
`sudo systemctl restart mindfs`**。本批内容只有 G-PW：`prepareAutoStartEnvironment()` 把
「快照文件不存在」从错误降级成 no-op（只放行 `os.ErrNotExist`，坏 JSON / 版本不符仍报错），
消除 pc-win 每次启动必失败的那条环境恢复路径；隔离实例实测 `--internal-autostart` 在无快照的
空 config 目录里起服务、health 200 且 stderr 无 `[mindfs/autostart]` 警告。门禁：
`go test -count=1 ./...` 全绿、`tsc` clean、Vitest 943 通过、`make check-upstream`
2577 delta / 375 组全绿。

**2026-11-22 四端发布 `v0.5.5-1201-156-g9f62b54b`**（origin/main `9f62b54b`，含
`28266b98..9f62b54b` 全部提交）。四端版本逐字一致：wsl / fn 的 user 单元 `is-active` + health 200
（`role=worker`）；pc-win 计划任务 PID 8128、`:7332` LISTENING、health 200（`role=worker`）；
本机已安装同一二进制（`/mindfs/health` 200 `role=control`，bundle `assets/index-C_qTgGGB.js` 已由
7331 服务），**运行进程仍是旧二进制，待用户 `sudo systemctl restart mindfs`**。本批上线的组：
G-PU（Agent 子进程随 MindFS 生命周期退出：Windows 共享 Job Object + kill-on-close、Unix pidfd
显式收尾 + `KillMode=control-group`；pc-win 已实测 `schtasks /end` 后 codex 子进程同时消失、
重启后 PID 可查、health 200）、G-PP（Claude 默认 200k，只有 `[1m]` 才给 1M）、G-PK（Codex 跨
provider 续接丢弃旧 provider 加密 reasoning）、G-PG/`881a94bd`（压缩后写回适配器上下文窗口）、
G-PT（任务开始/终止动作与「待处理」文案）。门禁：`go test -count=1 ./...` 全绿、`tsc` clean、
Vitest 891 通过、`make check-upstream` 2465 delta / 373 组全绿。

**2026-11-22 四端发布 `v0.5.5-1201-57-g0cc70c6e`**（origin/main `0cc70c6e`，含 `6159f483..0cc70c6e`
全部提交）。四端版本逐字一致：本机 system 单元由用户重启，运行进程与安装文件同 md5
`540a0e8f…`、`/mindfs/health` 200 `role=control`；wsl / fn 的 user 单元 `is-active` + health 200
（`role=worker`）；pc-win 计划任务 PID 在跑、`:7332` LISTENING、health 200。本批上线的组：G-PE
（W2/W3 收口 + 固化 stale 守卫 `0cc70c6e` + 两份隔离验收脚本）、G-PG（压缩按钮跟随服务端
`compact_pending`、压缩后上下文与胶囊累计口径）、G-MS（直连回复也补结算压缩总结）、G-BC（详情
菜单动作与卡片同源）、G-MN（胶囊不再提示缺失用量样本）、G-NW（飞书幂等键 / 投递退避）、G-NY
（胶囊回到流内）。

**发布后线上只读验收 11/11 PASS**（`/tmp` 一次性脚本，未入库）：线上 bundle == 本机安装的那份；
四个节点数据面（逐节点 `/api/dirs`）全可达；HTML 预览 `web/public/offline.html` 在 iframe 里真的
渲染出「当前离线」且无报错提示条；图片 `web/public/pwa-512.png` 原始尺寸加载、放大到 150%、重置回
100%、全屏灯箱打开且 Escape 收起；文件树菜单 →「Agent 配置」浮层列出 claude / codex。另用 CDP
合成双指手势在移动视口实测缩放 100% → 200%。

**2026-11-22 追加四端发布 `v0.5.5-1201-67-ga48e3684`**（origin/main `a48e3684`，含
`0cc70c6e..a48e3684` 全部提交；上一批记为「仍未部署」的 `045680dc`（G-PG 流尾异常）、
`bc508be4`（G-PI Windows Codex 桌面端 CLI）、`48d2074a`（G-NY 详情面板固定尺寸）一并上线）。
四端版本逐字一致：wsl / fn user 单元 `is-active` + health 200（`role=worker`）；pc-win 计划任务
PID 56792、`:7332` LISTENING、health 200；本机已安装同一二进制（`/mindfs/health` 200
`role=control`；该批发布时本机曾暂由旧进程应答，用户已在 21:01:37 重启完成，见下一条），静态资源
`assets/index-ChCKKhIO.js` 已由 7331 服务。本批内容：`0dd1abb5`（线上 bundle / 面板几何探针）、
`b32cd5c3`（按 500 行硬线拆四个超长文件，纯移动无行为改动）、`a48e3684`（拆分文件的上游定制
锚点跟随）。门禁在干净 worktree 上跑：`go test ./...` 全绿、`tsc --noEmit` clean、
Vitest 263 文件 / 877 通过 / 6 跳过。

**2026-11-22 四端发布 `v0.5.5-1201-112-g4a039bdb`**（发布构建 `4a039bdb`；核对记录
`28266b98` 已在 origin/main）。用户重启本机后已完成核对：四端版本逐字一致，本机 PID `3316496`
（21:01:37 起）、`/proc/3316496/exe` 指向 `~/.local/bin/mindfs`、两者 md5 同为
`5ab087de057ae5bc79b6c3f00e852bc2`，`/mindfs/health` 200 `role=control`；wsl / fn 的 user 单元
health 200 `role=worker`；pc-win 进程 PID `4276`、`:7332` LISTENING、health 200 `role=worker`。
本批上线 G-MD「会话流式记录 A+」（provisional 块流 + 中断恢复 + 前端 interrupted 失败态）。
门禁：`go test` 全绿（kanban 295.410s）、`tsc` clean、Vitest 266 文件 / 889 通过 / 6 跳过、
`make check-upstream` 2419 delta / 368 组全绿。

