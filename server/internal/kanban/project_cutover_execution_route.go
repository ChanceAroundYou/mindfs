package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// routeActionWithCutover 保留原授权检查之后、实际副作用之前的接入口：绑定任务
// 先领取当前归属方的执行认领，成功结清证据；失败或失联记 unknown，不由重放
// 自动解封。只读或用户明确停止动作始终放行。
func (s *ActivityService) applyRouteActionWithCutover(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	if routeActionBypassesCutoverClaim(action) {
		return s.applyAuthorizedRouteAction(ctx, decision, task, userAct, state, action)
	}
	cutover, bound, err := resolveTaskCutoverBinding(ctx, s.tasks, task.RootID, task.ID)
	if err != nil {
		return fmt.Errorf("route action: %w", err)
	}
	if !bound {
		return s.applyAuthorizedRouteAction(ctx, decision, task, userAct, state, action)
	}
	// 接管后仍保留旧入口的用户/Worker 对话。答复由决策转录直接投影，
	// 不调用 applyRouteSay，避免旧方改写项目方的任务状态和结果摘要。
	if action.Kind == RouterActionSay && cutover.Owner == ProjectCutoverSideProject &&
		!RouterActionNeedsApproval(action) {
		if strings.TrimSpace(action.Body) == "" {
			return errors.New("say body required")
		}
		return nil
	}
	claim, effectID, err := claimCutoverExecution(ctx, s.tasks, cutover,
		ProjectCutoverSideLegacy, decision.ID, action.Seq)
	if err != nil {
		return fmt.Errorf("route action: %w", err)
	}
	if claim.Replayed {
		return s.replayLegacyRouteCutover(ctx, claim, effectID, decision, task, action)
	}
	if err := s.precheckLegacyClaimedRun(ctx, task, decision, action); err != nil {
		return settleCutoverUnknownWithError(ctx, s.tasks, cutover, effectID, ProjectCutoverSideLegacy, err)
	}
	if err := s.applyAuthorizedRouteAction(ctx, decision, task, userAct, state, action); err != nil {
		return settleCutoverUnknownWithError(ctx, s.tasks, cutover, effectID, ProjectCutoverSideLegacy, err)
	}
	ev, runID, err := s.buildLegacyRouteCutoverEvidence(ctx, effectID, decision, task, userAct, action)
	if err != nil {
		return settleCutoverUnknownWithError(ctx, s.tasks, cutover, effectID, ProjectCutoverSideLegacy, err)
	}
	raw, err := marshalCutoverExecutionEvidence(ev)
	if err != nil {
		return settleCutoverUnknownWithError(ctx, s.tasks, cutover, effectID, ProjectCutoverSideLegacy, err)
	}
	if err := settleCutoverExecution(ctx, s.tasks, cutover, effectID, ProjectCutoverSideLegacy,
		ProjectCutoverOutcomeResolved, raw, runID); err != nil {
		return fmt.Errorf("route action: record resolved effect: %w", err)
	}
	return nil
}

func (s *ActivityService) applyAuthorizedRouteAction(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	state *routeApplyState,
	action RouterAction,
) error {
	if RouterActionNeedsApproval(action) {
		return s.requestRouterActionApproval(ctx, decision, task, action)
	}
	return s.applyRouteActionKind(ctx, decision, task, userAct, state, action)
}

func routeActionBypassesCutoverClaim(action RouterAction) bool {
	switch action.Kind {
	case RouterActionSilent, RouterActionPauseTask, RouterActionCancelRun,
		RouterActionCancelNode, RouterActionInterruptNode:
		return true
	case RouterActionSendToNode:
		return strings.EqualFold(strings.TrimSpace(action.Mode), "interrupt")
	default:
		return false
	}
}

func legacyRouteActionStartsRun(kind RouterActionKind) bool {
	return kind == RouterActionRunWorkflow || kind == RouterActionMessageAgent
}

func (s *ActivityService) replayLegacyRouteCutover(
	ctx context.Context,
	claim ProjectCutoverClaim,
	effectID string,
	decision *RouterDecision,
	task Task,
	action RouterAction,
) error {
	identity := cutoverExecutionIdentity{
		EffectID: effectID, Side: ProjectCutoverSideLegacy, Entrypoint: cutoverExecutionEntryLegacy,
		DecisionID: decision.ID, ActionSeq: action.Seq, Kind: string(action.Kind),
		TaskID: task.ID, RequireRun: legacyRouteActionStartsRun(action.Kind),
	}
	_, _, err := verifyCutoverClaimEvidence(ctx, s.tasks, claim, identity)
	if err != nil {
		return fmt.Errorf("route action: %w", err)
	}
	return nil
}

func (s *ActivityService) precheckLegacyClaimedRun(
	ctx context.Context,
	task Task,
	decision *RouterDecision,
	action RouterAction,
) error {
	if !legacyRouteActionStartsRun(action.Kind) || strings.TrimSpace(decision.PlaceholderActivityID) != "" {
		return nil
	}
	runID := routeLaunchRunID(decision.ID, action.Seq)
	if runID == "" {
		return nil
	}
	run, err := s.tasks.RunflowByID(ctx, runID)
	if errors.Is(err, ErrRunflowNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("project cutover: precheck legacy run %s: %w", runID, err)
	}
	if run.TaskID != task.ID {
		return fmt.Errorf("%w: pre-existing run %s belongs to task %s, want %s",
			ErrProjectCutoverEvidenceMissing, run.ID, run.TaskID, task.ID)
	}
	expected, err := s.legacyRouteExpectedGraphDigest(ctx, task, nil, action)
	if err != nil {
		return err
	}
	if strings.TrimSpace(run.GraphHash) == "" || WorkflowGraphHash(run.Graph) != run.GraphHash ||
		(expected != "" && run.GraphHash != expected) {
		return fmt.Errorf("%w: pre-existing run %s graph digest %q does not match action",
			ErrProjectCutoverEvidenceMissing, run.ID, run.GraphHash)
	}
	return fmt.Errorf("%w: run %s already exists before claimed legacy launch",
		ErrProjectCutoverEvidenceMissing, run.ID)
}

func (s *ActivityService) buildLegacyRouteCutoverEvidence(
	ctx context.Context,
	effectID string,
	decision *RouterDecision,
	task Task,
	userAct *TaskActivity,
	action RouterAction,
) (projectCutoverExecutionEvidence, string, error) {
	ev := projectCutoverExecutionEvidence{
		Version: cutoverExecutionEvidenceVersion, EffectID: effectID,
		Side: string(ProjectCutoverSideLegacy), Entrypoint: cutoverExecutionEntryLegacy,
		DecisionID: decision.ID, ActionSeq: action.Seq, Kind: string(action.Kind), TaskID: task.ID,
	}
	if !legacyRouteActionStartsRun(action.Kind) {
		return ev, "", nil
	}
	runID, err := s.legacyRouteCutoverRunID(ctx, decision, action)
	if err != nil {
		return projectCutoverExecutionEvidence{}, "", err
	}
	run, err := s.tasks.RunflowByID(ctx, runID)
	if err != nil {
		return projectCutoverExecutionEvidence{}, "", fmt.Errorf(
			"%w: legacy run %s: %v", ErrProjectCutoverEvidenceMissing, runID, err)
	}
	if run.TaskID != task.ID {
		return projectCutoverExecutionEvidence{}, "", fmt.Errorf("%w: run %s belongs to task %s, want %s",
			ErrProjectCutoverEvidenceMissing, run.ID, run.TaskID, task.ID)
	}
	expected, err := s.legacyRouteExpectedGraphDigest(ctx, task, userAct, action)
	if err != nil {
		return projectCutoverExecutionEvidence{}, "", err
	}
	if strings.TrimSpace(run.GraphHash) == "" || WorkflowGraphHash(run.Graph) != run.GraphHash ||
		(expected != "" && run.GraphHash != expected) {
		return projectCutoverExecutionEvidence{}, "", fmt.Errorf(
			"%w: run %s graph digest %q != expected %q",
			ErrProjectCutoverEvidenceMissing, run.ID, run.GraphHash, expected)
	}
	ev.RunID = run.ID
	ev.GraphDigest = run.GraphHash
	return ev, run.ID, nil
}

func (s *ActivityService) legacyRouteCutoverRunID(
	ctx context.Context,
	decision *RouterDecision,
	action RouterAction,
) (string, error) {
	if !legacyRouteActionStartsRun(action.Kind) {
		return "", nil
	}
	if strings.TrimSpace(decision.PlaceholderActivityID) == "" {
		deterministic := routeLaunchRunID(decision.ID, action.Seq)
		if deterministic != "" {
			if _, err := s.tasks.RunflowByID(ctx, deterministic); err == nil {
				return deterministic, nil
			} else if !errors.Is(err, ErrRunflowNotFound) {
				return "", fmt.Errorf("project cutover: load legacy run %s: %w", deterministic, err)
			}
		}
	}
	effect, err := NewRouterStore(s.tasks.db).RouteLaunchEffect(ctx, decision.ID, action.Seq)
	if err != nil {
		if errors.Is(err, ErrRouterLaunchEffectNotFound) {
			return "", fmt.Errorf("%w: legacy %s launch effect missing", ErrProjectCutoverEvidenceMissing, action.Kind)
		}
		return "", fmt.Errorf("project cutover: load legacy launch effect: %w", err)
	}
	if runID := strings.TrimSpace(effect.RunID); runID != "" {
		return runID, nil
	}
	if activityID := strings.TrimSpace(effect.ActivityID); activityID != "" && s.activities != nil {
		if act, aerr := s.activities.Get(ctx, activityID); aerr == nil && strings.TrimSpace(act.RunID) != "" {
			return strings.TrimSpace(act.RunID), nil
		}
	}
	return "", fmt.Errorf("%w: legacy %s launch has no run", ErrProjectCutoverEvidenceMissing, action.Kind)
}

// legacyRouteExpectedGraphDigest 用与启动路径相同的解析/建图规则核对 Run 图摘要；
// 声明了参数的发布版本在落库时会绑定运行期值，重复计算不可比较，返回空只做完整性校验。
func (s *ActivityService) legacyRouteExpectedGraphDigest(
	ctx context.Context,
	task Task,
	userAct *TaskActivity,
	action RouterAction,
) (string, error) {
	switch action.Kind {
	case RouterActionRunWorkflow:
		version, err := s.resolveRouteWorkflowVersion(ctx, task, action)
		if err != nil {
			return "", fmt.Errorf("%w: resolve legacy workflow graph: %v", ErrProjectCutoverEvidenceMissing, err)
		}
		if len(version.Parameters) > 0 {
			return "", nil
		}
		digest := WorkflowGraphHash(version.Graph)
		if digest == "" {
			return "", fmt.Errorf("%w: legacy workflow graph digest empty", ErrProjectCutoverEvidenceMissing)
		}
		return digest, nil
	case RouterActionMessageAgent:
		selection := s.resolveBuiltInSelection(ctx, task.ID, activityTurnSelection(userAct))
		digest := WorkflowGraphHash(builtinWorkflowGraph(selection, strings.TrimSpace(action.Body)))
		if digest == "" {
			return "", fmt.Errorf("%w: legacy built-in graph digest empty", ErrProjectCutoverEvidenceMissing)
		}
		return digest, nil
	default:
		return "", nil
	}
}
