package kanban

import (
	"strings"
	"time"
)

// ── WP-05/06 Workflow domain types (spec 2026-11-09) ────────────────────────
// WorkflowVersion is immutable and lives on the control plane (main node).
// Runflow/RunflowNode are data-plane, stored with the Task's node and carry an
// inlined immutable snapshot so workers never query the control plane.

const (
	NodeKindAgent     = "agent"
	NodeKindCondition = "condition"
	NodeKindHumanGate = "human_gate"
	NodeKindLoop      = "loop"
	NodeKindNotify    = "notify"
)

// Runflow origin (triggered_by). Conversation tasks record who asked for a
// run so failures and history can be attributed without joining activities.
const (
	WorkflowTriggeredByUser      = "user"
	WorkflowTriggeredByAgentAuto = "agent_auto"
	WorkflowTriggeredByScheduled = "scheduled"
	// WorkflowTriggeredByLegacyImport 标记一次性迁移生成的历史 Run。
	// 启动对账必须跳过它：这些 RunflowNode 是审计证据，重放会真的再跑一遍 Agent。
	// 它也不占「每任务至多一个非终态 Run」的名额，用户留言可以替换它。
	WorkflowTriggeredByLegacyImport = "legacy_import"
)

// 节点只有六个状态（docs/plans/2026-12-19 §3.4）：pending 表示等待依赖、回答、
// 外部条件或恢复核实；running/success/fail/skipped/cancelled 含义不变。
// queued / waiting_user / unknown 已退役：等待原因写进 PendingReason 作诊断，
// 调度只看依赖、PendingAsk、执行事实与资源锁，不再以原因字符串做第二状态机。
const (
	RunflowNodePending   = "pending"
	RunflowNodeRunning   = "running"
	RunflowNodeSuccess   = "success"
	RunflowNodeFail      = "fail"
	RunflowNodeSkipped   = "skipped"
	RunflowNodeCancelled = "cancelled"
)

// PendingReason 的诊断取值（只解释原因，不参与调度判定）。
const (
	RunflowNodePendingReasonAwaitingApproval = "awaiting_approval"
	RunflowNodePendingReasonAwaitingAnswer   = "awaiting_answer"
	RunflowNodePendingReasonAwaitingUser     = "awaiting_user"
	RunflowNodePendingReasonRecoveryRequired = "recovery_required"
)

// workflowNodeStatusValid 判定状态是否在当前六态词表内。退役的 queued /
// waiting_user / unknown 一律拒绝： live 代码不得再写出旧状态。
func workflowNodeStatusValid(status string) bool {
	switch status {
	case RunflowNodePending, RunflowNodeRunning, RunflowNodeSuccess, RunflowNodeFail, RunflowNodeSkipped, RunflowNodeCancelled:
		return true
	}
	return false
}

// workflowNodeAwaitingUser reports whether a diagnostic reason indicates 「等用户
// 答复/审批」. These parked rows are not auto-retried, auto-cancelled or
// auto-restored — they stay for the user's answer/approval.
func workflowNodeAwaitingUser(reason string) bool {
	switch reason {
	case RunflowNodePendingReasonAwaitingApproval, RunflowNodePendingReasonAwaitingAnswer, RunflowNodePendingReasonAwaitingUser:
		return true
	}
	return false
}

// workflowNodeFailed reports whether a runflow node row is retryable by failure:
// fail, or recovery_required pending（执行事实待核）. Awaiting-user parked rows are
// not retryable — they go through the answer/approval path.
func workflowNodeFailed(n RunflowNode) bool {
	switch n.Status {
	case RunflowNodeFail:
		return true
	case RunflowNodePending:
		return n.PendingReason == RunflowNodePendingReasonRecoveryRequired
	default:
		return false
	}
}

// workflowNodeRetryable reports whether a runflow node row may be retried or
// re-attempted on resume: workflowNodeFailed plus cancelled rows (a stop
// interrupted them; resume re-opens an attempt for the latest node state).
func workflowNodeRetryable(n RunflowNode) bool {
	return workflowNodeFailed(n) || n.Status == RunflowNodeCancelled
}

// workflowNodePendingReasonValid 判定 pending_reason 诊断值：空串（无等待）或
// 已知诊断取值。它是解释字段，不是状态机的一部分。
func workflowNodePendingReasonValid(reason string) bool {
	switch reason {
	case "", RunflowNodePendingReasonAwaitingApproval, RunflowNodePendingReasonAwaitingAnswer, RunflowNodePendingReasonAwaitingUser, RunflowNodePendingReasonRecoveryRequired:
		return true
	}
	return false
}

const (
	LoopDefaultMax = 5
	LoopMinMax     = 1
	LoopMaxMax     = 20
)

// WorkflowNode is one node in a workflow graph. Params holds typed config per kind:
//   - agent:    {agent,harness,model,prompt,writes_workspace(bool,default true),plan_mode(bool,default false),worktree("independent" opt-in),concurrent_shared_tree_write(bool,default false),session_strategy}
//     concurrent_shared_tree_write=true 只对共享主树写节点生效（只读、独立 worktree、
//     缺省或非 bool 一律回落 false）：跳过同任务写节点串行锁，仍保留物理树共享锁。
//     危险：节点会在同一 git checkout 上与同任务其他节点并发执行，图作者必须保证
//     它们不写同一批文件/目录、不并发执行 git 索引类操作，否则会互相覆盖或损坏状态。
//   - condition:{expression(string),routes([]string)} selects exactly one route
//   - human_gate:{prompt}
//   - loop:     {max_iterations(int 1..20,default 5),exit_expression(string),graph(WorkflowDefinition)}
//   - notify:   {message}
type WorkflowNode struct {
	ID     string         `json:"id"`
	Name   string         `json:"name"`
	Kind   string         `json:"kind"`
	Params map[string]any `json:"params,omitempty"`
}

// WorkflowEdge is a directed dependency. Route is set only on edges out of a
// condition node; empty Route means unconditional.
type WorkflowEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Route string `json:"route,omitempty"`
}

type WorkflowDefinition struct {
	Nodes  []WorkflowNode `json:"nodes"`
	Edges  []WorkflowEdge `json:"edges,omitempty"`
	RootID string         `json:"root_id,omitempty"` // scope: empty=global, else project
	// Completion 是这一版工作流的完成契约：任务能不能收尾，按它列出的证据逐条
	// 核对，而不是按「节点都跑完了」推断。Run 创建时快照进图表，运行期不可改
	// （见 completionContractHash 的冻结守卫）。为空 = 没有契约，求值器 fail-closed。
	Completion *CompletionContract `json:"completion,omitempty"`
	// Defaults 是这一版工作流的默认档（W3 T4）：目前只有模型。它承担「按任务选
	// 模型」这一层 —— 任务选哪个 workflow 就继承它的默认模型，节点 params.model
	// 仍可单独覆盖。为空时按 Worker 的 Connector 选择缺省档。
	Defaults *WorkflowDefaults `json:"defaults,omitempty"`
}

// WorkflowDefaults 是 workflow 级的默认档。刻意只有模型一档：agent / harness
// 绑在节点上（换 harness 是结构性选择），而模型是逐任务最容易变的那一档。
type WorkflowDefaults struct {
	Model string `json:"model,omitempty"`
}

// workflowModelDefault 是显式选择「交给 harness 自动选默认模型」的哨兵。
// 它和缺省不同：缺省（空串）在解析时会继承 workflow defaults.model，而显式
// default 必须压过这一档，直接表示 harness 全局默认。
const workflowModelDefault = "default"

func isWorkflowHarnessDefault(model string) bool {
	return strings.EqualFold(strings.TrimSpace(model), workflowModelDefault)
}

// RoutineWorkerModel 仅用于支持该别名的常规 Worker，与 Router 和普通聊天的模型无关。
const RoutineWorkerModel = "haiku"

// configuredAgentProfile 保留“未指定模型”这一信息，供重试区分显式改档和缺省值变化。
func (d WorkflowDefinition) configuredAgentProfile(node WorkflowNode) WorkflowNodeAgentProfile {
	profile := WorkflowNodeAgentProfileOf(node)
	if profile.Model == "" && d.Defaults != nil {
		profile.Model = strings.TrimSpace(d.Defaults.Model)
	}
	return profile
}

// AgentProfileFor 按节点、图、常规 Worker 的顺序选模型。显式 default 交给
// Harness。其他 Connector 不注入 Claude 别名，auto 仍须提供能确定归属的模型。
func (d WorkflowDefinition) AgentProfileFor(node WorkflowNode) WorkflowNodeAgentProfile {
	profile := d.configuredAgentProfile(node)
	if profile.Model == "" {
		switch strings.ToLower(profile.Agent) {
		case workflowAgentDefault, "dsh":
			profile.Model = RoutineWorkerModel
		}
	}
	return profile
}

// Triggered reports whether the node has a persisted RunflowNode (queued/started).
func (d WorkflowDefinition) node(id string) (WorkflowNode, bool) {
	for _, n := range d.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return WorkflowNode{}, false
}

type WorkflowVersion struct {
	Version     string              `json:"version"` // immutable id e.g. "wf1:v3"
	WorkflowID  string              `json:"workflow_id"`
	Revision    string              `json:"revision"` // draft revision this was published from
	Graph       WorkflowDefinition  `json:"graph"`
	Parameters  []WorkflowParameter `json:"parameters,omitempty"` // Task 11：从成功 Run 提取的默认参数
	Author      string              `json:"author"`
	PublishedBy string              `json:"published_by"`
	PublishedAt time.Time           `json:"published_at"`
	// RequestID 是 relay 发布的幂等键，作用域限于同一 workflow_id。
	// 主控发布时写入；人工发布为空。
	RequestID string `json:"request_id,omitempty"`
}

// WorkflowVersionAppend 是主控 relay 发布接口的输入。它不经过草稿 CAS：
// 远端发布只追加不可变版本，绝不覆盖主控人工草稿。
type WorkflowVersionAppend struct {
	WorkflowID  string
	Name        string
	Description string
	RootID      string
	Graph       WorkflowDefinition
	Parameters  []WorkflowParameter
	RequestID   string
}

// WorkflowTombstone 记录已删除工作流的删除证据。墓碑隐藏列表、保留 NextSeq，
// 并随同步以 remove 记录形式传播。
type WorkflowTombstone struct {
	ID            string    `json:"id"`
	DeletedAt     time.Time `json:"deleted_at"`
	DeletedBy     string    `json:"deleted_by"`
	Instance      string    `json:"instance,omitempty"`
	LatestVersion string    `json:"latest_version,omitempty"`
	// LatestDraftRevision / LatestCanonicalRevision 是删除时可见的最高草稿与目录修订序号，
	// 用于拒绝迟到重放复活已删除的定义。
	LatestDraftRevision     int `json:"latest_draft_revision,omitempty"`
	LatestCanonicalRevision int `json:"latest_canonical_revision,omitempty"`
}

type WorkflowDraft struct {
	WorkflowID string              `json:"workflow_id"`
	Revision   string              `json:"revision"` // current revision id, e.g. "rN"
	Graph      WorkflowDefinition  `json:"graph"`
	Parameters []WorkflowParameter `json:"parameters,omitempty"` // Task 11：发布时随版本冻结
	Author     string              `json:"author"`
	UpdatedAt  time.Time           `json:"updated_at"`
}

// ResolvedRevision returns the pinned revision id for CAS / publish confirmation.
func (d WorkflowDraft) ResolvedRevision() string { return d.Revision }

type LoopState struct {
	Iteration     int `json:"iteration"`
	MaxIterations int `json:"max_iterations"`
}

// Workflow 是控制面的静态定义（Workflow/Runflow 改造 2026-12-17）：
// ID 稳定、Revision 是 CAS 令牌（"rN"）而不是用户可见版本链。保存即原地覆盖
// 同一 ID；另存为走新建分支（新 ID、r1、不带任何来源关系）。Runflow
// （Runflow）是它的运行快照，两者各自独立演化。
//
// WorkflowSaveMode* 是保存模式：in_place 原地更新原定义（CAS 修订号），
// as_new 从编辑起点派生全新 Workflow，不继承源的修订号或覆盖关系。
const (
	WorkflowSaveModeInPlace = "in_place"
	WorkflowSaveModeAsNew   = "as_new"
)

type Workflow struct {
	ID       string             `json:"id"`
	Name     string             `json:"name"`
	Revision string             `json:"revision"`
	Graph    WorkflowDefinition `json:"graph"`
	// Parameters 是定义携带的可重绑定参数（从成功 Run 提取的默认值）。
	// 原地保存不改 Parameters；遗留迁移从 Draft/Version 折叠而来。
	Parameters []WorkflowParameter `json:"parameters,omitempty"`
	Author     string              `json:"author"`
	UpdatedAt  time.Time           `json:"updated_at"`
}

type Runflow struct {
	loadedStates  map[string]string
	loadedOutputs map[string]map[string]any
	ID            string `json:"id"`
	TaskID        string `json:"task_id"`
	// WorkflowID 指向控制面的静态 Workflow 定义（Runflow 的来源）。
	// ad-hoc Run 可空；与遗留 Version 字段并存，破坏性迁移后 Version 移除。
	WorkflowID string             `json:"workflow_id,omitempty"`
	Version    string             `json:"version,omitempty"` // base WorkflowVersion id (may be empty for ad-hoc runs)
	Revision   int                `json:"revision"`          // run edit revision, CAS
	Graph      WorkflowDefinition `json:"graph"`             // inlined immutable snapshot + future edits
	// GraphHash 是 Graph 的规范指纹（节点/边排序后 sha256）。它随 Run 持久化，
	// 让「同一个 Run 的图是否被改过」在不比较整张图时也能回答。
	GraphHash string `json:"graph_hash,omitempty"`
	// IntegrationBranch 是创建 Run 时从项目当前 checkout 解析出的合并目标（D11）。
	// 运行时的 merge 只许读这个快照，不允许再隐式回落到 "main"。
	IntegrationBranch string `json:"integration_branch,omitempty"`
	// TriggeredBy / ActivityID 记录 Run 的来源（对话式任务 Phase 2）。TriggeredBy
	// 取值 user / agent_auto / scheduled；ActivityID 指向触发它的用户留言活动。
	// 两者在创建时写入、之后不再改，属于审计信息而不是运行状态。
	TriggeredBy string `json:"triggered_by,omitempty"`
	ActivityID  string `json:"activity_id,omitempty"`
	// SessionKey 是这一轮 Run 的会话键。节点侧已不再由 prepare 惰性写入
	// （plan §8.1 只保留 new_session / specified_session，共享靠各节点指名同一个 key）；
	// 它由 Router 选「接续」时预置成上一条会话，投递锁与历史 Run 也读它。
	// 为空与非空都必须能读回，所以不进 Run 的 CAS 更新。
	SessionKey string `json:"session_key,omitempty"`
	// HoldsUsed 是这一轮 Run 已经用掉的配额挂起额度（见 workflow_node_quota_hold.go）。
	// 配额挂起不改变任务状态，但同一轮里反复撞上游限额不能永远「等 15 分钟再试」，
	// 所以额度用完就把人叫来。只由 IncrementRunflowHolds 推进，不参与 Run 的
	// CAS 更新：引擎每次 SaveRunflow 都会写整行，读-改-写会把它抹回旧值。
	HoldsUsed      int                       `json:"holds_used,omitempty"`
	NodeStates     map[string]string         `json:"node_states,omitempty"`
	NodeOutputs    map[string]map[string]any `json:"node_outputs,omitempty"`
	SelectedRoutes map[string]string         `json:"selected_routes,omitempty"`
	LoopState      map[string]*LoopState     `json:"loop_state,omitempty"`
	LoopExitExpr   map[string]string         `json:"loop_exit_expr,omitempty"`
	CreatedAt      time.Time                 `json:"created_at"`
	UpdatedAt      time.Time                 `json:"updated_at"`
}

// FrozenNodeIDs returns nodes that already triggered (have a RunflowNode).
func (r *Runflow) FrozenNodeIDs() map[string]bool {
	frozen := map[string]bool{}
	for id, st := range r.NodeStates {
		if st != "" && st != RunflowNodePending {
			frozen[id] = true
		}
	}
	return frozen
}

type WorkflowNodeSessionHistoryEntry struct {
	SessionKey string `json:"session_key"`
	SwitchedAt string `json:"switched_at,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type RunflowNode struct {
	ID        string `json:"id"`
	RunID     string `json:"runflow_id"`
	NodeID    string `json:"graph_node_id"`
	LoopPath  string `json:"loop_path,omitempty"` // e.g. "l/2" iteration path, empty = top-level
	Iteration int    `json:"iteration,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Model     string `json:"model,omitempty"`
	// CapabilityBasis 是 claim 时冻结的 Connector 选择依据（JSON，见
	// workflow_node_capability.go）。非空表示这一行已经做过能力解析：重试/恢复
	// 必须沿用行上的 agent/harness/model，不得按当前节点配置重新选。为空只可能
	// 出现在本次改动之前创建的老行，按旧的「直接执行节点 profile」语义处理。
	CapabilityBasis      string                            `json:"capability_basis,omitempty"`
	SessionKey           string                            `json:"session_key,omitempty"`
	SessionHistory       []string                          `json:"session_history,omitempty"`
	SessionSwitchHistory []WorkflowNodeSessionHistoryEntry `json:"session_switch_history,omitempty"`
	ExecutionGen         int64                             `json:"-"` // 同一绑定原地重开时隔离旧执行，不改变消息目标。
	BindingVersion       int64                             `json:"binding_version,omitempty"`
	// WorktreeID/Path/Branch 是该 RunflowNode 的 workspace 归属（D16）。三者都空 =
	// 节点使用 Task 的共享主工作树/项目根，没有独立 worktree。
	WorktreeID     string `json:"worktree_id,omitempty"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
	Status         string `json:"status"`
	// PendingReason 仅在 Status=pending 时解释等待原因（awaiting_approval /
	// awaiting_answer / recovery_required 等），是诊断字段：调度器不得据它分支。
	PendingReason string         `json:"pending_reason,omitempty"`
	Input         map[string]any `json:"input,omitempty"`
	Output        map[string]any `json:"output,omitempty"`
	StartedAt     time.Time      `json:"started_at,omitempty"`
	FinishedAt    time.Time      `json:"finished_at,omitempty"`
	// NotBefore 是配额挂起的解除时刻（RFC3339 UTC，空 = 立即可跑）。撞到上游用量
	// 上限的节点不立刻重试，而是挂到重置时刻由扫描唤醒，避免几秒内烧光重试预算。
	NotBefore string `json:"not_before,omitempty"`
}
