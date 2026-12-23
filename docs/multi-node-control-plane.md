# 控制面 / 数据面分离（三角色）

> 回答一个新 API 调用该打哪儿：**`controlPath` 还是 `appPath`/`appURL`？**
> 节点表与兼容映射见 [`../AGENTS.md`](../AGENTS.md)；规则见 [`agent/rules/backend/roles.md`](agent/rules/backend/roles.md)。

mindfs 是同一个二进制在每台机器上各跑一遍。控制面（账户表、偏好、提示词、工作流、
节点表、WebPush、应用更新）**全局只有一份真相**；数据面（项目/会话/任务/文件/git/
agent 池/定时任务）天然按机器分片。项目 Router 的跨节点管理不能把数据面任务复制成控制面事实：
项目引用必须携带稳定 `project_id`、节点和根实例，执行归属、运行快照、会话与事件仍由原节点持有。
把两类职责混在每台机器上，会得到按机器漂移的
副本；三角色就是为了让「谁持有真相」变成显式配置。

## 三角色与能力矩阵

代码判据是 `nodeinfo.Role.Capabilities()`，不要散落地比较角色字符串。零值/未知值按
`controller` 处理（少提供 UI 比多提供几个端点危险得多）。

| 能力 | `controller` | `edge` | `worker` |
|---|---|---|---|
| 提供完整前端 `ServesUI` | ✓ | ✓ | ✗（`GET /` 403） |
| 权威控制面 `AuthoritativeControlPlane` | ✓ | ✗ | ✗ |
| 控制面副本 `MirrorsControlPlane` | ✗ | ✓ | ✗ |
| 在线代理控制面 `ProxiesControlPlane` | ✗ | ✓ | ✗ |
| 数据面 `ServesDataPlane` | ✓ | ✓ | ✓ |
| relay hub `RunsRelayHub` | ✓ | ✗ | ✗ |
| 拨出 relay `DialsRelay` | ✗ | ✓ | ✓ |
| 节点登记 `AcceptsEnrollment` | ✓ | ✗ | ✗ |
| 装配 control_sync | ✓ | ✓ | ✗ |
| 可提升为 controller | ✗ | ✓ | ✓（须先拉快照） |

本机是 controller，pc-wsl/fn 是 worker，pc 是 edge。一个账户最多一台 controller。
`CanServeControlPlane()` 对 controller/edge 为真；worker 上 `/api/control-plane*` 等前缀
由中间件整体 fail-closed（403），而不是逐个 handler 自己判断。`api/enrollment` 在三类
节点上都注册、由 handler 自己回 403，保证状态字一致。

**回环管理面不在这张表里**：`/local/api/*`（status / profiles / activate / restart /
transfer/accept）和常量页面 `GET /local/` 只要求回环 RemoteAddr + Host + 跨站守卫，
worker 也能用；relay 隧道明确拒绝 `/local` 前缀。worker 没有 `staticDir`，
`/local/` 必须走独立路由而不是静态兜底。

## 旧配置兼容

`nodeinfo.EffectiveRole(nodeRole, controlSyncRole)` 在启动时归一；外部只应看到新值。

| 旧 `role` | 旧 `control_sync.role` | 归一为 |
|---|---|---|
| `""` / `control` / `controller` | 空 / `primary` | `controller` |
| `""` / `control` / `controller` | `edge` | `edge` |
| `worker` | 任意 | `worker` |
| `edge` | 任意 | `edge` |

`/health.role` 与 `/api/node-info.role` 报 `controller|worker|edge`；controller 多带一个
`legacyRole:"control"`。**不要用 `GET /` 403 推断 worker**：edge 在隔离实例里也可能
没有静态目录。前端与托盘一律读 `/health.role`；worker 上 `/api/node-info` 属于控制面
前缀，返回 403，不能拿它做探活。

## 路由归属

- 控制面：`/api/auth`、`/api/users`、`/api/preferences`、`/api/prompts`、`/api/pins`、
  `/api/workflows`、`/api/web-push`、`/api/nodes`、`/api/node-info`、
  `/api/app/update`、`/api/channels/feishu/relay`、`/api/control-plane`。
  前端走 `controlPath`（不接受 nodeId）；edge 在线时代理到 controller，离线用本地副本。
- 数据面：`/api/dirs`、`/api/sessions`、`/api/tasks`、`/api/tree`、`/api/file`、`/api/git/*`，
  以及 agent 配置类 `/api/agents*` — 都按机器分片，前端走 `appPath/appURL + nodeId`。
- 旁路状态要逐节点拉并增量合并：不传 `nodeId` 会静默打激活节点；整体替换会在节点失败时
  误清别人的状态（`web/tests/cross-node-replying-state.test.mjs`）。
- 前缀用 `nodeinfo.IsControlPlanePath()` 的逐段匹配，`/localized` 这类路径不会被误伤。

## 工作流：本地工作区 + 主控发布库

工作流不是一刀切的控制面：**发布库仍是控制面唯一真值，创作与草稿是数据面**。

- 主控 `workflows.json`（`WorkflowStore`）持有权威发布版本，是控制面同步 / 副本 / capture
  的唯一来源。controller 与 edge 的 `/api/workflows` 读写照旧走它，行为不变。
- worker 另有两份同目录、不同文件的数据面库：
  - `workflows.local.json`（本地草稿工作区）— worker 的 `/api/workflows` CRUD **只写这里**，
    `<id>:draft-rN` 引用按它解析。
  - `workflows.mirror.json`（只读镜像）— worker 缓存的已发布版本，供离线预览 / 执行回退。
- worker 上的版本解析顺序：不可变版本 `control → mirror`，草稿引用 `local`。草稿命中后把
  草稿图**快照进 run 的 `graph_json`**，之后草稿推进不影响已在跑的历史运行。
- `specified` 版本解析失败**必须可见地失败**（`ErrVersionNotFound`，判失败而不是直连）；
  只有 `workflow_choice=empty`（空选择）且三份库都没有可用工作流时，才允许降级直连
  `RunDirectActivity`。
- 隔离保证：`local` / `mirror` 两个 store **不进入** `controlSyncStores.workflows`，因此
  永不外泄到 `ExportForSync`、replica apply 或 capture（见 `workflow_store_sync_test.go`）。

## worker relay 与账户级绑定

- worker 通过 `enrollment.controller_url` / `enrollment.instance_id` / `enrollment.relay`
  拨出 relay（老 edge 的 `control_sync.primary_url` 等字段仍兼容派生），token 从
  `token_file` 读，缺失时不拒绝启动 —— 它还在等配对。edge 也可拨 relay，但没有权威控制面。
- `controller_bindings` 按账户记录 `controller_id` + `instance_id` + `generation`：
  一账户最多一台 controller。冒用（controller_id 对但 instance/generation 不对）不能改写
  绑定；交接时按账户整体迁移。启动 claim 失败的账户由 `ControllerTransferGuard` 标记，
  其权威控制面读写回 409，直到交接解决。
- 多账户是配置档，不是安全边界：API 不鉴权，`user=` 只分项目/会话/任务库。

## 交接（`/api/control-plane/transfer`）

状态机阶段：`designate → quiesce → snapshot → standby → commit → demote → converged`；
任何阶段可进入 `aborted`。入口：

- `GET|POST /api/control-plane/transfer`、`GET /api/control-plane/transfer/{id}`；
- `POST /api/control-plane/transfer/{id}/ready | /commit | /abort`；
- `GET /api/control-sync/snapshot`：显式鉴权例外，继任者凭自己的 relay token + 仍 active
  的 transfer 拉快照，不依赖 legacy control-sync token；
- 目标机本机在回环控制台里 `POST /local/api/transfer/accept`
  （`controller_url`、`transfer_id`、`profile`、`force`）。

**edge 快路径**：edge 已有控制面副本，ready → commit 只需追平增量，不需要整份快照。
**worker 快照路径**：worker 没有副本，必须先在 `snapshot` 阶段拉全量快照、校验来源
instance，再进入 standby 等待 commit；原 controller 随后 demote（进程内不可复位，
重启才重新成为候选）。冲突态下 `POST /api/control-plane/transfer` 仍放行，否则没有恢复路径。

## profile 切换与回滚

身份档把「这台机器以哪个角色/配置启动」变成可切换的本地状态：

- `GET /local/api/status`：当前 `role`、`profile`、`controller_url`、`busy`、`state`
  （`last_good_profile` / `previous_good_profile` / `pending_profile` / `last_error`）；
- `GET /local/api/profiles` 列出可选档；`POST /local/api/profiles/{name}/validate` 预校验；
- `POST /local/api/profiles/activate`：`{name, force, restart}`，默认重启；
- `POST /local/api/restart`：`{reason}`。失败时回到 `last_good_profile` / `previous_good_profile`，
  `last_error` 说明原因；`pending_profile` 表示切换已被记录但尚未确认。
- 所有写请求必须带 `X-MindFS-Local: 1`、`Content-Type: application/json`，且不能跨站；
  浏览器入口是 `http://127.0.0.1:<port>/<prefix>/local/`（常量页面，无外部依赖，
  相对路径调用同前缀下的 API；无前缀构建即 `/local/`）。

## 运维细节（仍然有效）

### 两侧最小配置（control-sync）

只写一侧会让照做的人卡在启动期（主节点缺 token 会被装配层拒绝）。主控侧：

```jsonc
{
  "role": "controller",
  "control_sync": {
    "enabled": true,
    "role": "primary",
    "token_file": "/home/<user>/.config/mindfs/control_sync.token"
  }
}
```

边控侧：

```jsonc
{
  "role": "edge",
  "control_sync": {
    "enabled": true,
    "role": "edge",
    "primary_url": "https://<controller-host>/mindfs",
    "token_file": "/home/<user>/.config/mindfs/control_sync.token"
  }
}
```

两边的 `token_file` 必须指向**同一个令牌**（路径可按用户/机器不同，文件内容必须一致）；
token 只从文件读，不进 `config.json`。`role` 是节点角色，`control_sync.role` 是兼容字段，
不是第二套角色体系。

- 主节点 token 从 `token_file` 读（≥16 字节），不存在则自动生成 32 字节 base64url（43 字符）
  并以 `0600` 落盘、目录 `0700`；只在日志里打路径，幂等复用，绝不因重启换钥匙。
  不进 `config.json`、不进命令行 —— 这条通道搬的是含口令 hash 的整份控制面。
- 主节点自检（不带 token 的 401 是正常的）：
  ```bash
  BASE='http://127.0.0.1:7331/mindfs'
  TOKEN="$(cat ~/.config/mindfs/control_sync.token)"
  curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/api/control-sync/head"   # 200 + head_rev
  curl -sS -H "Authorization: Bearer $TOKEN" "$BASE/api/control-sync/edges"  # 已登记边控端
  ```
  `/head` 404 表示没启用同步，401 表示 token 不匹配，都不是 edge 的问题。
- `/edges` 可列人、踢人、恢复；`/api/control-sync/status` 报四态（未启用时 404 属正常）。
  这张表是运维索引，不是准入白名单：共享 token 语义下踢人只让该端立刻 403 并停在本地模式。
- 历史迁移：`scripts/migrate-control-plane-to-primary.sh` 把运行节点独有提示词按值并集并入
  主机（默认预览，`--apply` 才写，写前备份，不删远端文件）；任务模板库已随阶段删除。
  **WebPush 订阅不能迁移**：VAPID 私钥在各自机器上，需要在主节点页面重新订阅。
- WSL / fn 没有源码库，永远别在 worker 上编译；分发只走 `bash scripts/deploy-all.sh`，
  不推 `web/dist`。本机重启仍只由用户执行。
