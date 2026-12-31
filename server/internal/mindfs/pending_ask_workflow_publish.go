package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// PendingAskActionWorkflowPublish 是「把这张图固化进目录」审批的 ActionKind。
//
// 它与 agentgw 的 workflow.publish_project / workflow.publish_global 并行而不同：
// 后者的 ExecuteApproved 走薄 HTTP 发布「当前草稿」，不携带落卡时冻结的图/参数
// 快照。这一类服务 mindfs 卡片快照审批 —— 批准的内容就是请求时用户看到的那份
// 图与参数，执行时复核各自 CAS 绑定（runflow revision + 图摘要 / 目录 revision /
// 草稿 revision），任一过期都不写目录，执行按失败留痕。
const PendingAskActionWorkflowPublish = "workflow.publish"

// 审批记录 ID 沿用旧活动卡 ID：同一 decisionID 派生同一 ID，既保住旧入口
// activity_id → 审批记录的一一映射，也让 CreatePendingAsk 的 decision_id 幂等
// 去重生效。Activity 影子行不再写入。
func workflowPublishAskID(decisionID string) string { return "workflow-publish:" + decisionID }
func workflowEditAskID(decisionID string) string    { return "workflow-edit:" + decisionID }
func workflowSaveAsAskID(decisionID string) string  { return "workflow-save-as:" + decisionID }

// publishPrecondition 从卡片请求里摘出 CAS 绑定，供审计与展示；执行仍以
// ActionPayload 里的快照为准并复核绑定有效性。
func publishPrecondition(req WorkflowPublishRequest) map[string]any {
	pre := map[string]any{}
	if id := strings.TrimSpace(req.WorkflowID); id != "" {
		pre["workflow_id"] = id
	}
	if rev := strings.TrimSpace(req.BaseDraftRevision); rev != "" {
		pre["base_draft_revision"] = rev
	}
	if rev := strings.TrimSpace(req.TemplateBaseRevision); rev != "" {
		pre["template_base_revision"] = rev
	}
	if run := strings.TrimSpace(req.SourceRunID); run != "" {
		pre["source_run_id"] = run
		pre["source_run_revision"] = req.SourceRunRevision
		pre["source_graph_hash"] = req.SourceGraphHash
	}
	if scope := strings.TrimSpace(req.Scope); scope != "" {
		pre["scope"] = scope
	}
	return pre
}

func publishAskTarget(req WorkflowPublishRequest) map[string]any {
	target := map[string]any{}
	if id := strings.TrimSpace(req.WorkflowID); id != "" {
		target["workflow_id"] = id
	}
	if scope := strings.TrimSpace(req.Scope); scope != "" {
		target["scope"] = scope
	}
	if run := strings.TrimSpace(req.SourceRunID); run != "" {
		target["source_run_id"] = run
	}
	return target
}

func workflowPublishCardPayload(card workflowPublishCard) (map[string]any, error) {
	raw, err := json.Marshal(card)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func workflowPublishCardFromPayload(payload map[string]any) (workflowPublishCard, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return workflowPublishCard{}, err
	}
	var card workflowPublishCard
	if err := json.Unmarshal(raw, &card); err != nil {
		return workflowPublishCard{}, err
	}
	return card, nil
}

// createWorkflowPublishPendingAsk 把「固化进目录」审批落成统一待办。审批锚点是
// pending_asks 的 CAS 状态，不再是 Activity 影子行；目录写入只发生在
// AnswerWorkflowPublishApproval 的批准分支，且恰好一次。
func (s *ActivityService) createWorkflowPublishPendingAsk(ctx context.Context, task Task, card workflowPublishCard, askID, body string) (PendingAsk, error) {
	if s == nil || s.tasks == nil {
		return PendingAsk{}, errors.New("task store unavailable")
	}
	userID := s.approvalUserID()
	if userID == "" {
		return PendingAsk{}, fmt.Errorf("%w: workflow publish approval requires user identity", ErrPendingAskInvalid)
	}
	payload, err := workflowPublishCardPayload(card)
	if err != nil {
		return PendingAsk{}, fmt.Errorf("workflow publish card payload: %w", err)
	}
	store := NewPendingAskStore(s.tasks.db)
	return store.CreatePendingAsk(ctx, PendingAskCreate{
		ID:                 askID,
		TaskID:             task.ID,
		RootID:             task.RootID,
		Source:             PendingAskSourceActionGate,
		Kind:               PendingAskKindApproval,
		ActionKind:         PendingAskActionWorkflowPublish,
		ActionTarget:       publishAskTarget(card.Request),
		ActionPayload:      payload,
		ActionPrecondition: publishPrecondition(card.Request),
		ActionSummary:      body,
		ActionReason:       strings.TrimSpace(card.Request.Reason),
		UserID:             userID,
		DecisionID:         card.DecisionID,
	})
}

// AnswerWorkflowPublishApproval 执行一次对「固化进目录」审批的人工决定：先 CAS
// 决定（pending → approved / rejected），批准分支再领取执行权并按卡片快照写目录；
// 拒绝分支什么都不写。过期、越权与重复决定都被 CAS 拒绝 —— 只有一次决定生效，
// 执行只被领取一次。
func (s *Service) AnswerWorkflowPublishApproval(ctx context.Context, rootID, taskID, askID string, approve bool, note, userID string) (PendingAsk, error) {
	store, err := s.PendingAskStoreForRoot(rootID)
	if err != nil {
		return PendingAsk{}, err
	}
	ask, err := store.GetPendingAsk(ctx, askID)
	if err != nil {
		return PendingAsk{}, err
	}
	if ask.Kind != PendingAskKindApproval || ask.ActionKind != PendingAskActionWorkflowPublish || ask.TaskID != taskID {
		return ask, fmt.Errorf("%w: %s is not a workflow publish approval of task %s", ErrPendingAskInvalid, askID, taskID)
	}
	decision := PendingAskDecisionReject
	if approve {
		decision = PendingAskDecisionApprove
	}
	decided, err := store.DecideApproval(ctx, askID, PendingAskDecisionInput{
		Decision:    decision,
		ActorRole:   PendingAskActorUser,
		ActorUserID: strings.TrimSpace(userID),
		Note:        strings.TrimSpace(note),
	})
	if err != nil {
		return ask, err
	}
	if ts, terr := s.taskStore(rootID); terr == nil {
		s.broadcastTask(ctx, ts, taskID)
	}
	if !approve {
		return decided, nil
	}
	return s.executeWorkflowPublishApproval(ctx, rootID, taskID, decided)
}

// executeWorkflowPublishApproval 为已批准的卡片领取执行权并写目录。任何失败都
// 收敛为 failed（原因留痕），用户看到「已批准但没写入」，可以重新发起；目录
// 绝不会被写半份。快照过期按 ErrWorkflowPublishStale 返回。
func (s *Service) executeWorkflowPublishApproval(ctx context.Context, rootID, taskID string, decided PendingAsk) (PendingAsk, error) {
	store, err := s.PendingAskStoreForRoot(rootID)
	if err != nil {
		return decided, err
	}
	claimToken := newID("publish-exec")
	claimed, err := store.ClaimApprovalExecution(ctx, decided.ID, PendingAskExecutionClaim{
		ActorRole:  PendingAskActorController,
		ClaimedBy:  "workflow_publish_approval",
		ClaimToken: claimToken,
	})
	if err != nil {
		return decided, err
	}
	card, err := workflowPublishCardFromPayload(claimed.ActionPayload)
	if err != nil {
		return s.completeFailedExecution(ctx, store, decided.ID, claimToken, fmt.Errorf("approval payload unreadable: %w", err))
	}
	taskStore, err := s.taskStore(rootID)
	if err != nil {
		return s.completeFailedExecution(ctx, store, decided.ID, claimToken, err)
	}
	task, err := taskStore.GetTask(ctx, taskID)
	if err != nil {
		return s.completeFailedExecution(ctx, store, decided.ID, claimToken, err)
	}
	result, err := s.applyApprovedPublishCard(ctx, taskStore, task, &card)
	if err != nil {
		return s.completeFailedExecution(ctx, store, decided.ID, claimToken, err)
	}
	done, err := store.CompleteApprovalExecution(ctx, decided.ID, PendingAskExecutionCompletion{
		ClaimToken: claimToken,
		Succeeded:  true,
		Result:     result,
	})
	if err != nil {
		return claimed, err
	}
	if ts, terr := s.taskStore(rootID); terr == nil {
		s.broadcastTask(ctx, ts, taskID)
	}
	return done, nil
}

func (s *Service) completeFailedExecution(ctx context.Context, store *PendingAskStore, id, claimToken string, cause error) (PendingAsk, error) {
	failed, err := store.CompleteApprovalExecution(ctx, id, PendingAskExecutionCompletion{
		ClaimToken: claimToken,
		Succeeded:  false,
		Error:      cause.Error(),
	})
	if err != nil {
		return PendingAsk{}, err
	}
	// 原样返回 cause：快照过期等哨兵错误必须保留包装，调用方（HTTP 409 映射）
	// 才能用 errors.Is 认出；失败原因已经写进 ask 的 execution_error。
	return failed, cause
}

// applyApprovedPublishCard 按卡片类型把获批快照写进目录。每个分支复核自己的
// CAS 绑定（runflow revision + 图摘要 / 目录 revision / 草稿 revision），任一
// 过期都不写目录并返回 ErrWorkflowPublishStale。
func (s *Service) applyApprovedPublishCard(ctx context.Context, store *TaskStore, task Task, card *workflowPublishCard) (map[string]any, error) {
	workflows := s.activityServiceForRoot(store.root.ID)
	if workflows == nil {
		return nil, errors.New("workflow control-plane store unavailable")
	}
	if strings.TrimSpace(card.Request.SourceGraphHash) != "" {
		return s.applyRunflowSaveCard(ctx, store, workflows, card)
	}
	if strings.TrimSpace(card.Request.TemplateBaseRevision) != "" {
		return s.applyTemplateEditCard(ctx, workflows, card)
	}
	return s.applyNewPublishCard(ctx, workflows, task, card)
}

// applyRunflowSaveCard 原子复核「Runflow 那一版没变过」（revision + 图摘要），
// 然后恰好创建一个新 Workflow。只保存用户看到的模板快照：审批期间的环境变化
// 不得改变获批图或参数。
func (s *Service) applyRunflowSaveCard(ctx context.Context, store *TaskStore, workflows *WorkflowStore, card *workflowPublishCard) (map[string]any, error) {
	run, err := store.RunflowByID(ctx, card.Request.SourceRunID)
	if err != nil {
		return nil, fmt.Errorf("%w: source runflow %s no longer exists", ErrWorkflowPublishStale, card.Request.SourceRunID)
	}
	if run.Revision != card.Request.SourceRunRevision || WorkflowGraphHash(run.Graph) != card.Request.SourceGraphHash {
		return nil, fmt.Errorf("%w: runflow %s was edited (pinned revision %d)", ErrWorkflowPublishStale, run.ID, card.Request.SourceRunRevision)
	}
	// 只保存用户看到的模板快照。审批期间的环境变化不得改变获批图或参数。
	graph := stripTaskBoundRuntimeParams(cloneGraph(card.Request.Graph))
	params := cloneWorkflowParameters(card.Request.Parameters)
	sourceNodes := append([]WorkflowPublishSourceNode(nil), card.Request.SourceNodes...)
	artifactRefs := append([]string(nil), card.Request.SourceArtifactRefs...)
	meta := &WorkflowMeta{
		Description:        "从已验证 Runflow 抽象的可复用流程",
		UseCases:           []string{},
		Tags:               []string{},
		AutoSelectEnabled:  true,
		SourceRunID:        run.ID,
		SourceNodes:        sourceNodes,
		SourceArtifactRefs: artifactRefs,
		SourcePermissions:  WorkflowGraphPermissions(graph),
	}
	if len(meta.SourcePermissions) == 0 {
		meta.SourcePermissions = append([]string(nil), card.Request.SourcePermissions...)
	}
	wf, err := workflows.SaveWorkflowTemplate(ctx, "", "", card.Request.Name, "user", graph, params, meta)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"saved_workflow_id":       wf.ID,
		"saved_workflow_revision": wf.Revision,
		"source_run_id":           run.ID,
	}, nil
}

// applyTemplateEditCard 决议「原位编辑」：批准 = 按卡住的目录 revision CAS 原地
// 覆盖，只生效一次；条目被改过按 stale 落失败，目录不动。图与参数用卡里的快照。
func (s *Service) applyTemplateEditCard(ctx context.Context, workflows *WorkflowStore, card *workflowPublishCard) (map[string]any, error) {
	current, err := workflows.GetWorkflow(ctx, card.Request.WorkflowID)
	if err != nil {
		return nil, fmt.Errorf("%w: workflow %s no longer exists", ErrWorkflowPublishStale, card.Request.WorkflowID)
	}
	if current.Revision != card.Request.TemplateBaseRevision {
		return nil, fmt.Errorf("%w: workflow %s was edited (pinned %s)", ErrWorkflowPublishStale, card.Request.WorkflowID, card.Request.TemplateBaseRevision)
	}
	graph := stripTaskBoundRuntimeParams(cloneWorkflowDefinition(card.Request.Graph))
	params := cloneWorkflowParameters(card.Request.Parameters)
	name := strings.TrimSpace(card.Request.Name)
	if name == "" {
		name = current.Name
	}
	meta := defaultWorkflowMeta(card.Request.WorkflowID)
	meta.Name = name
	wf, err := workflows.SaveWorkflowTemplate(ctx, card.Request.WorkflowID, card.Request.TemplateBaseRevision, name, "router", graph, params, meta)
	if err != nil {
		if errors.Is(err, ErrWorkflowRevisionConflict) {
			// 核对与写入之间条目又被改过：CAS 兜住，目录不动。
			return nil, fmt.Errorf("%w: workflow %s was edited between check and write (pinned %s)", ErrWorkflowPublishStale, card.Request.WorkflowID, card.Request.TemplateBaseRevision)
		}
		return nil, err
	}
	return map[string]any{
		"workflow_id": wf.ID,
		"revision":    wf.Revision,
		"mode":        "template_edit",
	}, nil
}

// applyNewPublishCard 走草稿 CAS 发布（新建/派生卡）。批准方是人，publishedBy
// 记到人身上，便于审计「谁让它进的目录」。
func (s *Service) applyNewPublishCard(ctx context.Context, workflows *WorkflowStore, task Task, card *workflowPublishCard) (map[string]any, error) {
	req, err := card.Request.Normalize()
	if err != nil {
		return nil, err
	}
	version, err := commitWorkflowPublish(ctx, workflows, req, task.RootID, "user")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"workflow_id": version.WorkflowID,
		"version":     version.Version,
		"revision":    version.Revision,
		"mode":        "publish",
	}, nil
}
