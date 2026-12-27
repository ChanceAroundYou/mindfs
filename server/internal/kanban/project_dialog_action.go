package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// Project Router（G-WTQ）：项目主对话逐任务登记的范围与
// 目标校验。它只决定哪些项目回合可以拿到实际单动作工具，绝不授予动作权限：
// 动作仍须经过原始 ProjectActionSubmitter 对 project_authorized_actions 的
// 真实授权、撤销与依赖检查，且本回合不会自行写入授权记录。
var (
	ErrProjectDialogActionPilotInvalid = errors.New("project dialog action: explicit pilot invalid")
	ErrProjectDialogActionPilotStale   = errors.New("project dialog action: explicit pilot revoked or stale")
	ErrProjectDialogActionNotPiloted   = errors.New("project dialog action: target task is not the piloted task")
)

// ProjectDialogActionPilot 是服务端对一张任务卡的显式登记。它绑定一个已切到
// 项目方、当前代次唯一绑定的任务，并带明确操作者；过期、撤销、切换方变化、
// 冻结、代次变化或绑定失配都会拒绝。登记只开放提议入口，实际启动仍须核对动作授权。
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

// SetProjectDialogActionPilot 仅用于注入进程内试点。nil 只能撤回这些注入项。
// 持久登记必须通过 ProjectPilotRevoke 指明项目、任务和代次。
func (s *Service) SetProjectDialogActionPilot(pilot *ProjectDialogActionPilot) error {
	if s == nil {
		return errors.New("project dialog action: service unavailable")
	}
	if pilot == nil {
		var injected, durable bool
		s.dialogPilots.Range(func(_, value any) bool {
			if value.(*ProjectDialogActionPilot).injected {
				injected = true
			} else {
				durable = true
			}
			return true
		})
		if durable || !injected {
			return fmt.Errorf("%w: use ProjectPilotRevoke for a durable registration", ErrProjectPilotControlPilotConflict)
		}
		s.dialogPilots.Range(func(key, value any) bool {
			if value.(*ProjectDialogActionPilot).injected {
				s.dialogPilots.CompareAndDelete(key, value)
			}
			return true
		})
		return nil
	}
	snapshot := *pilot
	snapshot.injected = true
	if strings.TrimSpace(snapshot.ActorID) == "" || strings.TrimSpace(snapshot.RootID) == "" ||
		strings.TrimSpace(snapshot.ProjectID) == "" || strings.TrimSpace(snapshot.RootInstance) == "" ||
		strings.TrimSpace(snapshot.TaskID) == "" || snapshot.BindingRevision < 1 ||
		snapshot.CutoverGeneration < 1 {
		return fmt.Errorf("%w: actor, root, project, instance, task, binding revision and cutover generation required",
			ErrProjectDialogActionPilotInvalid)
	}
	if current := s.projectDialogActionPilot(snapshot.RootID); current != nil && !current.injected {
		return ErrProjectPilotControlPilotConflict
	}
	s.dialogPilots.Store(snapshot.RootID, &snapshot)
	return nil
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

// ProjectDialogActionPilotStatus 只读评估当前主对话绑定的试点资格与可查原因。
func (s *Service) taskPilotStatus(ctx context.Context, main ProjectContext, task string) ProjectDialogActionPilotStatus {
	pilot := s.taskPilot(main.RootID, task)
	if pilot == nil {
		return ProjectDialogActionPilotStatus{Reason: "no explicit pilot"}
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
		return ProjectCutoverState{}, fmt.Errorf("%w: explicit pilot unavailable", ErrProjectDialogActionPilotInvalid)
	}
	if svc.taskPilot(main.RootID, pilot.TaskID) != pilot {
		return ProjectCutoverState{}, fmt.Errorf("%w: pilot grant was revoked or replaced", ErrProjectDialogActionPilotStale)
	}
	if strings.TrimSpace(pilot.ActorID) == "" || strings.TrimSpace(pilot.RootID) == "" ||
		strings.TrimSpace(pilot.ProjectID) == "" || strings.TrimSpace(pilot.RootInstance) == "" ||
		strings.TrimSpace(pilot.TaskID) == "" || pilot.BindingRevision < 1 || pilot.CutoverGeneration < 1 {
		return ProjectCutoverState{}, fmt.Errorf("%w: incomplete explicit pilot", ErrProjectDialogActionPilotInvalid)
	}
	if pilot.ownerRevision > 0 && !svc.currentProjectOwner(ctx, main, pilot) {
		return ProjectCutoverState{}, fmt.Errorf("%w: workspace owner no longer active", ErrProjectDialogActionPilotStale)
	}
	if !pilot.ExpiresAt.IsZero() && !time.Now().UTC().Before(pilot.ExpiresAt.UTC()) && !svc.legacyProjectOwnerAccess(ctx, main, pilot) {
		return ProjectCutoverState{}, fmt.Errorf("%w: pilot expired", ErrProjectDialogActionPilotStale)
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
		return ProjectCutoverState{}, fmt.Errorf("%w: main binding does not match explicit pilot",
			ErrProjectCutoverTargetMismatch)
	}
	if strings.TrimSpace(taskID) != pilot.TaskID {
		return ProjectCutoverState{}, fmt.Errorf("%w: task %q is not the piloted task %q",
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
		return state, fmt.Errorf("%w: task %s generation=%d want piloted generation %d",
			ErrProjectCutoverGenerationConflict, taskID, state.Generation, pilot.CutoverGeneration)
	}
	b := state.Binding
	if b.TaskID != taskID || b.ProjectID != main.ProjectID || b.RootID != main.RootID ||
		b.RootInstance != main.Ref.RootInstance || b.Revision != main.Ref.Revision ||
		b.OwnerID != main.OwnerID || b.ContextKey != ProjectTaskContextKey(taskID) ||
		b.SessionKey != RouterSessionKeyForProjectContext(b.ProjectID, b.ContextKey) ||
		b.NodeID != main.Ref.NodeID || b.Ref != main.Ref {
		return state, fmt.Errorf("%w: task %s binding does not match piloted main generation",
			ErrProjectCutoverGenerationConflict, taskID)
	}
	resolvedMain, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return state, fmt.Errorf("project dialog action: resolve main binding: %w", err)
	}
	if resolvedMain != main {
		return state, fmt.Errorf("%w: main context differs from piloted task binding",
			ErrProjectCutoverTargetMismatch)
	}
	return state, nil
}

// projectDialogActionOptions 只对显式试点且当前校验通过的项目主对话回合
// 暴露实际工具；其余回合保持无动作工具，并在日志留下不可用原因。
func (rs *RouterService) projectDialogActionOptions(ctx context.Context, main ProjectContext, msg ProjectDialogMessage) *ProjectActionTurnOptions {
	if rs == nil || rs.service == nil || rs.taskStore() == nil {
		return nil
	}
	var scope map[string]bool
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
	}
	opts := &ProjectActionTurnOptions{pilots: map[string]*ProjectDialogActionPilot{}}
	for _, id := range rs.service.pilotTasks(ctx, main.RootID) {
		if scope != nil && !scope[id] {
			continue
		}
		p := rs.service.taskPilot(main.RootID, id)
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
		return nil
	}
	// The pilot proposes a start through its own approval channel. Read access
	// alone never adds an action tool.
	turn.dialogPilot = in.ProjectAction.Pilot
	turn.dialogTargets = in.ProjectAction.pilots
	if in.dialog != nil && (agent == "codex" || (agent == "claude" && len(in.Tools) > 0)) {
		if !turn.HasPilotApprovalChannel(ctx) {
			turn.dialogPilot = nil
			return nil
		}
	}
	if turn.HasPilotApprovalChannel(ctx) && in.dialog != nil {
		if len(turn.dialogTargets) > 1 {
			in.Prompt += "\n已接管多个任务。先用 project_tasks 核对目标任务和当前 Run，再按完整 task_id 操作。不同任务使用不同 action_seq。"
		} else if hint := projectCloseoutHint(ctx, turn.holder.taskStore(), turn.dialogPilot.TaskID); hint != "" {
			in.Prompt += "\n" + hint + "\n按实际回执推进验收、返修、完成和归档。仅当返回 approval_requested 时等待原卡处理。返修使用当前 Run 的 node_run_id。"
		}
	}
	return attachProjectActionTool(in, turn)
}
