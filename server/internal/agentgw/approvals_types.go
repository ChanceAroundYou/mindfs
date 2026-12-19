package agentgw

import (
	"errors"
	"time"
)

// ApprovalStatus 是审批卡的状态。状态机见设计 §5.7：
//
//	pending ──approve──▶ approved ──claim──▶ executing ──ok──▶ executed
//	   │                    └────────exec err──▶ failed
//	   ├──reject─────────▶ rejected
//	   ├──cancel─────────▶ cancelled
//	   └──ttl────────────▶ expired
//
// 任何其他迁移返回 ErrApprovalAlreadyDecided。failed 是终态，不回到 pending
// （重试 = 新建一张卡）。
type ApprovalStatus string

const (
	ApprovalPending  ApprovalStatus = "pending"
	ApprovalApproved ApprovalStatus = "approved"
	// ApprovalExecuting 表示执行者已持久化领取动作，正在调用外部目标。
	// 进程在此时崩溃/重启，动作结果未知，不能自动重放，只能留待人工核对。
	ApprovalExecuting ApprovalStatus = "executing"
	ApprovalExecuted  ApprovalStatus = "executed"
	ApprovalRejected  ApprovalStatus = "rejected"
	ApprovalCancelled ApprovalStatus = "cancelled"
	ApprovalExpired   ApprovalStatus = "expired"
	ApprovalFailed    ApprovalStatus = "failed"
)

// ApprovalRequest 是新建审批卡的输入。Origin* 记录发起方，Target* 记录动作目标
// （空 TargetNode → 取 OriginNode）。Payload 是动作参数；Precondition 是 CAS 锚点
// （空 = 无 CAS）。DecisionID 仅对同请求幂等，动作/目标/载荷/前提/身份不同
// 返回 ErrApprovalDecisionConflict；TTL 为 0 时取默认 24h。
type ApprovalRequest struct {
	UserID        string
	OriginNode    string
	OriginRootID  string
	OriginSession string
	OriginTaskID  string
	CallerRole    string
	CallerAgent   string
	Reason        string
	TargetNode    string
	TargetRootID  string
	ActionKind    string
	Summary       string
	Payload       map[string]any
	Precondition  map[string]any
	DecisionID    string
	TTL           time.Duration
}

// Approval 是一行审批的完整对外形状（GET/WS/CLI 共用，字段名即 JSON 名）。
type Approval struct {
	ID              string         `json:"id"`
	UserID          string         `json:"user_id"`
	OriginNode      string         `json:"origin_node"`
	OriginRootID    string         `json:"origin_root_id"`
	OriginSession   string         `json:"origin_session_key,omitempty"`
	OriginTaskID    string         `json:"origin_task_id,omitempty"`
	CallerRole      string         `json:"caller_role"`
	CallerAgent     string         `json:"caller_agent,omitempty"`
	Reason          string         `json:"reason"`
	TargetNode      string         `json:"target_node"`
	TargetRootID    string         `json:"target_root_id,omitempty"`
	ActionKind      string         `json:"action_kind"`
	Summary         string         `json:"summary"`
	Payload         map[string]any `json:"payload,omitempty"`
	Precondition    map[string]any `json:"precondition,omitempty"`
	DecisionID      string         `json:"decision_id,omitempty"`
	Status          ApprovalStatus `json:"status"`
	DecisionNote    string         `json:"decision_note,omitempty"`
	DecidedBy       string         `json:"decided_by,omitempty"`
	DecidedAt       *time.Time     `json:"decided_at,omitempty"`
	ExecutionStatus int            `json:"execution_status,omitempty"`
	ExecutionError  string         `json:"execution_error,omitempty"`
	ExecutedAt      *time.Time     `json:"executed_at,omitempty"`
	ExpiresAt       time.Time      `json:"expires_at"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// ApprovalListOptions 是 list 的过滤条件。After 为 updated_at 水位（RFC3339Nano），
// 供前端增量拉取；Limit 0 → 50，上限 200。
type ApprovalListOptions struct {
	UserID string
	RootID string
	Status ApprovalStatus
	After  string
	Limit  int
}

var (
	// ErrApprovalStoreNotReady 表示审批账本未装配（nil 存储），调用方应回 501。
	ErrApprovalStoreNotReady = errors.New("approval_store_not_ready")
	// ErrApprovalNotFound 表示卡不存在或不属于该账户。
	ErrApprovalNotFound = errors.New("approval_not_found")
	// ErrApprovalAlreadyDecided 表示卡不在 pending（已决定/已执行为终态）。
	ErrApprovalAlreadyDecided = errors.New("approval_already_decided")
	// ErrApprovalExpired 表示卡已超过 TTL。
	ErrApprovalExpired = errors.New("approval_expired")
	// ErrPreconditionFailed 表示 CAS 锚点与目标当前状态不一致，或锚点键不可识别（fail-closed）。
	ErrPreconditionFailed = errors.New("precondition_failed")
	// ErrUnsupportedActionKind 表示 action_kind 不在执行器分派表内。
	ErrUnsupportedActionKind = errors.New("unsupported_action_kind")
	// ErrApprovalWaitTimeout 表示 Wait 在超时前未等到终态。
	ErrApprovalWaitTimeout = errors.New("approval_wait_timeout")
	// ErrApprovalExecutionUnknown 表示执行权已被持久化领取后进程中断，
	// 外部动作是否发生无法确认；该行不能自动重放。
	ErrApprovalExecutionUnknown = errors.New("approval_execution_unknown")
	// ErrApprovalDecisionConflict 表示同一 decision_id 被用于不同请求
	// （动作、目标、载荷、前提或身份不一致）；旧行保持原样，不新建也不重放执行。
	ErrApprovalDecisionConflict = errors.New("approval_decision_conflict")
)
