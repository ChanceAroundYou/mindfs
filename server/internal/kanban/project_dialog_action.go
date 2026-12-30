package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// A task binding scopes tool selection. Authorization and effect receipts
// are checked separately when an action is submitted.
var (
	ErrProjectPilotControlPilotConflict = errors.New("project task scope changed")
	ErrProjectDialogActionPilotInvalid  = errors.New("project dialog action: task binding invalid")
	ErrProjectDialogActionPilotStale    = errors.New("project dialog action: task binding revoked or stale")
	ErrProjectDialogActionNotPiloted    = errors.New("project dialog action: target task is not the bound task")
)

// ProjectDialogActionPilot is the task/owner snapshot derived from the current
// project context. Expiry is populated only by historical protocol fixtures.
type ProjectDialogActionPilot struct {
	ActorID           string
	RootID            string
	ProjectID         string
	RootInstance      string
	TaskID            string
	BindingRevision   int64
	CutoverGeneration int64
	ExpiresAt         time.Time
	ownerRevision     int64 // Stable binding identity, separate from any delegated lease.
	injected          bool  // 仅由 SetProjectDialogActionPilot 安装的进程内试点。
}

func projectDialogMainBinding(turn *ProjectContextTurn) ProjectContext {
	return ProjectContext{
		ProjectID:    turn.ProjectID,
		ContextKey:   turn.ContextKey,
		OwnerID:      turn.OwnerID,
		NodeID:       turn.Ref.NodeID,
		RootID:       turn.RootID,
		RootInstance: turn.Ref.RootInstance,
		Revision:     turn.Ref.Revision,
		TaskID:       turn.TaskID,
		SessionKey:   RouterSessionKeyForProjectContext(turn.ProjectID, turn.ContextKey),
		Ref:          turn.Ref,
	}
}

// ProjectDialogActionPilotStatus 是只读判定结果：不写切换、授权或动作账本。
type ProjectDialogActionPilotStatus struct {
	ExpiresAt         time.Time
	Piloted           bool
	Eligible          bool
	TaskID            string
	CutoverGeneration int64
	Reason            string
}

// ProjectDialogActionPilotStatus 核对当前主对话与任务的归属。
func (s *Service) taskPilotStatus(ctx context.Context, main ProjectContext, task string) ProjectDialogActionPilotStatus {
	pilot := s.taskPilot(main.RootID, task)
	if pilot == nil {
		return ProjectDialogActionPilotStatus{Reason: "project task binding unavailable"}
	}
	status := ProjectDialogActionPilotStatus{Piloted: true, TaskID: pilot.TaskID, ExpiresAt: pilot.ExpiresAt}
	store, err := s.taskStore(main.RootID)
	if err != nil {
		status.Reason = err.Error()
		return status
	}
	state, err := validateProjectDialogActionTarget(ctx, store, s, pilot, main, pilot.TaskID)
	if err != nil {
		status.Reason = err.Error()
		return status
	}
	if err := verifyStoredProjectBinding(ctx, store, main.Ref, main.OwnerID, pilot.TaskID); err != nil {
		status.Reason = err.Error()
		return status
	}
	if s.legacyProjectOwnerAccess(ctx, main, pilot) {
		status.ExpiresAt = time.Time{}
	}
	status.Eligible = true
	status.CutoverGeneration = state.Generation
	return status
}

// validateProjectDialogActionTarget 复用 ProjectCutover.ResolveTask / ResolveMain
// 校验目标已切项目方、处于当前代次且任务与主对话唯一绑定。任何失败都给出
// 可查原因，不修改切换或授权状态。
func validateProjectDialogActionTarget(ctx context.Context, store *TaskStore, svc *Service,
	pilot *ProjectDialogActionPilot, main ProjectContext, taskID string) (ProjectCutoverState, error) {
	if pilot == nil || svc == nil || store == nil || store.db == nil {
		return ProjectCutoverState{}, fmt.Errorf("%w: task binding unavailable", ErrProjectDialogActionPilotInvalid)
	}
	if svc.taskPilot(main.RootID, pilot.TaskID) != pilot {
		return ProjectCutoverState{}, fmt.Errorf("%w: project binding changed", ErrProjectDialogActionPilotStale)
	}
	if strings.TrimSpace(pilot.ActorID) == "" || strings.TrimSpace(pilot.RootID) == "" ||
		strings.TrimSpace(pilot.ProjectID) == "" || strings.TrimSpace(pilot.RootInstance) == "" ||
		strings.TrimSpace(pilot.TaskID) == "" || pilot.BindingRevision < 1 || pilot.CutoverGeneration < 1 {
		return ProjectCutoverState{}, fmt.Errorf("%w: incomplete task binding", ErrProjectDialogActionPilotInvalid)
	}
	if pilot.ownerRevision > 0 && !svc.currentProjectOwner(ctx, main, pilot) {
		return ProjectCutoverState{}, fmt.Errorf("%w: workspace owner no longer active", ErrProjectDialogActionPilotStale)
	}
	if !pilot.ExpiresAt.IsZero() && !time.Now().UTC().Before(pilot.ExpiresAt.UTC()) && !svc.legacyProjectOwnerAccess(ctx, main, pilot) {
		return ProjectCutoverState{}, fmt.Errorf("%w: legacy snapshot expired", ErrProjectDialogActionPilotStale)
	}
	var archived string
	if err := store.db.QueryRowContext(ctx, `SELECT archived_at FROM tasks WHERE root_id=? AND id=?`, pilot.RootID, pilot.TaskID).Scan(&archived); err != nil {
		return ProjectCutoverState{}, fmt.Errorf("project dialog action: load task: %w", err)
	}
	if archived != "" {
		return ProjectCutoverState{}, fmt.Errorf("%w: task archived", ErrProjectDialogActionPilotStale)
	}
	if !authoritativeMainContext(main, pilot.RootID) {
		return ProjectCutoverState{}, fmt.Errorf("%w: turn is not an authoritative project main context",
			ErrProjectCutoverTargetMismatch)
	}
	if main.ProjectID != pilot.ProjectID || main.RootID != pilot.RootID ||
		main.Ref.RootInstance != pilot.RootInstance || main.Ref.Revision != pilot.BindingRevision {
		return ProjectCutoverState{}, fmt.Errorf("%w: main binding does not match task binding",
			ErrProjectCutoverTargetMismatch)
	}
	if strings.TrimSpace(taskID) != pilot.TaskID {
		return ProjectCutoverState{}, fmt.Errorf("%w: task %q is not the bound task %q",
			ErrProjectDialogActionNotPiloted, taskID, pilot.TaskID)
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, main.RootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, fmt.Errorf("project dialog action: resolve task cutover: %w", err)
	}
	if !state.Recorded || state.Owner != ProjectCutoverSideProject {
		return state, fmt.Errorf("%w: task %s owner=%s recorded=%t generation=%d",
			ErrProjectCutoverWrongOwner, taskID, state.Owner, state.Recorded, state.Generation)
	}
	if state.Phase != ProjectCutoverPhaseActive {
		return state, fmt.Errorf("%w: task %s phase=%s generation=%d",
			ErrProjectCutoverFrozen, taskID, state.Phase, state.Generation)
	}
	if state.Generation != pilot.CutoverGeneration {
		return state, fmt.Errorf("%w: task %s generation=%d want binding generation %d",
			ErrProjectCutoverGenerationConflict, taskID, state.Generation, pilot.CutoverGeneration)
	}
	b := state.Binding
	if b.TaskID != taskID || b.ProjectID != main.ProjectID || b.RootID != main.RootID ||
		b.RootInstance != main.Ref.RootInstance || b.Revision != main.Ref.Revision ||
		b.OwnerID != main.OwnerID || b.ContextKey != ProjectTaskContextKey(taskID) ||
		b.SessionKey != RouterSessionKeyForProjectContext(b.ProjectID, b.ContextKey) ||
		b.NodeID != main.Ref.NodeID || b.Ref != main.Ref {
		return state, fmt.Errorf("%w: task %s binding does not match current main generation",
			ErrProjectCutoverGenerationConflict, taskID)
	}
	resolvedMain, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return state, fmt.Errorf("project dialog action: resolve main binding: %w", err)
	}
	if resolvedMain != main {
		return state, fmt.Errorf("%w: main context differs from current task binding",
			ErrProjectCutoverTargetMismatch)
	}
	return state, nil
}

// projectDialogActionOptions 捕获本轮已有的有效任务绑定；工作区主对话
// 可在准备回合时启用动态目标，并在工具调用时校验新增绑定。
func (rs *RouterService) projectDialogActionOptions(ctx context.Context, main ProjectContext, msg ProjectDialogMessage) *ProjectActionTurnOptions {
	if rs == nil || rs.service == nil || rs.taskStore() == nil {
		return nil
	}
	var scope map[string]bool
	var siblingOrigin string
	if msg.Source == "pilot" {
		id, ok := strings.CutPrefix(msg.Timeline, "task-")
		if !ok || !projectHintID(id) || msg.Origin != ProjectDialogOriginUser {
			return nil
		}
		scope = map[string]bool{id: true}
	} else if msg.Timeline == "task-instruction" {
		task, ok := strings.CutPrefix(msg.Source, "task:")
		if !ok || !projectHintID(task) || msg.Origin != ProjectDialogOriginUser {
			return nil
		}
		scope = map[string]bool{task: true}
	}
	if request, ok := projectTaskEventRequestID(msg); ok {
		row, err := loadProjectInboxRow(ctx, rs.taskStore().db, request)
		if err != nil || projectTaskEventReceiptMatches(row, msg) != nil {
			return nil
		}
		payload, err := parseProjectTaskEventPayload(row.payloadJSON)
		if err != nil {
			return nil
		}
		scope = map[string]bool{}
		for _, event := range payload.Events {
			scope[event.TaskID] = true
		}
		if original, ok := rs.eventIntakeOrigin(ctx, main, msg, false); ok {
			siblingOrigin = original.ID
		}
	}
	opts := &ProjectActionTurnOptions{pilots: map[string]*ProjectDialogActionPilot{}}
	for _, id := range rs.service.pilotTasks(ctx, main.RootID) {
		p := rs.service.taskPilot(main.RootID, id)
		if scope != nil && !scope[id] {
			if siblingOrigin == "" || p == nil || p.injected || p.ownerRevision <= 0 || !p.ExpiresAt.IsZero() {
				continue
			}
			original, err := splitOrigin(ctx, rs.taskStore(), main, id)
			if err != nil || original.ID != siblingOrigin {
				continue
			}
		}
		if p == nil {
			continue
		}
		if _, err := validateProjectDialogActionTarget(ctx, rs.taskStore(), rs.service, p, main, id); err != nil {
			continue
		}
		if err := verifyStoredProjectBinding(ctx, rs.taskStore(), main.Ref, main.OwnerID, id); err != nil {
			continue
		}
		if opts.Pilot == nil {
			opts.Pilot = p
		}
		opts.pilots[id] = p
	}
	if opts.Pilot == nil {
		return nil
	}
	return opts
}

// requireProjectDialogActionAuthorization 在冻结决定前按真实授权账本预检，
// 不写授权记录；无合法许可时只落待核对请求并返回含动作号与范围的查明原因。
func requireProjectDialogActionAuthorization(ctx context.Context, turn *ProjectContextTurn,
	store *TaskStore, actionID string, intent projectActionIntentContext) error {
	authorized, err := projectActionAuthorized(ctx, store, turn.Ref, actionID, projectActionScopeStartWorkflow)
	if err != nil {
		return fmt.Errorf("project action: authorization check: %w", err)
	}
	if authorized {
		// 旧预授权可能没有请求。存在待核对请求时必须重验其原始意图，
		// 动作号本身不能区分任务、图、操作者或切换代次。
		saved, found, err := NewProjectOwnership(store, turn.Ref.NodeID, nil).
			ProjectActionIntent(ctx, ProjectActionIntentRequestID(actionID))
		if err != nil {
			return err
		}
		if found && (saved.ActionID != actionID || saved.Scope != projectActionScopeStartWorkflow ||
			saved.ActorID != strings.TrimSpace(intent.Pilot.ActorID) || saved.TaskID != intent.TaskID ||
			saved.CutoverGeneration != intent.CutoverGeneration || saved.GraphDigest != intent.GraphDigest ||
			saved.ActionSeq != intent.ActionSeq || saved.ProjectID != turn.Ref.ProjectID ||
			saved.RootID != turn.Ref.RootID || saved.NodeID != turn.Ref.NodeID ||
			saved.RootInstance != turn.Ref.RootInstance || saved.Revision != turn.Ref.Revision) {
			return fmt.Errorf("%w: approved action differs from requested intent", ErrProjectActionSubmitConflict)
		}
		if found {
			return intent.Snapshot.save(ctx, store, saved.RequestID)
		}
		return nil
	}
	revoked, err := projectActionRevoked(ctx, store, turn.Ref, actionID)
	if err != nil {
		return fmt.Errorf("project action: check revocation: %w", err)
	}
	if revoked {
		denied := fmt.Errorf("%w: action_id=%s scope=%s reason=confirmed_stop",
			ErrProjectActionStopped, actionID, projectActionScopeStartWorkflow)
		log.Printf("[router] project_dialog.action.denied project=%s action=%s scope=%s reason=%v",
			turn.ProjectID, actionID, projectActionScopeStartWorkflow, denied)
		return denied
	}
	saved, err := recordProjectActionAuthorizationIntent(ctx, store, turn, actionID, intent)
	if err != nil {
		return err
	}
	if err := turn.holder.service.requestProjectActionApproval(ctx, store, saved, intent.Snapshot); err != nil {
		return err
	}
	denied := fmt.Errorf("%w: action_id=%s scope=%s reason=no_matching_authorization",
		ErrProjectActionNotAuthorized, actionID, projectActionScopeStartWorkflow)
	log.Printf("[router] project_dialog.action.denied project=%s action=%s scope=%s reason=%v",
		turn.ProjectID, actionID, projectActionScopeStartWorkflow, denied)
	return denied
}

// HasPilotApprovalChannel checks owner authority or a delegated approval channel. The handler
// revalidates task, cutover generation and authorization on each invocation.
func (t *ProjectContextTurn) HasPilotApprovalChannel(ctx context.Context) bool {
	if t == nil || t.dialogPilot == nil {
		return false
	}
	if len(t.dialogTargets) == 0 {
		return t.hasApprovalFor(ctx, t.dialogPilot)
	}
	for _, pilot := range t.dialogTargets {
		if t.hasApprovalFor(ctx, pilot) {
			return true
		}
	}
	return false
}

func (t *ProjectContextTurn) hasApprovalFor(ctx context.Context, pilot *ProjectDialogActionPilot) bool {
	if t == nil || pilot == nil || t.holder == nil || t.holder.service == nil {
		return false
	}
	s := t.holder.service
	if pilot.ActorID == "" || pilot.ActorID != s.ApprovalUser() || s.taskPilot(t.RootID, pilot.TaskID) != pilot {
		return false
	}
	if pilot.ownerRevision > 0 {
		return !pilot.injected && pilot.ExpiresAt.IsZero() && s.currentProjectOwner(ctx, projectDialogMainBinding(t), pilot)
	}
	if t.legacyOwnerAccess(ctx, pilot) {
		return true
	}
	return s.ApprovalCreator() != nil && (pilot.ExpiresAt.IsZero() || time.Now().Before(pilot.ExpiresAt))
}

func prepareTurnAction(ctx context.Context, in *ProjectContextRunInput, turn *ProjectContextTurn, agent string) error {
	if in.ProjectAction == nil {
		if !turn.liveProjectTargets {
			return nil
		}
		in.ProjectAction = &ProjectActionTurnOptions{}
	}
	// The pilot proposes a start through its own approval channel. Read access
	// alone never adds an action tool.
	turn.dialogPilot = in.ProjectAction.Pilot
	turn.dialogTargets = in.ProjectAction.pilots
	if in.dialog != nil && (agent == "codex" || (agent == "claude" && len(in.Tools) > 0)) {
		if !turn.liveProjectTargets && !turn.HasPilotApprovalChannel(ctx) {
			turn.dialogPilot = nil
			return nil
		}
	}
	if turn.HasPilotApprovalChannel(ctx) && in.dialog != nil {
		if len(turn.dialogTargets) > 1 {
			in.Prompt += "\n已接管多个任务。先用 project_tasks 核对目标任务和当前 Run，按 task 传单个 #编号或任务 ID，系统自动区分各卡动作。"
		} else if hint := projectCloseoutHint(ctx, turn.holder.taskStore(), turn.dialogPilot.TaskID); hint != "" {
			in.Prompt += "\n" + hint + "\n按实际回执推进验收、返修、完成和归档。仅当返回 approval_requested 时等待原卡处理。多节点返修指定当前 Run 的 node_run_id。"
		}
	}
	return attachProjectActionTool(in, turn)
}
