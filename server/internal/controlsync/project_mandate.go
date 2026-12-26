package controlsync

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 1c 有效委托（G-WTQ）。委托挂在控制端负责人索引旁：
// 记录受管身份、作用域、代次、决定版本与过期时间；它是访问许可的唯一来源，
// 项目映射与负责人本身不构成许可。撤销保留记录并置 Revoked，重签必须提升代次。

var (
	// ErrProjectMandateInvalid 表示委托缺少必填字段或版本非法。
	ErrProjectMandateInvalid = errors.New("controlsync: invalid project mandate")
	// ErrProjectMandateNotFound 表示没有匹配的委托记录。
	ErrProjectMandateNotFound = errors.New("controlsync: project mandate not found")
)

// ProjectMandate 是某项目对某受管身份/角色的有效委托。
type ProjectMandate struct {
	ProjectID       string    `json:"project_id"`
	ActorID         string    `json:"actor_id"`
	Role            string    `json:"role"`
	TaskID          string    `json:"task_id,omitempty"`
	SessionKey      string    `json:"session_key,omitempty"`
	Generation      int64     `json:"generation"`
	DecisionVersion int64     `json:"decision_version"`
	Scopes          []string  `json:"scopes"`
	ExpiresAt       time.Time `json:"expires_at"`
	Revoked         bool      `json:"revoked,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func projectMandateKey(projectID, actorID, role, taskID, sessionKey string) string {
	return strings.TrimSpace(projectID) + "\x00" + strings.TrimSpace(actorID) + "\x00" +
		strings.TrimSpace(role) + "\x00" + strings.TrimSpace(taskID) + "\x00" + strings.TrimSpace(sessionKey)
}

func validateProjectMandate(in ProjectMandate) error {
	if strings.TrimSpace(in.ProjectID) == "" || strings.TrimSpace(in.ActorID) == "" ||
		strings.TrimSpace(in.Role) == "" || in.Generation <= 0 || len(in.Scopes) == 0 {
		return fmt.Errorf("%w: project/actor/role/generation/scopes required", ErrProjectMandateInvalid)
	}
	for _, scope := range in.Scopes {
		if strings.TrimSpace(scope) == "" {
			return fmt.Errorf("%w: empty scope", ErrProjectMandateInvalid)
		}
	}
	return nil
}

// GrantWorkMandate 写入/替换一条有效委托；引用必须通过当前活动映射校验。
// 同一上下文重签必须提升代次，旧代次不能复活。
func (idx *ProjectOwnerIndex) GrantWorkMandate(m *ProjectMap, ref ProjectRef, in ProjectMandate) (ProjectMandate, error) {
	if idx == nil {
		return ProjectMandate{}, errors.New("controlsync: project owner index not initialized")
	}
	if m == nil {
		return ProjectMandate{}, errors.New("controlsync: project map required")
	}
	if err := m.VerifyRef(ref); err != nil {
		return ProjectMandate{}, err
	}
	in.ProjectID = ref.ProjectID
	in.ActorID = strings.TrimSpace(in.ActorID)
	in.Role = strings.TrimSpace(in.Role)
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.SessionKey = strings.TrimSpace(in.SessionKey)
	if err := validateProjectMandate(in); err != nil {
		return ProjectMandate{}, err
	}

	idx.mu.Lock()
	defer idx.mu.Unlock()
	owner, ok := idx.data.Owners[ref.ProjectID]
	if !ok {
		return ProjectMandate{}, fmt.Errorf("%w: %s", ErrProjectOwnerNotFound, ref.ProjectID)
	}
	if owner.NodeID != ref.NodeID || owner.RootID != ref.RootID ||
		owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
		return ProjectMandate{}, fmt.Errorf("%w: owner binding does not match project ref", ErrProjectRefStale)
	}
	key := projectMandateKey(in.ProjectID, in.ActorID, in.Role, in.TaskID, in.SessionKey)
	if existing, found := idx.data.Mandates[key]; found && in.Generation <= existing.Generation {
		return ProjectMandate{}, fmt.Errorf("%w: generation %d must exceed %d",
			ErrProjectMandateInvalid, in.Generation, existing.Generation)
	}
	next := idx.data.clone()
	in.Scopes = append([]string(nil), in.Scopes...)
	in.UpdatedAt = time.Now().UTC()
	next.Mandates[key] = in
	if err := idx.persistLocked(next); err != nil {
		return ProjectMandate{}, err
	}
	idx.data = next
	return in, nil
}

// WorkMandate 按上下文精确查找委托（含已撤销/已过期记录，由调用方判定）。
func (idx *ProjectOwnerIndex) WorkMandate(projectID, actorID, role, taskID, sessionKey string) (ProjectMandate, bool, error) {
	if idx == nil {
		return ProjectMandate{}, false, errors.New("controlsync: project owner index not initialized")
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	mandate, ok := idx.data.Mandates[projectMandateKey(projectID, actorID, role, taskID, sessionKey)]
	if ok {
		mandate.Scopes = append([]string(nil), mandate.Scopes...)
	}
	return mandate, ok, nil
}

// RevokeWorkMandate 撤销匹配的委托并保留记录（重放时仍可见 Revoked）。
func (idx *ProjectOwnerIndex) RevokeWorkMandate(projectID, actorID, role, taskID, sessionKey string) (ProjectMandate, error) {
	if idx == nil {
		return ProjectMandate{}, errors.New("controlsync: project owner index not initialized")
	}
	return idx.revokeWorkMandate(projectID, actorID, role, taskID, sessionKey, 0, nil)
}

// RevokeWorkMandateAtGeneration 在同一锁内比较代次并撤销，避免迟到撤销误伤新代次。
func (idx *ProjectOwnerIndex) RevokeWorkMandateAtGeneration(projectID, actorID, role, taskID, sessionKey string, generation int64) (ProjectMandate, error) {
	if idx == nil {
		return ProjectMandate{}, errors.New("controlsync: project owner index not initialized")
	}
	if generation <= 0 {
		return ProjectMandate{}, fmt.Errorf("%w: generation must be positive", ErrProjectMandateInvalid)
	}
	return idx.revokeWorkMandate(projectID, actorID, role, taskID, sessionKey, generation, nil)
}

func (idx *ProjectOwnerIndex) revokeWorkMandate(projectID, actorID, role, taskID, sessionKey string, generation int64, ref *ProjectRef) (ProjectMandate, error) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if ref != nil {
		owner, ok := idx.data.Owners[projectID]
		if !ok || owner.OwnerID != actorID || owner.NodeID != ref.NodeID || owner.RootID != ref.RootID || owner.RootInstance != ref.RootInstance || owner.Revision != ref.Revision {
			return ProjectMandate{}, fmt.Errorf("%w: read mandate owner binding changed", ErrProjectRefStale)
		}
	}
	key := projectMandateKey(projectID, actorID, role, taskID, sessionKey)
	existing, ok := idx.data.Mandates[key]
	if !ok {
		return ProjectMandate{}, fmt.Errorf("%w: %s", ErrProjectMandateNotFound, projectID)
	}
	if generation > 0 && existing.Generation != generation {
		return ProjectMandate{}, fmt.Errorf("%w: expected generation %d, current %d", ErrProjectReadMandateGenerationStale, generation, existing.Generation)
	}
	if generation > 0 && existing.Revoked {
		existing.Scopes = append([]string(nil), existing.Scopes...)
		return existing, nil
	}
	next := idx.data.clone()
	existing.Revoked = true
	existing.UpdatedAt = time.Now().UTC()
	next.Mandates[key] = existing
	if err := idx.persistLocked(next); err != nil {
		return ProjectMandate{}, err
	}
	idx.data = next
	return existing, nil
}
