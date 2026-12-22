package kanban

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Runflow 另存 Workflow 的发起端（Runflow 改造 2026-12-17 任务 7）。
// Router 只能发起：RequestWorkflowSave 把 Runflow 当前 revision 与图摘要钉进
// 统一审批待办（pending_asks，ActionKind workflow.publish）；决议只能由 CLI/UI
// 的人做（Service.AnswerWorkflowPublishApproval），Router 工具面没有任何
// 批准/拒绝动作。批准绑定这一版：Runflow 之后被编辑（revision 或图摘要变化）
// 则批准失效，须重新发起。

// RequestWorkflowSave 发起「把任务当前 Runflow 的运行图另存为新 Workflow」的
// 审批请求。expectedRevision > 0 时要求 Runflow 正好停在该版，否则
// ErrRunConflict；传 0 表示钉住当前版。同一 decisionID 重放幂等（decision_id
// 去重）。name 为空时用 Runflow id 生成默认名。
func (s *ActivityService) RequestWorkflowSave(ctx context.Context, task Task, decisionID, name string, expectedRevision int) error {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return errors.New("workflow save request requires a decision id")
	}
	run, err := s.tasks.RunflowForTask(ctx, task.ID)
	if err != nil {
		if errors.Is(err, ErrRunflowNotFound) {
			return fmt.Errorf("task %s has no runflow; nothing to save as workflow", task.ID)
		}
		return err
	}
	if expectedRevision > 0 && run.Revision != expectedRevision {
		return fmt.Errorf("%w: runflow %s is at revision %d, request expected %d", ErrRunConflict, run.ID, run.Revision, expectedRevision)
	}
	digest := strings.TrimSpace(run.GraphHash)
	if digest == "" {
		digest = WorkflowGraphHash(run.Graph)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = fmt.Sprintf("Runflow 另存 · %s", run.ID)
	}
	abstractGraph, abstractParams, abstractSources := workflowReuseTemplate(ctx, s, task, run)
	req := WorkflowPublishRequest{
		WorkflowID:         run.ID,
		Name:               name,
		Scope:              WorkflowScopeProject,
		Graph:              cloneGraph(abstractGraph),
		Parameters:         abstractParams,
		SourceRunID:        run.ID,
		SourceRunRevision:  run.Revision,
		SourceGraphHash:    digest,
		SourceNodes:        workflowTemplateSourceNodes(abstractGraph, run),
		SourceArtifactRefs: append([]string(nil), abstractSources.Artifacts...),
		SourcePermissions:  WorkflowGraphPermissions(abstractGraph),
	}
	card := workflowPublishCard{Request: req, DecisionID: decisionID}
	_, err = s.createWorkflowPublishPendingAsk(ctx, task, card, workflowSaveAsAskID(decisionID), runflowSaveCardBody(req))
	return err
}

// applyRouteRequestWorkflowSave 把 router 的 request_save_workflow_from_runflow
// 动作落到发起端。Router 只能发起，批准只能由用户在 CLI/UI 上做。
func (s *ActivityService) applyRouteRequestWorkflowSave(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	return s.RequestWorkflowSave(ctx, task, decision.ID, action.WorkflowName, 0)
}

func runflowSaveCardBody(req WorkflowPublishRequest) string {
	digest := req.SourceGraphHash
	if len(digest) > 12 {
		digest = digest[:12]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "把当前 Runflow 的运行图另存为新的 Workflow：**%s**\n\n", req.Name)
	fmt.Fprintf(&b, "来源 Runflow：`%s`（revision %d，图摘要 `%s…`，%d 个节点）。\n", req.SourceRunID, req.SourceRunRevision, digest, len(req.Graph.Nodes))
	b.WriteString("\n批准绑定这一版：Runflow 之后被编辑则批准失效，须重新发起。批准后创建一个新 Workflow（新 id，不继承）；拒绝/撤销则什么都不写。只有用户能在 CLI/UI 上决议。")
	return b.String()
}
