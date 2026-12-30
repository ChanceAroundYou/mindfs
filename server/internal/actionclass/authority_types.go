package actionclass

import (
	"context"
	"errors"
	"time"

	"mindfs/server/internal/actionclass/classify"
	"mindfs/server/internal/controlsync"
)

// Project Router 1c 的服务端授权类型与窄接口。
//
// 受管身份（ManagedActor）必须由服务端从 caller token / 账户会话解析；
// ClaimedSource 是客户端或提示里自报的角色/来源，只用于检测伪造，绝不用于授权。
// 项目映射（controlsync.ProjectRef）只证明项目身份与修订，不是访问许可；
// 访问许可来自有效委托、作用域与审批，由 OwnershipResolver 提供。

type ActorRole = classify.ActorRole

const (
	RoleOperator = classify.RoleOperator
	RoleChat     = classify.RoleChat
	RoleRouter   = classify.RoleRouter
	RoleWorker   = classify.RoleWorker
	RoleSchedule = classify.RoleSchedule
	RoleLocalCLI = classify.RoleLocalCLI
)

type SourceKind string

const (
	SourceSessionChannel SourceKind = "session_channel"
	SourceManagedToken   SourceKind = "managed_token"
	SourceOperatorAuth   SourceKind = "operator_auth"
	SourceLoopbackCLI    SourceKind = "loopback_cli"
)

// ManagedActor 是服务端解析出的调用者身份。
type ManagedActor struct {
	UserID        string
	Role          ActorRole
	NodeID        string
	RootID        string
	SessionKey    string
	TaskID        string
	RunflowID     string
	RunflowNodeID string
	Source        SourceKind
	// Resolved 由服务端解析器置位；客户端请求无法设置它。
	Resolved bool
}

func (a ManagedActor) Key() string {
	return a.UserID + "|" + string(a.Role) + "|" + a.NodeID + "|" + a.RootID + "|" +
		a.SessionKey + "|" + a.TaskID
}

// ClaimedSource 是不可信的自报来源。它只参与伪造检测；不匹配时拒绝，
// 即使内容一致也不会提升任何权限。
type ClaimedSource struct {
	Role           string
	OriginNode     string
	OriginRootID   string
	OriginSession  string
	OriginTaskID   string
	DecisionSource string
}

func (c *ClaimedSource) matcher() *ClaimedSource {
	if c == nil {
		return nil
	}
	copy := *c
	return &copy
}

type TargetState string

const (
	TargetActive   TargetState = "active"
	TargetTerminal TargetState = "terminal"
	TargetUnknown  TargetState = "unknown"
)

// Target 是本次动作的目标。ProjectRef 来自 1a controlsync 项目映射。
type Target struct {
	ProjectRef controlsync.ProjectRef
	NodeID     string
	RootID     string
	TaskID     string
	SessionKey string
	Resource   string
	ActionID   string
	State      TargetState
	Running    bool
}

// Mandate 是 1b 项目执行归属存储提供的有效委托。在 1b 接入前，
// OwnershipResolver 的默认实现始终返回 ErrOwnershipUnavailable（缺权拒绝）。
type Mandate struct {
	ActorID         string
	ProjectID       string
	Role            ActorRole
	TaskID          string
	Generation      int64
	DecisionVersion int64
	Scopes          []string
	ExpiresAt       time.Time
	Revoked         bool
}

// 委托能力记号。
const (
	ScopeRead      = "read"
	ScopeManage    = "manage"
	ScopeTakeover  = "takeover"
	ScopeTerminal  = "terminal_manage"
	ScopeCrossNode = "cross_node"
	ScopeProject   = "project"
)

func (m Mandate) HasScope(scope string) bool {
	for _, candidate := range m.Scopes {
		if candidate == scope || candidate == "*" {
			return true
		}
	}
	return false
}

// Prohibition 是项目决定版本上的停止/禁令标记。目标端领取和实际开始前都要核对。
type Prohibition struct {
	ProjectID   string
	Action      Action
	ActionID    string
	TaskID      string
	Resource    string
	Generation  int64
	Active      bool
	Reason      string
	StopReceipt string
}

// MandateQuery 是向 1b 归属存储查询有效委托/禁令的输入。
type MandateQuery struct {
	Actor  ManagedActor
	Target Target
	Action Action
	Now    time.Time
}

// OwnershipResolver 是 1c 接入 1b 项目执行归属的窄接口。1b 尚未集成：
// 生产装配必须使用 UnavailableOwnership（拒绝所有需要委托的动作），
// 不能静默放行。
//
// TODO(1b 接入点): 用 1b ProjectOwnership 实现此接口：按 project_id 返回
// 有效委托（actor/scope/generation/decision_version/expiry）与该版本的停止禁令。
type OwnershipResolver interface {
	ResolveMandate(ctx context.Context, q MandateQuery) (Mandate, error)
	ActiveProhibitions(ctx context.Context, q MandateQuery) ([]Prohibition, error)
}

var (
	// ErrOwnershipUnavailable 表示 1b 归属接口尚未接入或查询不可用。
	ErrOwnershipUnavailable = errors.New("actionclass: ownership resolver unavailable (1b integration pending)")
	// ErrMandateMissing 表示没有有效委托。
	ErrMandateMissing = errors.New("actionclass: effective mandate missing")
	// ErrMandateStale 表示委托代次/决定版本过期或被撤销。
	ErrMandateStale = errors.New("actionclass: mandate stale or revoked")
	// ErrProhibited 表示存在有效的停止/禁令标记。
	ErrProhibited = errors.New("actionclass: action prohibited by active stop")
)

// UnavailableOwnership 是 1b 接入前的缺省实现：所有委托查询都拒绝。
type UnavailableOwnership struct{}

func (UnavailableOwnership) ResolveMandate(context.Context, MandateQuery) (Mandate, error) {
	return Mandate{}, ErrOwnershipUnavailable
}

func (UnavailableOwnership) ActiveProhibitions(context.Context, MandateQuery) ([]Prohibition, error) {
	return nil, ErrOwnershipUnavailable
}

// ProjectVerifier 是 controlsync.ProjectMap 的窄接口。VerifyRef 只核对身份与
// 修订，不能当作许可使用。
type ProjectVerifier interface {
	VerifyRef(ref controlsync.ProjectRef) error
}

// ApprovalVerifier 可选地核对审批卡是否已被消费（防重放）。nil 表示只依赖
// ApprovalBinding.Consumed 字段。
type ApprovalVerifier interface {
	ApprovalConsumed(ctx context.Context, approvalID string) (bool, error)
}

// Code 是共享的拒绝/放行原因，所有入口返回同一套语义。
type Code string

const (
	CodeAllow                      Code = "allow"
	CodeApprovalRequired           Code = "approval_required"
	CodeFailClosed                 Code = "fail_closed"
	CodeActorUnresolved            Code = "actor_unresolved"
	CodeOriginMismatch             Code = "origin_mismatch"
	CodeUnknownAction              Code = "unknown_action"
	CodeProjectVerifierUnavailable Code = "project_verifier_unavailable"
	CodeProjectRefRequired         Code = "project_ref_required"
	CodeProjectRefStale            Code = "project_ref_stale"
	CodeProjectRefMismatch         Code = "project_ref_mismatch"
	CodeProjectRefInvalid          Code = "project_ref_invalid"
	CodeScopeViolation             Code = "scope_violation"
	CodeOwnershipUnavailable       Code = "ownership_unavailable"
	CodeMandateMissing             Code = "mandate_missing"
	CodeMandateStale               Code = "mandate_stale"
	CodeProhibited                 Code = "prohibited"
	CodeTerminalRequiresExplicit   Code = "terminal_requires_explicit_resume"
	CodeIllegalState               Code = "illegal_state"
	CodeOperatorRequired           Code = "operator_identity_required"
	CodeApprovalSubjectMismatch    Code = "approval_subject_mismatch"
	CodeApprovalTargetMismatch     Code = "approval_target_mismatch"
	CodeApprovalActionMismatch     Code = "approval_action_mismatch"
	CodeApprovalParamsMismatch     Code = "approval_params_mismatch"
	CodeApprovalVersionMismatch    Code = "approval_version_mismatch"
	CodeApprovalExpired            Code = "approval_expired"
	CodeApprovalReplayed           Code = "approval_replayed"
	CodeApprovalInvalid            Code = "approval_invalid"
)

// Decision 是共享授权判定。Allowed=false 时 Code/Blockers/Next 说明原因与下一步。
type Decision struct {
	Allowed           bool
	Code              Code
	Layer             Layer
	NeedsApproval     bool
	ApprovalKind      string
	AuditRequired     bool
	MandateGeneration int64
	DecisionVersion   int64
	// Scopes 是本次授权依赖的有效委托作用域；目标端许可复核逐项核对。
	Scopes      []string
	Blockers    []string
	Next        string
	Message     string
	Consequence []R02Boundary
}

// Request 是一次授权请求。Actor 必须是服务端解析出的身份。
type Request struct {
	// Set by the local task gateway for a report POST only. DELETE shares
	// ActionTaskMessage, and must never receive this exemption.
	WorkerReport    bool `json:"-"`
	Actor           ManagedActor
	Claimed         *ClaimedSource // 不可信；只用于伪造检测
	Action          Action
	Target          Target
	Parameters      map[string]any
	DecisionVersion int64
	// ExplicitContinue 表示请求明确要求恢复终态任务的执行（R03）。
	ExplicitContinue bool
	// InternalAuthorization 表示「内部授权消息」，例如 Router/Worker 的内部许可。
	// 它满足不了 R02 的外部发布/删除等用户审批要求。
	InternalAuthorization bool
	Approval              *ApprovalBinding
}

func (r Request) cloneClaimed() *ClaimedSource { return r.Claimed.matcher() }

// LocalWorkerReport authorizes communication, not control of the target task.
func (r Request) LocalWorkerReport() bool {
	a, t := r.Actor, r.Target
	return r.WorkerReport && r.Action == ActionTaskMessage && a.Role == RoleWorker && a.Resolved &&
		(a.Source == SourceSessionChannel || a.Source == SourceManagedToken) &&
		a.UserID != "" && a.SessionKey != "" && a.RootID != "" && a.RootID == t.RootID &&
		a.NodeID == t.NodeID && t.TaskID != "" &&
		(t.ProjectRef.ProjectID == "" || (t.ProjectRef.RootID == t.RootID && t.ProjectRef.NodeID == t.NodeID))
}
