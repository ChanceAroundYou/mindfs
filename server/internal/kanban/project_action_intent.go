package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ProjectActionIntent 是显式试点缺授权时落盘的待核对请求。它只是请求记录，
// 不是授权：不改变授权账本、不冻结决定，也不启动任何 Runflow。
type ProjectActionIntent struct {
	RequestID         string
	ActionID          string
	Scope             string
	ActorID           string
	TaskID            string
	CutoverGeneration int64
	PilotExpiresNS    int64
	GraphDigest       string
	ActionSeq         int

	ProjectID    string
	NodeID       string
	RootID       string
	RootInstance string
	Revision     int64

	State       string
	Delivered   bool
	PayloadHash string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// projectActionIntentContext 是服务端从已校验试点、目标、代次与冻结图提取的
// 请求上下文；没有任何字段来自模型自报的授权信息。
type projectActionIntentContext struct {
	Scope             string
	Snapshot          projectActionSnapshot
	Pilot             *ProjectDialogActionPilot
	TaskID            string
	GraphDigest       string
	ActionSeq         int
	CutoverGeneration int64
}

// ProjectActionIntentRequestID 从动作号派生稳定请求号：同一 turn/seq 重放同一号，
// 同号换图或换目标由待转发引用的载荷校验判冲突。
func ProjectActionIntentRequestID(actionID string) string {
	return "project-action-intent:" + strings.TrimSpace(actionID)
}

// recordProjectActionAuthorizationIntent 把缺授权的显式试点动作登记为待核对请求。
// 单机没有主控链路时请求仍在本地持久化为 pending，可供离线查明；
// 同号异图/换目标冲突沿原有 ErrProjectRequestConflict 暴露。
func recordProjectActionAuthorizationIntent(ctx context.Context, store *TaskStore,
	turn *ProjectContextTurn, actionID string, in projectActionIntentContext) (ProjectActionIntent, error) {
	if turn == nil || store == nil || in.Pilot == nil {
		return ProjectActionIntent{}, fmt.Errorf("%w: action intent context unavailable", ErrProjectInvalidRequest)
	}
	actionID = strings.TrimSpace(actionID)
	actorID := strings.TrimSpace(in.Pilot.ActorID)
	taskID := strings.TrimSpace(in.TaskID)
	digest := strings.TrimSpace(in.GraphDigest)
	if actionID == "" || actorID == "" || taskID == "" || digest == "" ||
		in.CutoverGeneration < 1 || in.ActionSeq < 0 {
		return ProjectActionIntent{}, fmt.Errorf(
			"%w: action intent requires action id, actor, task, generation, graph digest and seq",
			ErrProjectInvalidRequest)
	}
	if strings.TrimSpace(in.Pilot.TaskID) != taskID || in.Pilot.CutoverGeneration != in.CutoverGeneration ||
		strings.TrimSpace(in.Pilot.RootID) != strings.TrimSpace(turn.RootID) ||
		strings.TrimSpace(in.Pilot.ProjectID) != strings.TrimSpace(turn.ProjectID) ||
		strings.TrimSpace(in.Pilot.RootInstance) != strings.TrimSpace(turn.Ref.RootInstance) ||
		in.Pilot.BindingRevision != turn.Ref.Revision {
		return ProjectActionIntent{}, fmt.Errorf("%w: action intent target does not match explicit pilot",
			ErrProjectDialogActionPilotInvalid)
	}
	scope := in.Scope
	if scope == "" {
		scope = projectActionScopeStartWorkflow
	}
	seq := in.ActionSeq
	revision := in.Pilot.revision()
	if turn.holder != nil && turn.holder.service != nil {
		svc := turn.holder.service
		main, found, err := svc.ResolveProjectContext(ctx, turn.RootID, turn.ProjectID, ProjectMainContextKey)
		if err != nil {
			return ProjectActionIntent{}, err
		}
		if found {
			revision = svc.projectOwnerRevision(ctx, main, in.Pilot)
		}
	}
	req := ProjectActionRequest{
		RequestID:         ProjectActionIntentRequestID(actionID),
		ActionID:          actionID,
		Scope:             scope,
		ActorID:           actorID,
		TaskID:            taskID,
		CutoverGeneration: in.CutoverGeneration,
		PilotExpiresNS:    revision,
		GraphDigest:       digest,
		ActionSeq:         &seq,
	}
	own := NewProjectOwnership(store, turn.Ref.NodeID, nil)
	ref, err := own.RequestProjectActionAuthorization(ctx, turn.Ref, req)
	if err != nil && !errors.Is(err, ErrProjectPrimaryUnavailable) {
		if errors.Is(err, ErrProjectRequestConflict) {
			return ProjectActionIntent{}, fmt.Errorf("%w: %w", ErrProjectActionSubmitConflict, err)
		}
		return ProjectActionIntent{}, err
	}
	return projectActionIntentFromRef(ref, req), nil
}

// ProjectActionIntent 按稳定请求号读取待核对请求；只查本地库，离线也可用。
func (o *ProjectOwnership) ProjectActionIntent(ctx context.Context, requestID string) (ProjectActionIntent, bool, error) {
	if err := o.requireStore(); err != nil {
		return ProjectActionIntent{}, false, err
	}
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return ProjectActionIntent{}, false, nil
	}
	ref, err := loadProjectForwardByRequestID(ctx, o.store.db, requestID)
	if errors.Is(err, ErrProjectRequestNotFound) {
		return ProjectActionIntent{}, false, nil
	}
	if err != nil {
		return ProjectActionIntent{}, false, err
	}
	if ref.PayloadHash != projectPayloadHash(ref.PayloadJSON) {
		return ProjectActionIntent{}, false, ErrProjectRequestConflict
	}
	if ref.Kind != projectForwardKindActionReq {
		return ProjectActionIntent{}, false, nil
	}
	var req ProjectActionRequest
	if err := json.Unmarshal([]byte(ref.PayloadJSON), &req); err != nil {
		return ProjectActionIntent{}, false, fmt.Errorf("project ownership: decode action intent: %w", err)
	}
	return projectActionIntentFromRef(ref, req), true, nil
}

// ListProjectActionIntents 列出项目本地已知的待核对请求，不依赖主控链路。
func (o *ProjectOwnership) ListProjectActionIntents(ctx context.Context, projectID string) ([]ProjectActionIntent, error) {
	if err := o.requireStore(); err != nil {
		return nil, err
	}
	refs, err := o.ListProjectForwards(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectActionIntent, 0)
	for _, ref := range refs {
		if ref.Kind != projectForwardKindActionReq {
			continue
		}
		var req ProjectActionRequest
		if err := json.Unmarshal([]byte(ref.PayloadJSON), &req); err != nil {
			return nil, fmt.Errorf("project ownership: decode action intent %s: %w", ref.RequestID, err)
		}
		out = append(out, projectActionIntentFromRef(ref, req))
	}
	return out, nil
}

func projectActionIntentFromRef(ref ProjectForwardRef, req ProjectActionRequest) ProjectActionIntent {
	seq := 0
	if req.ActionSeq != nil {
		seq = *req.ActionSeq
	}
	return ProjectActionIntent{
		RequestID:         ref.RequestID,
		ActionID:          req.ActionID,
		Scope:             req.Scope,
		ActorID:           req.ActorID,
		TaskID:            req.TaskID,
		CutoverGeneration: req.CutoverGeneration,
		PilotExpiresNS:    req.PilotExpiresNS,
		GraphDigest:       req.GraphDigest,
		ActionSeq:         seq,
		ProjectID:         ref.ProjectID,
		NodeID:            ref.NodeID,
		RootID:            ref.RootID,
		RootInstance:      ref.RootInstance,
		Revision:          ref.Revision,
		State:             ref.State,
		Delivered:         ref.State == projectForwardDelivered,
		PayloadHash:       ref.PayloadHash,
		CreatedAt:         ref.CreatedAt,
		UpdatedAt:         ref.UpdatedAt,
	}
}
