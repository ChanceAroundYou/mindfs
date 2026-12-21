package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"strings"
)

// ActivityTypeWorkflowPublish 是「把这张图固化进目录」的待批准卡。载荷里带完整
// 请求（含整张图），所以批准时看到的就是将要写入的东西；卡片的 id 由决策 id
// 派生，重放不会插出第二张。
const ActivityTypeWorkflowPublish = "workflow_publish"

// workflowPublishCard 是卡片的 payload 形状。
type workflowPublishCard struct {
	Request    WorkflowPublishRequest `json:"request"`
	DecisionID string                 `json:"decision_id,omitempty"`
}

// applyRouteSaveWorkflow 落一次「固化 workflow」的决策。
//
// 2026-12-19 执行口径：保存抽象后的定义须绑定 revision 并经用户审批。新条目、
// 派生与原位编辑一律落一张待批准卡，等人点批准 —— Router 永远不能自己把人该批
// 的事批了；批准前目录不动，决议只认 ResolveWorkflowPublish 的人工决定。
func (s *ActivityService) applyRouteSaveWorkflow(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.tasks != nil {
		engine, err := s.tasks.TaskEngine(ctx, task.ID)
		if err != nil {
			return err
		}
		if action.Graph != nil && engine.Engine != EngineWorkflow {
			return errors.New("save_workflow dynamic graph requires a successful workflow run")
		}
		if engine.Engine == EngineWorkflow {
			run, err := s.tasks.RunflowByID(ctx, engine.RunflowID)
			if err != nil {
				return err
			}
			if ProjectStatusFromRun(run) != StatusSuccess {
				return fmt.Errorf("save_workflow requires a successful workflow run (status=%s)", ProjectStatusFromRun(run))
			}
			if req, reqErr := s.workflowPublishRequest(ctx, action); reqErr == nil {
				req.SourceRunID = run.ID
				if rows, rowsErr := s.tasks.ListRunflowNodes(ctx, run.ID); rowsErr == nil {
					latest := map[string]WorkflowPublishSourceNode{}
					for _, row := range rows {
						if row.LoopPath != "" {
							continue
						}
						candidate := WorkflowPublishSourceNode{NodeID: row.NodeID, Attempt: row.Attempt, Agent: row.Agent, Model: row.Model}
						if old, ok := latest[row.NodeID]; !ok || candidate.Attempt > old.Attempt {
							latest[row.NodeID] = candidate
						}
					}
					for _, node := range latest {
						req.SourceNodes = append(req.SourceNodes, node)
					}
					sort.Slice(req.SourceNodes, func(i, j int) bool { return req.SourceNodes[i].NodeID < req.SourceNodes[j].NodeID })
				}
				// Task 11：成功 Run 的具体值提取为参数，同时保留 artifact refs
				// 与权限要求；保存结果仍是普通 Workflow。二次保存已参数化的
				// 版本时沿用仍被图引用的旧参数。
				baseDefaults := req.Parameters // 派生模式带过来的来源版本默认值
				sources := s.workflowParameterSourcesForSave(ctx, task, run, req.Graph)
				var existing []WorkflowParameter
				if s.workflows != nil && run.Version != "" {
					if ver, verErr := s.getVersionInOrder(ctx, run.Version); verErr == nil {
						existing = ver.Parameters
					}
				}
				req.Graph, req.Parameters = ExtractWorkflowParameters(req.Graph, sources)
				// 来源默认值排在当前运行版本参数之后：同名的派生默认值优先，
				// 本次从具体值提取出的参数再覆盖两者。
				existing = append(append([]WorkflowParameter(nil), existing...), baseDefaults...)
				req.Parameters = mergeWorkflowParameters(existing, req.Parameters, req.Graph)
				req.SourceArtifactRefs = sources.Artifacts
				req.SourcePermissions = WorkflowGraphPermissions(req.Graph)
				return s.applyRouteSaveWorkflowWithRequest(ctx, decision, task, action, req)
			}
		}
	}
	return s.applyRouteSaveWorkflowWithRequest(ctx, decision, task, action, WorkflowPublishRequest{})
}

func (s *ActivityService) applyRouteSaveWorkflowWithRequest(ctx context.Context, decision *RouterDecision, task Task, action RouterAction, source WorkflowPublishRequest) error {
	req, err := s.workflowPublishRequest(ctx, action)
	if err != nil {
		return err
	}
	if source.SourceRunID != "" {
		req.SourceRunID = source.SourceRunID
		req.SourceNodes = source.SourceNodes
		req.Parameters = source.Parameters
		req.SourceArtifactRefs = source.SourceArtifactRefs
		req.SourcePermissions = source.SourcePermissions
		if len(source.Graph.Nodes) > 0 {
			req.Graph = source.Graph
		}
	}
	if s.workflows == nil {
		return errors.New("workflow control-plane store unavailable")
	}
	// 在落卡/写目录之前就把没有值的 {param.*} 和畸形占位符挡下来；只校验
	// {param.*}，{previous_input} 等 Router 运行期占位符不受影响。
	if err := validateWorkflowParameterBindings(req.Graph, req.Parameters, "save_workflow "+req.WorkflowID); err != nil {
		return err
	}
	if strings.TrimSpace(action.BaseRevision) != "" {
		// 原位编辑：绑定 Router 在 inspect_workflow 里看到的那一版落待批准卡。
		// 批准前不写目录；决议时按这一版做 CAS，目录被改过则批准失效、什么都不写。
		req.TemplateBaseRevision = strings.TrimSpace(action.BaseRevision)
		wf, err := s.workflows.GetWorkflow(ctx, req.WorkflowID)
		if err != nil {
			return fmt.Errorf("workflow %s not found: %w", req.WorkflowID, err)
		}
		if wf.Revision != req.TemplateBaseRevision {
			return fmt.Errorf("workflow %s was edited since inspect (base_revision %s is stale): run router_inspect_workflow again and re-apply", req.WorkflowID, req.TemplateBaseRevision)
		}
		graph := cloneWorkflowDefinition(req.Graph)
		graph.RootID = RootIDForScope(task.RootID, strings.TrimSpace(action.Scope))
		fillDefaultNodeAgent(graph.Nodes)
		req.Graph = graph
		if strings.TrimSpace(req.Name) == "" {
			// 卡面要显示将被写入的名字；留空时沿用目标条目现有名字。
			req.Name = strings.TrimSpace(wf.Name)
		}
		return s.recordWorkflowTemplateEditRequest(ctx, decision, task, req)
	}
	draft, err := s.workflows.GetDraft(ctx, req.WorkflowID)
	switch {
	case err == nil:
		req.BaseDraftRevision = draft.Revision
	case errors.Is(err, ErrDraftNotFound):
	default:
		return err
	}
	// 新条目 / 派生同样落待批准卡：批准前不写目录，批准后按请求时看到的
	// 草稿 revision 做 CAS 发布。
	return s.recordWorkflowPublishRequest(ctx, decision, task, req)
}

// workflowPublishRequest 把动作翻译成请求。派生模式下从目标条目已发布的最高版本
// 复制图 —— 记录 `derived_from`，不改来源条目的版本链。
func (s *ActivityService) workflowPublishRequest(ctx context.Context, action RouterAction) (WorkflowPublishRequest, error) {
	req := WorkflowPublishRequest{
		WorkflowID:  strings.TrimSpace(action.WorkflowID),
		Name:        strings.TrimSpace(action.WorkflowName),
		Scope:       strings.TrimSpace(action.Scope),
		DerivedFrom: strings.TrimSpace(action.DerivedFrom),
		Reason:      strings.TrimSpace(action.Reason),
	}
	if action.Graph != nil {
		// 补 agent 只改副本：决策里存的图还要原样重放。
		req.Graph = cloneWorkflowDefinition(*action.Graph)
		fillDefaultNodeAgent(req.Graph.Nodes)
	}
	req, err := req.Normalize()
	if err != nil {
		return req, err
	}
	if req.Graph.Nodes != nil {
		return req, nil
	}
	if req.DerivedFrom == "" {
		return req, errors.New("save_workflow requires graph or base_workflow_id")
	}
	if s.workflows == nil {
		return req, errors.New("workflow control-plane store unavailable")
	}
	latest, ok := s.latestVersion(ctx, req.DerivedFrom)
	if !ok {
		return req, fmt.Errorf("workflow %s has no published version to derive from", req.DerivedFrom)
	}
	base, err := s.getVersionInOrder(ctx, latest)
	if err != nil {
		return req, err
	}
	graph := base.Graph
	graph.RootID = ""
	sanitized, err := sanitizeRouterGraph(&graph)
	if err != nil {
		return req, err
	}
	// 派生沿用来源的图，agent 同样要落成具体 harness。
	req.Graph = *sanitized
	// 来源图里的 {param.*} 必须连同来源版本的默认值一起复制，否则派生版本
	// 会把这些占位符冻结成没有值的字面量。只保留图仍引用的参数。
	req.Parameters = filterWorkflowParametersReferencedByGraph(base.Parameters, req.Graph)
	return req, nil
}

// recordWorkflowPublishRequest 写待批准卡。状态停在 waiting_user：它是一条要人
// 拍板的行，不是已完成的通知。
func (s *ActivityService) recordWorkflowPublishRequest(ctx context.Context, decision *RouterDecision, task Task, req WorkflowPublishRequest) error {
	payload, err := json.Marshal(workflowPublishCard{Request: req, DecisionID: decision.ID})
	if err != nil {
		return err
	}
	act := &TaskActivity{
		ID:          "workflow-publish:" + decision.ID,
		TaskID:      task.ID,
		RootID:      task.RootID,
		Type:        ActivityTypeWorkflowPublish,
		Author:      "router",
		Role:        "system",
		Status:      ActivityStatusWaitingUser,
		Body:        workflowPublishCardBody(req),
		PayloadJSON: string(payload),
	}
	_, err = s.activities.InsertOrIgnore(ctx, act)
	return err
}

func workflowPublishCardBody(req WorkflowPublishRequest) string {
	scope := "当前项目"
	if req.Scope == WorkflowScopeGlobal {
		scope = "全局（所有项目）"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Router 想把一版工作流固化进目录：**%s**（`%s`，%s，%d 个节点）。\n\n", req.Name, req.WorkflowID, scope, len(req.Graph.Nodes))
	if req.DerivedFrom != "" {
		fmt.Fprintf(&b, "来源：从 `%s` 派生。\n", req.DerivedFrom)
	}
	if req.SourceRunID != "" {
		fmt.Fprintf(&b, "来源 Run：`%s`（%d 个节点执行档）。\n", req.SourceRunID, len(req.SourceNodes))
	}
	if req.Reason != "" {
		fmt.Fprintf(&b, "理由：%s\n", req.Reason)
	}
	b.WriteString("\n批准绑定这一版（请求时的草稿 revision）：草稿被改过则批准失效，须重新发起。批准后发布为一个新版本；驳回/撤销则什么都不写。只有用户能在 CLI/UI 上决议。")
	return b.String()
}

// recordWorkflowTemplateEditRequest 落「原位编辑」待批准卡：绑定请求时看到的
// 目录 revision，批准前不写目录；决议时按这一版做 CAS 原地覆盖。
func (s *ActivityService) recordWorkflowTemplateEditRequest(ctx context.Context, decision *RouterDecision, task Task, req WorkflowPublishRequest) error {
	payload, err := json.Marshal(workflowPublishCard{Request: req, DecisionID: decision.ID})
	if err != nil {
		return err
	}
	act := &TaskActivity{
		ID:          "workflow-edit:" + decision.ID,
		TaskID:      task.ID,
		RootID:      task.RootID,
		Type:        ActivityTypeWorkflowPublish,
		Author:      "router",
		Role:        "system",
		Status:      ActivityStatusWaitingUser,
		Body:        workflowTemplateEditCardBody(req),
		PayloadJSON: string(payload),
	}
	_, err = s.activities.InsertOrIgnore(ctx, act)
	return err
}

func workflowTemplateEditCardBody(req WorkflowPublishRequest) string {
	scope := "当前项目"
	if req.Scope == WorkflowScopeGlobal {
		scope = "全局（所有项目）"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Router 想原位编辑一版工作流：**%s**（`%s`，%s，%d 个节点）。\n\n", req.Name, req.WorkflowID, scope, len(req.Graph.Nodes))
	if req.Reason != "" {
		fmt.Fprintf(&b, "理由：%s\n", req.Reason)
	}
	fmt.Fprintf(&b, "批准绑定这一版（inspect 到的 revision `%s`）：条目被改过则批准失效，须重新发起。批准后按这一版原地覆盖；驳回/撤销则什么都不写。只有用户能在 CLI/UI 上决议。", req.TemplateBaseRevision)
	return b.String()
}

func scopeLabel(scope string) string {
	if scope == WorkflowScopeGlobal {
		return "全局"
	}
	return "项目级"
}
