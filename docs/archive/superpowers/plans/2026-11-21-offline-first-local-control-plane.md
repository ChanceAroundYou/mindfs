# 离线优先的本地控制面：执行计划

> **ARCHIVED — 历史执行记录**。本文件是压缩后的精炼记录；完整计划与逐条执行流水见
> [PLAN_HISTORY](../../../plans/PLAN_HISTORY.md) 与 git 历史（压缩前版本在提交 `416370ad`）。
> 设计见 [spec](../specs/2026-11-21-offline-first-local-control-plane-design.md)。

## 背景与目标

此前控制面（账户/偏好/节点/提示词/pin/workflow）只在主节点权威持有，双 control 各自为政：
边缘节点（Windows 边控端 pc-win / hasee）打不开页面，主节点不可达时整个控制面失效。
本计划把控制面做成**离线优先的本地控制面**：边缘自带前端、持有控制面副本，在线时只转发
不本地写，主节点不可达时降级到本机副本继续工作，恢复后三方合并、冲突交人裁决；前端资源
走镜像通道，边缘不依赖主节点出页面。Scope: G-PF，执行期 2026-11-21 至 2026-11-23。

## 用户拍板与确认口径

- **Q1** 边缘出页面并转发控制面请求；**Q2** 复制口令哈希；**Q3** 同步通道一律 https；
  **Q4** 冲突按域冻结。
- 按 spec §12：**D1** 只同步控制面、**D5** 在线禁止本地直写（两条是架构分水岭，改则重开
  设计评审）；**D8** 已作废（账户 id 由用户名确定性派生，跨机天然一致）。
- 约束：不引入第三方同步库（只用 stdlib）；token 只走 `token_file`（无内联字段、无 flag）；
  `control_sync.enabled` 默认 `false`，关闭时零行为变化；新增 Go 文件 ≤500 行。

## 方案架构（最终落地形态）

- **状态机四态**（`server/internal/controlsync/mode.go`）：`online` / `offline-local` /
  `reconciling` / `conflict-review`。探测 10 s 一次、3 s 超时，连续 3 次失败降级、2 次成功
  升级（正压在「断开 ≤30 s 进本地模式」预算内）；模式持久化在 `state` 表，重启读回；
  `conflict-review` 不受探测影响。探活 `GET /head` 只判 2xx，不解析响应体。
- **在线单写者**：控制面请求转发到 `primary_url`（强制 https、TLS 1.2 起步、系统根 +
  `ca_file`，无跳过校验开关）；失败返回 `503`，不本地回落（D5）。只转发 `nodeinfo` 控制面
  前缀并排除本地域（`/api/web-push`、`/api/app/update`、`/api/node-info`、
  `/api/control-sync/*`）；头白名单只带 Cookie / Authorization / Content-Type，补
  `X-MindFS-Forwarded-By`；两段超时（10 s 等响应头 / 10 min 流式逐块透传）；3xx 原样回传。
- **同步域六个**：`users`（按 username 对齐）、`preferences`（顶层字段级）、`nodes`（key =
  归一化 URL 而非 id）、`prompts` / `pins`（key 带账户前缀，防跨账户覆盖）、`workflows`
  （`wf:<id>:meta|draft|version:<n>`；版本只追加、草稿不回退、`NextSeq` 随草稿推进）。
  排除项：`/api/auth/login` 不算账户变更不映射；数据面（`/api/dirs` 等）与本机状态不参与。
- **变更采集与抑制**：非 GET 成功（2xx）后按路径白名单采集 + 每 15 s 兜底全量 diff；远端
  Apply 期间 `Suppress` 并**采纳基线** —— 只跳过当下采集不够，否则两侧互相回传成死循环。
  墓碑携带最后一次内容 hash，区分「我删的」与「远端改完再删」。
- **恢复合并**：边缘离线写落 `pending`（同域多次只留最后载荷、`base_hash` 保第一次）；恢复时
  三方比对：无 pending → apply、双删或同 hash → converged、远端 == 祖先 → kept（等推送）、
  否则 conflict。先 Apply 权威存储再提交水位，失败不推水位；冲突 id 用 `pull:<domain>:<key>`
  防重连堆卡。主节点 `POST /push` 判定顺序固定：幂等（`applied_changes` 先于 hash 比较）→
  `base_hash` 命中 → 收敛 → 冲突；冲突不动权威存储与 `changes`，等裁决。
- **同步通道认证**：bearer + 时间戳 ±5 分钟 + nonce + HMAC-SHA256 over
  `timestamp\nnonce\nbody`；nonce 只在签名通过后记账；坏签名不占 nonce。
- **身份与追平锁**：`/head` 带 `instance_id` / `build_version` / `schema_version`；边缘记主
  节点身份，schema 或身份不符 → `BlockLocal` 持久化锁（探活成功也不自动升级，防模式来回
  跳）；出路 `adopt_primary`：丢副本、**保留 pending**、清锁重追平，前端两步确认，只在
  `blocked_code=origin-mismatch` 时出现。
- **前端资源镜像与版本切换**：`ui-manifest.json` 由 Go 生成（`server/cmd/ui-manifest`，哈希与
  路径校验只能有一份实现，偏离原计划的 vite 方案）；边缘 `UIMirror` 每 5 分钟：取清单 →
  `min_server_build` 判定 → 下载 → `<version>.tmp` 逐文件 sha256 → rename → `.complete` →
  指针文件 `current`（普通文件，Windows 无符号链接特权），保留两版；`StaticDirProvider`
  每请求求值，坏包保留旧版，指针不完整回落安装目录。
- **存储**：`control_sync.db`（0600，目录 0700）六表 `records / changes / applied_changes /
  pending / state / conflicts` + `mode_events`；edge 的 `replica` 表与 `records` 列相同，合并
  为一张。迁移 DSN 带 `_txlock=immediate`，WAL pragma 挪进 `Migrate` 带 BUSY 退避。90 天 /
  50 万行清理（批量预算 5000），`state.pruned_through_rev` 防 rev 复用与水位错配；保留窗口
  缺口 → `ErrRetentionGap` → 409 → 边缘锁本地。
- **回滚**：`control_sync.enabled=false` 即恢复原行为（转发与镜像都停，本地 Store 不动）。

## 波次与交付（P0–P9 / T1–T29）

| 波次 | 任务 | 交付与关键结论 |
|---|---|---|
| P0 基线 | T1–T3 | `ControlPlaneIsolation` 钉住双 control 各自为政（构造顺序是契约，B 必须在 A 写完后建）；控制面前缀表快照 11 条已存在；T3 取证**纠正假设**：单节点失败已「弹提示 + 保留条目」，真正缺的是节点表失败被 `catch(() => {})` 吞、零项目分支不区分真空 |
| P1 安装 | T4、T5 | `build-all.sh` 打包前检查前端（缺则在编译前失败）并写 `web/BUILD_VERSION`；`install.ps1` 前端必需、装完逐项核对 `index.html`/`favicon.svg`、注释纯 ASCII；T4 经 T28/T29 真机完成 |
| P2 内核 | T6–T9 | `controlsync` 包：Record / CanonicalJSON（必须 `UseNumber`，否则 2^53 以上整数 hash 跨机漂移）；store 迁移幂等、并发迁移不撞 rev（`65baf743`）；六域适配器 34 用例（`66810078`；store 侧五入口 `f1e4c85d`）；采集 `Suppress`+采纳基线（`f619c97d`） |
| P3 转发 | T10–T11 | 手写白名单转发器（不用 `httputil.ReverseProxy`，本机头不外泄，`189b1e6b`）；`Replicator` 水位语义 `since=base_rev+1` 与服务端 `rev >= since` 成对、一页一事务、重放旧页不倒退 |
| P4 模式 | T12 | `ModeController` 四态 + `state` 表持久化（未知模式值 fail closed）；`POST /mode` 的 `local`/`retry`；retry 探不通仍 200 + 最新 status |
| P5 合并 | T13–T15 | `Pusher` 单事务四步（rev → records → changes → applied_changes）；`Reconciler` 无进展守卫防死循环；冲突裁决先 CAS 占坑 → 写权威存储 → 改 pending，失败退坑；三种选择 local/primary/payload，`users` 域响应脱敏（`936ade82`） |
| 装配 | — | `cli/cmd` 增 `control_sync` 段（缺 token 的 primary、worker 启用一律拒绝启动）；`server/app` 组装 Store/Registry/Capturer/Runtime；中间件顺序**采集在内、转发在外**；默认关闭时不建库、不起 goroutine、端点 404 |
| P6 前端 | T16–T18 | 横幅/面板受架构红线分层（shared 纯函数映射 / service 请求 / hook / portal 组件）；status 端点 404 折成 null 并停表（未启用的机器不刷屏）；冲突面板 users 域只给「保留本地/采用主节点」、批量一次确认一次提交；`nodeHealth` 服务层单例 + 三种空状态（真空/全不可达/清单不可信），未观测 ≠ 离线 |
| P7 镜像 | T19–T20 | 清单与包由 Go 生成并同档鉴权（无 token 404）；边缘镜像并发只下载一次、超两版清理、启动读回指针 |
| P8 验收 | T21–T23 | 见「最终验证结果」；上线未做 |
| P9 补漏 | T24–T27 | 认证（T24）、身份锁与 `adopt_primary`（T25）、模式事件与横幅动作列表（T26，偏离计划：不塞 kanban 每任务 / router 每 root 事件，落 `mode_events` 表 + `/status.recent_events` + 横幅；提醒按事件 id 幂等）、存储卫生（T27） |

## 执行中打出并修掉的缺陷

- **T21 修复一**：边缘本机默认记录（默认管理员、内置工作流）被兜底扫描误记为 pending，恢复
  后与主节点撞冲突 → `SweepWhen`（交接完成才扫）+ `RefreshBaseline`；主节点启动即 `CaptureAll`。
- **T21 修复二**：迟到的追平收尾把刚降级的边缘拉回 online（约 1/3 概率），且内存与 `state` 表
  分属两个写方各说各话 → `CompleteReconcile` 只接受 `reconciling`/`conflict-review`，`applyMu`
  串行化判定 + 内存 + 落库（`Mode()` 不取锁，转发不被库写阻塞）。
- **T17 后端缺陷**：conflict id 含 `/`（prompts key `<账户>/sha256:...`、nodes key 是 URL），
  chi 转义段未解码导致最常冲突的两个域裁决不了 → 前端 `encodeURIComponent` + 服务端
  `PathUnescape`。
- **并发迁移误判**：两进程同时 `ensureColumns` 撞 `duplicate column name` → `addColumn` 只把
  「重复列」认作成功（后置条件已成立），其余 ALTER 错误照旧上抛。
- **T25 偏离计划（必要）**：光「拒绝合并」停不住 —— 探活 2 次成功就把模式拉回来回跳 →
  持久化追平锁 `blocked_reason`，重试给一次真正的机会。
- **T28 真机缺陷**：`toStatus` 只映射四个字段，`blocked_code` / `recent_events` / 冲突计数在
  真浏览器永远出不来（单测只钉源码字符串没钉服务层解析）→ 导出完整投影 `toControlSyncStatus`。
- **T29 测试账号问题**：账户无项目 → `currentRootId` 空 → 一条 WS 都不建、发送键恒灰（不是
  产品缺陷）；加项目后顺带实证 `/api/dirs` 由边缘本机回答，是「数据面在边缘」的证据。

## 最终验证结果

- **T23 门禁全绿**（提交 `6c41cf55`）：`go test -count=1 ./...` 36 包全 ok（kanban 偶发红为
  既有 flake，单跑即过）、`go build` 通过、`tsc -b --noEmit` 0 错、vitest 263 文件 / 885 用例
  通过、`make build` 通过（ui-manifest files=287）、`make check-upstream` 2443 delta / 358 组全绿。
- **T21 双实例 e2e**（`e2e/test_control_sync_offline.py`，真实双进程 7470/7471，不碰 7331）：
  六场景（在线转发 / 断网降级 / 离线写 / 重启保持 / 恢复无冲突 / 恢复有冲突）修复后连续
  6 次全 PASS；场景断言含「到达模式后 5 s 内不得离开 + `state` 表一致」。
- **T22 e2e**（`e2e/test_control_sync_ui_and_auth.py`，真进程 + 真 Chromium，7470/7471/7472）：
  安全六条（无签名/错签/重放 401、启用后 200、未启用端点 404）+ 页面五条（横幅、节点不可达、
  冲突面板、裁决收敛）连续三次全 PASS；钉住三条产品事实：在线时边缘不写本地权威存储（D5）、
  `nodes.json` 只在交接落盘、副本追平 5 s 一拍落后于转发（断网前须等追平）。
- **T28 pc-win 真机**（2026-11-22，192.168.1.10:7332）：`role=control` 首页 200、在线横幅与
  转发落地、身份不符 → `offline-local` + `origin-mismatch`、采纳按钮两步确认后回 online；
  收尾恢复 `role=worker` 原配置与二进制，隔离实例与产物全清。
- **T29 pc-win 离线全链路**（2026-11-23）：在线/离线两态各跑真 agent 回合 PASS；停主节点
  **9 秒**进 `offline-local`；离线写落 `pending`（`preferences/agents` 带祖先 hash，`base_rev`
  停在 7）；恢复后 `mode_events` 完整四态链（reconciling 仅停 1.0 s）、主节点真收到推送
  rev 8（origin `pc-win`）、`preferences.json` 与边缘一致；收尾恢复 `role=worker`，二进制与
  `config.json` 逐字节等于备份，测试产物全清。本机 / WSL / fn 与生产 7331 全程未碰。

## 已知遗留 / 未做

- **四端全部未部署**：`control_sync.enabled` 在所有 `config.json` 仍是 `false`；T23 的上线
  顺序（hasee / 主节点由用户，WSL / fn 由 Agent）未执行；pc-win 的 `role=control` 长期上线未做。
- 真浏览器未点验「主节点被换掉」档的采纳按钮（T22 脚本不含该场景；T28 只在 pc-win 手工验过）。
- 聚合请求路径（`getNodes()` 为空打裸 `/api/dirs`）失败不写健康状态 —— 此时没有节点被声称
  在线，不算说谎；真浏览器点验其余留 T22。
- `applied_changes` 不随清理回收（幂等凭据、行小；删了会把已应用的推送重判成冲突）。
- `users` 域只按用户名对齐，账户改名不在范围；批量裁决里的「手动合并」只在逐条里提供；
  `server/cmd/mindfs-server` 备用入口不解析 `control_sync`（`make build` 装 `cli/cmd`）。

## 重要路径

- 内核：`server/internal/controlsync/`（`record.go` / `store*.go` / `capture.go` / `mode.go` /
  `merge.go` / `reconcile.go` / `conflicts.go` / `auth.go` / `feed.go` / `replicator.go` /
  `push_client.go` / `ui_mirror.go` / `uibundle.go` / `blocked.go` / `store_prune.go` /
  `store_mode_events.go`）
- 转发与 HTTP：`server/internal/api/controlproxy.go`、`http_control_sync*.go`、`http_routes.go`
- 装配与配置：`server/app/control_sync.go`、`server/app/server.go`、`cli/cmd/control_sync.go`
- 前端：`web/src/shared/controlMode.ts`、`syncConflicts.ts`、`nodeAvailability.ts`、
  `web/src/services/net/controlSync.ts`、`nodeHealth.ts`、`web/src/hooks/useControlSyncStatus.ts`、
  `web/src/components/app/ControlModeBanner.tsx`、`SyncConflictPanel.tsx`
- 脚本：`scripts/build-all.sh`、`scripts/install.ps1`、`server/cmd/ui-manifest`
- e2e：`e2e/test_control_sync_offline.py`、`e2e/test_control_sync_ui_and_auth.py`
- 文档：[multi-node-control-plane](../../../multi-node-control-plane.md)（离线 control
  安装一节）、`docs/upstream-customizations.yaml`（G-PF 组）

---

完整执行流水见 [PLAN_HISTORY](../../../plans/PLAN_HISTORY.md) 与 git 历史
（压缩前版本在提交 `416370ad`）。