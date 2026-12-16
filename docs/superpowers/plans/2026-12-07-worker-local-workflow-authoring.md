# Worker 本地工作流创作 + 主控持久化

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WJ（P1）/ G-WK（P2）/ G-WL（P3）（claimed 2026-12-06T21:26Z）

> 2026-12-07 起 Active。两层：worker 本地工作区（数据面）+ 主控发布库（控制面唯一真值）。
> 本计划只覆盖后端与接口；节点级 UI 另排（P4 非目标）。

## 目标

让 worker 上的会话/Agent 能自由创建、修改、删除临时工作流并直接执行；需要长期保存时，
通过主控开放接口显式发布，由主控制分配版本号并保持唯一真值。worker 不再需要手工拷贝
`workflows.json`，也不会因为本地没有库而静默降级成直连回合。

## 现状与根因（证据）

- 工作流库是控制面：`/api/workflows*` 在 `nodeinfo.controlPlanePrefixes` 里，
  `rejectControlPlaneOnWorker` 对 worker 返回 `{"error":"node_is_worker"}`；
  `isLocalCLIPath` 白名单也不含工作流路径。worker 上的 Agent 无法增删改。
- 执行却读本地：`ActivityService.resolveWorkflowVersion` / `latestVersion` /
  `defaultWorkflowVersion` 只查本地 `WorkflowStore`；worker 上库为空或只有手工拷贝的旧版本。
- 兜底掩盖了缺口：`activity_service_turns.go` 的
  `if s.directExecutor != nil && !s.hasWorkflowLibrary(ctx)` 让 worker 在库为空时
  静默走直连回合；显式指定版本时也一样降级，用户看不到「这个版本不存在」。
- 边缘在线同步只应用 `users` 域（`applyOnlineUsers`），工作流只在离线交接时应用；
  把 pc-wsl 改成 edge 能在线管理库，但执行侧仍看不到新发布（Windows pc 的
  `workflows.json` 停在 12-03 就是现场证据），而且那会把「授权问题」偷换成「角色变更」。
- 结论：需要的是**分层**，不是换角色。worker 本地写入是数据面；发布是显式的控制面写。

## 架构

```
worker 节点                                   主控（唯一真值）
┌─────────────────────────────┐               ┌──────────────────────────────┐
│ workflows.local.json        │  publish ───▶ │ workflows.json               │
│  临时/草稿，随便增删改      │  (relay 鉴权) │  meta / draft / version:*    │
│ workflows.mirror.json       │ ◀── pull ──── │  版本只追加，序号由主控分配    │
│  按需拉取的已发布只读副本   │  (relay 鉴权) │                              │
│ workflows.json (控制面缓存) │               └──────────────────────────────┘
└─────────────────────────────┘
```

- **本地工作区**是数据面：每节点一份 `<configDir>/workflows.local.json`，不参与任何同步、
  不进入 capture、不会被导出；增删改全部本地完成，立即可以执行。
- **已发布库**是控制面：只有主控的 `<configDir>/workflows.json` 是权威。worker 上的同名文件
  只是历史缓存/只读镜像，进程不再向它写入新的本地创作。
- **镜像缓存**是 worker 的只读副本：`<configDir>/workflows.mirror.json`，由按需拉取写入；
  版本号不可变，所以缓存可以长期保留。
- **单向发布**：worker 只能通过主控的 relay 接口发布；主控分配版本序号。worker 永不持有
  控制同步 token，也不参与控制面复制。

### 不变式

- I1 已发布版本只追加，不原地修改；版本号由主控按 `NextSeq` 分配，删除后也不回退。
- I2 本地工作区与镜像缓存永不出现在 `ExportForSync` / replica apply / capture 里。
- I3 发布是显式动作：worker 的 `POST /api/workflows/{id}/publish` 才触发，不在草稿保存时自动发生。
- I4 发布接口必须按节点认证（relay token + 签名 + body hash），并留下 `PublishedBy` 审计。
- I5 幂等：同一 `request_id` 的重试返回同一个版本，不重复追加。
- I6 执行快照：run 的 `graph_json` 在创建时固化；之后改草稿不影响已在跑的 run。
- I7 只有「自动选择」可以在完全拿不到库时降级直连；显式指定版本解析失败必须可见地失败。
- I8 主控本地路径（无 relay 鉴权）行为保持现有语义；所有既有测试继续通过。

## 已定决策

- **D1 临时工作流可本地执行**：版本引用 `<workflowID>:draft-r<revision>`，执行时把草稿图
  快照进 run 的 `graph_json`；草稿再次修改后旧引用失效（`ErrVersionNotFound`），必须显式选新版本。
- **D2 改已发布工作流 = 本地 fork 草稿再发布新版本**：`POST /api/workflows` 接受
  `from_version`，从主控/镜像的不可变版本复制图到本地草稿；发布追加 `:vN+1`，不覆盖旧版本。
- **D3 已发布删除走主控墓碑**：必须显式确认（body 里重复 workflow id + 当前最新版本号），
  记录 `DeletedAt/DeletedBy/Instance`；列表隐藏，`NextSeq` 保留；审计日志落主控。
  权限：请求方必须是该工作流最新版本的发布节点（`PublishedBy == "node:<instance>"`），
  或主控本机操作者（无 relay 鉴权）。
- **D4 v1 消费 = 按需拉取**：worker 在解析不到版本/列表时向主控拉一次目录并写入镜像；
  不做后台增量复制（后续再评估）。
- **D5 自动选择拉主控可用列表**：`workflow_choice=empty` 时 worker 先确保目录已拉取，
  再按主控的 `available` 选；本地草稿默认不参与自动选择，只接受显式指定。
- **D6 版本命名空间分开**：主控版本 `<id>:vN`；本地草稿快照 `<id>:draft-rN`。两者不会互相解析。
- **D7 v1 面是会话/API**：节点级 UI（在 worker 的网页上管理本地草稿）属 P4，不阻塞本计划。
- **D8 手工拷贝的旧库**：pc-wsl 现有 `workflows.json` 原样保留，进程只读不写，当作镜像；
  首次发布或拉取成功后再逐步覆盖为拉取结果。

## 设计

### 存储与装配

- `kanban.WorkflowStore` 增加按文件名构造的入口（现有默认值仍是 `workflows.json`）：
  `NewWorkflowStoreFile(dir, name string) *WorkflowStore`。三个实例共享同一目录：
  - `workflows.json` — 控制面（主控权威；worker 只读缓存）
  - `workflows.local.json` — 本地草稿（读写，仅本机）
  - `workflows.mirror.json` — 拉取缓存（读写，只由 pull-through 写）
- `kanban.Service` 增加 `LocalWorkflows *WorkflowStore`、`MirrorWorkflows *WorkflowStore`；
  `server/app/server.go` 用 `configDir` 构造后经 `workspace_build.go` 共享给所有账户
  （工作流不属于账户私有数据，必须同一份实例）。

### 版本解析顺序（kanban 层）

`ActivityService.resolveWorkflowVersion` 与 `latestVersion` / `defaultWorkflowVersion`：

1. `<id>:draft-rN` → 本地草稿（`LocalWorkflows`），要求 `N == draft.Revision`，合成内存
   `WorkflowVersion{Version: 请求值, WorkflowID, Revision, Graph: draft.Graph}`。
2. 控制面 `Workflows.GetVersion`。
3. 镜像 `MirrorWorkflows.GetVersion`。
4. 如果仍缺失且注入了 `WorkflowRemoteSource`（worker + relay 已配置）：
   `EnsureCatalog(ctx)` 拉主控目录到镜像，再查一次。
5. `specified` 仍缺失 → 返回 `ErrVersionNotFound`（不静默降级）。
6. `empty` → `EnsureCatalog` 后按 `ListAvailable` + `latestVersion` 选择；仍为空才返回
   `ErrNoAvailableWorkflows`，由 dispatch 降级直连（保留现有兜底，但只在 empty）。

`hasWorkflowLibrary` 改名为 `ensureWorkflowCatalog(ctx) bool`：三库任一有内容即 true；
否则尝试远程拉取（60s 内不重复拉），成功且非空即 true。worker 首次留言不再直接掉进直连。

### API（worker 与主控同一组路径，按角色分派）

`rejectControlPlaneOnWorker` 对 `role=worker` 放行 `/api/workflows`（edge 仍 403/代理不变），
handler 按角色选择存储：

| 方法 | 路径 | worker 行为 | 主控行为 |
|---|---|---|---|
| GET | `/api/workflows` | local + mirror + control 合并；同 id 本地优先，带 `source`/`revision` | 现有列表 |
| POST | `/api/workflows` | 写本地草稿；支持 `from_version` 做 fork | 现有控制面草稿 |
| PUT | `/api/workflows/{id}` | 写本地草稿（CAS `base_revision`） | 现有 |
| DELETE | `/api/workflows/{id}` | 只删本地草稿；不碰控制面/镜像 | 现有（P2 起改为墓碑） |
| GET | `/api/workflows/available` | 镜像 + 本地草稿；空则拉主控 | 现有 |
| GET | `/api/workflows/published` | 镜像；空则拉主控 | 现有 |
| GET | `/api/workflows/versions/{v}` | control → mirror（含 `draft-rN` → local） | 现有 |
| POST | `/api/workflows/{id}/publish` | 读本地草稿 → relay 发布 → 返回版本 → 写入镜像 | 现有发布（P2 加审计/墓碑） |

### 主控 relay 接口（新，`/api/control-sync/workflows/*`）

与 relay 隧道同一信任命名空间，全部走 `verifyRelayRequest`，并要求 `role=worker`：

- `GET  /api/control-sync/workflows/catalog`
  → `{metas:[...], drafts:[...], versions:[...]}`（只含控制面记录，不含 tombstone）。
- `POST /api/control-sync/workflows/publish`
  body `{workflow_id, name, description, root_id, graph, request_id}`；
  主控校验图、创建/更新控制面草稿（内部实现可直接 `AppendPublishedVersion`，不覆盖主控人工草稿），
  分配 `:vN`，记录 `PublishedBy="node:<instance>"`、`RequestID`、`PublishedAt`；
  同 `request_id` 已存在时原样返回已有版本。
- `POST /api/control-sync/workflows/delete`
  body `{workflow_id, latest_version, confirm}`；`confirm` 必须等于 workflow id；
  校验请求方是 `latest_version.PublishedBy` 的节点；写墓碑并返回 `{deleted: id}`。

签名细节：relay 校验覆盖规范化查询串，body 不进签名。因此 publish/delete 必须在查询参数里
带 `body_sha256=<hex(sha256(body))>`；服务端验签后先比对 body hash 再解码。
客户端用 `q.Encode()` 作为 `SignSyncRequest` 的 payload（与 `verifyRelaySignature` 一致）。

### 发布客户端

新增 `server/internal/controlsync/workflow_client.go`（复用签名与 TLS 辅助）：

```go
type WorkflowRelayClient struct { /* primaryURL, token, instanceID, http.Client */ }
func (c *WorkflowRelayClient) Catalog(ctx) (WorkflowCatalog, error)
func (c *WorkflowRelayClient) Publish(ctx, WorkflowPublishRequest) (kanban.WorkflowVersion, error)
func (c *WorkflowRelayClient) Delete(ctx, WorkflowDeleteRequest) error
```

装配：`server/app` 在 `role=worker` 且 `opts.Relay` 已启用时构造一份，注入
`kanban.Service.WorkflowRemote`（供解析/拉取）与 `api.AppContext.WorkflowRelay`（供发布/删除）。
超时 10s；失败返回明确错误，不吞掉。

## Task 1（P1）：本地工作区 + 草稿执行

**范围**：worker 上的 `/api/workflows` 本地 CRUD；`workflows.local.json`；`draft-rN` 执行；
列表合并；同步隔离。

**改动文件**

- `server/internal/kanban/workflow_store.go`：`NewWorkflowStoreFile`；`Path()` 便于测试。
- `server/internal/kanban/service.go`：`LocalWorkflows`、`MirrorWorkflows` 字段。
- `server/internal/kanban/activity_service.go`：解析顺序第 1/2/3 步；`ensureWorkflowCatalog`。
- `server/internal/kanban/activity_service_turns.go`：降级条件改为仅 `empty`。
- `server/internal/api/http_nodes.go` + `http_routes.go`：worker 放行 `/api/workflows`。
- `server/internal/api/http_workflows.go`：按角色选库；worker CRUD 只落 local；`from_version` fork。
- `server/app/server.go` / `workspace_build.go`：构造并注入 local + mirror store。
- `docs/multi-node-control-plane.md`：补「工作流本地工作区 + 主控发布库」两层说明；
  `AGENTS.md` 关键约束 5 加一句 worker 本地工作区不改变控制面唯一真值。

**测试（先红后绿）**

- `server/internal/kanban/workflow_local_store_test.go`：三文件互不串；本地草稿 CRUD；默认库路径不变。
- `server/internal/kanban/workflow_local_draft_dispatch_test.go`：`x:draft-r1` 执行并固化
  `graph_json`；草稿升到 r2 后旧引用 `ErrVersionNotFound`；显式指定缺失版本不降级直连。
- `server/internal/api/http_workflows_worker_test.go`：worker 上 POST/PUT/DELETE 只改 local；
  control/mirror 字节不变；controller 行为不变；edge 仍 403。
- `server/internal/kanban/workflow_store_sync_test.go`（补）：`ExportForSync` 不含本地/镜像记录。

**验收**

```bash
go test ./server/internal/kanban/... ./server/internal/api/...
```

**实现状态（2026-12-10 独立复核）**：已实现。三库分离与同步隔离有测试钉住
（`TestExportForSyncExcludesLocalAndMirrorStores`）；worker 本地 CRUD 只写
`workflows.local.json`；`draft-rN` 执行与降级条件符合计划。

复核发现的偏差（已修，Scope: G-WJ）：G-WZ 把 `patch/validate`、`patch/apply` 加入
worker 本地路径白名单时，两个 handler 仍用 `workflowStore`（控制面库），worker 上表现为
本地草稿 404、`patch/apply` 反而写控制面 `workflows.json`。改为 `workflowWriteStore`，
新增 `TestWorkerWorkflowPatchValidateReadsLocalDraft`、
`TestWorkerWorkflowPatchApplyWritesLocalDraft`（RED: 404 / 未落到 local；GREEN: 422 校验路径
与 local r1→r2，且控制面文件字节不变）。

## Task 2（P2）：主控发布接口 + 审计 + 墓碑删除

**范围**：relay 鉴权的发布/删除/目录接口；主控 `AppendPublishedVersion`（幂等）；
`PublishedBy` 审计；删除墓碑。

**改动文件**

- `server/internal/controlsync/workflow_client.go`（新）+ 测试。
- `server/internal/api/http_workflow_relay.go`（新）：catalog / publish / delete。
- `server/internal/api/http_routes.go`：注册 `/api/control-sync/workflows/*`。
- `server/internal/kanban/workflow_store.go`：`AppendPublishedVersion`、`RequestID` 去重、
  `DeleteWorkflow` 改墓碑（`Deleted` 表、`NextSeq` 保留、列表过滤）、`ListDeleted`（审计用）。
- `server/internal/kanban/workflow_store_sync.go`：墓碑随同步导出为 remove 记录。
- `server/internal/api/http_workflows.go`：worker publish handler 调 relay 客户端；
  发布成功后把返回版本写入镜像。
- `server/app/*`：注入 relay 客户端。

**测试**

- `server/internal/api/workflow_relay_publish_test.go`：签名/角色不对 401；发布追加 `:vN`；
  同 `request_id` 重放返回同版本；body 被篡改（hash 不符）401；`PublishedBy` 为节点身份。
- `server/internal/api/workflow_relay_delete_test.go`：缺确认 400；非发布节点 403；
  发布节点成功写墓碑；删除后列表不可见、`NextSeq` 不回退、再次发布得 `:vN+1`。
- `server/internal/kanban/workflow_store_tombstone_test.go`：墓碑 CRUD、同步 remove 记录、隐藏语义。
- `server/internal/api/http_workflows_worker_test.go`（补）：worker publish 走 relay 客户端
  （假实现），不直接写控制面 store。

**验收**

```bash
go test ./server/internal/kanban/... ./server/internal/api/... ./server/internal/controlsync/...
```

**实现状态（2026-12-10 独立复核）**：已实现。relay 四要素（role/token/签名/nonce）由
`verifyRelayRequest` + 按实例 token 校验；`body_sha256` 与消息体比对；实例头只作索引。
`AppendPublishedVersion` 按 `(WorkflowID, RequestID)` 幂等，超时重试不会追加第二个版本；
远端发布不触碰主控人工草稿（`TestAppendPublishedVersionDoesNotOverwriteManualDraft`）。

复核发现的偏差（已修，Scope: G-WK）：

1. `DeletePublishedWorkflow` 只校验请求节点是请求里点名版本的发布者，未校验该版本是当前
   最新版本：发布过旧版本的节点可以点名自己的旧版，删掉后来接手节点的新版本。增加
   `latestVersionLocked` 比较，测试 `TestWorkflowRelayDeleteRejectsStaleLatestVersion`
   （RED: 200 且 :v2 被删；GREEN: 403 且 :v2 保留）。
2. `CreateDraft` 无条件把 `NextSeq[id]` 置 1，墓碑后以同 id 重建草稿会把版本号复位到 `:v1`，
   与「`NextSeq` 只前进、编号不复用」冲突。改为仅在 `< 1` 时初始化；测试
   `TestCreateDraftAfterTombstoneKeepsVersionNumberAdvancing`
   （RED: 重建后发布得 `:v1`；GREEN: 得 `:v2`）。

未修（非本次 diff，记录备查）：`activity_route_reply.go` 的 `resolveRouteWorkflowVersion`
在同时给出 `workflow_id` 与不存在的 `version_id` 时会静默回落到最新版本，与 P3 的
specified 失败语义不一致；该函数自规划提交以来未被本分支修改，不在 G-WJ/WK/WL 范围。

## Task 3（P3）：按需拉取 + 自动选择

**范围**：`WorkflowRemoteSource` 端口；目录拉取（60s TTL）；版本/可用列表 miss 时拉取；
镜像写入；发布后刷新。

**改动文件**

- `server/internal/kanban/workflow_remote.go`（新）：端口接口、TTL、镜像落盘、错误语义。
- `server/internal/kanban/activity_service.go`：解析第 4 步、`ensureWorkflowCatalog`、自动选择。
- `server/internal/api/http_workflows.go`：`available` / `published` / `versions` 的 worker 分支。
- `server/internal/controlsync/workflow_client.go`：实现 `WorkflowRemoteSource`。

**测试**

- `server/internal/kanban/workflow_pull_through_test.go`：空库 worker + 假远端 → 指定版本可解析并执行；
  自动选择取远端 available；远端失败时 empty 降级直连、specified 报错；TTL 内不重复拉。
- `server/internal/api/http_workflows_worker_test.go`（补）：`available`/`published` 从镜像返回并刷新。
- `server/internal/kanban/workflow_store_sync_test.go`（补）：镜像记录不导出。

**验收**

```bash
go test ./server/internal/kanban/... ./server/internal/api/... ./server/internal/controlsync/...
make check-upstream
```

**实现状态（2026-12-10 独立复核）**：已实现，未发现偏差。空库 + 假远端的拉取、TTL、
`available` 自动选择、`specified` 可见失败、`empty` 仅在没有库时降级直连均有测试
（`workflow_pull_through_test.go`）；镜像记录不进入 `ExportForSync`。

`make check-upstream` 在本次复核工作区因另一份计划的未提交占位组 G-XN
（`~/.claude/plans/expressive-puzzling-nova.md`，与本计划无关）而变红；
G-WJ/G-WK/G-WL 三组的 files/tests/anchors 均完整，锚点在修复后仍可命中。

## 非目标（P4 另排）

- worker 网页上的本地草稿管理 UI（列表、编辑、发布按钮、来源标记）。
- 控制面到 worker 的后台增量复制；worker 之间的草稿协作。
- 账户级工作流隔离（工作流仍是节点级共享）。
- 把 worker 改成 edge，或修改角色能力矩阵。
- 任何 push / deploy / 本机 `sudo systemctl restart mindfs`。

## 风险

- **请求路径上的网络调用**：拉取放在解析 miss 时，10s 超时 + 60s TTL；失败只影响本次解析。
- **主控不可达时的体验**：empty 仍降级直连；specified 明确失败，不假装执行。
- **镜像陈旧**：版本不可变，陈旧只会缺少新版本；指定新版本会触发拉取。
- **草稿并发**：更新用 `base_revision` CAS；执行要求 revision 与当前一致。
- **墓碑与同步**：删除记录必须能被 replica 以 remove 形式应用；`NextSeq` 保留避免版本号复用。
- **既有边缘路径**：edge 的 `/api/workflows` 仍走控制面代理/403，不因 worker 放行而改变。

## Review Focus

1. 同步隔离：`workflows.local.json` / `workflows.mirror.json` 是否可能被 capture、导出或 apply；
   worker 是否有任何路径能直接写 `workflows.json`。
2. 鉴权：relay 接口是否同时校验 role、token、签名、nonce、body hash；instance 头是否只作索引。
3. 幂等：超时重试是否可能追加两个版本；`request_id` 的作用域是否包含 workflow id。
4. 并发：两个节点同时发布是否拿到不同序号；主控人工草稿是否会被远端发布覆盖。
5. 执行一致性：run 是否始终用创建时快照；草稿修改是否可能影响在跑 run。
6. 降级语义：specified 失败是否可见；empty 降级是否只发生在确实没有库时。
7. 删除：确认、权限、墓碑、`NextSeq`、同步 remove 是否闭环。
8. 回滚面：worker 上旧的手工 `workflows.json` 是否仍可执行；主控既有 API 是否零行为变化。

## 实施记录（2026-12-10 收尾）

**结论**：P1–P3 已实现并完成独立复核，三处缺陷按 RED→GREEN 修复并补测试。已提交态
（HEAD `99cd41bd`）通过 `go test` 三包与 `check-upstream` 门禁；未 push、未部署、未重启。
当前共享工作区另有在飞计划的未提交改动，直跑门禁会红，与本计划无关（见「测试结果」）。

### 改动文件

按 Scope 归并（含测试）：

- **kanban（P1/P2/P3）**：`activity_service.go`、`activity_service_ports.go`、
  `activity_service_turns.go`、`activity_service_workflow.go`、`service.go`、
  `service_activities.go`、`service_activity_broadcast.go`、`workflow_remote.go`、
  `workflow_store.go`、`workflow_store_remote.go`、`workflow_store_sync.go`、
  `workflow_types.go`；测试 `activity_service_worker_fallback_test.go`、
  `workflow_local_draft_dispatch_test.go`、`workflow_local_store_test.go`、
  `workflow_pull_through_test.go`、`workflow_pull_tombstone_test.go`、
  `workflow_store_sync_test.go`、`workflow_store_tombstone_test.go`。
- **api（P1/P2/P3）**：`appcontext.go`、`http_nodes.go`、`http_routes.go`、
  `http_workflow_agent.go`、`http_workflow_relay.go`、`http_workflows.go`、
  `http_workflows_relay_publish.go`、`http_workflows_task.go`、
  `http_workflows_worker.go`；测试 `http_workflows_worker_patch_test.go`、
  `http_workflows_worker_pull_test.go`、`http_workflows_worker_test.go`、
  `http_workflows_worker_tombstone_test.go`、`http_workflows_worker_publish_test.go`、
  `workflow_relay_publish_test.go`、`workflow_relay_delete_test.go`。
- **controlsync（P2/P3）**：`domain_workflows.go`、`workflow_client.go`；测试
  `domain_workflows_test.go`、`workflow_client_test.go`。
- **app（P1/P2/P3）**：`server.go`、`workspace.go`、`workspace_build.go`、
  `workspace_relay_config.go`、`workflow_relay.go`。
- **docs / 登记**：`AGENTS.md`、`docs/multi-node-control-plane.md`、
  `docs/plans/README.md`、`docs/upstream-customizations.yaml`、本计划。

### 三组 Scope 的提交

- **G-WJ（P1）**：`e3215aba` feat(kanban) 本地工作流存储与草稿执行；`de2be429` feat(api)
  本地 CRUD 与草稿版本解析；`9119282f` feat(app) 装配本地 store；`2ee860f2` docs 两层说明
  与登记；`0315c5a9` docs 锚点对齐；复核修复 `ca695a8b` fix(api) patch 校验/应用改用本地库；
  收口 `99cd41bd`。
- **G-WK（P2）**：`2762008e` feat(kanban) 远端发布追加版本与墓碑删除；`a8580ed4`
  feat(controlsync) relay 客户端与墓碑同步；`41cf4c65` feat(api) relay 发布/删除接口与
  worker 转发；`ee925678` feat(app) 装配 relay 客户端；`435b46f7`、`69218364` docs
  登记/锚点；复核修复 `b8444cf1` fix(kanban) 墓碑后 `NextSeq` 不回退、`aa0051b6`
  fix(kanban) 删除只允许当前最新版本发布者。
- **G-WL（P3）**：`6ee6836a` feat(kanban) 按需拉取与 miss 回源；`2bd7d965`
  feat(controlsync) 拉取端口；`f469480f` feat(api) 列表/版本详情 miss 回源；`70f46b1d`
  feat(app) 装配拉取器；`b500abc2` docs 登记/锚点；`86700733` feat(kanban) 应用墓碑并清理
  镜像/存量缓存；`24c00b20` feat(api) 主控目录下发墓碑；`143aa0b7` perf(kanban) 墓碑清理
  按库批量；`ed7a701e` fix(go) 500 行硬线拆分。

### 测试结果（真实输出）

在 HEAD `99cd41bd` 的独立 worktree 重跑：

```bash
go test ./server/internal/kanban/... ./server/internal/api/... ./server/internal/controlsync/...
# ok   mindfs/server/internal/kanban          385.273s   （整包重跑；首次合跑有两例抖动）
# ok   mindfs/server/internal/api              72.320s
# ok   mindfs/server/internal/api/usecase      34.357s
# ok   mindfs/server/internal/controlsync     （cached）
go run ./scripts/check-upstream
# ✓ 全部通过：3524 个 delta 文件被 562 组完整覆盖
git diff --check
# exit 0
```

首次整包运行时 `TestRecoveryDelayedOldRunEventKeepsNewRun` 与
`TestRouterRouteRunWorkflowStartsRunWithPlaceholder` 失败；两例单跑均通过，随后整包重跑
通过。符合既有 sqlite/TempDir 合跑抖动的已知现象。

在共享工作区 `task-182`（含另一份计划的未提交改动）直跑时：

- `go test ...`：`kanban`（388.898s）、`api/usecase`、`controlsync` 通过；
  `server/internal/api` 红于 `TestAllGoFilesStayBelowTheHardLine` ——
  `server/app/workspace.go` 为 506 行（HEAD 为 491 行），超出部分来自未提交的
  `parallelBranchLimit` 接线。
- `go run ./scripts/check-upstream`：8 处红 —— 5 个未提交占位组
  `G-XN/G-XS/G-XT/G-XU/G-XV`（「WIP — 待填写」），3 个锚点失配
  `G-MB/G-NF/G-PG`（`server/app/server.go` 新增字段触发 gofmt 对齐，锚点空格多一位）。
  同一 HEAD 上述门禁全部通过。
- `git diff --check`：exit 0。

### 计划偏差

1. **G-WJ**：worker 的 `patch/validate|apply` 曾取控制面库，worker 上本地草稿 404、
   `patch/apply` 反而写 `workflows.json`。已改为 `workflowWriteStore`；测试
   `TestWorkerWorkflowPatchValidateReadsLocalDraft`、
   `TestWorkerWorkflowPatchApplyWritesLocalDraft`（RED: 404／未落到 local；GREEN: 422
   校验路径与 local r1→r2，且控制面文件字节不变）。
2. **G-WK**：`DeletePublishedWorkflow` 曾只校验请求节点是点名版本的发布者，旧版发布者可
   删掉别人接手的最新版。已增加与 `latestVersionLocked` 的一致校验；测试
   `TestWorkflowRelayDeleteRejectsStaleLatestVersion`（RED: 200 且 `:v2` 被删；GREEN: 403
   且 `:v2` 保留）。
3. **G-WK**：`CreateDraft` 曾无条件把 `NextSeq` 置 1，墓碑后以同 id 重建草稿会回到 `:v1`。
   已改为仅 `< 1` 时初始化；测试 `TestCreateDraftAfterTombstoneKeepsVersionNumberAdvancing`
   （RED: 重建后发布得 `:v1`；GREEN: 得 `:v2`）。
4. **P3**：未发现偏差。

### 未覆盖项

- P4（worker 网页本地草稿管理 UI、控制面到 worker 的后台增量复制、worker 间协作、
  账户级隔离）按计划非目标。
- `server/internal/kanban/activity_route_reply.go` 的 `resolveRouteWorkflowVersion` 在同时
  给出 `workflow_id` 与不存在的 `version_id` 时会静默回落到最新版本，与 P3 的 specified
  失败语义不一致；该文件自规划提交以来未被本分支修改，不属于 G-WJ/WK/WL，记录备查。
- 未 push、未部署、未重启；线上与多节点行为未验证。

### 2026-12-10 补充验收证据（由用户确认后补齐）

**三处修复测试重跑（main 合并态）：**

- `TestCreateDraftAfterTombstoneKeepsVersionNumberAdvancing`（kanban）：PASS。
- `TestWorkflowRelayDeleteRejectsStaleLatestVersion`（api）：PASS。
- `TestWorkerWorkflowPatchValidateReadsLocalDraft`（api）：PASS。
- `TestWorkerWorkflowPatchApplyWritesLocalDraft`（api）：PASS。

**合并态验收：**

- `go test ./server/internal/kanban/... ./server/internal/api/...`：`api` 与 `api/usecase`
  通过；`kanban` 整包单次运行时
  `TestRouterShadowDoesNotMutateAndSnapshotsBriefBeforeDispatch` 失败，单跑该用例 PASS——
  属已知合跑抖动，非本计划缺陷。
- `go run ./scripts/check-upstream`：已提交态 `1f72ca19` 上 569 组 / 3552 delta 全绿；
  当前工作区唯一红点为 `G-XY third_party/go-webview2/`，来自另一会话未提交的
  `third_party/go-webview2`（已 staged、未 commit），非本计划。

**合并与索引：**

- 合并提交 `1f72ca19`（`Merge task worktree 'task-182' into 'main'`，父提交
  `bca507fb` + `656fa911`）。
- `docs/plans/README.md` 同时含「Router 自主任务管理」与「Worker 本地工作流创作 + 主控持久化」
  两条 Active 条目，无冲突标记。