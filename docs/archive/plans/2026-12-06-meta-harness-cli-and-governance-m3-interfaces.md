# Milestone M3（Task/Workflow/Schedule CLI 与三层治理）锁定接口契约

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> 所属计划：[2026-12-06-meta-harness-cli-and-governance.md](2026-12-06-meta-harness-cli-and-governance.md)（Milestone 3 / KT-3，Task 9–12）  
> 设计规范：[2026-12-06-meta-harness-cli-and-governance-design.md](../specs/2026-12-06-meta-harness-cli-and-governance-design.md)（§5.4 / §5.6）  
> **Scope ID**：`G-WQ`（已通过 `scope-id claim` 在 `docs/upstream-customizations.yaml` 与计划头部占位，所有 M3 提交必须以 `Scope: G-WQ` 结尾）  
> **状态**：接口已锁定（`exec_core` 与 `exec_surface` 必须严格遵守，禁止擅自改签；M3 无 TypeScript / Web 变更）

---

## 0. 全局工程约束（M3 实施必守）

1. **禁止 push、禁止部署、绝不执行 `sudo systemctl restart mindfs`**。
2. **严格 TDD**：每个行为改动先写失败测试并观察到 FAIL，再最小实现至 PASS，最后用 Conventional Commits（中文描述）+ `Scope: G-WQ` 提交。
3. **500 行文件硬线（`TestAllGoFilesStayBelowTheHardLine`）**：
   - 所有新增与修改的 `.go` 文件（含测试）**必须 ≤ 500 行**。
   - M3 涉及的存量逼近硬线文件与强制拆分策略：
     - `server/internal/kanban/router_service.go`（493 行）→ **禁止加长**；新增 `ApprovalCreator` 读取/设置放 `router_service_accessors.go`（21 行）。
     - `server/internal/kanban/router_coordinate_turn.go`（490 行）→ **禁止加长**；辅助函数放新兄弟文件 `router_event_worker_request.go`。
     - `server/internal/kanban/router_coordinate.go`（489 行）→ 仅在 `routerTriggerForEvent` 加 3 行分支，保持 ≤ 495 行。
     - `server/internal/kanban/router_event_brief.go`（484 行）→ 仅在 `routerEventBriefPayloadKeys` 增白名单键与 `routerEventRunStatus` 增 2 行分支，保持 ≤ 495 行。
     - `server/internal/kanban/router_types.go`（465 行）→ 仅增 `RouterTriggerWorkerRequest`、`RouterActionCreateApproval` 与 `RouterAction` 的 3 个审批字段（保持 ≤ 485 行）。
     - `server/internal/api/http_local.go`（402 行）→ 在 `/local/api/agent` 路由组仅增 `tasks` / `workflows` / `schedules` 注册（≤ 12 行）。
     - `server/internal/api/http_local_agent.go`（214 行）→ 治理拦截与三域网关 handler 按域落独立兄弟文件：`http_local_agent_policy.go`、`http_local_agent_tasks.go`、`http_local_agent_workflows.go`、`http_local_agent_schedules.go`。
     - `cli/cmd/agent_cli.go`（422 行）与 `cli/cmd/agent_cli_core.go`（439 行）→ `agent_cli.go` 仅增 `confirm`/`reason` 全局字段与请求头/查询透传；`agent_cli_core.go` 仅注册 `"task"` / `"workflow"` / `"schedule"` 路由与 3 行 usage；各域子命令全部落新文件 `agent_cli_task.go` / `agent_cli_workflow.go` / `agent_cli_schedule.go`。
   - **基线已知存量项**：`main`（`71225faf` / `G-WL`）已将 `server/app/workspace.go` 写至 506 行（导致 `TestAllGoFilesStayBelowTheHardLine` 在 `main` 上已红）。M3 不修改 `server/app/workspace.go`，但 M3 触碰的所有文件必须严守 ≤ 500 行。
4. **控制面 / 数据面路由不变量（`AGENTS.md` #5）**：
   - `/api/workflows/*` 位于 `nodeinfo.controlPlanePrefixes`：`/local/api/agent/workflows/*` 在 `controller` 进程内（或经 `AgentRouter.DoControlPlane`）执行，在 `edge` 走 `AgentRouter.DoControlPlane`（离线降级副本 / 冻结 409），在 `worker` 经 `AgentRouter.DoControlPlane` 转发主控（绝不破坏 worker 对外 `/api/*` 403 边界）。
   - `/api/tasks/*` 与 `/api/scheduled-agent-tasks/*` 是节点数据面：无 `--node` 或 `--node` 为本机时进程内分发；指定远端 `--node` 时走 `AgentRouter.DoNode`。
   - `POST /local/api/agent/tasks/{id}/escalate` 仅限本机任务（`--node` 指向远端或其他任务 ID 一律拒绝）。
5. **Router 工具边界（用户裁定 3A）**：
   - M3 **严禁**给 Router 新增 `patch_run_graph` / `pause_task` / `spawn_task` 执行工具；仅新增 `router_create_approval` 工具（`RouterActionCreateApproval`），且校验禁止跨任务 ID。
6. **Review Focus #4（必测必守）**：
   - `RoleHeadless`（非 TTY 省略 `--caller-token`）与 `RoleSchedule` 触及任何 L3 操作一律 `DecisionFailClosed`（HTTP `403` + `action_status: "fail_closed"` + CLI 退出码 `13`），绝不降权或放行。
7. **无 TypeScript / Web 变更**：M3（Task 9–12）不涉及 `web/` 任何 TypeScript 类型、组件或测试改动。

---

## 1. 涉及文件的完整路径清单

### `exec_core`（`claude/sonnet` — Task 9、Task 10）

| 路径 | 动作 | 所属任务 | 职责 |
|---|---|---|---|
| `server/internal/agentgw/policy.go` | Create | Task 9 | `DecisionKind`、`ActionKind`、`PolicyInput`、`PolicyDecision`、`EvaluatePolicy`（逐项实现 §5.6 治理矩阵） |
| `server/internal/agentgw/policy_test.go` | Create | Task 9 | `TestPolicyMatrixDailyAgent`、`TestPolicyMatrixWorker3Tier`、`TestPolicyHeadlessAndScheduleFailClosedOnL3` |
| `server/internal/kanban/workflow_publish.go` | Modify | Task 9 | 新增 `(*WorkflowStore).HasPublishedVersions(ctx, workflowID)`；更新 `workflowPublishNeedsApproval` 改用 `HasPublishedVersions`（保留 `WorkflowExists` 向后兼容） |
| `server/internal/kanban/workflow_publish_test.go` | Create | Task 9 | `TestWorkflowPublishNeedsApprovalAllowsFirstPublishOfProjectDraft`（未发布项目草稿免批、已发 v1 再发需批、global 恒需批） |
| `server/internal/kanban/router_tools_approval.go` | Create | Task 10 | `ErrApprovalStoreNotReady`、`TaskApprovalRequest`、`ApprovalCreator` 端口、`router_create_approval` 工具定义与 `validateCreateApprovalAction` |
| `server/internal/kanban/router_event_worker_request.go` | Create | Task 10 | `WorkerRequestPayload`、`RouterEventWorkerRequestInstanceKey`、`AppendWorkerRequestEvent`、`AppendWorkerAuditActivity`、`BuildEventSituationBrief` 辅助与 `applyRouteCreateApproval` |
| `server/internal/kanban/router_event_types.go` | Modify | Task 10 | 新增 `RouterEventWorkerRequest = "worker_request"`；注册至 `knownRouterEventKind` 与 `RouterEventInstanceKey` |
| `server/internal/kanban/router_types.go` | Modify | Task 10 | 新增 `RouterTriggerWorkerRequest`、`RouterActionCreateApproval`；`RouterAction` 增 `ApprovalAction` / `ApprovalTarget` / `ApprovalPayload` |
| `server/internal/kanban/service_turn_settled.go` | Modify | Task 10 | `routerEventAllowsEmptyRun`、`routerTurnAllowsNoUserActivity`、`routeActionAllowedWithoutUserActivity`、`eventTurnBudgetSkip` 支持 `RouterEventWorkerRequest` 与 `RouterActionCreateApproval` |
| `server/internal/kanban/router_coordinate.go` | Modify | Task 10 | `routerTriggerForEvent` 映射 `RouterEventWorkerRequest` → `RouterTriggerWorkerRequest` |
| `server/internal/kanban/router_coordinate_evidence.go` | Modify | Task 10 | `validateRuntimeEventActions` 放行 `RouterActionCreateApproval`，并对 `RouterTriggerWorkerRequest` 放行既有可控动作（`deliver_to_active_run`、`save_workflow`、`skip_node`、`set_node_model`） |
| `server/internal/kanban/router_event_brief.go` | Modify | Task 10 | `routerEventBriefPayloadKeys` 增 `worker_session_key`、`requested_action`、`target`、`params`；`routerEventRunStatus` 增 `worker_request` |
| `server/internal/kanban/router_event_turn_evidence.go` | Modify | Task 10 | `attachRouterEventEvidence` 处理 `RouterEventWorkerRequest`（`RunID == ""` 不写 `run missing`；有 `RunID` 附节点证据） |
| `server/internal/kanban/router_tools.go` | Modify | Task 10 | `validateRouterActions` 增加 `case RouterActionCreateApproval` 校验 |
| `server/internal/kanban/router_tools_specs.go` | Modify | Task 10 | `e.tools()` 注册 `e.createApprovalTool()` |
| `server/internal/kanban/team_role.go` | Modify | Task 10 | `TeamCapabilityForRouterAction` 将 `RouterActionCreateApproval` 归入 Leader 权限（`TeamCapRunAdvancement`） |
| `server/internal/kanban/service.go` | Modify | Task 10 | `Service` 增 `approvalCreator ApprovalCreator` 字段并透传至 `ActivityServiceForRoot` |
| `server/internal/kanban/router_service_accessors.go` | Modify | Task 10 | `(*Service).SetApprovalCreator` / `(*Service).ApprovalCreator()` |
| `server/internal/kanban/activity_service_ports.go` | Modify | Task 10 | `ActivityService` 增 `approvalCreator ApprovalCreator` 字段 |
| `server/internal/kanban/activity_route_apply.go` | Modify | Task 10 | `applyRouteAction` 增加 `case RouterActionCreateApproval` 分发 |
| `server/internal/kanban/router_prompt.md` | Modify | Task 10 | 增 `router_create_approval` 工具说明与 `worker_request` 处理规则（≤ 8 行） |
| `server/internal/kanban/router_worker_request_test.go` | Create | Task 10 | `TestWorkerRequestEventSupportsDirectTaskWithoutRunID`、`TestRouterCreateApprovalToolAppliesAndCallsPort` 等单测 |
| `server/internal/api/http.go` | Modify | Task 9/10 | `HTTPHandler` 增 `ApprovalCreator kanban.ApprovalCreator`（M3 测试注 fake；M4 Task 13 接 SQLite `ApprovalStore`） |
| `server/internal/api/http_local.go` | Modify | Task 9/10 | `/local/api/agent` 下注册 `/tasks`、`/tasks/*`、`/workflows`、`/workflows/*`、`/schedules`、`/schedules/*` |
| `server/internal/api/http_local_agent_policy.go` | Create | Task 9/10 | 网关统一治理入口 `enforceLocalAgentPolicy`、提取 `confirm`/`reason`、L3 落卡或 `501 approval_store_not_ready`、Worker L2 活动流留痕写入 |
| `server/internal/api/http_local_agent_sessions.go` | Modify | Task 9 | 写操作（`DELETE /sessions/{key}`、`POST .../compact|fork|archive|repoint`）过 `enforceLocalAgentPolicy` |
| `server/internal/api/http_local_agent_tasks.go` | Create | Task 9/10 | `/local/api/agent/tasks/*` 全路由 + `POST /local/api/agent/tasks/{id}/escalate`（fire-and-yield + 非 `coordinate` 回退 L3） |
| `server/internal/api/http_local_agent_workflows.go` | Create | Task 9 | `/local/api/agent/workflows/*` 全路由（含 `publish` 作用域与 `HasPublishedVersions` 判定） |
| `server/internal/api/http_local_agent_schedules.go` | Create | Task 9 | `/local/api/agent/schedules/*` 全路由（映射到 `/api/scheduled-agent-tasks/*`） |
| `server/internal/api/http_local_agent_governance_test.go` | Create | Task 9/10 | 网关策略拦截、Worker 留痕审计、未发布工作流发布、`TestEscalateFallsBackToL3WhenRouterNotCoordinate` |

### `exec_surface`（`claude/haiku` — Task 11）

| 路径 | 动作 | 所属任务 | 职责 |
|---|---|---|---|
| `cli/cmd/agent_cli.go` | Modify | Task 11 | `agentCLIGlobals` 增 `confirm bool` / `reason string`；`agentCLIClient` 增 `confirm` / `reason` 并在非 GET 请求查询串自动附带 `confirm=1` / `reason=...` |
| `cli/cmd/agent_cli_core.go` | Modify | Task 11 | `consumeLeadingGlobalFlag` / `extractAgentCLIGlobals` 支持 `--confirm` / `--reason`；`splitAgentCLIVerb` 与 `agentCLIDispatch` 注册 `"task"` / `"workflow"` / `"schedule"` 并更新 `agentCLIUsage` |
| `cli/cmd/agent_cli_task.go` | Create | Task 11 | `mindfs task list\|get\|overview\|create\|message\|start\|pause\|resume\|complete\|cancel\|terminate\|delete\|activities\|decisions\|router-transcript\|escalate` |
| `cli/cmd/agent_cli_workflow.go` | Create | Task 11 | `mindfs workflow list\|get\|available\|create\|patch-validate\|patch-apply\|dry-run\|publish\|proposals`（含 `--file -` stdin JSON） |
| `cli/cmd/agent_cli_schedule.go` | Create | Task 11 | `mindfs schedule list\|create\|update\|delete\|run` |
| `cli/cmd/agent_cli_kanban_test.go` | Create | Task 11 | `TestCLITaskWarnConfirmAndEscalateExitCodes`、`TestCLIWorkflowPatchValidateDryRunAndPublish`、`TestCLIScheduleCRUDAndRun` 与既有 `<rootid> -task <n>` 回归测试 |
| `internal/agentskills/skills/mindfs-tasks.md` | Modify | Task 11 | 对齐精确 `mindfs task ...` 子命令、参数与退出码（保持 ≤ 120 行、零 `/api/` 硬编码） |
| `internal/agentskills/skills/mindfs-workflows.md` | Modify | Task 11 | 对齐精确 `mindfs workflow ...` 子命令、`--scope`、`--file -` 与退出码（保持 ≤ 120 行） |
| `internal/agentskills/skills/mindfs-ops.md` | Modify | Task 11 | 对齐精确 `mindfs schedule ...` 子命令与退出码（保持 ≤ 120 行） |

### `lead_review_fix`（`antigravity/gemini-4-neon` — Task 12）

| 路径 | 动作 | 所属任务 | 职责 |
|---|---|---|---|
| `server/internal/api/agent_gateway_m3_integration_test.go` | Create | Task 12 | `TestM3WorkerGovernanceEndToEnd`（覆盖 Worker 3 层全链路 + 日常 Agent 工作流首次/二次发布 + Headless/Schedule L3 fail-closed） |

---

## 2. 锁定 Go 签名（类型、字段、方法）

> M3 **无 TypeScript 签名变更**。

### 2.1 `server/internal/agentgw`（Task 9）

```go
// server/internal/agentgw/policy.go
package agentgw

type DecisionKind string

const (
	DecisionAllow           DecisionKind = "allow"
	DecisionWarnConfirm     DecisionKind = "warn_confirm"     // CLI exit 10
	DecisionEscalateRouter  DecisionKind = "escalate_router"  // CLI exit 11
	DecisionRequireApproval DecisionKind = "require_approval" // CLI exit 12
	DecisionFailClosed      DecisionKind = "fail_closed"      // CLI exit 13
)

type ActionKind string

const (
	// L0 只读 / 校验 / 试跑
	ActionRead ActionKind = "read"

	// L1 协作对话
	ActionSessionCreate ActionKind = "session.create"
	ActionSessionSend   ActionKind = "session.send"

	// L2 常规写
	ActionSessionFork        ActionKind = "session.fork"
	ActionSessionCompact     ActionKind = "session.compact"
	ActionSessionArchive     ActionKind = "session.archive"
	ActionSessionRepoint     ActionKind = "session.repoint"
	ActionTaskCreate         ActionKind = "task.create"
	ActionTaskMessage        ActionKind = "task.message"
	ActionTaskStart          ActionKind = "task.start"
	ActionTaskPause          ActionKind = "task.pause"
	ActionTaskResume         ActionKind = "task.resume"
	ActionTaskComplete       ActionKind = "task.complete"
	ActionTaskCancel         ActionKind = "task.cancel"
	ActionTaskReopen         ActionKind = "task.reopen"
	ActionWorkflowCreate     ActionKind = "workflow.create"
	ActionWorkflowPatchApply ActionKind = "workflow.patch_apply"
	ActionWorkflowPublish    ActionKind = "workflow.publish" // 项目级且尚无已发布版本
	ActionScheduleCreate     ActionKind = "schedule.create"
	ActionScheduleUpdate     ActionKind = "schedule.update"
	ActionScheduleRun        ActionKind = "schedule.run"

	// L2-W 任务调度变更（Worker 升级 Router）
	ActionTaskRetryNode     ActionKind = "task.retry_node"
	ActionTaskSkipNode      ActionKind = "task.skip_node"
	ActionTaskCancelNode    ActionKind = "task.cancel_node"
	ActionTaskPatchRunGraph ActionKind = "task.patch_run_graph"
	ActionTaskSpawn         ActionKind = "task.spawn"

	// L3 高危 / 共享 / 破坏性写
	ActionSessionDelete            ActionKind = "session.delete"
	ActionTaskDelete               ActionKind = "task.delete"
	ActionTaskTerminate            ActionKind = "task.terminate"
	ActionWorkflowPublishGlobal    ActionKind = "workflow.publish_global"
	ActionWorkflowPublishOverwrite ActionKind = "workflow.publish_overwrite"
	ActionWorkflowDelete           ActionKind = "workflow.delete"
	ActionScheduleDelete           ActionKind = "schedule.delete"
)

type PolicyInput struct {
	Caller           CallerIdentity
	Action           ActionKind
	TargetNode       string // 空表示本机（Caller.NodeName）
	TargetRootID     string
	TargetTaskID     string
	TargetSessionKey string
	TargetRunning    bool // 目标任务是否处于运行中（chat 取消运行中任务升 L3）
	Confirm          bool // 客户端显式 --confirm
	Reason           string
}

type PolicyDecision struct {
	Decision      DecisionKind `json:"decision"`
	ActionStatus  string       `json:"action_status,omitempty"` // "", "warn_confirm", "escalated", "pending_approval", "fail_closed"
	ExitCode      int          `json:"exit_code"`               // 0 / 10 / 11 / 12 / 13
	AuditRequired bool         `json:"audit_required,omitempty"`
	Code          string       `json:"code,omitempty"`
	Message       string       `json:"message,omitempty"`
}

func EvaluatePolicy(in PolicyInput) PolicyDecision
```

**`EvaluatePolicy` 锁定裁决矩阵（完全对齐 Spec §5.6）**：

| 角色 | L0 / L1 | 常规 L2 | L2-W（调度/图/暂停/取消/重开/派生） | L3（高危/全局/覆盖/删除/强停） |
|---|---|---|---|---|
| `RoleOperatorTTY` | `Allow` (0) | `Allow` (0) | `Allow` (0) | `Allow` (0) |
| `RoleChat` | `Allow` (0) | `Allow` (0)（`task.cancel` 若 `TargetRunning` 或跨节点 → 升 L3） | `Allow` (0)（其中 `task.terminate` 为 L3） | `RequireApproval` (12, `pending_approval`) |
| `RoleWorker` | `Allow` (0) | **本任务/本会话/项目草稿内**：缺 `Confirm` 或 `strings.TrimSpace(Reason)==""` → `WarnConfirm` (10, `warn_confirm`)；具备 `Confirm && Reason!=""` → `Allow` (0, **`AuditRequired: true`**)。**跨任务 / 跨节点 / `schedule.*`** → 升 L3 (`RequireApproval`, 12) | **本任务内**（`task.retry_node`, `task.skip_node`, `task.cancel_node`, `task.patch_run_graph`, `task.pause`, `task.cancel`, `task.reopen`, `task.spawn`, `task.create`）→ `EscalateRouter` (11, `escalated`)；跨任务 → `RequireApproval` (12) | `RequireApproval` (12, `pending_approval`) |
| `RoleSchedule` / `RoleHeadless` / 未知角色 | `Allow` (0) | `Allow` (0)（`task.cancel` 若 `TargetRunning` → 升 L3） | `FailClosed` (13, `fail_closed`) | `FailClosed` (13, `fail_closed`) *(Review Focus #4)* |

> 约束：对 `RoleWorker`，若 `in.TargetTaskID != "" && in.Caller.TaskID != "" && in.TargetTaskID != in.Caller.TaskID`，或非 L0/L1 写操作跨节点（`in.TargetNode != "" && in.Caller.NodeName != "" && in.TargetNode != in.Caller.NodeName`），无论原动作是否 L2/L2-W，一律升格为 L3 (`DecisionRequireApproval`)。

---

### 2.2 `server/internal/kanban`（Task 9 & Task 10）

```go
// server/internal/kanban/workflow_publish.go
// HasPublishedVersions 仅在存在至少一条不可变已发布 WorkflowVersion 时返回 true（忽略草稿）。
func (s *WorkflowStore) HasPublishedVersions(ctx context.Context, workflowID string) (bool, error)

// workflowPublishNeedsApproval 更新为：
//   req.Scope == WorkflowScopeGlobal → true
//   否则 → store.HasPublishedVersions(ctx, req.WorkflowID)
// 保留 WorkflowExists 不删，确保存量调用方与测试不变。
```

```go
// server/internal/kanban/router_event_types.go
const (
	RouterEventWorkerRequest RouterEventKind = "worker_request"
)

// server/internal/kanban/router_event_worker_request.go
type WorkerRequestPayload struct {
	WorkerSessionKey string         `json:"worker_session_key"`
	NodeRunID        string         `json:"node_run_id,omitempty"`
	RequestedAction  string         `json:"requested_action"`
	Target           map[string]any `json:"target,omitempty"`
	Params           map[string]any `json:"params,omitempty"`
	Reason           string         `json:"reason"`
}

func RouterEventWorkerRequestInstanceKey(requestID string) string // "wreq:" + strings.TrimSpace(requestID)

// AppendWorkerRequestEvent 校验载荷（≤ RouterEventMaxPayloadBytes=8192）、允许 RunID==""，
// 持久化 RouterEventWorkerRequest，并写入一条可见的 ActivityTypeSystemEvent 活动流条目。
// 若任务处于 coordinate 模式，立即唤醒对应 RouterService.ConsumeRouterEvents。
func (s *Service) AppendWorkerRequestEvent(
	ctx context.Context,
	rootID, taskID, runID, userActivityID string,
	payload WorkerRequestPayload,
) (RouterEvent, error)

// AppendWorkerAuditActivity 在 Worker L2 经 --confirm --reason 放行后，向任务活动流
// 写入一条可见审计行：`[Worker 自管操作] <action>: <reason>`（ActivityTypeSystemEvent）。
func (s *Service) AppendWorkerAuditActivity(
	ctx context.Context,
	rootID, taskID, sessionKey, action, reason string,
) (*TaskActivity, error)

// BuildEventSituationBrief 构造指定 RouterEvent 的 SituationBrief（供单测与 coordinate 共用）。
func BuildEventSituationBrief(ctx context.Context, store *TaskStore, event RouterEvent, cfg RouterConfig) (*SituationBrief, error)
```

```go
// server/internal/kanban/router_types.go
const (
	RouterTriggerWorkerRequest RouterTriggerKind = "worker_request"
	RouterActionCreateApproval RouterActionKind  = "create_approval"
)

// RouterAction 新增字段（omitempty 兼容存量决策 JSON）：
//   ApprovalAction  string         `json:"approval_action,omitempty"`
//   ApprovalTarget  map[string]any `json:"approval_target,omitempty"`
//   ApprovalPayload map[string]any `json:"approval_payload,omitempty"`
```

```go
// server/internal/kanban/router_tools_approval.go
var ErrApprovalStoreNotReady = errors.New("approval_store_not_ready")

// TaskApprovalRequest 是 Router（router_create_approval）与网关 L3 拦截共用的审批创建入参。
// M3 测试注入内存 fake；M4 Task 13 将由 SQLite ApprovalStore 适配实现，无需改签。
type TaskApprovalRequest struct {
	UserID        string         `json:"user_id,omitempty"`
	OriginNode    string         `json:"origin_node,omitempty"`
	OriginRootID  string         `json:"origin_root_id"`
	OriginTaskID  string         `json:"origin_task_id,omitempty"`
	OriginSession string         `json:"origin_session_key,omitempty"`
	CallerRole    string         `json:"caller_role,omitempty"`
	CallerAgent   string         `json:"caller_agent,omitempty"`
	TargetNode    string         `json:"target_node,omitempty"`
	TargetRootID  string         `json:"target_root_id,omitempty"`
	ActionKind    string         `json:"action_kind"`
	Summary       string         `json:"summary"`
	Reason        string         `json:"reason"`
	Payload       map[string]any `json:"payload,omitempty"`
	DecisionID    string         `json:"decision_id,omitempty"`
}

type ApprovalCreator interface {
	CreateTaskApproval(ctx context.Context, in TaskApprovalRequest) (approvalID string, err error)
}

// router_service_accessors.go
func (s *Service) SetApprovalCreator(creator ApprovalCreator)
func (s *Service) ApprovalCreator() ApprovalCreator
```

**`router_create_approval` 工具契约**：
- 工具名：`router_create_approval`（`Class: RouterToolWrite`）
- JSON 入参 Schema：
  - `action_kind` (`string`, required, minLength 1)：请求审批的动作类型（如 `task.patch_run_graph` / `task.spawn` / `task.pause` / `workflow.publish_global` / `task.delete`）
  - `summary` (`string`, required, minLength 1, max 500B)：面向用户的审批卡片一句话摘要
  - `reason` (`string`, required, minLength 1, max 1000B)：Router 评估理由
  - `target` (`object`, optional)：目标资源标识；**硬守卫**：若含 `task_id` 且非空且 `!= brief.Task.ID`，校验期直接拒绝（守住 Rule 8 禁跨任务边界）
  - `payload` (`object`, optional)：结构化执行参数
- `applyRouteCreateApproval`：调用 `s.approvalCreator.CreateTaskApproval(...)`；若 `s.approvalCreator == nil` 返回 `ErrApprovalStoreNotReady`；成功后向任务活动流追加一条可见说明（携带 `approval_id`、`summary`、`reason`）。

**Router 运行期事件整合清单（`exec_core` 必须全部打通）**：
1. `routerEventAllowsEmptyRun` 加入 `RouterEventWorkerRequest`（支持直连任务 `RunID == ""`）。
2. `routerTurnAllowsNoUserActivity` 加入 `string(RouterEventWorkerRequest)`；`routeActionAllowedWithoutUserActivity` 对 `RouterActionCreateApproval` 返回 `true`，且对 `string(RouterEventWorkerRequest)` 允许 `RouterActionDeliver` / `RouterActionSaveWorkflow` / `RouterActionSkipNode` / `RouterActionSetNodeModel` / `RouterActionRetryNode` / `RouterActionCancelNode` / `RouterActionCancelRun` / `RouterActionCancelTask`。
3. `eventTurnBudgetSkip` 加入 `case RouterEventWorkerRequest: return "", nil`（不挤占用户留言 3 回合预算）。
4. `routerTriggerForEvent` 映射 `RouterEventWorkerRequest` → `RouterTriggerWorkerRequest`（`triggerRef` 缺 `RunID` 时落 `ev.TaskID`）。
5. `validateRuntimeEventActions` 允许 `RouterActionCreateApproval`；当 `brief.Trigger.Kind == RouterTriggerWorkerRequest` 时额外放行 `RouterActionSaveWorkflow`、`RouterActionSkipNode`、`RouterActionSetNodeModel`、`RouterActionDeliver`（各自原有单动作/节点卡片校验照常生效）。
6. `TeamCapabilityForRouterAction` 将 `RouterActionCreateApproval` 归为 Leader 能力，防止 `AuthorizeRouterAction` 误放 Teammate。
7. `routerEventBriefPayloadKeys` 加入 `"worker_session_key"`, `"requested_action"`, `"target"`, `"params"`（`"node_run_id"` 与 `"reason"` 已在白名单中），避免正常 `worker_request` 被误标 `truncated: true`。

---

### 2.3 `server/internal/api`（Task 9 & Task 10）

```go
// server/internal/api/http.go — HTTPHandler 新增字段：
ApprovalCreator kanban.ApprovalCreator

// server/internal/api/http_local_agent_policy.go
type localAgentGovernanceMeta struct {
	Confirm bool
	Reason  string
}

// enforceLocalAgentPolicy 评估治理策略；允许则直接返回 (decision, true)；
// 被拦截（warn_confirm / escalate_router / require_approval / fail_closed）时已写好响应并返回 false。
func (h *HTTPHandler) enforceLocalAgentPolicy(
	w http.ResponseWriter,
	r *http.Request,
	in agentgw.PolicyInput,
	approvalSummary string,
	approvalPayload map[string]any,
) (agentgw.PolicyDecision, bool)

// writeWorkerAuditIfNeeded 当 decision.AuditRequired == true 时向 caller.TaskID 写审计活动行。
func (h *HTTPHandler) writeWorkerAuditIfNeeded(
	ctx context.Context,
	identity agentgw.CallerIdentity,
	decision agentgw.PolicyDecision,
	action agentgw.ActionKind,
	reason string,
)
```

---

### 2.4 `cli/cmd`（Task 11）

```go
// cli/cmd/agent_cli.go
// agentCLIGlobals 增字段：
//   confirm bool
//   reason  string
// agentCLIClient 增字段：
//   confirm bool
//   reason  string
// Do(...) 在 method != http.MethodGet 时，若 c.confirm 为 true 附 ?confirm=1，
// 若 c.reason != "" 附 ?reason=<escaped>（若 URL 未自带同名 query）。

// cli/cmd/agent_cli_task.go
func agentCLITask(args []string, client *agentCLIClient, stdout, stderr io.Writer) int

// cli/cmd/agent_cli_workflow.go
func agentCLIWorkflow(args []string, client *agentCLIClient, stdout, stderr io.Writer) int

// cli/cmd/agent_cli_schedule.go
func agentCLISchedule(args []string, client *agentCLIClient, stdout, stderr io.Writer) int
```

---

## 3. HTTP 路由与请求/响应 JSON 形状

所有新网关端点均挂在回环 `/local/api/agent` 下（复用 `localGuard` + `X-MindFS-Local-CLI-Token` + `X-MindFS-Caller-Token`，受 `relay.go:74` 封锁不对外暴露）。
所有写端点均接受查询串 `?confirm=1&reason=<utf8>`（及 JSON body 兜底字段 `confirm` / `reason`），向后端 `/api/*` 转发前剥离 `node` / `confirm` / `reason` 查询参数（保留 `escalate` / task move 的 body `reason`）。

### 3.1 任务域 `/local/api/agent/tasks/*`（数据面：本机进程内 / 远端 `AgentRouter.DoNode`）

| 网关路由 | 策略动作 | 映射下游 `/api/*` | 请求 / 响应形状 |
|---|---|---|---|
| `GET /local/api/agent/tasks` | `read` | `GET /api/tasks` | query: `root?`（本机缺省 `identity.RootID`）, `status?`, `limit?`, `task_number?` → `200 {"items":[TaskDetail...]}` |
| `GET /local/api/agent/tasks/overview` | `read` | `GET /api/tasks/overview` | query: `root?` → `200 { ...overview }` |
| `GET /local/api/agent/tasks/{id}` | `read` | 查 `GET /api/tasks?root=<root>` 并按 `id`（或 `#N`）匹配 | `200 TaskDetail`；未找到 `404 {"error":"task not found"}` |
| `POST /local/api/agent/tasks` | `task.create` | `POST /api/tasks` | req: `{"root_id"?,"input","name"?,"create_worktree"?,"start_immediately"?,"workflow_choice"?,"workflow_version_id"?}` → `200 TaskDetail` |
| `POST /local/api/agent/tasks/{id}/activities` | `task.message` | `POST /api/tasks/{id}/activities` | req: `{"root_id"?,"body","workflow_choice"?,"workflow_version_id"?,"agent"?}` → `200 {"user_activity":...,"agent_activity":...}` |
| `GET /local/api/agent/tasks/{id}/activities` | `read` | `GET /api/tasks/{id}/activities` | query: `root_id?` / `root?` → `200 {"activities":[...]}` |
| `POST /local/api/agent/tasks/{id}/{start\|pause\|resume\|complete\|cancel\|terminate\|reopen}` | 对应 `task.<verb>` | `POST /api/tasks/{id}/{verb}` | req: `{"root_id"?,"reason"?}` → `200 TaskDetail`（`cancel` 先查任务当前状态判定 `TargetRunning`） |
| `DELETE /local/api/agent/tasks/{id}` | `task.delete` (L3) | `DELETE /api/tasks/{id}?root_id=<root>` | query: `root_id?` / `root?` → `200 {"ok":true}` |
| `GET /local/api/agent/tasks/{id}/router-decisions` | `read` | `GET /api/tasks/{id}/router-decisions` | query: `root_id?`, `limit?`, `before?` → `200 {"decisions":[...]}` |
| `GET /local/api/agent/tasks/{id}/router-session/transcript` | `read` | `GET /api/tasks/{id}/router-session/transcript` | query: `root_id?` → `200 {...}` |
| `POST /local/api/agent/tasks/{id}/escalate` | 专用升级入口 | 本机 `kanban.Service.AppendWorkerRequestEvent` | 见下方详细契约 |

**`POST /local/api/agent/tasks/{id}/escalate` 详细契约**：
- 校验：
  - 禁止指定远端 `?node=`（非本机返回 `400 {"error":"escalate only supports local task node"}`）。
  - 若 `identity.Role == RoleWorker && identity.TaskID != "" && id != identity.TaskID` → 返回 `403 {"error":"worker cannot escalate another task","code":"cross_task_escalate_forbidden"}`。
  - 请求 JSON：
    ```json
    {
      "root_id": "mindfs",
      "action": "skip_node",
      "target": {"node_id": "verify"},
      "params": {},
      "reason": "upstream fixture unavailable"
    }
    ```
    （`action` 与 `reason` 必填，缺省 `root_id` 取 `identity.RootID`；`action` 别名兼容 `requested_action`。）
- 路由分叉：
  1. 读取本节点 `routerCfg := svc.RouterConfig().Normalized()`、`mode := routerCfg.ModeForRoot(rootID)`、`supMode := routerCfg.Supervision.Normalized().Mode`。
  2. 需要监管能力的动作集合：`retry_node`, `cancel_node`, `cancel_run`, `cancel_task`, `resume_run`, `retry_direct`。
  3. **可由 Router 消费**：`mode == kanban.RouterModeCoordinate` 且（动作不需监管 OR `supMode == kanban.RouterSupervisionOn`）→ 调 `svc.AppendWorkerRequestEvent(...)`，返回 **`202 Accepted`**：
     ```json
     {
       "action_status": "escalated",
       "event_id": "revt_...",
       "task_id": "task_...",
       "requested_action": "skip_node",
       "yield_required": true,
       "message": "escalated to task router; end this turn and yield control to the router"
     }
     ```
  4. **不可由 Router 消费（非 `coordinate` 或所需监管未开）**：不写孤儿 `RouterEvent`！确定 `fallbackReason`（`"router_not_coordinate"` 或 `"router_supervision_disabled"`），改走 L3 审批创建：
     - 若 `ApprovalCreator` 已配置 → 创建审批并返回 **`202 Accepted`**：
       ```json
       {
         "action_status": "pending_approval",
         "approval_id": "appr_...",
         "task_id": "task_...",
         "requested_action": "skip_node",
         "fallback_reason": "router_not_coordinate",
         "message": "router is not in coordinate mode; created L3 user approval instead"
       }
       ```
     - 若 `ApprovalCreator == nil`（M4 落库前生产兜底）→ 返回 **`501 Not Implemented`**：
       ```json
       {
         "error": "approval_store_not_ready",
         "code": "approval_store_not_ready",
         "action_status": "fail_closed",
         "fallback_reason": "router_not_coordinate",
         "message": "router is not in coordinate mode and approval store is not ready"
       }
       ```

### 3.2 工作流域 `/local/api/agent/workflows/*`（控制面：`DoControlPlane` / 控制器进程内）

| 网关路由 | 策略动作 | 映射下游 `/api/*` | 请求 / 响应形状 |
|---|---|---|---|
| `GET /local/api/agent/workflows` | `read` | `GET /api/workflows` | `200 {"items":[...]}` |
| `GET /local/api/agent/workflows/available` | `read` | `GET /api/workflows/available` | query: `user_input?` → `200 {"workflows":[...]}` |
| `GET /local/api/agent/workflows/{id}` 或 `/snapshot` | `read` | `GET /api/workflows/{id}/snapshot` | `200 {"draft":...,"limits":...}` |
| `GET /local/api/agent/workflows/{id}/publish-proposals` | `read` | `GET /api/workflows/{id}/publish-proposals` | `200 {"items":[...]}` |
| `POST /local/api/agent/workflows` | `workflow.create` | `POST /api/workflows` | req: `{"workflow_id","root_id"?,"author"?,"graph"}` → `200 {"draft":...}` |
| `POST /local/api/agent/workflows/{id}/patch/validate` | `read` | `POST /api/workflows/{id}/patch/validate` | req: `WorkflowPatch` → `200 {"valid":true,"diff":...}` |
| `POST /local/api/agent/workflows/{id}/patch/apply` | `workflow.patch_apply` | `POST /api/workflows/{id}/patch/apply` | req: `WorkflowPatch` → `200 {"draft":...,"diff":...}` |
| `POST /local/api/agent/workflows/dry-run` | `read` | `POST /api/workflows/dry-run` | req: `WorkflowDryRunInput` → `200 WorkflowDryRunResult` |
| `POST /local/api/agent/workflows/{id}/publish` | 动态判定：`workflow.publish` (L2) / `workflow.publish_global` (L3) / `workflow.publish_overwrite` (L3) | `POST /api/workflows/{id}/publish` | req: `{"confirmed_revision"?,"published_by"?,"scope"?: "project"\|"global"}` → `200 {"version":...}` 或 L3 `202 pending_approval` |
| `DELETE /local/api/agent/workflows/{id}` | `workflow.delete` (L3) | `DELETE /api/workflows/{id}` | `200 {"deleted":"<id>"}` 或 L3 拦截 |

**`POST /local/api/agent/workflows/{id}/publish` 判定规则**：
1. 读取目标草稿快照（本机控制面直读 `WorkflowStore`，否则 `DoControlPlane GET /api/workflows/{id}/snapshot`）；草稿不存在直接 `404`。
2. 补齐 `confirmed_revision`（若入参省略则取草稿当前 `revision`）；确定 `scope`（显式 `"global"` 或 `draft.Graph.RootID == ""` → `global`，否则 `project`）。
3. 查 `HasPublishedVersions`（本机控制面直调 `WorkflowStore.HasPublishedVersions`；否则 `DoControlPlane GET /api/workflows/published` 检查是否存在 `workflow_id == id`）。
4. 选定 `ActionKind`：
   - `scope == "global"` → `ActionWorkflowPublishGlobal`（L3）
   - `hasPublished == true` → `ActionWorkflowPublishOverwrite`（L3）
   - `scope == "project" && !hasPublished` → `ActionWorkflowPublish`（L2）
5. 经 `enforceLocalAgentPolicy` 放行后，再调下游 `POST /api/workflows/{id}/publish` 完成发布；若为 `RoleWorker` 且 `AuditRequired` 写任务审计行。

### 3.3 定时任务域 `/local/api/agent/schedules/*`（数据面：本机进程内 / 远端 `AgentRouter.DoNode`）

| 网关路由 | 策略动作 | 映射下游 `/api/*` | 请求 / 响应形状 |
|---|---|---|---|
| `GET /local/api/agent/schedules` | `read` | `GET /api/scheduled-agent-tasks` | query: `root?` → `200 {"tasks":[...]}` |
| `POST /local/api/agent/schedules` | `schedule.create` | `POST /api/scheduled-agent-tasks` | req: `scheduled.SaveInput`（本机缺省 `root_id` 补 `identity.RootID`）→ `200 {"task":...}` |
| `PUT /local/api/agent/schedules/{id}` | `schedule.update` | `PUT /api/scheduled-agent-tasks/{id}` | req: `scheduled.SaveInput` → `200 {"task":...}` |
| `DELETE /local/api/agent/schedules/{id}` | `schedule.delete` (L3) | `DELETE /api/scheduled-agent-tasks/{id}?root=<root>` | `200 {"ok":true}` 或 L3 拦截 |
| `POST /local/api/agent/schedules/{id}/run` | `schedule.run` | `POST /api/scheduled-agent-tasks/{id}/run?root=<root>` | `200 {"task":...}` |

---

## 4. 错误码与 CLI 退出码语义

| 场景 | HTTP 状态码 | JSON 载荷关键字段 | CLI 退出码 |
|---|---|---|---|
| 成功执行 | `200` / `201` / `202`（无拦截 `action_status`） | 业务 JSON | `0` |
| 参数缺失 / 非法标志 / 无效 JSON 文件 | — 或 `400` | `{"error":"..."}` | `2`（CLI 用法错误）/ `1`（远端 400） |
| 令牌过期 / 网络错误 / 下游 4xx/5xx | `401` / `404` / `409` / `502` / `503` | `{"error":"caller_token_expired"}` 等 | `1` |
| Worker L2 缺 `--confirm` 或 `--reason` | `409 Conflict` | `{"action_status":"warn_confirm","code":"worker_confirm_required","action_kind":"...","message":"...retry with --confirm --reason <why>..."}` | **`10`** |
| Worker L2-W 被策略拦下提示升级 / `task escalate` 成功落账 | `202 Accepted`（`escalate`）/ `409 Conflict`（直接调 L2-W 写路由） | `{"action_status":"escalated","event_id":"revt_...","yield_required":true,"message":"..."}`（拦截时带 `"code":"escalate_to_router_required"`） | **`11`** |
| L3 拦截建审批卡 / 非 `coordinate` escalate 回退建卡 | `202 Accepted` | `{"action_status":"pending_approval","approval_id":"appr_...","action_kind":"...","summary":"...","fallback_reason":"..."}` | **`12`** |
| Headless / Schedule 触及 L3 或 L2-W（fail-closed） | `403 Forbidden` | `{"action_status":"fail_closed","code":"headless_l3_denied","action_kind":"...","message":"..."}` | **`13`** |
| M3 生产期 `ApprovalCreator == nil` 触发 L3 | `501 Not Implemented` | `{"action_status":"fail_closed","code":"approval_store_not_ready","error":"approval_store_not_ready","message":"..."}` | **`13`** |

> 说明：`cli/cmd/agent_cli.go` 的 `gatewayActionStatusError` 与 `gatewayErrorFrom` 已完整映射 `warn_confirm→10`、`escalated→11`、`pending_approval→12`、`rejected|fail_closed|timeout→13`。CLI 在收到这些结构化治理响应时，非 JSON 模式下向 stderr/stdout 清晰打印提示（`warn_confirm` 打印重试指引、`escalated` 打印 `event_id` 与 fire-and-yield 停手提醒、`pending_approval` 打印 `approval_id`），JSON 模式下输出完整网关 JSON 并以对应退出码退出。

---

## 5. `exec_core` 与 `exec_surface` 逐任务拆分

### 5.1 `exec_core`（`claude/sonnet` — Task 9 & Task 10）

#### Task 9：治理策略引擎、Worker 留痕审计、未发布工作流规则与三域网关接线
- **输入**：本接口文档 §2.1、§2.2（`workflow_publish.go`）、§2.3、§3、§4；Spec §5.6；Plan Task 9。
- **涉及文件**：
  - Create: `server/internal/agentgw/policy.go`, `server/internal/agentgw/policy_test.go`, `server/internal/kanban/workflow_publish_test.go`, `server/internal/api/http_local_agent_policy.go`, `server/internal/api/http_local_agent_tasks.go`, `server/internal/api/http_local_agent_workflows.go`, `server/internal/api/http_local_agent_schedules.go`, `server/internal/api/http_local_agent_governance_test.go`
  - Modify: `server/internal/kanban/workflow_publish.go`, `server/internal/api/http.go`, `server/internal/api/http_local.go`, `server/internal/api/http_local_agent_sessions.go`
- **必测项（先 RED 后 GREEN）**：
  1. `TestPolicyMatrixDailyAgent`（含 `workflow.patch_apply` 与未发布项目 `workflow.publish` 放行；L3 全部 `DecisionRequireApproval`）
  2. `TestPolicyMatrixWorker3Tier`（本任务 L2 无确认 `DecisionWarnConfirm`、带确认+理由 `DecisionAllow` + `AuditRequired: true`；L2-W `DecisionEscalateRouter`；L3 / 跨任务 `DecisionRequireApproval`）
  3. `TestPolicyHeadlessAndScheduleFailClosedOnL3` *(Review Focus #4)*
  4. `TestWorkflowPublishNeedsApprovalAllowsFirstPublishOfProjectDraft`
  5. 网关层单测：Worker L2 确认后在 `/api/tasks/{id}/activities` 留下 `[Worker 自管操作]` 行；未发布项目草稿 `POST /local/api/agent/workflows/{id}/publish` 成功、二次发布被 L3 拦截；`DELETE /local/api/agent/sessions/{key}` 在 `headless` 下 403 `fail_closed`。
- **验收命令**：
  ```bash
  go test -v ./server/internal/agentgw -run 'TestPolicy'
  go test -v ./server/internal/kanban -run 'TestWorkflowPublishNeedsApprovalAllowsFirstPublish|TestApplySaveWorkflow|TestCommitWorkflowPublish'
  go test -v ./server/internal/api -run 'TestLocalAgent(Gateway|Session|Governance|Workflow|Task|Schedule)'
  ```
- **提交**：`feat(governance): 实现两层/三层策略引擎、Worker 留痕审计与未发布项目工作流判据` + `Scope: G-WQ`。

#### Task 10：`RouterEventWorkerRequest`、Fire-and-Yield `escalate`、非 `coordinate` 回退与 `router_create_approval` 工具
- **输入**：本接口文档 §2.2（`router_*`）、§3.1（`escalate`）、§4；Spec §5.6；Plan Task 10。
- **涉及文件**：
  - Create: `server/internal/kanban/router_tools_approval.go`, `server/internal/kanban/router_event_worker_request.go`, `server/internal/kanban/router_worker_request_test.go`
  - Modify: `server/internal/kanban/router_event_types.go`, `server/internal/kanban/router_types.go`, `server/internal/kanban/service_turn_settled.go`, `server/internal/kanban/router_coordinate.go`, `server/internal/kanban/router_coordinate_evidence.go`, `server/internal/kanban/router_event_brief.go`, `server/internal/kanban/router_event_turn_evidence.go`, `server/internal/kanban/router_tools.go`, `server/internal/kanban/router_tools_specs.go`, `server/internal/kanban/team_role.go`, `server/internal/kanban/service.go`, `server/internal/kanban/router_service_accessors.go`, `server/internal/kanban/activity_service_ports.go`, `server/internal/kanban/activity_route_apply.go`, `server/internal/kanban/router_prompt.md`, `server/internal/api/http_local_agent_tasks.go`, `server/internal/api/http_local_agent_governance_test.go`
- **必测项（先 RED 后 GREEN）**：
  1. `TestWorkerRequestEventSupportsDirectTaskWithoutRunID`（`RunID == ""` 入账成功、>8192B 拒绝、`BuildEventSituationBrief` 完整渲染且非 `truncated`）
  2. `TestRouterCreateApprovalToolAppliesAndCallsPort`（Router 消费 `worker_request` 调 `router_create_approval` + 可选 `router_say` 写入 `ApprovalCreator`；跨任务 `target.task_id` 被拒绝；`ApprovalCreator == nil` 显式返回 `ErrApprovalStoreNotReady`）
  3. `TestEscalateFallsBackToL3WhenRouterNotCoordinate`（`router.mode == "off"` 不写孤儿 `RouterEvent`，返回 `action_status: "pending_approval"` + `fallback_reason: "router_not_coordinate"`；以及 `router.mode == "coordinate"` 但 `supervision == "off"` 时监管动作同样回退）
- **验收命令**：
  ```bash
  go test -v ./server/internal/kanban -run 'TestWorkerRequest|TestRouterCreateApproval|TestRouterEvent|TestRouterTool|TestTeamAuthorizeRouterAction'
  go test -v ./server/internal/api -run 'TestEscalate'
  ```
- **提交**：`feat(router): 新增 worker_request 持久事件、fire-and-yield 升级与 router_create_approval 工具` + `Scope: G-WQ`。

---

### 5.2 `exec_surface`（`claude/haiku` — Task 11）

#### Task 11：`mindfs task`、`mindfs workflow`、`mindfs schedule` CLI 子命令与内置 Skill 同步
- **输入**：`exec_core` 已提交的 `/local/api/agent/{tasks,workflows,schedules}/*` 网关路由与本接口文档 §2.4、§3、§4；Plan Task 11。
- **涉及文件**：
  - Create: `cli/cmd/agent_cli_task.go`, `cli/cmd/agent_cli_workflow.go`, `cli/cmd/agent_cli_schedule.go`, `cli/cmd/agent_cli_kanban_test.go`
  - Modify: `cli/cmd/agent_cli.go`, `cli/cmd/agent_cli_core.go`, `internal/agentskills/skills/mindfs-tasks.md`, `internal/agentskills/skills/mindfs-workflows.md`, `internal/agentskills/skills/mindfs-ops.md`
- **命令树细则**：
  - `mindfs task list|get <id>|overview|create <input> [--name ...] [--worktree]|message <id> <body...>|start|pause|resume|complete|cancel|terminate|delete <id>|activities <id>|decisions <id>|router-transcript <id>|escalate <id> --action <act> --reason <why> [--target <json>] [--params <json>]`
  - `mindfs workflow list|get <id>|available [--input ...]|create <id> --file <path|->|patch-validate <id> --file <path|->|patch-apply <id> --file <path|->|dry-run --file <path|->|publish <id> [--scope project|global] [--revision <rev>]|proposals <id>`
  - `mindfs schedule list|create --name ... --cron ... --agent ... --prompt ... [--model ...] [--enabled]|update <id> ...|delete <id>|run <id>`
  - **兼容性硬约束**：`mindfs <rootid> -task <n>` 存量路径完全不受影响（`splitAgentCLIVerb` 仅匹配子命令动词 `"task"`，绝不劫持 `-task` 标志）。
  - **Skill 约束**：更新 `mindfs-tasks.md` / `mindfs-workflows.md` / `mindfs-ops.md`，每个 ≤ 120 行、零硬编码 `127.0.0.1` 或 `/api/`。
- **必测项（先 RED 后 GREEN）**：
  1. `TestCLITaskWarnConfirmAndEscalateExitCodes`（无 `--confirm` 退 10；带 `--confirm --reason "sync"` 退 0；`task escalate` 退 11 并打印 fire-and-yield 提醒）
  2. `TestCLIWorkflowPatchValidateDryRunAndPublish`（`--file` / `--file -` stdin、`--scope project|global`、L3 返回退 12）
  3. `TestCLIScheduleCRUDAndRun`（`list/create/update/delete/run` JSON 输出与 `--node` 路由）
  4. 存量 `<rootid> -task <n>` 仍 `handled == false`（不破坏旧 CLI）
- **验收命令**：
  ```bash
  go test -v ./cli/cmd -run 'TestCLI|TestCoreSubcommands'
  go test -v ./internal/agentskills/...
  ```
- **提交**：`feat(cli): 新增 task/workflow/schedule CLI 子命令并同步内置 Skill` + `Scope: G-WQ`。

---

### 5.3 `lead_review_fix`（`antigravity/gemini-4-neon` — Task 12）

- **输入**：`exec_core`（Task 9–10）与 `exec_surface`（Task 11）全部提交；Plan Review Focus #4 与 Task 12。
- **涉及文件**：Create `server/internal/api/agent_gateway_m3_integration_test.go`。
- **核心覆盖**：`TestM3WorkerGovernanceEndToEnd`（Worker 3 层全链路 + 日常 Agent 工作流首次/二次发布 + Headless/Schedule L3 fail-closed + 全部修改文件 ≤ 500 行核查）。
- **验收命令**：
  ```bash
  go test ./server/internal/agentgw/... ./server/internal/kanban/... ./server/internal/api/... ./cli/cmd/... ./internal/agentskills/...
  ```

---

## 6. 第 2 步基线测试记录（2026-12-07，`task-161` rebase 至 `main` `4a8a1212` 后）

执行命令：
```bash
go test ./server/internal/agentgw/... ./server/internal/kanban/... ./server/internal/api ./cli/cmd/... ./internal/agentskills/...
go test -count=1 ./internal/agentskills/...
go test -v ./server/internal/api -run 'TestSessionMessageRejectsTaskSessionFromAgent|TestAllGoFilesStayBelowTheHardLine'
```

真实结果：
- `mindfs/server/internal/agentgw`：**PASS**（`0.020s`）
- `mindfs/server/internal/kanban`：**PASS**（`364.925s`）
- `mindfs/cli/cmd`：**PASS**（`1.686s`）
- `mindfs/internal/agentskills`：**PASS**（`0.008s`，`-count=1`）
- `mindfs/server/internal/api`（`61.194s`）：除以下两项基线问题外全过：
  1. **存量 `main` 越线（非 M3 引入）**：`TestAllGoFilesStayBelowTheHardLine` FAIL — `server/app/workspace.go: 506 lines > 500`（源自 `main` 提交 `71225faf` / `70f46b1d` `G-WL`）。
  2. **M2 测试并发清理抖动**：`TestSessionMessageRejectsTaskSessionFromAgent` 在全包并发跑时出现一次 `TempDir RemoveAll cleanup: unlinkat .../.mindfs/sessions: directory not empty`（单跑稳定 PASS `0.03s`），`lead_review_fix` 可按需顺手收口。