# Milestone M4（统一审批账本与聊天流确认卡）锁定接口契约

> **ARCHIVED — 历史执行记录**：本文保留在 `docs/superpowers/` 作为执行/设计证据，不再作为当前指令或状态来源。当前计划索引见 [docs/plans/README.md](../../plans/README.md)；未单独登记的旧记录已移至 [docs/archive/README.md](../../archive/README.md)。

> 所属计划：[2026-12-06-meta-harness-cli-and-governance.md](2026-12-06-meta-harness-cli-and-governance.md)（Milestone 4 / KT-4，Task 13–16）
> 设计规范：[2026-12-06-meta-harness-cli-and-governance-design.md](../specs/2026-12-06-meta-harness-cli-and-governance-design.md)（§5.7，退出码沿用 §5.4）
> **Scope ID**：`G-WU`（已通过 `scope-id claim` 在 `docs/upstream-customizations.yaml` 与计划头部占位，所有 M4 提交必须以 `Scope: G-WU` 结尾）
> **状态**：接口已锁定。`exec_core` / `exec_surface` 必须遵守本文件的签名、路由、JSON 形状与错误码；实现细节（SQLite 索引、清理周期、migration 序号、REST vs RPC 形态）按设计 §7 由实施者自定，但不得改变本文列出的对外字段名与状态机。

---

## 0. 全局工程约束（M4 实施必守）

1. **禁止 push、禁止部署、绝不执行 `sudo systemctl restart mindfs`**。
2. **严格 TDD**：每个行为改动先写失败测试并观察到 FAIL，再最小实现至 PASS；Conventional Commits（中文描述）+ 末行 `Scope: G-WU`。
3. **500 行文件硬线**：所有新增/修改的 `.go` 文件（含测试）≤ 500 行。M4 触碰的既有文件长度与对策：

   | 文件 | 现有行数 | 对策 |
   |---|---|---|
   | `server/app/workspace.go` | **506（已超线，非本轮引入）** | **禁止再动**；装配放新文件 `server/app/approval_wiring.go` |
   | `server/app/server.go` | 402 | 只加一行调用 `wireApprovalLedger(...)`，不写装配逻辑 |
   | `server/internal/api/http_local.go` | 408 | 只加 2 行路由注册（`/approvals`、`/approvals/*`） |
   | `server/internal/api/http_routes.go` | 342 | 只加 3 行 `/api/approvals` 路由 |
   | `server/internal/api/http_local_agent.go` | 214 | 不改；网关 handler 落新文件 |
   | `server/internal/session/types_worktree.go` | 107 | 加 1 个字段 + 1 个 patch 字段 + payload 1 行 |
   | `cli/cmd/agent_cli.go` | 476 | 只加 1 行分发；子命令落新文件 |
   | `web/src/components/session/SessionViewerTimeline.tsx` | 219 | 只加 1 个渲染分支 |
   | `web/src/components/session/SessionCardTopBadges.tsx` | 133 | 只加 1 个徽标判断 |

4. **分层与依赖方向（`docs/agent/rules/backend/layering.md`）**：
   - `api/` 只解析参数 + 派发；审批落库/执行属于 `agentgw` 与 `kanban` 域。
   - `agentgw` **不得** import `kanban`，`kanban` **不得** import `agentgw`（现状两者互不依赖，保持）。因此 `kanban.ApprovalCreator`（已存在）与 `agentgw.ApprovalCreator` 是两个独立端口，由 `server/app/approval_wiring.go` 用**同一个** `*agentgw.ApprovalStore` 适配两者（`kanban.TaskApprovalRequest` → `agentgw.ApprovalRequest` 逐字段映射，`ErrApprovalStoreNotReady` 语义保持）。
5. **数据面 / 控制面（`AGENTS.md` #5）**：
   - 审批账本按账户存在**发起端**的 `MetaDir()`（`AGENTS.md` #4）。`/api/approvals*` **不是**控制面：**不**加入 `nodeinfo.controlPlanePrefixes`，worker 与 edge 都本地提供自己的账本；前端用 `appPath("/api/approvals", nodeId)` 按节点取。
   - 审批执行的目标写入走 `agentgw.Router.DoNode(target_node, …)`（数据面）或 `DoControlPlane(…, "/api/workflows/{id}/publish")`（工作流发布是控制面）。**禁止**在发起端直接改远端库文件。
6. **多账户不是安全边界**（`AGENTS.md` #4）：账本按 `user_id` 分行只为隔离数据，`/api/approvals*` 不加鉴权，与其余数据面端点一致；防绕过靠第 3 节工具面门禁，不靠身份。
7. **前端构建**：M4 触碰 `web/`，收尾须 `make build-web && make install`（安装不等于重启；本机重启仍只由用户执行）。

---

## 1. 涉及文件的完整路径清单

### `exec_core`（`claude/sonnet` — Task 13、Task 14）

```
server/internal/agentgw/approvals_store.go        (新) 表结构、CRUD、状态机、TTL 清理
server/internal/agentgw/approvals_exec.go         (新) CAS 校验 + 跨节点延迟执行器
server/internal/agentgw/approvals_types.go        (新) 导出类型与错误（避免 store 文件超线）
server/internal/agentgw/approvals_test.go         (新)
server/app/approval_wiring.go                     (新) 打开 per-account store，适配 kanban.ApprovalCreator + api handler
server/app/approval_wiring_test.go                (新)
server/internal/api/http_approvals.go             (新) /api/approvals 三个浏览器端点 + 工具面门禁
server/internal/api/http_approvals_test.go        (新)
server/internal/api/http_local_agent_approvals.go (新) /local/api/agent/approvals* 四个 CLI 端点
server/internal/api/http_local_agent_approvals_test.go (新)
server/internal/api/http_routes.go                (改) 注册 /api/approvals*
server/internal/api/http_local.go                 (改) 注册 /local/api/agent/approvals*
server/internal/api/http_local_agent.go           (改) 仅在 handleXXX 不变的前提下无改动；如需装配字段，加到 http.go 的 HTTPHandler
server/internal/api/http.go                       (改) 新增 `Approvals *agentgw.ApprovalStore` 字段（nil = 501）
server/internal/session/types_worktree.go         (改) SessionAuxFlags 增 ApprovalWaiting
server/internal/api/appcontext_notify.go          (改) approval 创建/终态的 WS 广播与只读提醒
server/app/server.go                              (改) 调用 wireApprovalLedger
```

### `exec_surface`（`claude/haiku` — Task 15）

```
web/src/components/session/ActionApprovalCard.tsx  (新)
web/src/services/approvals/approvalApi.ts          (新)
web/src/components/session/SessionViewerTimeline.tsx   (改) 渲染审批卡
web/src/components/session/SessionCardTopBadges.tsx    (改) 等待徽标
web/src/app/realtimeWsHandlers.ts / realtimeWsApprovalHandlers.ts (改/新) 订阅 approval.created/updated
web/src/i18n/locales/zh-CN-tasks.ts, en-US-tasks.ts    (改) 卡片文案键
web/tests/action-approval-card.test.mjs            (新)
cli/cmd/agent_cli_approval.go                      (新)
cli/cmd/agent_cli_approval_test.go                 (新)
cli/cmd/agent_cli.go                               (改) 分发 `approval` 域
internal/agentskills/skills/mindfs-ops.md          (改) approval 用法
```

### `lead_review_fix`（`antigravity/gemini-4-neon` — Task 16）

```
e2e/live/meta-harness-cli.spec.mjs                 (新，live 冒烟；需凭证，不在本地门禁内跑)
docs/upstream-customizations.yaml                  (改) G-WU 完整登记
docs/plans/README.md                               (改) 计划状态
docs/superpowers/plans/2026-12-06-meta-harness-cli-and-governance.md (改) M4 实施记录
```

---

## 2. 锁定 Go 签名（类型、字段、方法）

### 2.1 `server/internal/agentgw/approvals_types.go`

```go
package agentgw

// ApprovalStatus 是 action_approvals.status 的封闭取值。
// pending → approved → executed
// pending → rejected | cancelled | expired
// approved → failed（执行期 CAS 冲突或目标错误，终态，不回到 pending）
type ApprovalStatus string

const (
	ApprovalPending   ApprovalStatus = "pending"
	ApprovalApproved  ApprovalStatus = "approved"
	ApprovalExecuted  ApprovalStatus = "executed"
	ApprovalRejected  ApprovalStatus = "rejected"
	ApprovalCancelled ApprovalStatus = "cancelled"
	ApprovalExpired   ApprovalStatus = "expired"
	ApprovalFailed    ApprovalStatus = "failed"
)

// ApprovalRequest 是发起一次 L3 审批的全部输入。kanban.TaskApprovalRequest
// 由 server/app 的适配器逐字段映射过来；字段名与设计 §5.7 一一对应。
type ApprovalRequest struct {
	UserID         string            // 账户；空 = 主账户
	OriginNode     string            // 发起端节点名（由网关权威盖章，不信任请求体）
	OriginRootID   string
	OriginSession  string            // origin_session_key
	OriginTaskID   string
	CallerRole     string            // chat / worker / schedule / headless / router / operator
	CallerAgent    string
	Reason         string
	TargetNode     string            // 空 = OriginNode
	TargetRootID   string
	ActionKind     string            // 见 §3.4 执行器可执行集合
	Summary        string
	Payload        map[string]any    // → payload_json
	Precondition   map[string]any    // → precondition_json（CAS 锚点）
	DecisionID     string            // Router 决策 id（可空）
	TTL            time.Duration     // 0 = 默认 24h；负值拒绝
}

// Approval 是一行审批的完整对外形状（GET/WS/CLI 共用，字段名即 JSON 名）。
type Approval struct {
	ID              string            `json:"id"`
	UserID          string            `json:"user_id"`
	OriginNode      string            `json:"origin_node"`
	OriginRootID    string            `json:"origin_root_id"`
	OriginSession   string            `json:"origin_session_key,omitempty"`
	OriginTaskID    string            `json:"origin_task_id,omitempty"`
	CallerRole      string            `json:"caller_role"`
	CallerAgent     string            `json:"caller_agent,omitempty"`
	Reason          string            `json:"reason"`
	TargetNode      string            `json:"target_node"`
	TargetRootID    string            `json:"target_root_id,omitempty"`
	ActionKind      string            `json:"action_kind"`
	Summary         string            `json:"summary"`
	Payload         map[string]any    `json:"payload,omitempty"`
	Precondition    map[string]any    `json:"precondition,omitempty"`
	Status          ApprovalStatus    `json:"status"`
	DecisionNote    string            `json:"decision_note,omitempty"`
	DecidedBy       string            `json:"decided_by,omitempty"`
	DecidedAt       *time.Time        `json:"decided_at,omitempty"`
	ExecutionStatus int               `json:"execution_status,omitempty"`
	ExecutionError  string            `json:"execution_error,omitempty"`
	ExecutedAt      *time.Time        `json:"executed_at,omitempty"`
	ExpiresAt       time.Time         `json:"expires_at"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

// ApprovalListOptions 是 list 的过滤条件。
type ApprovalListOptions struct {
	UserID string
	RootID string
	Status ApprovalStatus // 空 = 全部
	After  string         // updated_at 水位（RFC3339Nano），供前端增量
	Limit  int            // 0 → 50，上限 200
}

var (
	ErrApprovalStoreNotReady  = errors.New("approval_store_not_ready")   // → 501
	ErrApprovalNotFound       = errors.New("approval_not_found")         // → 404
	ErrApprovalAlreadyDecided = errors.New("approval_already_decided")   // → 409
	ErrApprovalExpired        = errors.New("approval_expired")           // → 410
	ErrPreconditionFailed     = errors.New("precondition_failed")        // → 409（CAS）
	ErrUnsupportedActionKind  = errors.New("unsupported_action_kind")    // → 执行期 failed
)
```

### 2.2 `server/internal/agentgw/approvals_store.go`

```go
// ApprovalStore 是 per-account 审批账本：一个账户一个 SQLite 文件、一个实例。
// 与 AGENTS.md #4 一致——共享数据必须走同一实例，不是同一文件两份实例。
type ApprovalStore struct {
	// 未导出字段：db *sql.DB、now func() time.Time、router *Router、path string
}

// OpenApprovalStore 打开/创建 <metaDir>/action_approvals.db（WAL）。
// metaDir 由调用方从 fs.RootInfo.EnsureMetaDir() 取，本包不解析账户路径。
func OpenApprovalStore(metaDir string) (*ApprovalStore, error)

// SetRouter 装配跨节点执行器（装配期一次；nil 时执行期返回 ErrApprovalStoreNotReady）。
func (s *ApprovalStore) SetRouter(r *Router)

func (s *ApprovalStore) Close() error

// Create 落一行 pending 并返回 id（"appr_"+12 字节随机 hex）。
// 同时按 TTL 过期本账户的 pending 行（惰性清理，无后台 goroutine）。
func (s *ApprovalStore) Create(ctx context.Context, in ApprovalRequest) (Approval, error)

// List / Get 只读。Get 先做惰性过期再返回；未找到 → ErrApprovalNotFound。
func (s *ApprovalStore) List(ctx context.Context, opts ApprovalListOptions) ([]Approval, error)
func (s *ApprovalStore) Get(ctx context.Context, userID, id string) (Approval, error)

// Decide 是唯一的状态迁移入口（CAS 单事务）：
//   approve=true : pending → approved（写 decided_by/decided_at）
//   approve=false: pending → rejected
// 非 pending → ErrApprovalAlreadyDecided；now > expires_at → ErrApprovalExpired。
// decide 本身**不执行**动作；执行由 ExecuteApproved 负责，保证"先迁移、后执行"可观察。
func (s *ApprovalStore) Decide(ctx context.Context, userID, id string, approve bool, note, decidedBy string) (Approval, error)

// Cancel 让发起者撤回：仅 pending → cancelled。
func (s *ApprovalStore) Cancel(ctx context.Context, userID, id string) (Approval, error)

// ExecuteApproved 对一行 approved 执行延迟动作并落终态：
//   成功       → executed + execution_status
//   CAS 冲突   → failed + ErrPreconditionFailed
//   目标错误   → failed（保留 execution_error）
// 非 approved 状态 → ErrApprovalAlreadyDecided。同一行只执行一次（行锁 + 状态守卫）。
func (s *ApprovalStore) ExecuteApproved(ctx context.Context, userID, id string) (Approval, error)

// Wait 是 CLI 长轮询：阻塞直到该行离开 pending/approved 或 ctx 到期。
// 返回最终行；超时且未终态时返回当前行与 ErrApprovalWaitTimeout。
func (s *ApprovalStore) Wait(ctx context.Context, userID, id string) (Approval, error)

var ErrApprovalWaitTimeout = errors.New("approval_wait_timeout")
```

### 2.3 `server/internal/agentgw/approvals_exec.go`

```go
// VerifyPrecondition 校验 precondition_json 与目标当前状态一致。
// 空 precondition → 无 CAS，直接通过（锁定的默认：无锚点动作不会因 CAS 永久失败）。
// 目前识别的锚点键：
//   workflow_id + scope + base_draft_revision → 读控制面草稿 revision 比对
//   updated_at                                → 读目标行 updated_at 比对（会话/任务删除）
// 未识别的锚点键 → ErrPreconditionFailed（fail-closed，避免"以为核了其实没核"）。
func (s *ApprovalStore) VerifyPrecondition(ctx context.Context, a Approval) error

// executeAction 按 ActionKind 分派（见 §3.4）；目标节点经 Router.DoNode，
// 工作流发布经 Router.DoControlPlane。返回目标 HTTP 状态与 body。
func (s *ApprovalStore) executeAction(ctx context.Context, a Approval) (int, []byte, error)
```

### 2.4 `server/internal/api`（Task 14）

```go
// http.go —— HTTPHandler 新增字段
Approvals *agentgw.ApprovalStore // nil → /api/approvals* 一律 501 approval_store_not_ready

// http_approvals.go
func (h *HTTPHandler) handleApprovalsList(w http.ResponseWriter, r *http.Request)
func (h *HTTPHandler) handleApprovalDetail(w http.ResponseWriter, r *http.Request)
func (h *HTTPHandler) handleApprovalDecide(w http.ResponseWriter, r *http.Request)
// browserToolSurfaceDenied 是 decide 的工具面门禁（见 §3.2），返回 true 表示已写响应并拒绝。
func (h *HTTPHandler) browserToolSurfaceDenied(w http.ResponseWriter, r *http.Request) bool

// http_local_agent_approvals.go（网关，全部经 localAgentCaller 身份 + CLI 令牌）
func (h *HTTPHandler) handleLocalAgentApprovals(w http.ResponseWriter, r *http.Request)
//   GET  /local/api/agent/approvals             → list（?root= &status= &after= &limit=）
//   GET  /local/api/agent/approvals/{id}        → get
//   POST /local/api/agent/approvals/{id}/cancel → cancel
//   GET  /local/api/agent/approvals/{id}/wait   → wait（?timeout=，单片 ≤20s）
//   POST /local/api/agent/approvals/{id}/decide → 404（工具面不暴露决定权）
```

### 2.5 `server/internal/session` + `server/internal/api`（`aux_flags` 与提醒）

```go
// types_worktree.go
type SessionAuxFlags struct {
	AskUserWaiting  bool   `json:"ask_user_waiting"`
	HasPlan         bool   `json:"has_plan"`
	HasTodos        bool   `json:"has_todos"`
	HasTask         bool   `json:"has_task"`
	ApprovalWaiting bool   `json:"approval_waiting"`   // 新增：该会话有 pending 审批卡
	SessionError    string `json:"session_error,omitempty"`
}

type SessionAuxFlagsPatch struct {
	AskUserWaiting  *bool
	HasPlan         *bool
	HasTodos        *bool
	HasTask         *bool
	ApprovalWaiting *bool   // 新增
	SessionError    *string
}
// AuxFlagsPayload 增加 "approval_waiting": f.ApprovalWaiting（三个构造点共用，只改一处）

// appcontext_notify.go
// notifyApprovalCreated / notifyApprovalSettled 负责：WS 广播 + 会话徽标 + 只读提醒。
// 只读提醒只调 Existing Feishu Notify(KindNotice) 与 notify.Payload，**绝不**注册
// Feishu 交互卡片（决定权只在浏览器）。
func (s *AppContext) notifyApprovalCreated(ctx context.Context, a agentgw.Approval) error
func (s *AppContext) notifyApprovalSettled(ctx context.Context, a agentgw.Approval) error
```

### 2.6 `server/app`

```go
// approval_wiring.go
// wireApprovalLedger 打开当前账户的 approval store 并装配三处：
//   handler.Approvals、kanban.ApprovalCreator（经 adapter）、agentgw.Router（执行器）。
// 返回 error 时调用方记录日志并保持 501 行为，不阻止启动。
func wireApprovalLedger(handler *api.HTTPHandler, svc kanbanServiceLike, router *agentgw.Router, metaDir string) error

// kanbanApprovalAdapter 让 *agentgw.ApprovalStore 满足 kanban.ApprovalCreator。
type kanbanApprovalAdapter struct{ store *agentgw.ApprovalStore }
func (a kanbanApprovalAdapter) CreateTaskApproval(ctx context.Context, in kanban.TaskApprovalRequest) (string, error)
```

### 2.7 `cli/cmd`（Task 15，`exec_surface`）

```go
// agent_cli_approval.go
func agentCLIApproval(args []string, stdout, stderr io.Writer, addrOverride, localToken, callerToken string, tty bool) (int, error)

// 子命令：
//   mindfs approval list   [--root] [--json] [--node]
//   mindfs approval get    <id>
//   mindfs approval wait   <id> [--timeout 5m]
//   mindfs approval cancel <id>
```

---

## 3. HTTP 路由与请求/响应 JSON 形状

### 3.1 浏览器端点 `/api/approvals*`（数据面，`http_routes.go`）

| 方法 | 路径 | 查询/体 | 成功响应 |
|---|---|---|---|
| GET | `/api/approvals` | `?root=&status=&after=&limit=` | `{"approvals":[Approval...]}` |
| GET | `/api/approvals/{id}` | — | `Approval` |
| POST | `/api/approvals/{id}/decide` | `{"decision":"approve"\|"reject","note":"..."}` | 见下 |

`decide` 成功（执行成功）：

```json
{
  "approval": { "...": "status=executed" },
  "execution": { "status": 200, "body": { "...": "目标端点原始返回" } }
}
```

`decide` 成功但执行失败（CAS 冲突）：

```json
{
  "error": "precondition_failed",
  "code": "precondition_failed",
  "detail": "workflow draft revision 3 != 2",
  "approval": { "...": "status=failed" }
}
```

HTTP 状态：成功 200；CAS 冲突在**状态码 200 里**返回 `approval.status=failed` **不**用 409。
理由：决定的迁移本身成功了（approved→failed 是终态写入），409 会让前端误以为没迁移、
重复提交。**409 只用于「行已被别人决定/过期」**，见 §4。执行失败必须能从 body 的
`approval.status` 读到，前端据此把卡置灰。

### 3.2 `decide` 工具面门禁（Review Focus #5）

`POST /api/approvals/{id}/decide` 在访问存储**之前**按顺序拒绝：

1. 请求带 `X-MindFS-Caller-Token` 或 `X-MindFS-Local-CLI-Token` → `403`
   `{"error":"self_approval_forbidden","code":"self_approval_forbidden"}`。
   （agent 拿自己的令牌批准自己的动作 = 工具面绕过。）
2. `transferBrowserOriginAllowed(r)` 为 false（跨站 / Origin 与 Host 不符 / 无 Origin 且无
   `Sec-Fetch-Site: same-origin`）→ `403` 同上。复用现成函数，不新写同源判定。
3. `h.Approvals == nil` → `501`。

唯一放行的是**同源浏览器**请求——与 G-I「API 层不鉴权」一致：决定权来自「有浏览器页面」，
不来自身份。

### 3.3 本机网关端点 `/local/api/agent/approvals*`（`http_local.go`）

全部先过 `localAgentCaller`（回环守卫 + CLI 令牌 + 调用者身份），与其余 `/local/api/agent/*` 相同。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/local/api/agent/approvals` | `{"approvals":[...]}`；`?root=&status=&after=&limit=` |
| GET | `/local/api/agent/approvals/{id}` | 单行 |
| POST | `/local/api/agent/approvals/{id}/cancel` | 撤回 pending → cancelled；`{"approval":...}` |
| GET | `/local/api/agent/approvals/{id}/wait` | 长轮询；`?timeout=`（默认 5m，上限 30m，**单片 ≤20s**） |
| POST | `/local/api/agent/approvals/{id}/decide` | **404**：决定权不从工具面暴露 |

`wait` 响应：

```json
{ "approval": { "...": "status" }, "timed_out": false }
```

结束条件：行进入终态（`executed/rejected/failed/cancelled/expired`）立即返回；单片超时返回
`{"approval":{...pending},"timed_out":true}`，CLI 继续下一片。单片上限 20s 与
`/api/sessions/{key}/turns/{id}/wait` 一致（relay 30s 头超时）。

`wait` **不**自己执行动作：`execute` 由 decide 触发。CLI 侧若看到 `approved` 但未 `executed`，
继续等下一片（执行可能在其他节点上进行）。

### 3.4 执行器可执行集合（`action_kind` → 目标调用）

| `action_kind` | 目标 | 调用 | 载荷键 |
|---|---|---|---|
| `session.delete` | `target_node` | `Router.DoNode(DELETE, /api/sessions/{session_key})` | `session_key` |
| `task.delete` | `target_node` | `Router.DoNode(DELETE, /api/tasks/{task_id})` | `task_id` |
| `schedule.delete` | `target_node` | `Router.DoNode(DELETE, /api/scheduled-agent-tasks/{id})` | `schedule_id` |
| `session.archive` | `target_node` | `Router.DoNode(POST, /api/sessions/{key}/archive)` | `session_key` |
| `workflow.publish_project` / `workflow.publish_global` | 主控 | `Router.DoControlPlane(POST, /api/workflows/{id}/publish)`，体 `{"confirmed_revision":<base_draft_revision>,"published_by":"approval"}` | `workflow_id`, `scope`, `base_draft_revision` |
| 其他 | — | 不调用，直接 `failed` + `ErrUnsupportedActionKind` | — |

`TargetNode` 为空时执行器补 `OriginNode`（本机执行，仍走 `DoNode` 以统一状态码语义）。

**工作流审批不双写**：chat 发起的 L3 `workflow.publish` 只落 `action_approvals` 一行，
批准后调控制面发布端点；**绝不**同时写 `WorkflowStore` 的 `publish_proposals`
（两条真相会在上游合并后打架）。

### 3.5 WS 事件

```json
{ "type": "approval.created", "payload": { "approval": { "...": "Approval" } } }
{ "type": "approval.updated", "payload": { "approval": { "...": "Approval" } } }
```

- `approval.created`：`Create` 成功后 `hub.BroadcastAll`。
- `approval.updated`：`Decide` / `ExecuteApproved` / `Cancel` / 惰性过期 后广播。
- 同时把发起会话（`origin_session_key` 非空时）的 `aux_flags.approval_waiting` 置真/假并广播
  `session.meta.updated`（沿用现有 `AuxFlagsPayload()`，只增一个键）。

### 3.6 只读提醒

- WebPush：`notify.Payload{Type:"approval.waiting", ...}`，文案含 `summary` 与节点名。
- Feishu：`feishu.Notice{Kind: feishu.KindNotice}`——**只读通知**，不建交互卡片、不带按钮；
  批准动作只能在浏览器完成。

---

## 4. 错误码与 CLI 退出码语义

### 4.1 HTTP 错误码

| HTTP | `code` | 触发 |
|---|---|---|
| 400 | `invalid_request` | 缺 id / decision 非 approve\|reject / limit 非法 / timeout 无法解析 |
| 403 | `self_approval_forbidden` | 带 caller/local-cli 令牌，或非同源浏览器（§3.2） |
| 404 | `approval_not_found` | 行不存在 / 不同 `user_id` |
| 404 | `route_not_found` | `POST /local/api/agent/approvals/{id}/decide` |
| 409 | `approval_already_decided` | 状态已非 `pending`（含并发重复 decide） |
| 409 | `precondition_failed` | **仅**执行器内部映射；`/api` 层见 §3.1 说明（作为 body 返回，200） |
| 410 | `approval_expired` | `now > expires_at` 后 decide |
| 501 | `approval_store_not_ready` | `handler.Approvals == nil`（Task 13 未装配） |

### 4.2 CLI 退出码（沿用 §5.4 全局契约）

| 退出码 | 含义 | 出现在 |
|---|---|---|
| 0 | 成功：`list/get/cancel` 完成；`wait` 得到 `executed` | 全部 |
| 1 | 运行时/网络/远端节点错误 | 全部 |
| 2 | 用法错误 | 全部 |
| 12 | 本次动作产生了新的 pending 审批卡（`action_status=pending_approval`） | 其他写命令沿用，M4 不新增 |
| 13 | `wait` 得到 `rejected` / `failed` / `cancelled` / `expired`，或本地 `--timeout` 用尽仍未终态 | `approval wait` |

`approval wait` 默认总超时 `5m`、上限 `30m`；单片 `20s`。超时退出码 13 且 stdout 打最后一行状态，
让调用方知道卡在哪。

### 4.3 状态机（唯一合法迁移）

```
pending ──approve──▶ approved ──exec ok──▶ executed
   │                    └────────exec err──▶ failed
   ├──reject─────────▶ rejected
   ├──cancel─────────▶ cancelled
   └──ttl────────────▶ expired
```

任何其他迁移返回 `ErrApprovalAlreadyDecided`。`failed` 是终态，不回到 pending（重试 = 新建一张卡）。

---

## 5. `exec_core` 与 `exec_surface` 逐任务拆分

### 5.1 `exec_core`（`claude/sonnet` — Task 13 & Task 14）

#### Task 13：`action_approvals` 持久化、CAS 校验器与跨节点延迟执行器

1. **RED**：`agentgw/approvals_test.go`
   - `TestApprovalStoreLifecycleAndExpiry`：`pending→approved→executed`、`pending→rejected`、
     重复 decide → `ErrApprovalAlreadyDecided`、过期行 decide → `ErrApprovalExpired` 且拒执行。
   - `TestApprovalExecutorWorkflowCASConflict`（Review Focus #5）：草稿 revision 在批准前变化
     → `ErrPreconditionFailed`、行 `status=failed`、**新草稿未被覆盖**。
   - `TestApprovalExecutorCrossNodeSessionDelete`：`origin_node=home`、`target_node=pc-wsl`，
     只在 `Decide(approve)` 后经 fake `Router.DoNode("pc-wsl", DELETE, /api/sessions/…)` 一次。
   - `TestApprovalExecutorRejectsUnknownActionKind`：未知 kind → `failed` + `ErrUnsupportedActionKind`。
   - `TestApprovalStoreLazyExpiryOnCreate`：新建时把同账户过期 pending 行置 `expired`。
2. **GREEN**：`approvals_types.go` → `approvals_store.go` → `approvals_exec.go`；SQLite WAL；
   单文件 `<metaDir>/action_approvals.db`；`schema_migrations` 惰性建表；`id` 前缀 `appr_`。
3. **接线**：`server/app/approval_wiring.go` 打开 store、装配 `handler.Approvals`、`kanban`
   adapter、`Router`；`server/app/server.go` 调一次；`api/http.go` 加字段；`http.go`/`http_routes.go`
   在 store 为 nil 时保持 501。
4. **PASS/commit**：`go test ./server/internal/agentgw ./server/app -run 'TestApproval'`；
   `git commit -m "feat(agentgw): action_approvals 持久化账本、CAS 校验与跨节点延迟执行器\n\nScope: G-WU"`

#### Task 14：审批 HTTP/WS 端点、工具面门禁、`aux_flags` 与只读提醒

1. **RED**：`api/http_approvals_test.go` + `api/http_local_agent_approvals_test.go`
   - `TestApprovalDecideRejectsAgentAndCLITokens`（Review Focus #5）：带 `X-MindFS-Caller-Token`
     → 403；带 `X-MindFS-Local-CLI-Token` → 403；`Sec-Fetch-Site: cross-site` → 403；
     同源 `Origin` 与 Host 相同 → 200 并执行。
   - `TestApprovalDecideRouteNotExposedOnAgentGateway`：`POST /local/api/agent/approvals/{id}/decide` → 404。
   - `TestApprovalWaitWakesOnDecideAndCaps20s`：`?timeout=60s` 单片夹紧 ≤20s；人一决定即刻唤醒，
     返回终态 payload。
   - `TestApprovalCreationBroadcastsWSAndReadOnlyAlert`：创建时广播 `approval.created`、置
     `aux_flags.approval_waiting`、调用只读提醒；断言**未**注册 Feishu 交互卡片。
   - `TestApprovalStoreNotReadyReturns501`：`handler.Approvals == nil`。
2. **GREEN**：`http_approvals.go`（含 `browserToolSurfaceDenied`）、`http_local_agent_approvals.go`、
   路由注册、`SessionAuxFlags.ApprovalWaiting`、`appcontext_notify.go` 的 created/settled 广播与提醒、
   `AuxFlagsPayload` 新键。
3. **PASS/commit**：`go test ./server/internal/api -run 'TestApproval'`；
   `git commit -m "feat(api): 审批 HTTP/WS 端点、工具面防绕过与只读提醒\n\nScope: G-WU"`

### 5.2 `exec_surface`（`claude/haiku` — Task 15）

#### Task 15a：`ActionApprovalCard` 与 `approvalApi`

```ts
// web/src/services/approvals/approvalApi.ts
export type ApprovalStatus = "pending"|"approved"|"executed"|"rejected"|"cancelled"|"expired"|"failed";
export type ActionApproval = {
  id: string; origin_node: string; target_node: string; action_kind: string;
  summary: string; reason: string; caller_role: string; origin_session_key?: string;
  status: ApprovalStatus; execution_error?: string; expires_at: string; updated_at: string;
};
export function listApprovals(nodeId?: string, rootId?: string): Promise<{ approvals: ActionApproval[] }>;
export function decideApproval(id: string, decision: "approve"|"reject", note?: string, nodeId?: string): Promise<{ approval: ActionApproval }>;

// web/src/components/session/ActionApprovalCard.tsx
export type ActionApprovalCardProps = {
  approval: ActionApproval;
  onDecide: (decision: "approve"|"reject") => void;  // pending 时才渲染按钮
  deciding?: boolean;
};
```

- 卡片按 `status` 渲染：`pending` 显示 批准/拒绝；`approved` 显示「执行中」；`executed` 绿勾；
  `rejected/cancelled/expired` 灰；`failed` 红并把 `execution_error` 打出来。
- `SessionViewerTimeline.tsx` 增加分支：timeline 项的辅助消息带 `approval_id` 时渲染本卡。
- `SessionCardTopBadges.tsx` 读 `aux_flags.approval_waiting` 显示徽标。
- WS：`realtimeWsApprovalHandlers.ts` 处理 `approval.created/updated`，按 `id` 增量替换列表项
  （**禁止**整体替换列表——节点失败会误清他人状态，见 `cross-node-replying-state.test.mjs` 的教训）。
- i18n 键加 `zh-CN-tasks.ts` / `en-US-tasks.ts`，不硬编码中文。

#### Task 15b：`mindfs approval` CLI 与 Skill

- `agent_cli_approval.go`：`list/get/wait/cancel`；`wait` 单片 20s、总超时 `--timeout`（默认 5m，
  上限 30m）；退出码按 §4.2。
- `agent_cli.go` 分发加 `approval` 域；`mindfs-ops.md` 增加「审批卡查询与等待」段与退出码提示。
- 测试：`web/tests/action-approval-card.test.mjs`（三种 status 渲染 + 增量替换）、
  `cli/cmd/agent_cli_approval_test.go`（`wait` 的 executed=0 / rejected=13 / failed=13 / timeout=13）。
- PASS：`(cd web && npx tsc --noEmit && node --test web/tests/action-approval-card.test.mjs)`；
  `go test ./cli/cmd -run 'TestCLIApproval'`。

### 5.3 `lead_review_fix`（`antigravity/gemini-4-neon` — Task 16）

1. 五项 Review Focus 逐一有通过测试（含 #5 CAS 409 语义与自批 403）。
2. 全量门禁：`make test`、`(cd web && npx tsc --noEmit && npm test)`、`make build`、
   `make check-upstream`、`go run ./scripts/scope-id check`。
3. **不在本地执行重启**：`make install` 后把 `sudo systemctl restart mindfs` 交给用户；
   远端用 `ssh wsl/fn 'systemctl --user restart mindfs'`（Agent 可执行，仍不 push）。
4. `e2e/live/meta-harness-cli.spec.mjs` 需线上凭证，本地门禁只保证语法与可导入。
5. 收口 `docs/upstream-customizations.yaml` 的 G-WU 与 `docs/plans/README.md`。

---

## 6. 第 2 步基线测试记录（2026-12-08，`task-161` @ `b27ade73`，Scope: G-WU）

受影响包（`agentgw` / `api` / `cli/cmd` / `server/app`）与前端：

| 包 | 结果 | 备注 |
|---|---|---|
| `server/internal/agentgw` | **PASS** | `0.012s` |
| `cli/cmd` | **PASS** | cached |
| `server/app` | **FAIL（存量抖动）** | `TestWorkspaceWorkerDerivesAccountID` 全包并发跑时 `TempDir RemoveAll cleanup: directory not empty`；**单跑 PASS** `0.150s`，与 `kanban-gate-flaky-sqlite-io` 同类抖动，非 M4 引入 |
| `server/internal/api` | **FAIL（存量超线）** | 仅 `TestAllGoFilesStayBelowTheHardLine`：`server/app/workspace.go: 506 lines > 500`（`main` `71225faf`/`G-WL` 引入；M4 明令不改该文件，装配落 `approval_wiring.go`） |
| `web`（vitest） | **1 FAIL（存量）** | `agent-docs.test.mjs`：`AGENTS.md` 8438 B > 8 KiB（`main` `2ee860f2`/G-WJ 引入）；其余 347 文件 / 1295 用例通过 |

结论：M4 起点无 **新增** 红色。上表两红一抖均可在 `main` 复核，M4 不修、不背。