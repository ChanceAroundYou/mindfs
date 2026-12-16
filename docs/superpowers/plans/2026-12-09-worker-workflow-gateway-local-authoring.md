# Worker 工作流创作网关接线（本机草稿可直接建、跑、提升）

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> Scope IDs: G-WZ（claimed 2026-12-08T18:12Z）

> 续 [2026-12-07-worker-local-workflow-authoring.md](2026-12-07-worker-local-workflow-authoring.md)（G-WJ / G-WK / G-WL）。
> 那份计划把存储层与 relay 发布做完了，但 worker 上的 CLI 网关仍把 authoring 请求转发给主控，
> 导致「在 worker 自己的项目里建 workflow」实际走不通。本计划只补网关接线。

## 背景

用户在 pc-wsl（worker）上要求：允许 worker 在自己的项目里创建可直接运行的 workflow，
关联到 task 并启动。拍板形态：

- **本地草稿直接跑**：草稿落在 worker 的 `workflows.local.json`，执行用 `<id>:draft-rN`。
- **可提升为项目版本**：同一草稿经 relay 发布到主控；首次项目发布是 L2，无需审批。
- **入口只做 agent / CLI**：不改前端。

存储层（P1/P2/P3）已经支持这些能力，实际阻塞在 CLI 网关的三处判定：

1. `handleLocalAgentWorkflows` 的 `isLocal` 只在 controller 为真，worker 自指请求被转发到主控，
   被控制面前缀门挡成 403/404。
2. 发布动作推导（`resolveWorkflowPublishAction`）在 worker 上读的是控制面库，而不是
   `workflows.local.json`，本地草稿查不到。
3. worker 本地工作流路径白名单只放了 `meta` / `publish`，`snapshot` / `patch/*` 被挡。

## 改动

### 1. 网关本地回放（`server/internal/api/http_local_agent_workflows.go`）

- `isLocal` 改为 `localAgentIsLocalTarget(...) && (controller || worker)`：worker 自指请求在
  进程内回放，edge 仍转发（edge 没有数据面工作流库）。
- create 时 `defaultWorkflowCreateRoot` 用调用方身份的项目补齐 `root_id`（仅 worker）。
  省略 `root_id` 的草稿若没有项目归属，发布会被判成 global 并进 L3 审批；worker 草稿必须
  默认项目作用域。无项目上下文的操作者保持原样。
- `loadWorkflowDraft` / `workflowHasPublishedVersions` 在本地分支改用
  `workflowAuthoringStore()` / `workflowPublishedStores()`，worker 上分别读
  `workflows.local.json` 与 mirror/控制缓存。

### 2. 存储选择器（`server/internal/api/http_workflows_worker.go`）

- `workflowAuthoringStore`：worker 用 `LocalWorkflows`，其余用控制面 `Workflows`。
- `workflowWriteStore`：CRUD 写入口统一走 authoring store。
- `workflowDraftReadStores`：worker 读顺序为 local → control → mirror。
- `workflowPublishedStores`：worker 为 mirror → control。

### 3. 草稿快照读本地（`server/internal/api/http_workflow_agent.go`）

`handleWorkflowDraftSnapshot` 按 `workflowDraftReadStores()` 顺序查找；只有
`ErrDraftNotFound` 继续试下一个库，其它读错误直接 500，不伪装成「不存在」。

### 4. worker 路径白名单（`server/internal/api/http_nodes.go`）

`isWorkerLocalWorkflowPath` 在 `meta` / `publish` 之外放行 `snapshot`、`patch/validate`、
`patch/apply` —— 它们读写的是同一个 `workflows.local.json`，属于本地草稿的 authoring 面；
其它控制面路径仍 403。

## 使用方式（pc-wsl 上）

```bash
# 建本地草稿（--root 可省略，网关按调用方项目补齐）
mindfs workflow create <id> --root wind-diff-world-model --file graph.json

# 直接以草稿版本启动任务
mindfs task create --node pc-wsl --root wind-diff-world-model \
  --workflow specified --workflow-version-id <id>:draft-r1 '<prompt>'

# 需要共享时提升为项目版本（首次 L2，无需审批）
mindfs workflow publish <id> --scope project
```

## 测试

`server/internal/api/http_local_agent_workflows_worker_test.go` 使用 worker 网关夹具
（`AgentRouter` 故意置 nil，任何转发都会 503，200 即证明本地回放）：

| 测试 | 钉住什么 |
|---|---|
| `TestWorkerGatewayCreatesDraftLocally` | create 落 `workflows.local.json`，控制面库不被写 |
| `TestWorkerGatewayDefaultsDraftRootToCallerProject` | 省略 `root_id` 时按调用方项目补齐 |
| `TestWorkerGatewayPublishesLocalDraftAsProjectScope` | 项目草稿经 relay 发布且带 root，无需审批 |
| `TestWorkerGatewayGlobalDraftStillRequiresApproval` | 无项目归属的草稿仍是 global，停在 501 审批门，不触 relay |
| `TestWorkerGatewaySnapshotReadsLocalDraft` | snapshot 优先读本地草稿 |

## 验证

```bash
go test ./server/internal/api/ -run 'TestWorkerGateway' -count=1
go test ./server/internal/api/ -count=1
go test ./server/internal/kanban/ -count=1
make check-upstream
```

## 边界

不 push、不部署、不重启任何服务。分发到 pc-wsl 需要用户另行批准。