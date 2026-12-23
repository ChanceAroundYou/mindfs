package actionclass

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 审批绑定：主体、目标、动作、参数与版本缺一不可。审批本身不能把非法
// 状态变更变合法（见 Authorizer 的顺序），也不能被重放二次执行。
type ApprovalBinding struct {
	ApprovalID        string
	ActorKey          string
	SubjectUserID     string
	TargetNode        string
	ProjectID         string
	RootID            string
	RootInstance      string
	Action            Action
	ParamsDigest      string
	DecisionVersion   int64
	MandateGeneration int64
	ApprovedBy        string
	ApprovedAt        time.Time
	ExpiresAt         time.Time
	Consumed          bool
}

// ApprovalError 带共享拒绝码，供各入口映射为相同语义。
type ApprovalError struct {
	Code Code
	Msg  string
}

func (e *ApprovalError) Error() string { return e.Msg }

// ParamsDigest 规范化计算动作参数摘要；nil 与空 map 视为同一摘要。
func ParamsDigest(params map[string]any) (string, error) {
	if len(params) == 0 {
		return digestJSON(map[string]any{})
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return "", fmt.Errorf("actionclass: encode parameters: %w", err)
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return "", fmt.Errorf("actionclass: normalize parameters: %w", err)
	}
	return digestJSON(normalized)
}

func digestJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// VerifyApproval 核对呈交的审批是否绑定到当前主体、目标、动作、参数及版本，
// 并拒绝过期、已消费或被重放的审批。
func VerifyApproval(ctx context.Context, req Request, class ActionClass, mandate Mandate, now time.Time, consumed ApprovalVerifier) error {
	b := req.Approval
	if b == nil || strings.TrimSpace(b.ApprovalID) == "" {
		return &ApprovalError{Code: CodeApprovalInvalid, Msg: "approval binding missing"}
	}
	if b.Consumed {
		return &ApprovalError{Code: CodeApprovalReplayed, Msg: "approval already consumed"}
	}
	if consumed != nil {
		used, err := consumed.ApprovalConsumed(ctx, b.ApprovalID)
		if err != nil {
			return &ApprovalError{Code: CodeApprovalInvalid, Msg: "approval consumption check failed"}
		}
		if used {
			return &ApprovalError{Code: CodeApprovalReplayed, Msg: "approval already consumed"}
		}
	}
	if strings.TrimSpace(b.ApprovedBy) == "" || b.ApprovedAt.IsZero() {
		return &ApprovalError{Code: CodeApprovalInvalid, Msg: "approval has no user decision"}
	}
	if b.ActorKey != req.Actor.Key() || b.SubjectUserID != req.Actor.UserID {
		return &ApprovalError{Code: CodeApprovalSubjectMismatch, Msg: "approval bound to another subject"}
	}
	if b.TargetNode != targetNode(req, mandate) ||
		b.ProjectID != req.Target.ProjectRef.ProjectID ||
		b.RootID != req.Target.ProjectRef.RootID ||
		b.RootInstance != req.Target.ProjectRef.RootInstance {
		return &ApprovalError{Code: CodeApprovalTargetMismatch, Msg: "approval bound to another target"}
	}
	if b.Action != req.Action {
		return &ApprovalError{Code: CodeApprovalActionMismatch, Msg: "approval bound to another action"}
	}
	wantDigest, err := ParamsDigest(req.Parameters)
	if err != nil {
		return &ApprovalError{Code: CodeApprovalInvalid, Msg: "cannot digest request parameters"}
	}
	if b.ParamsDigest != wantDigest {
		return &ApprovalError{Code: CodeApprovalParamsMismatch, Msg: "approval bound to different parameters"}
	}
	if b.DecisionVersion != req.DecisionVersion || b.MandateGeneration != mandate.Generation {
		return &ApprovalError{Code: CodeApprovalVersionMismatch, Msg: "approval bound to another decision or mandate version"}
	}
	if !b.ExpiresAt.IsZero() && !now.Before(b.ExpiresAt) {
		return &ApprovalError{Code: CodeApprovalExpired, Msg: "approval expired"}
	}
	_ = class
	return nil
}

func targetNode(req Request, mandate Mandate) string {
	if strings.TrimSpace(req.Target.NodeID) != "" {
		return req.Target.NodeID
	}
	return req.Actor.NodeID
}
