package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 4a 持久等待与回执恢复（G-WTQ，docs/plans/2026-12-23-task-lifecycle.md）。
//
// 等待是责任节点上的持久记录，不是会话运行状态：登记先落库，再查当前快照并
// 补读登记窗口，因此先回复后登记、登记瞬间完成都不会漏唤醒。条件命中、已见游标
// 与待投递引用在同一事务提交；唤醒账本复用 router_event_lifecycle 的 CAS 认领、
// 到期过滤、租约回收与终态清理语义。
//
// 4b 的可复验接口：
//   - 自定义观察源实现 ProjectWaitObserver（SnapshotWait / BackfillWait），通过
//     WaitSet.RegisterObserver 注册；外部状态、Router 事件与远端检查不需要改本包表结构。
//   - 单次事件用 WaitSet.ObserveSource 或 ProjectWaitStore.ApplyObservation 送入；
//     收件与投递收据可直接用 WaitSet.ObserveInboxReceipt / ObserveDeliveryReceipt。
//   - 持久等待跨重启保留；PauseWait 只暂停结算与唤醒，ResumeWait 按已记录命中结算。
//   - 唤醒消费者按 ListPendingWakeups → ClaimWakeup → CompleteWakeup（失败用
//     RetryWakeup）驱动，启动对账用 RecoverClaimedWakeups，租约兜底用
//     ReclaimStaleWakeups，清理用 PruneWakeups。
type ProjectWaitStatus string

const (
	ProjectWaitStatusWaiting   ProjectWaitStatus = "waiting"
	ProjectWaitStatusSatisfied ProjectWaitStatus = "satisfied"
	ProjectWaitStatusException ProjectWaitStatus = "exception"
	ProjectWaitStatusCancelled ProjectWaitStatus = "cancelled"
)

type ProjectWaitMode string

const (
	ProjectWaitModeAny ProjectWaitMode = "any"
	ProjectWaitModeAll ProjectWaitMode = "all"
)

type ProjectWaitConditionStatus string

const (
	ProjectWaitConditionPending   ProjectWaitConditionStatus = "pending"
	ProjectWaitConditionSatisfied ProjectWaitConditionStatus = "satisfied"
	ProjectWaitConditionException ProjectWaitConditionStatus = "exception"
	ProjectWaitConditionCancelled ProjectWaitConditionStatus = "cancelled"
)

type ProjectWaitSourceKind string

const (
	ProjectWaitSourceInboxReceipt    ProjectWaitSourceKind = "inbox_receipt"
	ProjectWaitSourceDeliveryReceipt ProjectWaitSourceKind = "delivery_receipt"
	ProjectWaitSourceRouterEvent     ProjectWaitSourceKind = "router_event"
	ProjectWaitSourceExternal        ProjectWaitSourceKind = "external"
)

type ProjectWaitObservationStatus string

const (
	ProjectWaitObservationPending   ProjectWaitObservationStatus = "pending"
	ProjectWaitObservationSatisfied ProjectWaitObservationStatus = "satisfied"
	ProjectWaitObservationException ProjectWaitObservationStatus = "exception"
)

type ProjectWaitWakeupStatus string

const (
	ProjectWaitWakeupPending   ProjectWaitWakeupStatus = "pending"
	ProjectWaitWakeupClaimed   ProjectWaitWakeupStatus = "claimed"
	ProjectWaitWakeupDone      ProjectWaitWakeupStatus = "done"
	ProjectWaitWakeupFailed    ProjectWaitWakeupStatus = "failed"
	ProjectWaitWakeupCancelled ProjectWaitWakeupStatus = "cancelled"
)

var (
	ErrProjectWaitNotFound       = errors.New("project wait: not found")
	ErrProjectWaitInvalid        = errors.New("project wait: invalid")
	ErrProjectWaitTerminal       = errors.New("project wait: terminal")
	ErrProjectWaitSourceMismatch = errors.New("project wait: observation source mismatch")
	ErrProjectWaitConflict       = errors.New("project wait: registration conflict")
	ErrProjectWaitWakeupNotFound = errors.New("project wait: wakeup not found")
)

func projectWaitInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProjectWaitInvalid, fmt.Sprintf(format, args...))
}

// ProjectWait 是责任节点上的持久等待记录。Cursor 是最近一次已应用观察的变化
// 版本；TargetJSON 是条件结算后继续推进的后续目标，原样交给唤醒消费者。
type ProjectWait struct {
	WaitID               string                 `json:"wait_id"`
	RootID               string                 `json:"root_id"`
	ProjectID            string                 `json:"project_id,omitempty"`
	SessionKey           string                 `json:"session_key,omitempty"`
	TaskID               string                 `json:"task_id,omitempty"`
	OwnerRef             string                 `json:"owner_ref"`
	RunID                string                 `json:"run_id,omitempty"`
	Mode                 ProjectWaitMode        `json:"mode"`
	Paused               bool                   `json:"paused"`
	Status               ProjectWaitStatus      `json:"status"`
	Cursor               string                 `json:"cursor,omitempty"`
	Target               json.RawMessage        `json:"target,omitempty"`
	TriggerSourceKind    ProjectWaitSourceKind  `json:"trigger_source_kind,omitempty"`
	TriggerSourceID      string                 `json:"trigger_source_id,omitempty"`
	TriggerChangeVersion string                 `json:"trigger_change_version,omitempty"`
	TriggerReason        string                 `json:"trigger_reason,omitempty"`
	TriggerEvidenceJSON  string                 `json:"trigger_evidence_json,omitempty"`
	CreatedAt            time.Time              `json:"created_at"`
	UpdatedAt            time.Time              `json:"updated_at"`
	SettledAt            time.Time              `json:"settled_at,omitempty"`
	Conditions           []ProjectWaitCondition `json:"conditions,omitempty"`
}

// ProjectWaitCondition 观察一个来源身份（SourceKind+SourceID）在指定 Run 上的
// 变化。SeenVersion 是该条件已见位置；Expect 由观察源解释，例如期望的终态或谓词。
type ProjectWaitCondition struct {
	ConditionID  string                     `json:"condition_id"`
	WaitID       string                     `json:"wait_id"`
	Position     int                        `json:"position"`
	SourceKind   ProjectWaitSourceKind      `json:"source_kind"`
	SourceID     string                     `json:"source_id"`
	RunID        string                     `json:"run_id,omitempty"`
	Expect       string                     `json:"expect,omitempty"`
	Status       ProjectWaitConditionStatus `json:"status"`
	SeenVersion  string                     `json:"seen_version,omitempty"`
	Reason       string                     `json:"reason,omitempty"`
	EvidenceJSON string                     `json:"evidence_json,omitempty"`
	CreatedAt    time.Time                  `json:"created_at"`
	UpdatedAt    time.Time                  `json:"updated_at"`
	SettledAt    time.Time                  `json:"settled_at,omitempty"`
}

// ProjectWaitObservation 是观察源对条件当前状态或一次变化的描述。ChangeVersion
// 是去重与游标键；Status=pending 表示只推进已见位置，不命中条件。
type ProjectWaitObservation struct {
	SourceKind    ProjectWaitSourceKind        `json:"source_kind"`
	SourceID      string                       `json:"source_id"`
	RunID         string                       `json:"run_id,omitempty"`
	ChangeVersion string                       `json:"change_version"`
	Status        ProjectWaitObservationStatus `json:"status"`
	Reason        string                       `json:"reason,omitempty"`
	EvidenceJSON  string                       `json:"evidence_json,omitempty"`
}

// ProjectWaitObserver 是 4b 与内置回执源共用的观察适配器接口。SnapshotWait 返回
// 当前快照（found=false 表示来源尚未出现）；BackfillWait 返回条件已见版本之后、
// 登记窗口内的事件。两者都必须无模型调用、可重复执行。
type ProjectWaitObserver interface {
	SnapshotWait(ctx context.Context, cond ProjectWaitCondition) (ProjectWaitObservation, bool, error)
	BackfillWait(ctx context.Context, cond ProjectWaitCondition) ([]ProjectWaitObservation, error)
}

// ProjectWaitConditionSpec 是登记等待时的条件输入。
type ProjectWaitConditionSpec struct {
	ConditionID string
	SourceKind  ProjectWaitSourceKind
	SourceID    string
	RunID       string
	Expect      string
	SeenVersion string
}

// ProjectWaitRegistration 登记一个持久等待。WaitID 若为空会生成新号；同号重登
// 幂等返回已有等待。Paused 可在登记时直接带上，暂停期间命中只记录不结算。
type ProjectWaitRegistration struct {
	WaitID     string
	RootID     string
	ProjectID  string
	SessionKey string
	TaskID     string
	OwnerRef   string
	RunID      string
	Mode       ProjectWaitMode
	Paused     bool
	Cursor     string
	Target     json.RawMessage
	Conditions []ProjectWaitConditionSpec
}

// ProjectWaitWakeup 是结算后与条件命中同事务写入的待投递引用。它按
// (WaitID, SourceKind, SourceID, ChangeVersion) 去重，并带有独立领取租约。
type ProjectWaitWakeup struct {
	WakeupID      string                  `json:"wakeup_id"`
	WaitID        string                  `json:"wait_id"`
	RootID        string                  `json:"root_id"`
	ProjectID     string                  `json:"project_id,omitempty"`
	SessionKey    string                  `json:"session_key,omitempty"`
	TaskID        string                  `json:"task_id,omitempty"`
	OwnerRef      string                  `json:"owner_ref"`
	RunID         string                  `json:"run_id,omitempty"`
	Target        json.RawMessage         `json:"target,omitempty"`
	SourceKind    ProjectWaitSourceKind   `json:"source_kind"`
	SourceID      string                  `json:"source_id"`
	ChangeVersion string                  `json:"change_version"`
	Outcome       ProjectWaitStatus       `json:"outcome"`
	Reason        string                  `json:"reason,omitempty"`
	Status        ProjectWaitWakeupStatus `json:"status"`
	Attempts      int                     `json:"attempts"`
	ClaimedBy     string                  `json:"claimed_by,omitempty"`
	ClaimedAt     string                  `json:"claimed_at,omitempty"`
	DueAt         string                  `json:"due_at"`
	LastError     string                  `json:"last_error,omitempty"`
	CreatedAt     string                  `json:"created_at"`
	UpdatedAt     string                  `json:"updated_at"`
	CompletedAt   string                  `json:"completed_at,omitempty"`
}

// ProjectWaitListFilter 只用于诊断与 4b 恢复查询；空字段表示不过滤。
type ProjectWaitListFilter struct {
	RootID     string
	SessionKey string
	TaskID     string
	OwnerRef   string
	Status     ProjectWaitStatus
}

func (r ProjectWaitRegistration) normalized() (ProjectWaitRegistration, error) {
	r.WaitID = strings.TrimSpace(r.WaitID)
	r.RootID = strings.TrimSpace(r.RootID)
	r.ProjectID = strings.TrimSpace(r.ProjectID)
	r.SessionKey = strings.TrimSpace(r.SessionKey)
	r.TaskID = strings.TrimSpace(r.TaskID)
	r.OwnerRef = strings.TrimSpace(r.OwnerRef)
	r.RunID = strings.TrimSpace(r.RunID)
	r.Cursor = strings.TrimSpace(r.Cursor)
	if r.RootID == "" {
		return r, projectWaitInvalid("root id required")
	}
	if r.OwnerRef == "" {
		return r, projectWaitInvalid("owner reference required")
	}
	if r.Mode == "" {
		r.Mode = ProjectWaitModeAny
	}
	if r.Mode != ProjectWaitModeAny && r.Mode != ProjectWaitModeAll {
		return r, projectWaitInvalid("unsupported wait mode %q", r.Mode)
	}
	if len(r.Conditions) == 0 {
		return r, projectWaitInvalid("at least one condition required")
	}
	seen := make(map[string]struct{}, len(r.Conditions))
	for i := range r.Conditions {
		c := &r.Conditions[i]
		c.ConditionID = strings.TrimSpace(c.ConditionID)
		c.SourceKind = ProjectWaitSourceKind(strings.TrimSpace(string(c.SourceKind)))
		c.SourceID = strings.TrimSpace(c.SourceID)
		c.RunID = strings.TrimSpace(c.RunID)
		if c.RunID == "" {
			c.RunID = r.RunID
		}
		c.Expect = strings.TrimSpace(c.Expect)
		c.SeenVersion = strings.TrimSpace(c.SeenVersion)
		if c.ConditionID == "" {
			return r, projectWaitInvalid("condition %d id required", i)
		}
		if _, dup := seen[c.ConditionID]; dup {
			return r, projectWaitInvalid("duplicate condition %q", c.ConditionID)
		}
		seen[c.ConditionID] = struct{}{}
		if c.SourceKind == "" || c.SourceID == "" {
			return r, projectWaitInvalid("condition %q requires source kind and source id", c.ConditionID)
		}
	}
	target := strings.TrimSpace(string(r.Target))
	if target == "" {
		r.Target = json.RawMessage(`{}`)
	} else if !json.Valid([]byte(target)) {
		return r, projectWaitInvalid("target must be valid json")
	} else {
		r.Target = json.RawMessage(target)
	}
	return r, nil
}

func normalizeProjectWaitObservation(obs ProjectWaitObservation) (ProjectWaitObservation, error) {
	obs.SourceKind = ProjectWaitSourceKind(strings.TrimSpace(string(obs.SourceKind)))
	obs.SourceID = strings.TrimSpace(obs.SourceID)
	obs.RunID = strings.TrimSpace(obs.RunID)
	obs.ChangeVersion = strings.TrimSpace(obs.ChangeVersion)
	obs.Reason = strings.TrimSpace(obs.Reason)
	obs.EvidenceJSON = strings.TrimSpace(obs.EvidenceJSON)
	if obs.SourceKind == "" || obs.SourceID == "" {
		return obs, projectWaitInvalid("observation requires source kind and source id")
	}
	if obs.ChangeVersion == "" {
		return obs, projectWaitInvalid("observation change version required")
	}
	if obs.Status == "" {
		obs.Status = ProjectWaitObservationPending
	}
	switch obs.Status {
	case ProjectWaitObservationPending, ProjectWaitObservationSatisfied, ProjectWaitObservationException:
	default:
		return obs, projectWaitInvalid("unsupported observation status %q", obs.Status)
	}
	if obs.EvidenceJSON != "" && !json.Valid([]byte(obs.EvidenceJSON)) {
		return obs, projectWaitInvalid("observation evidence must be valid json")
	}
	return obs, nil
}
