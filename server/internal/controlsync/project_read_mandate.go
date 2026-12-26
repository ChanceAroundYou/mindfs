package controlsync

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 只读委托窄入口（G-WTQ）：角色固定 router、作用域固定 read，
// 不接受任意 scope，也不带任务/会话身份。本入口只操作已存在的映射与负责人，
// 不自动创建映射或委托；签发复用 GrantWorkMandate（同代重签被拒，不能重放复活），
// 撤销复用 RevokeWorkMandate 并按期望代次防迟到撤销误伤新代次。
//
// 常量与 actionclass.RoleRouter / actionclass.ScopeRead 同值；本包不能导入
// actionclass（方向相反会成环），由 app 层测试钉住一致性。

const (
	// ProjectReadMandateRole 是只读委托固定角色（与 actionclass.RoleRouter 同值）。
	ProjectReadMandateRole = "router"
	// ProjectReadMandateScope 是只读委托固定作用域（与 actionclass.ScopeRead 同值）。
	ProjectReadMandateScope = "read"
)

var (
	// ErrProjectReadMandateInputInvalid 表示窄入口必填项缺失或非法。
	ErrProjectReadMandateInputInvalid = errors.New("controlsync: invalid project read mandate input")
	// ErrProjectReadMandateGenerationStale 表示操作针对旧代次；迟到撤销不得
	// 落到更新代次上。
	ErrProjectReadMandateGenerationStale = errors.New("controlsync: project read mandate generation stale")
)

func validateProjectReadMandateRef(ref ProjectRef) error {
	if strings.TrimSpace(ref.ProjectID) == "" || strings.TrimSpace(ref.NodeID) == "" ||
		strings.TrimSpace(ref.RootID) == "" || strings.TrimSpace(ref.RootInstance) == "" ||
		ref.Revision < 1 {
		return fmt.Errorf("%w: incomplete project ref %+v", ErrProjectReadMandateInputInvalid, ref)
	}
	return nil
}

// IssueProjectReadMandate 给已通过当前映射校验的项目签发只读委托。actorID 是
// 受管身份（由调用方对照权威负责人绑定）；generation 必须大于既有代次；
// expiresAt 必须是非零的未来时刻。返回落盘后的委托。
func IssueProjectReadMandate(idx *ProjectOwnerIndex, m *ProjectMap, ref ProjectRef,
	actorID string, generation int64, decisionVersion int64, expiresAt time.Time) (ProjectMandate, error) {
	if idx == nil {
		return ProjectMandate{}, errors.New("controlsync: project owner index not initialized")
	}
	if m == nil {
		return ProjectMandate{}, errors.New("controlsync: project map required")
	}
	if err := validateProjectReadMandateRef(ref); err != nil {
		return ProjectMandate{}, err
	}
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return ProjectMandate{}, fmt.Errorf("%w: actor id required", ErrProjectReadMandateInputInvalid)
	}
	if generation <= 0 {
		return ProjectMandate{}, fmt.Errorf("%w: generation must be positive", ErrProjectReadMandateInputInvalid)
	}
	if decisionVersion < 0 {
		return ProjectMandate{}, fmt.Errorf("%w: negative decision version", ErrProjectReadMandateInputInvalid)
	}
	expiresAt = expiresAt.UTC()
	if expiresAt.IsZero() || !expiresAt.After(time.Now().UTC()) {
		return ProjectMandate{}, fmt.Errorf("%w: expires_at must be a future instant", ErrProjectReadMandateInputInvalid)
	}
	in := ProjectMandate{
		ProjectID:       ref.ProjectID,
		ActorID:         actorID,
		Role:            ProjectReadMandateRole,
		Generation:      generation,
		DecisionVersion: decisionVersion,
		Scopes:          []string{ProjectReadMandateScope},
		ExpiresAt:       expiresAt,
	}
	return idx.GrantWorkMandate(m, ref, in)
}

// RevokeProjectReadMandate 按期望代次撤销只读委托。当前代次不等于期望代次时
// 拒绝（迟到撤销不落到新代次）；委托已撤销时幂等返回既有记录，不复活也不重复改写。
func RevokeProjectReadMandate(idx *ProjectOwnerIndex, ref ProjectRef,
	actorID string, expectedGeneration int64) (ProjectMandate, error) {
	if idx == nil {
		return ProjectMandate{}, errors.New("controlsync: project owner index not initialized")
	}
	if err := validateProjectReadMandateRef(ref); err != nil {
		return ProjectMandate{}, err
	}
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return ProjectMandate{}, fmt.Errorf("%w: actor id required", ErrProjectReadMandateInputInvalid)
	}
	if expectedGeneration <= 0 {
		return ProjectMandate{}, fmt.Errorf("%w: expected generation must be positive",
			ErrProjectReadMandateInputInvalid)
	}
	current, ok, err := idx.WorkMandate(ref.ProjectID, actorID, ProjectReadMandateRole, "", "")
	if err != nil {
		return ProjectMandate{}, err
	}
	if !ok {
		return ProjectMandate{}, fmt.Errorf("%w: %s", ErrProjectMandateNotFound, ref.ProjectID)
	}
	if current.Generation != expectedGeneration {
		return ProjectMandate{}, fmt.Errorf("%w: expected generation %d, current %d",
			ErrProjectReadMandateGenerationStale, expectedGeneration, current.Generation)
	}
	if current.Revoked {
		return current, nil
	}
	return idx.RevokeWorkMandate(ref.ProjectID, actorID, ProjectReadMandateRole, "", "")
}