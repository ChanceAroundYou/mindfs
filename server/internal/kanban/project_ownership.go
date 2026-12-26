package kanban

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// Project Router 1b 执行归属（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 设备库按节点独立；Task/Runflow/Node/工作区/执行事件留在原节点，归属引用复用
// controlsync.ProjectRef（节点 + 根 + 根实例 + 修订号）。映射与负责人索引都不是
// 访问许可，这里只存归属事实、待转发引用与目标收据，不实现 1c 的许可事务。
//
// 跨库边界：本地写入与待转发引用同事务落盘；送达只靠稳定 request_id 与目标收据
// 幂等，不假定分布式事务。断网时已授权的本地计算/观察与留言可继续本地落盘，
// 新授权、换负责人与未确认停止不得靠旧缓存生效。
type ProjectOwnership struct {
	store  *TaskStore
	nodeID string
	link   ProjectPrimaryLink
	now    func() time.Time
}

// ProjectPrimaryLink 是节点到主控（或转发目标）的可丢包链路。
// ProjectLinkAvailable 让断网时不发起调用（不把「离线」误记成一次投递尝试）；
// DeliverProjectForward 可能已让目标应用成功却丢掉回执，调用方必须用同一
// request_id 重试，由目标收据保证只应用一次。
type ProjectPrimaryLink interface {
	ProjectLinkAvailable() bool
	DeliverProjectForward(ctx context.Context, env ProjectForwardEnvelope) (ProjectReceipt, error)
}

var (
	// ErrProjectPrimaryUnavailable 表示主控当前不可达，不能取得新授权或同步变更。
	ErrProjectPrimaryUnavailable = errors.New("project ownership: primary unavailable")
	// ErrProjectDecisionVersionConflict 表示项目决定写入的预期版本已过期。
	ErrProjectDecisionVersionConflict = errors.New("project ownership: decision version conflict")
	// ErrProjectRequestConflict 表示同一 request_id 携带了不同内容。
	ErrProjectRequestConflict = errors.New("project ownership: request id conflict")
	// ErrProjectActionNotAuthorized 表示本地没有该动作的既有授权记录。
	ErrProjectActionNotAuthorized = errors.New("project ownership: action not authorized")
	// ErrProjectActionStopped 表示目标已确认停止该动作。
	ErrProjectActionStopped = errors.New("project ownership: action stopped")
	// ErrProjectTargetMismatch 表示停止目标与本地节点/根引用不匹配。
	ErrProjectTargetMismatch = errors.New("project ownership: stop target mismatch")
	// ErrProjectRequestNotFound 表示请求号没有对应记录。
	ErrProjectRequestNotFound = errors.New("project ownership: request not found")
	// ErrProjectInvalidRef 表示项目引用缺字段、修订号非法或不属于本地节点。
	ErrProjectInvalidRef = errors.New("project ownership: invalid project reference")
	// ErrProjectInvalidRequest 表示请求缺必填字段。
	ErrProjectInvalidRequest = errors.New("project ownership: invalid request")
)

// ProjectForwardEnvelope 是跨库转发的稳定请求：请求号由发起端生成并沿用，
// payload_hash 绑定内容，目标按请求号与收据去重。
type ProjectForwardEnvelope struct {
	RequestID    string    `json:"request_id"`
	ProjectID    string    `json:"project_id"`
	NodeID       string    `json:"node_id"`
	RootID       string    `json:"root_id"`
	RootInstance string    `json:"root_instance"`
	Revision     int64     `json:"revision"`
	Kind         string    `json:"kind"`
	PayloadJSON  string    `json:"payload_json"`
	PayloadHash  string    `json:"payload_hash"`
	CreatedAt    time.Time `json:"created_at"`
}

// ProjectReceipt 是目标端持久化的收据；同一请求号重放返回原收据。
type ProjectReceipt struct {
	RequestID   string    `json:"request_id"`
	ProjectID   string    `json:"project_id"`
	NodeID      string    `json:"node_id"`
	RootID      string    `json:"root_id"`
	Kind        string    `json:"kind"`
	PayloadHash string    `json:"payload_hash"`
	ReceiptJSON string    `json:"receipt_json"`
	AppliedAt   time.Time `json:"applied_at"`
}

const (
	projectForwardPending   = "pending"
	projectForwardDelivered = "delivered"
	projectForwardUnknown   = "unknown"

	projectForwardKindMessage     = "message"
	projectForwardKindObservation = "observation"
	projectForwardKindActionReq   = "action_request"
	projectForwardKindOwnerChange = "owner_change"
	projectForwardKindDecision    = "decision"
)

// ProjectForwardRef 是发送端一条待转发/已转发/冻结的引用。
type ProjectForwardRef struct {
	ProjectForwardEnvelope
	State       string
	Attempts    int
	ReceiptJSON string
	UpdatedAt   time.Time
	DeliveredAt time.Time
}

// ProjectForwardResult 是一次断点补传的计数。
type ProjectForwardResult struct {
	Delivered int
	Pending   int
	Frozen    int
}

// ProjectEntityRef 把原节点上的实体（Task/Runflow/Node/工作区/事件）绑定到项目引用。
type ProjectEntityRef struct {
	ProjectID    string
	NodeID       string
	RootID       string
	RootInstance string
	Revision     int64
	Kind         string
	EntityID     string
	CreatedAt    time.Time
}

// ProjectOwner 是项目负责人的本地记录/镜像；负责人是逻辑身份，不是会话编号。
type ProjectOwner struct {
	ProjectID       string
	OwnerID         string
	NodeID          string
	RootID          string
	RootInstance    string
	Revision        int64
	DecisionVersion int64
	UpdatedAt       time.Time
}

// ProjectAuthorizedAction 记录此前已获授权的在途动作，不构成新授权。
type ProjectAuthorizedAction struct {
	ActionID string
	Scope    string
}

// ProjectActionRequest 是节点请求主控为新动作授权的稳定请求。
// 新字段均为可选且 omitempty：旧调用方的 JSON 与载荷哈希保持原样。
type ProjectActionRequest struct {
	RequestID string
	ActionID  string
	Scope     string

	ActorID           string `json:",omitempty"`
	TaskID            string `json:",omitempty"`
	CutoverGeneration int64  `json:",omitempty"`
	PilotExpiresNS    int64  `json:",omitempty"`
	GraphDigest       string `json:",omitempty"`
	ActionSeq         *int   `json:",omitempty"`
}

// ProjectOwnerChange 是请求更换项目负责人的稳定请求。
type ProjectOwnerChange struct {
	RequestID string
	OwnerID   string
}

// ProjectMessage 是本地留言；Delivered/ForwardState 由待转发引用推导，不虚报送达。
type ProjectMessage struct {
	RequestID    string
	TaskID       string
	Body         string
	CreatedAt    time.Time
	ForwardState string
	Delivered    bool
}

// ProjectObservation 是已授权本地计算/观察的落盘记录。
type ProjectObservation struct {
	RequestID    string
	ActionID     string
	Summary      string
	ResultJSON   string
	CreatedAt    time.Time
	ForwardState string
	Delivered    bool
}

// ProjectDecisionWrite 是主控按版本条件写入项目决定的请求。
type ProjectDecisionWrite struct {
	RequestID       string
	DecisionID      string
	ExpectedVersion int64
	Kind            string
	PayloadJSON     string
}

// ProjectDecision 是已落盘的项目决定版本。
type ProjectDecision struct {
	ProjectID   string
	DecisionID  string
	Version     int64
	RequestID   string
	Kind        string
	PayloadJSON string
	CreatedAt   time.Time
}

// ProjectStopRequest 是停止要求：Reachable=true 表示目标就是本节点且可达，
// 就地核对引用后确认；否则只记为未确认，不能报告已停。
type ProjectStopRequest struct {
	RequestID    string
	ActionID     string
	TargetNodeID string
	TargetRootID string
	Reachable    bool
}

// ProjectStop 是停止记录/回执。
type ProjectStop struct {
	RequestID    string
	ProjectID    string
	NodeID       string
	RootID       string
	RootInstance string
	Revision     int64
	ActionID     string
	TargetNodeID string
	TargetRootID string
	State        string
	Confirmed    bool
	CreatedAt    time.Time
	ConfirmedAt  time.Time
}

func NewProjectOwnership(store *TaskStore, nodeID string, link ProjectPrimaryLink) *ProjectOwnership {
	own := &ProjectOwnership{store: store, nodeID: strings.TrimSpace(nodeID), link: link, now: time.Now}
	if store != nil && store.now != nil {
		own.now = store.now
	}
	return own
}

// PrimaryAvailable 报告主控链路是否可用于取得新授权；未配置链路（单机本地
// 模式）视为可用，显式链路断开时为新授权 fail-closed。
func (o *ProjectOwnership) PrimaryAvailable() bool {
	if o == nil || o.link == nil {
		return true
	}
	return o.link.ProjectLinkAvailable()
}

func (o *ProjectOwnership) SetLink(link ProjectPrimaryLink) {
	if o != nil {
		o.link = link
	}
}

func (o *ProjectOwnership) clockNow() time.Time {
	if o != nil && o.now != nil {
		return o.now().UTC()
	}
	return time.Now().UTC()
}

func validateProjectRef(ref projectref.ProjectRef) error {
	if strings.TrimSpace(ref.ProjectID) == "" || strings.TrimSpace(ref.NodeID) == "" ||
		strings.TrimSpace(ref.RootID) == "" || strings.TrimSpace(ref.RootInstance) == "" || ref.Revision < 1 {
		return fmt.Errorf("%w: %+v", ErrProjectInvalidRef, ref)
	}
	return nil
}

func (o *ProjectOwnership) requireLocalRef(ref projectref.ProjectRef) error {
	if err := validateProjectRef(ref); err != nil {
		return err
	}
	if o == nil || o.store == nil || o.store.db == nil {
		return errors.New("project ownership: store not initialized")
	}
	if strings.TrimSpace(o.nodeID) == "" || ref.NodeID != o.nodeID {
		return fmt.Errorf("%w: ref node %q does not match local node %q", ErrProjectInvalidRef, ref.NodeID, o.nodeID)
	}
	return nil
}

func projectPayloadHash(payload string) string {
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func newProjectEnvelope(ref projectref.ProjectRef, requestID, kind, payloadJSON string, now time.Time) ProjectForwardEnvelope {
	env := ProjectForwardEnvelope{
		RequestID: strings.TrimSpace(requestID), ProjectID: ref.ProjectID, NodeID: ref.NodeID,
		RootID: ref.RootID, RootInstance: ref.RootInstance, Revision: ref.Revision,
		Kind: kind, PayloadJSON: payloadJSON, CreatedAt: now.UTC(),
	}
	env.PayloadHash = projectPayloadHash(payloadJSON)
	return env
}

func validateProjectEnvelope(env ProjectForwardEnvelope) error {
	if strings.TrimSpace(env.RequestID) == "" || strings.TrimSpace(env.ProjectID) == "" ||
		strings.TrimSpace(env.NodeID) == "" || strings.TrimSpace(env.RootID) == "" ||
		strings.TrimSpace(env.RootInstance) == "" || env.Revision < 1 || strings.TrimSpace(env.Kind) == "" {
		return fmt.Errorf("%w: envelope missing required fields", ErrProjectInvalidRequest)
	}
	return nil
}

func projectReceiptJSON(requestID string) string {
	return fmt.Sprintf(`{"applied":true,"request_id":%q}`, requestID)
}

func formatProjectTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseProjectTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}
