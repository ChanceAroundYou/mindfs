package api

import (
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"strconv"
	"strings"

	"mindfs/server/internal/mindfs"
)

const projectStartApproval = "project.start_workflow"

// projectApprovalScope enumerates the only project actions handled here.
func projectApprovalScope(kind string) (string, bool) {
	switch kind {
	case projectStartApproval:
		return "start_workflow", true
	case "project.manage", "project.disposition", "project.record_acceptance", "project.complete_task", "project.archive_task", "project.request_repair", "project.control_node", "project.review", "project.schedule_check", "project.control_run":
		return strings.TrimPrefix(kind, "project."), true
	default:
		return "", false
	}
}

var (
	errProjectResumeUnavailable = errors.New("项目动作恢复服务未装配")
	errProjectApprovalMismatch  = errors.New("项目审批与原请求不一致")
)

type projectApprovalResumer interface {
	ResumeApprovedProjectAction(context.Context, mindfs.PendingAsk) (mindfs.ProjectActionSubmitResult, error)
}

var projectApprovalPort = func(svc *mindfs.Service) projectApprovalResumer {
	if svc == nil {
		return nil
	}
	port, _ := any(svc).(projectApprovalResumer)
	return port
}

func (h *HTTPHandler) resumeProjectApproval(ctx context.Context, original, a mindfs.PendingAsk, user string) (map[string]any, error) {
	if h.AppContext == nil || h.AppContext.Kanban == nil {
		return nil, errProjectResumeUnavailable
	}
	// 项目映射和审批卡使用节点 ID。仅旧装配缺少 ID 时沿用旧节点名。
	nodeID := strings.TrimSpace(h.NodeID)
	if nodeID == "" {
		nodeID = h.NodeName
	}
	svc := h.AppContext.Kanban
	port := projectApprovalPort(svc)
	if port == nil {
		return nil, errProjectResumeUnavailable
	}
	if !ownedAction(a, user) || a.Status != mindfs.PendingAskStatusExecuting || a.ExecutionClaimToken == "" ||
		!mindfs.ProjectDecisionActorValid(a) || a.DecidedUserID != user || !isProjectApproval(a.ActionKind) ||
		a.ID != original.ID || a.UserID != original.UserID || a.RootID != original.RootID || a.TaskID != original.TaskID ||
		a.ActionKind != original.ActionKind || a.DecisionID != original.DecisionID || !validProjectCard(a, nodeID) ||
		!sameProjectBindings(a, original) {
		return nil, errProjectApprovalMismatch
	}
	store, err := svc.TaskStoreForRoot(a.RootID)
	if err != nil {
		return nil, err
	}
	intent, found, err := mindfs.NewProjectOwnership(store, nodeID, nil).ProjectActionIntent(ctx, a.DecisionID)
	if err != nil {
		return nil, err
	}
	if !found || !matchesProjectIntent(a, intent, nodeID) {
		return nil, errProjectApprovalMismatch
	}
	// 同代显式试点、冻结载荷原字节和执行许可由恢复服务重读核验，卡片本身不授予权限。
	result, err := port.ResumeApprovedProjectAction(ctx, a)
	if err != nil {
		return nil, err
	}
	allowNoRun := false
	switch a.ActionKind {
	case "project.manage", "project.disposition", "project.review", "project.record_acceptance", "project.complete_task", "project.archive_task":
		allowNoRun = true
	}
	validResult := result.ActionID == intent.ActionID && (allowNoRun || strings.TrimSpace(result.RunID) != "")
	if a.ActionKind == projectStartApproval {
		validResult = validResult && result.Started && (result.State == mindfs.ProjectActionSubmitStarted || result.State == mindfs.ProjectActionSubmitProcessed)
	} else {
		validResult = validResult && result.State == mindfs.ProjectActionSubmitProcessed && result.Processed && !result.Started
	}
	if !validResult {
		return nil, mindfs.ErrProjectActionSubmitUnknown
	}
	return map[string]any{"action_id": result.ActionID, "run_id": result.RunID, "state": string(result.State), "started": result.Started, "processed": result.Processed}, nil
}

func validProjectCard(a mindfs.PendingAsk, node string) bool {
	action, _ := a.ActionPayload["action_id"].(string)
	snapshot, _ := a.ActionPrecondition["snapshot_hash"].(string)
	if len(snapshot) != 64 || strings.ToLower(snapshot) != snapshot {
		return false
	}
	_, err := hex.DecodeString(snapshot)
	return err == nil && node != "" && a.RootID != "" && a.TaskID != "" &&
		a.ActionTarget["node_id"] == node && a.ActionTarget["task_id"] == a.TaskID && a.ActionTarget["root_id"] == a.RootID &&
		len(a.ActionPayload) == 2 && action != "" && strings.TrimSpace(action) == action &&
		a.DecisionID == mindfs.ProjectActionIntentRequestID(action) && a.ActionPayload["request_id"] == a.DecisionID
}

func matchesProjectIntent(a mindfs.PendingAsk, i mindfs.ProjectActionIntent, node string) bool {
	pre := a.ActionPrecondition
	scope, ok := projectApprovalScope(a.ActionKind)
	return ok && i.Scope == scope && i.ActorID == a.UserID && i.TaskID == a.TaskID && i.RootID == a.RootID && i.NodeID == node &&
		i.RequestID == a.DecisionID && a.ActionPayload["action_id"] == i.ActionID &&
		i.PayloadHash != "" && pre["intent_hash"] == i.PayloadHash && i.GraphDigest != "" && pre["graph_digest"] == i.GraphDigest &&
		i.CutoverGeneration > 0 && pre["cutover_generation"] == strconv.FormatInt(i.CutoverGeneration, 10)
}

func isProjectApproval(kind string) bool {
	_, ok := projectApprovalScope(kind)
	return ok
}

// 只比较字符串绑定；非标量不能作为审批凭据。
func sameProjectBindings(a, b mindfs.PendingAsk) bool {
	same := func(x, y any) bool { v, ok := x.(string); return ok && y == v }
	return maps.EqualFunc(a.ActionTarget, b.ActionTarget, same) && maps.EqualFunc(a.ActionPayload, b.ActionPayload, same) && maps.EqualFunc(a.ActionPrecondition, b.ActionPrecondition, same)
}
