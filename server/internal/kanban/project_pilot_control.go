package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project Router 第十四批（G-WTQ）：Service 层单任务受控操作。它把
// ProjectCutoverStore 的冻结/切换/回退原语与显式试点登记收编成一次一步的
// 受控入口：每次调用只推进一个状态机步骤，都按 root、task、期望代次与
// 权威同代主上下文校验，事实全部取自服务端 TaskStore，不接受调用方自证。
//
// 边界（与第十三批预检一致）：
//   - ProjectCutover.ResolveTask 只查归属、ResolveMain 只定位同代主对话，
//     本层与二者都不授予任何权限；动作执行仍须 ProjectActionSubmitter 的
//     真实授权核对，本层不写 project_authorized_actions、不调模型、
//     不启动 Run、不改任何线上状态。
//   - 未决认领、错代、未冻结一律原样报错（errors.Is 可判），不吞、不自动
//     解封、不自动抢占其他试点；失败后调用方可查明现状（返回的预检快照或
//     可查原因）并带正确代次安全重试。
//   - 登记试点必须带正 TTL（有到期时间）且目标已切项目方活跃；已有任何
//     登记试点时拒绝；到期后仅原操作者与同绑定同代次可显式续登记。
var (
	ErrProjectPilotControlMainRequired  = errors.New("project pilot control: authoritative same-generation main context unavailable")
	ErrProjectPilotControlPilotConflict = errors.New("project pilot control: explicit pilot conflict")
	ErrProjectPilotControlNoPilot       = errors.New("project pilot control: no explicit pilot registered")
)

// projectPilotControlTarget 解析权威绑定并核对同代项目主对话存在。
// 绑定缺失按目标失配报错，主对话解析失败给出可查原因，不静默降级。
func projectPilotControlTarget(ctx context.Context, s *Service, rootID, taskID string) (*TaskStore, ProjectCutoverState, ProjectContext, error) {
	if s == nil {
		return nil, ProjectCutoverState{}, ProjectContext{}, errors.New("project pilot control: service unavailable")
	}
	rootID, taskID = strings.TrimSpace(rootID), strings.TrimSpace(taskID)
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, ProjectCutoverState{}, ProjectContext{}, fmt.Errorf("project pilot control: task store: %w", err)
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, taskID)
	if err != nil {
		return nil, ProjectCutoverState{}, ProjectContext{}, fmt.Errorf("project pilot control: resolve task: %w", err)
	}
	if strings.TrimSpace(state.Binding.TaskID) == "" {
		return nil, ProjectCutoverState{}, ProjectContext{},
			fmt.Errorf("%w: task %s has no project binding", ErrProjectCutoverTargetMismatch, taskID)
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return nil, ProjectCutoverState{}, ProjectContext{},
			fmt.Errorf("%w: %v", ErrProjectPilotControlMainRequired, err)
	}
	return store, state, main, nil
}

// ProjectPilotFreezeTask 冻结当前调度归属（缺记录按旧方活跃建记录并冻结，
// 同代同绑定幂等）。期望代次失配原样报 ErrProjectCutoverGenerationConflict。
func (s *Service) ProjectPilotFreezeTask(ctx context.Context, rootID, taskID string, expectedGeneration int64) (ProjectPilotPreflight, error) {
	store, state, _, err := projectPilotControlTarget(ctx, s, rootID, taskID)
	if err != nil {
		return ProjectPilotPreflight{}, err
	}
	if _, err := store.ProjectCutover().Freeze(ctx, ProjectCutoverRequest{
		RootID: state.RootID, TaskID: state.TaskID, Binding: state.Binding,
		ExpectedGeneration: expectedGeneration,
	}); err != nil {
		return ProjectPilotPreflight{}, fmt.Errorf("project pilot control: freeze: %w", err)
	}
	return s.ProjectPilotPreflight(ctx, state.RootID, state.TaskID)
}

// ProjectPilotSwitchToProjectTask 在已冻结且无未决认领时把任务交给项目负责人。
// 未冻结、错代与未决阻塞都原样报错，调用方结清或重冻后可安全重试。
func (s *Service) ProjectPilotSwitchToProjectTask(ctx context.Context, rootID, taskID string, expectedGeneration int64) (ProjectPilotPreflight, error) {
	store, state, _, err := projectPilotControlTarget(ctx, s, rootID, taskID)
	if err != nil {
		return ProjectPilotPreflight{}, err
	}
	if err := requirePilotCutoverFrozenForTransition(state); err != nil {
		return ProjectPilotPreflight{}, err
	}
	if _, err := store.ProjectCutover().SwitchToProject(ctx, ProjectCutoverRequest{
		RootID: state.RootID, TaskID: state.TaskID, Binding: state.Binding,
		ExpectedGeneration: expectedGeneration,
	}); err != nil {
		return ProjectPilotPreflight{}, fmt.Errorf("project pilot control: switch to project: %w", err)
	}
	return s.ProjectPilotPreflight(ctx, state.RootID, state.TaskID)
}

// ProjectPilotRollbackToLegacyTask 同样要求已冻结且无未决，把调度归还旧方。
func (s *Service) ProjectPilotRollbackToLegacyTask(ctx context.Context, rootID, taskID string, expectedGeneration int64) (ProjectPilotPreflight, error) {
	store, state, _, err := projectPilotControlTarget(ctx, s, rootID, taskID)
	if err != nil {
		return ProjectPilotPreflight{}, err
	}
	if err := requirePilotCutoverFrozenForTransition(state); err != nil {
		return ProjectPilotPreflight{}, err
	}
	if _, err := store.ProjectCutover().RollbackToLegacy(ctx, ProjectCutoverRequest{
		RootID: state.RootID, TaskID: state.TaskID, Binding: state.Binding,
		ExpectedGeneration: expectedGeneration,
	}); err != nil {
		return ProjectPilotPreflight{}, fmt.Errorf("project pilot control: rollback to legacy: %w", err)
	}
	return s.ProjectPilotPreflight(ctx, state.RootID, state.TaskID)
}

// requirePilotCutoverFrozenForTransition 把「必须先冻结」「未决阻塞」提前
// 成可查错误；代次与静默核对仍由 ProjectCutoverStore 的事务内权威判定兜底。
func requirePilotCutoverFrozenForTransition(state ProjectCutoverState) error {
	if !state.Recorded || state.Phase != ProjectCutoverPhaseFrozen {
		return fmt.Errorf("%w: task %s phase=%s recorded=%t, freeze first",
			ErrProjectCutoverNotFrozen, state.TaskID, state.Phase, state.Recorded)
	}
	if state.UnresolvedClaims > 0 {
		return fmt.Errorf("%w: task %s has %d unresolved execution claims",
			ErrProjectCutoverPendingEffects, state.TaskID, state.UnresolvedClaims)
	}
	return nil
}

// ProjectPilotRegister 为已切项目方、活跃代次的任务登记唯一试点：必须带
// 操作者与正 TTL（到期时间），登记后按权威事实复核资格，资格缺失立即撤销
// 并报可查原因。到期后仅原操作者及同绑定同代次可显式续登记。
func (s *Service) ProjectPilotRegister(ctx context.Context, rootID, taskID string, expectedGeneration int64, actorID string, ttl time.Duration) (ProjectPilotPreflight, error) {
	if ttl <= 0 {
		return ProjectPilotPreflight{}, ErrProjectDialogActionPilotInvalid
	}
	return s.registerProjectTask(ctx, rootID, taskID, expectedGeneration, actorID, ttl)
}

// BindProjectTask ties management to current ownership, with no clock deadline.
// Explicitly delegated registrations keep their own expiration semantics.
func (s *Service) BindProjectTask(ctx context.Context, rootID, taskID string, expectedGeneration int64, actorID string) (ProjectPilotPreflight, error) {
	return s.registerProjectTask(ctx, rootID, taskID, expectedGeneration, actorID, 0)
}

func (s *Service) registerProjectTask(ctx context.Context, rootID, taskID string, expectedGeneration int64, actorID string, ttl time.Duration) (ProjectPilotPreflight, error) {
	if s == nil {
		return ProjectPilotPreflight{}, errors.New("project pilot control: service unavailable")
	}
	actorID = strings.TrimSpace(actorID)
	rootID, taskID = strings.TrimSpace(rootID), strings.TrimSpace(taskID)
	if actorID == "" || rootID == "" || taskID == "" {
		return ProjectPilotPreflight{}, fmt.Errorf(
			"%w: actor, root and task required",
			ErrProjectDialogActionPilotInvalid)
	}
	store, state, main, err := projectPilotControlTarget(ctx, s, rootID, taskID)
	if err != nil {
		return ProjectPilotPreflight{}, err
	}
	if state.Generation != expectedGeneration {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: have %d, want %d", ErrProjectCutoverGenerationConflict, state.Generation, expectedGeneration)
	}
	if !state.Recorded || state.Owner != ProjectCutoverSideProject {
		return ProjectPilotPreflight{}, fmt.Errorf(
			"%w: task %s owner=%s recorded=%t, switch to project side before registering pilot",
			ErrProjectCutoverWrongOwner, taskID, state.Owner, state.Recorded)
	}
	if state.Phase != ProjectCutoverPhaseActive {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: task %s phase=%s generation=%d",
			ErrProjectCutoverFrozen, taskID, state.Phase, state.Generation)
	}
	if state.Binding.Ref.Revision < 1 || state.Generation < 1 {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: task %s binding revision=%d generation=%d",
			ErrProjectDialogActionPilotInvalid, taskID, state.Binding.Ref.Revision, state.Generation)
	}
	var archived string
	if err := store.db.QueryRowContext(ctx, `SELECT archived_at FROM tasks WHERE root_id=? AND id=?`, rootID, taskID).Scan(&archived); err != nil {
		return ProjectPilotPreflight{}, err
	}
	if archived != "" {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: task archived", ErrProjectDialogActionPilotStale)
	}
	if err := verifyStoredProjectBinding(ctx, store, main.Ref, main.OwnerID, taskID); err != nil {
		return ProjectPilotPreflight{}, err
	}
	pilot := &ProjectDialogActionPilot{
		ActorID: actorID, RootID: rootID, ProjectID: state.Binding.ProjectID,
		RootInstance: state.Binding.Ref.RootInstance, TaskID: taskID,
		BindingRevision: state.Binding.Ref.Revision, CutoverGeneration: state.Generation,
	}
	if ttl > 0 {
		pilot.ExpiresAt = time.Now().UTC().Add(ttl)
	} else {
		pilot.ownerRevision = time.Now().UnixNano()
	}
	existing := s.taskPilot(rootID, taskID)
	if state.UnresolvedClaims > 0 && existing == nil {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: task %s has %d unresolved execution claims", ErrProjectCutoverPendingEffects, taskID, state.UnresolvedClaims)
	}
	if existing != nil && (existing.ExpiresAt.IsZero() || time.Now().Before(existing.ExpiresAt)) {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: pilot already registered for task %s", ErrProjectPilotControlPilotConflict, existing.TaskID)
	}
	if err := registerPilot(ctx, store, pilot); err != nil {
		return ProjectPilotPreflight{}, err
	}
	registered := pilot
	pilot = s.taskPilot(rootID, taskID)
	if pilot == nil || *pilot != *registered {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: pilot changed during registration", ErrProjectPilotControlPilotConflict)
	}
	// 事后复核：资格缺失立即撤销，保证失败可查明且可安全重试，不暴露动作。
	status := s.taskPilotStatus(ctx, main, taskID)
	if !status.Eligible {
		_ = revokePilot(ctx, store, pilot)
		s.dialogPilots.CompareAndDelete(pilotKey{rootID, taskID}, pilot)
		return ProjectPilotPreflight{}, fmt.Errorf("%w: pilot ineligible after registration: %s",
			ErrProjectDialogActionPilotStale, status.Reason)
	}
	return s.ProjectPilotPreflight(ctx, rootID, taskID)
}

// ProjectPilotRevoke 显式撤销登记试点；只认 root/task 匹配的试点，撤销
// 其他任务的试点视为冲突拒绝。无登记试点时报可查错误，不静默成功。
func (s *Service) ProjectPilotRevoke(ctx context.Context, rootID, taskID string, expectedGeneration int64) (ProjectPilotPreflight, error) {
	if s == nil {
		return ProjectPilotPreflight{}, errors.New("project pilot control: service unavailable")
	}
	rootID, taskID = strings.TrimSpace(rootID), strings.TrimSpace(taskID)
	existing := s.taskPilot(rootID, taskID)
	if existing == nil {
		if s.ProjectPilotOccupied(rootID) {
			return ProjectPilotPreflight{}, ErrProjectPilotControlPilotConflict
		}
		return ProjectPilotPreflight{}, fmt.Errorf("%w: nothing to revoke for task %s", ErrProjectPilotControlNoPilot, taskID)
	}
	if existing.RootID != rootID || existing.TaskID != taskID {
		return ProjectPilotPreflight{}, fmt.Errorf(
			"%w: registered pilot targets task %s (root %s), not %s/%s",
			ErrProjectPilotControlPilotConflict, existing.TaskID, existing.RootID, rootID, taskID)
	}
	store, state, _, err := projectPilotControlTarget(ctx, s, rootID, taskID)
	if err != nil {
		return ProjectPilotPreflight{}, err
	}
	if state.Generation != expectedGeneration {
		return ProjectPilotPreflight{}, fmt.Errorf("%w: have %d, want %d", ErrProjectCutoverGenerationConflict, state.Generation, expectedGeneration)
	}
	if err := revokePilot(ctx, store, existing); err != nil {
		return ProjectPilotPreflight{}, err
	}
	s.dialogPilots.CompareAndDelete(pilotKey{rootID, taskID}, existing)
	return s.ProjectPilotPreflight(ctx, rootID, taskID)
}
