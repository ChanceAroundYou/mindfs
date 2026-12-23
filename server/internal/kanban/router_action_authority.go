package kanban

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"mindfs/server/internal/actionclass/classify"
)

// RouterActionAuthority describes who can originate an action and whether the
// action needs the originating user's message body. Supervision events are a
// valid Router authority for current-task management; they are not a user
// message and therefore cannot authorize message-backed delivery.
type RouterActionAuthority struct {
	AllowsWithoutUserMessage bool
}

// routerActionAuthorities is the fail-closed action authority table. A new
// RouterActionKind must be classified here before it can be applied from an
// autonomous supervision turn.
var routerActionAuthorities = map[RouterActionKind]RouterActionAuthority{
	RouterActionSay:                 {AllowsWithoutUserMessage: true},
	RouterActionAskUser:             {AllowsWithoutUserMessage: true},
	RouterActionSilent:              {AllowsWithoutUserMessage: true},
	RouterActionNotifyUser:          {AllowsWithoutUserMessage: true},
	RouterActionEscalate:            {AllowsWithoutUserMessage: true},
	RouterActionCreateApproval:      {AllowsWithoutUserMessage: true},
	RouterActionSendToNode:          {AllowsWithoutUserMessage: true},
	RouterActionInterruptNode:       {AllowsWithoutUserMessage: true},
	RouterActionFinishWorktree:      {AllowsWithoutUserMessage: true},
	RouterActionSessionMaintenance:  {AllowsWithoutUserMessage: true},
	RouterActionRepointSession:      {AllowsWithoutUserMessage: true},
	RouterActionWithdrawComment:     {AllowsWithoutUserMessage: true},
	RouterActionReconcileNodeState:  {AllowsWithoutUserMessage: true},
	RouterActionRestoreNode:         {AllowsWithoutUserMessage: true},
	RouterActionSetNodeModel:        {AllowsWithoutUserMessage: true},
	RouterActionSetNodeSession:      {AllowsWithoutUserMessage: true},
	RouterActionSkipNode:            {AllowsWithoutUserMessage: true},
	RouterActionPatchRun:            {AllowsWithoutUserMessage: true},
	RouterActionSaveWorkflow:        {AllowsWithoutUserMessage: true},
	RouterActionRequestWorkflowSave: {AllowsWithoutUserMessage: true},
	RouterActionRetryNode:           {AllowsWithoutUserMessage: true},
	RouterActionResumeRun:           {AllowsWithoutUserMessage: true},
	RouterActionPauseTask:           {AllowsWithoutUserMessage: true},
	RouterActionCancelNode:          {AllowsWithoutUserMessage: true},
	RouterActionCancelRun:           {AllowsWithoutUserMessage: true},
	RouterActionRecordAcceptance:    {AllowsWithoutUserMessage: true},
	RouterActionArchiveTask:         {AllowsWithoutUserMessage: true},
	RouterActionUnarchiveTask:       {AllowsWithoutUserMessage: true},
	RouterActionRenameTask:          {AllowsWithoutUserMessage: true},
	RouterActionComplete:            {AllowsWithoutUserMessage: true},
	RouterActionMessageAgent:        {AllowsWithoutUserMessage: true},
	RouterActionRunWorkflow:         {AllowsWithoutUserMessage: true},
	RouterActionAnswerWaiting:       {AllowsWithoutUserMessage: true},
}

// RouterActionAllowedWithoutUserMessage reports whether a supervision event
// may execute this action without inventing a user activity. Message-free
// actions still pass their normal validation, role, and approval checks.
func RouterActionAllowedWithoutUserMessage(kind RouterActionKind) bool {
	authority, ok := routerActionAuthorities[kind]
	return ok && authority.AllowsWithoutUserMessage
}

// RouterActionRequiresUserMessage reports whether the action needs an actual
// user message represented by a TaskActivity. Event payload text never
// substitutes for one.
func RouterActionRequiresUserMessage(kind RouterActionKind) bool {
	authority, ok := routerActionAuthorities[kind]
	return !ok || !authority.AllowsWithoutUserMessage
}

// routerActionClass maps Router actions onto the shared actionclass actions
// and target flags. Unknown kinds fail closed via the bool result.
func routerActionClass(action RouterAction) (classify.Action, classify.ClassifyFlags, bool) {
	switch action.Kind {
	case RouterActionSay, RouterActionAskUser, RouterActionSilent, RouterActionNotifyUser,
		RouterActionEscalate, RouterActionMessageAgent, RouterActionAnswerWaiting:
		return classify.ActionTaskMessage, classify.ClassifyFlags{}, true
	case RouterActionCreateApproval:
		return classify.ActionCreateApproval, classify.ClassifyFlags{}, true
	case RouterActionSendToNode, RouterActionInterruptNode, RouterActionSetNodeModel,
		RouterActionSetNodeSession, RouterActionRepointSession, RouterActionWithdrawComment,
		RouterActionReconcileNodeState, RouterActionRestoreNode, RouterActionPauseTask,
		RouterActionRecordAcceptance:
		return classify.ActionTaskMutation, classify.ClassifyFlags{}, true
	case RouterActionRunWorkflow:
		return classify.ActionTaskStart, classify.ClassifyFlags{}, true
	case RouterActionFinishWorktree:
		if action.FinishMode == "teardown" {
			return classify.ActionWorktreeTeardown, classify.ClassifyFlags{}, true
		}
		return classify.ActionTaskMutation, classify.ClassifyFlags{}, true
	case RouterActionSessionMaintenance:
		switch action.MaintenanceAction {
		case "purge_empty":
			return classify.ActionSessionDelete, classify.ClassifyFlags{}, true
		case "rescue":
			return classify.ActionSessionMaintenanceRescue, classify.ClassifyFlags{}, true
		case "restore":
			return classify.ActionSessionMaintenanceRestore, classify.ClassifyFlags{}, true
		default:
			return classify.ActionTaskMutation, classify.ClassifyFlags{}, true
		}
	case RouterActionSkipNode:
		return classify.ActionTaskSkipNode, classify.ClassifyFlags{}, true
	case RouterActionPatchRun:
		return classify.ActionTaskPatchRunGraph, classify.ClassifyFlags{}, true
	case RouterActionRetryNode:
		return classify.ActionTaskRetryNode, classify.ClassifyFlags{}, true
	case RouterActionResumeRun:
		return classify.ActionTaskStart, classify.ClassifyFlags{}, true
	case RouterActionCancelNode:
		return classify.ActionTaskCancelNode, classify.ClassifyFlags{}, true
	case RouterActionCancelRun:
		return classify.ActionTaskCancel, classify.ClassifyFlags{}, true
	case RouterActionSaveWorkflow, RouterActionRequestWorkflowSave:
		return classify.ActionWorkflowSave, classify.ClassifyFlags{}, true
	case RouterActionArchiveTask:
		return classify.ActionTaskArchive, classify.ClassifyFlags{}, true
	case RouterActionUnarchiveTask:
		return classify.ActionTaskUnarchive, classify.ClassifyFlags{}, true
	case RouterActionRenameTask:
		return classify.ActionTaskRename, classify.ClassifyFlags{}, true
	case RouterActionComplete:
		return classify.ActionTaskComplete, classify.ClassifyFlags{}, true
	default:
		return "", classify.ClassifyFlags{}, false
	}
}

// RouterActionNeedsApproval reports the Router actions whose effect is
// destructive or irreversible. This is derived from the shared actionclass
// classification and action arguments, never from natural-language risk labels.
func RouterActionNeedsApproval(action RouterAction) bool {
	mapped, flags, ok := routerActionClass(action)
	if !ok {
		return true // unknown action fails closed
	}
	class, ok := classify.Classify(mapped, flags)
	if !ok {
		return true
	}
	return class.NeedsUserApproval(classify.RoleRouter)
}

func routerActionApprovalKind(action RouterAction) string {
	switch action.Kind {
	case RouterActionSessionMaintenance:
		switch action.MaintenanceAction {
		case "purge_empty":
			return "session.maintenance.purge_empty"
		case "rescue":
			return "session.maintenance.rescue"
		case "restore":
			return "session.maintenance.restore"
		}
	case RouterActionFinishWorktree:
		if action.FinishMode == "teardown" {
			return "task.worktree.teardown"
		}
	}
	return ""
}

func (s *ActivityService) requestRouterActionApproval(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	kind := routerActionApprovalKind(action)
	if kind == "" {
		return fmt.Errorf("action %q is protected but has no approval kind", action.Kind)
	}
	if s.approvalCreator == nil {
		return ErrApprovalStoreNotReady
	}
	decisionID := ""
	if decision != nil {
		decisionID = routerApprovalKey(decision, action)
	}
	request := TaskApprovalRequest{
		OriginRootID: task.RootID,
		OriginTaskID: task.ID,
		CallerRole:   "router",
		CallerAgent:  "router",
		TargetRootID: task.RootID,
		TargetNode:   strings.TrimSpace(s.routerLocalNodeID),
		ActionKind:   kind,
		Summary:      fmt.Sprintf("Router 请求批准 %s", action.Kind),
		Reason:       strings.TrimSpace(action.Body),
		Payload:      routerActionApprovalPayload(action),
		Precondition: action.ApprovalPrecondition,
		DecisionID:   decisionID,
	}
	if payload := routerActionApprovalPayload(action); payload != nil && action.Kind == RouterActionFinishWorktree {
		payload["task_id"] = task.ID
		request.Payload = payload
	}
	_, err := s.approvalCreator.CreateTaskApproval(ctx, request)
	return err
}

func routerActionApprovalPayload(action RouterAction) map[string]any {
	switch action.Kind {
	case RouterActionSessionMaintenance:
		payload := map[string]any{
			"session_key":        strings.TrimSpace(action.SessionKey),
			"maintenance_action": strings.TrimSpace(action.MaintenanceAction),
		}
		if strings.TrimSpace(action.Body) != "" {
			payload["reason"] = strings.TrimSpace(action.Body)
		}
		return payload
	case RouterActionFinishWorktree:
		return map[string]any{
			"finish_mode": strings.TrimSpace(action.FinishMode),
		}
	default:
		return nil
	}
}

// Keep the first approval under the original decision key. Additional distinct
// requests use their first position in the immutable, normalized action list.
func routerApprovalKey(d *RouterDecision, action RouterAction) string {
	id := strings.TrimSpace(d.ID)
	if id == "" {
		return ""
	}
	action.Seq = 0
	first := true
	for index, candidate := range d.Actions {
		if candidate.Kind != RouterActionCreateApproval && !RouterActionNeedsApproval(candidate) {
			continue
		}
		candidate.Seq = 0
		if reflect.DeepEqual(candidate, action) {
			if first {
				return id
			}
			return fmt.Sprintf("%s:approval:%d", id, index)
		}
		first = false
	}
	return id
}
