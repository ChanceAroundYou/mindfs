package kanban

import (
	"errors"
	"time"
)

// PendingAsk 是统一的问题与审批待办模型。
//
// 它把 Node/Router 的提问卡、Workflow Human Gate、动作审批和普通 Session
// 的提问收拢到同一张 pending_asks 表，不再维护 audience、escalation 或
// 父子 Ask 概念。Id 仅通过归属字段查询，回答与决策都通过状态 CAS 领取。
const pendingAsksDDL = `
CREATE TABLE IF NOT EXISTS pending_asks (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL DEFAULT '',
	runflow_id TEXT NOT NULL DEFAULT '',
	node_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL CHECK (source IN ('node', 'router', 'workflow_gate', 'action_gate', 'session')),
	kind TEXT NOT NULL CHECK (kind IN ('question', 'approval')),
	session_key TEXT NOT NULL DEFAULT '',
	tool_call_id TEXT NOT NULL DEFAULT '',
	questions_json TEXT NOT NULL DEFAULT '[]',
	action_target_json TEXT NOT NULL DEFAULT '{}',
	action_kind TEXT NOT NULL DEFAULT '',
	action_payload_json TEXT NOT NULL DEFAULT '{}',
	action_precondition_json TEXT NOT NULL DEFAULT '{}',
	action_summary TEXT NOT NULL DEFAULT '',
	action_reason TEXT NOT NULL DEFAULT '',
	user_id TEXT NOT NULL DEFAULT '',
	origin_node TEXT NOT NULL DEFAULT '',
	root_id TEXT NOT NULL DEFAULT '',
	caller_role TEXT NOT NULL DEFAULT '',
	caller_agent TEXT NOT NULL DEFAULT '',
	caller_origin TEXT NOT NULL DEFAULT '',
	authorized_scope_json TEXT NOT NULL DEFAULT '[]',
	decision_id TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL CHECK (status IN ('pending', 'answering', 'delivered', 'approved', 'executing', 'execution_unknown', 'executed', 'rejected', 'failed', 'cancelled', 'expired', 'invalidated')),
	answer_json TEXT NOT NULL DEFAULT '',
	answer_claim_token TEXT NOT NULL DEFAULT '',
	answer_claimed_by TEXT NOT NULL DEFAULT '',
	answer_claimed_at TEXT NOT NULL DEFAULT '',
	answer_delivered_at TEXT NOT NULL DEFAULT '',
	execution_claim_token TEXT NOT NULL DEFAULT '',
	execution_claimed_by TEXT NOT NULL DEFAULT '',
	execution_claimed_at TEXT NOT NULL DEFAULT '',
	execution_result_json TEXT NOT NULL DEFAULT '{}',
	execution_error TEXT NOT NULL DEFAULT '',
	executed_at TEXT NOT NULL DEFAULT '',
	execution_unknown_at TEXT NOT NULL DEFAULT '',
	execution_unknown_reason TEXT NOT NULL DEFAULT '',
	execution_result_delivered_at TEXT NOT NULL DEFAULT '',
	decided_by TEXT NOT NULL DEFAULT '',
	decided_user_id TEXT NOT NULL DEFAULT '',
	decision_note TEXT NOT NULL DEFAULT '',
	decided_at TEXT NOT NULL DEFAULT '',
	end_reason TEXT NOT NULL DEFAULT '',
	ended_by TEXT NOT NULL DEFAULT '',
	ended_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_pending_asks_decision_id
	ON pending_asks(decision_id) WHERE decision_id <> '';
CREATE INDEX IF NOT EXISTS idx_pending_asks_task_status
	ON pending_asks(task_id, status);
CREATE INDEX IF NOT EXISTS idx_pending_asks_runflow_status
	ON pending_asks(runflow_id, status);
CREATE INDEX IF NOT EXISTS idx_pending_asks_node_status
	ON pending_asks(node_id, status);
CREATE INDEX IF NOT EXISTS idx_pending_asks_session_status
	ON pending_asks(session_key, status);
CREATE INDEX IF NOT EXISTS idx_pending_asks_tool_call
	ON pending_asks(session_key, tool_call_id);
CREATE INDEX IF NOT EXISTS idx_pending_asks_source_kind_status
	ON pending_asks(source, kind, status);
CREATE INDEX IF NOT EXISTS idx_pending_asks_status_expires
	ON pending_asks(status, expires_at);
`

type PendingAskSource string

const (
	PendingAskSourceNode         PendingAskSource = "node"
	PendingAskSourceRouter       PendingAskSource = "router"
	PendingAskSourceWorkflowGate PendingAskSource = "workflow_gate"
	PendingAskSourceActionGate   PendingAskSource = "action_gate"
	PendingAskSourceSession      PendingAskSource = "session"
)

type PendingAskKind string

const (
	PendingAskKindQuestion PendingAskKind = "question"
	PendingAskKindApproval PendingAskKind = "approval"
)

type PendingAskStatus string

const (
	PendingAskStatusPending          PendingAskStatus = "pending"
	PendingAskStatusAnswering        PendingAskStatus = "answering"
	PendingAskStatusDelivered        PendingAskStatus = "delivered"
	PendingAskStatusApproved         PendingAskStatus = "approved"
	PendingAskStatusExecuting        PendingAskStatus = "executing"
	PendingAskStatusExecutionUnknown PendingAskStatus = "execution_unknown"
	PendingAskStatusExecuted         PendingAskStatus = "executed"
	PendingAskStatusRejected         PendingAskStatus = "rejected"
	PendingAskStatusFailed           PendingAskStatus = "failed"
	PendingAskStatusCancelled        PendingAskStatus = "cancelled"
	PendingAskStatusExpired          PendingAskStatus = "expired"
	PendingAskStatusInvalidated      PendingAskStatus = "invalidated"
)

type PendingAskActorRole string

const (
	PendingAskActorUser       PendingAskActorRole = "user"
	PendingAskActorController PendingAskActorRole = "controller"
	PendingAskActorRouter     PendingAskActorRole = "router"
)

var (
	ErrPendingAskStoreNotReady    = errors.New("pending ask store not ready")
	ErrPendingAskNotFound         = errors.New("pending ask not found")
	ErrPendingAskInvalid          = errors.New("invalid pending ask")
	ErrPendingAskExists           = errors.New("pending ask already exists")
	ErrPendingAskQuestionInvalid  = errors.New("invalid pending ask question")
	ErrPendingAskAnswerInvalid    = errors.New("invalid pending ask answer")
	ErrPendingAskNotOpen          = errors.New("pending ask not open")
	ErrPendingAskUnauthorized     = errors.New("pending ask actor unauthorized")
	ErrPendingAskKindMismatch     = errors.New("pending ask kind mismatch")
	ErrPendingAskExpired          = errors.New("pending ask expired")
	ErrPendingAskClaimMismatch    = errors.New("pending ask claim token mismatch")
	ErrPendingAskTargetMismatch   = errors.New("pending ask delivery target mismatch")
	ErrPendingAskAlreadyClaimed   = errors.New("pending ask already claimed")
	ErrPendingAskExecutionUnknown = errors.New("pending ask approval execution unknown")
	// ErrPendingAskDecisionConflict 表示同一 decision_id 被用于不同请求
	// （动作、目标、载荷、前提或身份不一致）；旧行保持原样，不新建也不重放执行。
	ErrPendingAskDecisionConflict = errors.New("pending ask decision conflict")
)

// PendingAskOption / PendingAskQuestion 保留原始稳定 ID，回答只引用这些 ID。
type PendingAskOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type PendingAskQuestion struct {
	ID            string             `json:"id"`
	Question      string             `json:"question"`
	Header        string             `json:"header,omitempty"`
	Options       []PendingAskOption `json:"options,omitempty"`
	MultiSelect   bool               `json:"multiSelect,omitempty"`
	AllowFreeText bool               `json:"allowFreeText,omitempty"`
}

type PendingAskAnswerValue struct {
	Selected []string `json:"selected,omitempty"`
	FreeText string   `json:"freeText,omitempty"`
}

type PendingAskAnswer struct {
	Values map[string]PendingAskAnswerValue `json:"values,omitempty"`
}

type PendingAsk struct {
	ID                         string               `json:"id"`
	TaskID                     string               `json:"task_id,omitempty"`
	RunflowID                  string               `json:"runflow_id,omitempty"`
	NodeID                     string               `json:"node_id,omitempty"`
	Source                     PendingAskSource     `json:"source"`
	Kind                       PendingAskKind       `json:"kind"`
	SessionKey                 string               `json:"session_key,omitempty"`
	ToolCallID                 string               `json:"tool_call_id,omitempty"`
	Questions                  []PendingAskQuestion `json:"questions,omitempty"`
	ActionTarget               map[string]any       `json:"action_target,omitempty"`
	ActionKind                 string               `json:"action_kind,omitempty"`
	ActionPayload              map[string]any       `json:"action_payload,omitempty"`
	ActionPrecondition         map[string]any       `json:"action_precondition,omitempty"`
	ActionSummary              string               `json:"action_summary,omitempty"`
	ActionReason               string               `json:"action_reason,omitempty"`
	UserID                     string               `json:"user_id,omitempty"`
	OriginNode                 string               `json:"origin_node,omitempty"`
	RootID                     string               `json:"root_id,omitempty"`
	CallerRole                 string               `json:"caller_role,omitempty"`
	CallerAgent                string               `json:"caller_agent,omitempty"`
	CallerOrigin               string               `json:"caller_origin,omitempty"`
	AuthorizedScope            []string             `json:"authorized_scope,omitempty"`
	DecisionID                 string               `json:"decision_id,omitempty"`
	ExpiresAt                  *time.Time           `json:"expires_at,omitempty"`
	Status                     PendingAskStatus     `json:"status"`
	Answer                     PendingAskAnswer     `json:"answer,omitempty"`
	AnswerClaimToken           string               `json:"answer_claim_token,omitempty"`
	AnswerClaimedBy            PendingAskActorRole  `json:"answer_claimed_by,omitempty"`
	AnswerClaimedAt            *time.Time           `json:"answer_claimed_at,omitempty"`
	AnswerDeliveredAt          *time.Time           `json:"answer_delivered_at,omitempty"`
	ExecutionClaimToken        string               `json:"execution_claim_token,omitempty"`
	ExecutionClaimedBy         string               `json:"execution_claimed_by,omitempty"`
	ExecutionClaimedAt         *time.Time           `json:"execution_claimed_at,omitempty"`
	ExecutionResult            map[string]any       `json:"execution_result,omitempty"`
	ExecutionError             string               `json:"execution_error,omitempty"`
	ExecutedAt                 *time.Time           `json:"executed_at,omitempty"`
	ExecutionUnknownAt         *time.Time           `json:"execution_unknown_at,omitempty"`
	ExecutionUnknownReason     string               `json:"execution_unknown_reason,omitempty"`
	ExecutionResultDeliveredAt *time.Time           `json:"execution_result_delivered_at,omitempty"`
	DecidedBy                  PendingAskActorRole  `json:"decided_by,omitempty"`
	DecidedUserID              string               `json:"decided_user_id,omitempty"`
	DecisionNote               string               `json:"decision_note,omitempty"`
	DecidedAt                  *time.Time           `json:"decided_at,omitempty"`
	EndReason                  string               `json:"end_reason,omitempty"`
	EndedBy                    PendingAskActorRole  `json:"ended_by,omitempty"`
	EndedAt                    *time.Time           `json:"ended_at,omitempty"`
	CreatedAt                  time.Time            `json:"created_at"`
	UpdatedAt                  time.Time            `json:"updated_at"`
}

// PendingAskCreate 是新建待办的输入。ID 为空时由存储生成；DecisionID 非空时
// 仅对同请求幂等，动作/目标/载荷/前提/身份不同返回 ErrPendingAskDecisionConflict。
type PendingAskCreate struct {
	ID                 string
	TaskID             string
	RunflowID          string
	NodeID             string
	Source             PendingAskSource
	Kind               PendingAskKind
	SessionKey         string
	ToolCallID         string
	Questions          []PendingAskQuestion
	ActionTarget       map[string]any
	ActionKind         string
	ActionPayload      map[string]any
	ActionPrecondition map[string]any
	ActionSummary      string
	ActionReason       string
	UserID             string
	OriginNode         string
	RootID             string
	CallerRole         string
	CallerAgent        string
	CallerOrigin       string
	AuthorizedScope    []string
	DecisionID         string
	ExpiresAt          *time.Time
	CreatedAt          time.Time
}

// PendingAskFilter 是统一查询条件；每个非零字段都是精确匹配。
type PendingAskFilter struct {
	Source     PendingAskSource
	Kind       PendingAskKind
	TaskID     string
	RunflowID  string
	NodeID     string
	SessionKey string
	ToolCallID string
	UserID     string
	RootID     string
	DecisionID string
	Status     PendingAskStatus
	OpenOnly   bool
	Limit      int
}

type PendingAskEndOutcome string

const (
	PendingAskEndCancelled   PendingAskEndOutcome = "cancelled"
	PendingAskEndExpired     PendingAskEndOutcome = "expired"
	PendingAskEndInvalidated PendingAskEndOutcome = "invalidated"
)

type PendingAskEnd struct {
	Outcome   PendingAskEndOutcome
	Reason    string
	ActorRole PendingAskActorRole
}

// PendingAskRequestScope 限定批量结束的范围；至少需要一个具体归属选择器。
type PendingAskRequestScope struct {
	Source     PendingAskSource
	Kind       PendingAskKind
	TaskID     string
	RunflowID  string
	NodeID     string
	SessionKey string
	ToolCallID string
}

type PendingAskDecision string

const (
	PendingAskDecisionApprove PendingAskDecision = "approve"
	PendingAskDecisionReject  PendingAskDecision = "reject"
)

type PendingAskDecisionInput struct {
	Decision    PendingAskDecision
	ActorRole   PendingAskActorRole
	ActorUserID string
	Note        string
}

type PendingAskAnswerClaim struct {
	Answers    PendingAskAnswer
	AnsweredBy PendingAskActorRole
	ClaimToken string
}

type PendingAskDeliveryAck struct {
	ClaimToken string
	SessionKey string
	ToolCallID string
}

type PendingAskExecutionClaim struct {
	ActorRole  PendingAskActorRole
	ClaimedBy  string
	ClaimToken string
}

type PendingAskExecutionCompletion struct {
	ClaimToken string
	Succeeded  bool
	Result     map[string]any
	Error      string
}

type PendingAskExecutionUnknownInput struct {
	ClaimToken string
	Reason     string
}

type PendingAskResultDeliveryAck struct {
	ExecutionClaimToken string
}
