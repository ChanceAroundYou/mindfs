package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Canonical Workflow 与遗留 Draft/Version 之间的兼容层，以及 Workflow 复用所需
// 的模板抽象、元数据整理和使用历史摘要。新文件独立放置，不扩张既有大文件。

// canonicalVersionID 是 Workflow 当前 revision 的稳定版本引用。
func canonicalVersionID(workflowID, revision string) string {
	revision = strings.TrimSpace(revision)
	if revision == "" {
		return ""
	}
	return strings.TrimSpace(workflowID) + ":" + revision
}

// parseCanonicalVersionRef 识别 "<workflow_id>:rN" 引用。遗留发布版本是 ":vN"，
// 草稿引用是 ":draft-rN"，都不会命中。
func parseCanonicalVersionRef(ref string) (workflowID, revision string, ok bool) {
	ref = strings.TrimSpace(ref)
	i := strings.LastIndex(ref, ":")
	if i <= 0 || i == len(ref)-1 {
		return "", "", false
	}
	rev := ref[i+1:]
	if len(rev) < 2 || rev[0] != 'r' {
		return "", "", false
	}
	for _, ch := range rev[1:] {
		if ch < '0' || ch > '9' {
			return "", "", false
		}
	}
	return ref[:i], rev, true
}

func canonicalWorkflowVersion(w Workflow) WorkflowVersion {
	return WorkflowVersion{
		Version:     canonicalVersionID(w.ID, w.Revision),
		WorkflowID:  w.ID,
		Revision:    w.Revision,
		Graph:       cloneGraph(w.Graph),
		Parameters:  cloneWorkflowParameters(w.Parameters),
		Author:      w.Author,
		PublishedBy: w.Author,
		PublishedAt: w.UpdatedAt,
	}
}

// canonicalWorkflowForVersion resolves a canonical ":rN" reference through the
// same ordered published stores as legacy versions.
func canonicalWorkflowForVersion(ctx context.Context, stores []*WorkflowStore, ref string) (WorkflowVersion, bool, error) {
	id, rev, ok := parseCanonicalVersionRef(ref)
	if !ok {
		return WorkflowVersion{}, false, nil
	}
	for _, store := range stores {
		if store == nil {
			continue
		}
		w, err := store.GetWorkflow(ctx, id)
		if errors.Is(err, ErrWorkflowNotFound) {
			continue
		}
		if err != nil {
			return WorkflowVersion{}, true, err
		}
		if w.Revision != rev {
			return WorkflowVersion{}, true, ErrVersionNotFound
		}
		return canonicalWorkflowVersion(w), true, nil
	}
	return WorkflowVersion{}, true, ErrVersionNotFound
}

// latestCanonicalVersion returns the current canonical revision of a workflow
// when no legacy published version exists.
func latestCanonicalVersion(ctx context.Context, stores []*WorkflowStore, workflowID string) (string, bool) {
	for _, store := range stores {
		if store == nil {
			continue
		}
		w, err := store.GetWorkflow(ctx, strings.TrimSpace(workflowID))
		if err == nil && w.ID != "" && w.Revision != "" {
			return canonicalVersionID(w.ID, w.Revision), true
		}
	}
	return "", false
}

func normalizeWorkflowMeta(meta *WorkflowMeta, id, name string, params []WorkflowParameter) *WorkflowMeta {
	var stored WorkflowMeta
	if meta != nil {
		stored = *meta
	}
	stored.ID = id
	if strings.TrimSpace(stored.Name) == "" {
		stored.Name = name
	}
	if stored.UseCases == nil {
		stored.UseCases = []string{}
	}
	if stored.Tags == nil {
		stored.Tags = []string{}
	}
	stored.Parameters = cloneWorkflowParameters(params)
	return &stored
}

// SaveWorkflowTemplate 是带参数与元数据的静态 Workflow 写入口。id 为空=另存为
// 新定义（不继承来源）；id 非空=原地保存并做 revision CAS。params 为 nil 时
// 保留旧定义的 Parameters，非 nil 时按图实际引用过滤后替换。
func (s *WorkflowStore) SaveWorkflowTemplate(ctx context.Context, id, baseRevision, name, author string, graph WorkflowDefinition, params []WorkflowParameter, meta *WorkflowMeta) (Workflow, error) {
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return Workflow{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Workflow{}, errors.New("workflow name required")
	}
	var normalizedParams []WorkflowParameter
	if params != nil {
		normalizedParams = filterWorkflowParametersReferencedByGraph(cloneWorkflowParameters(params), graph)
		if err := validateWorkflowParameterBindings(graph, normalizedParams, "workflow save"); err != nil {
			return Workflow{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return Workflow{}, err
	}
	now := s.nowT()
	if strings.TrimSpace(id) == "" {
		w := &Workflow{ID: newWorkflowID(), Name: name, Revision: "r1", Graph: cloneGraph(graph), Parameters: normalizedParams, Author: author, UpdatedAt: now}
		f.Workflows[w.ID] = w
		if f.NextSeq[w.ID] < 1 {
			f.NextSeq[w.ID] = 1
		}
		if meta != nil {
			f.Meta[w.ID] = normalizeWorkflowMeta(meta, w.ID, name, w.Parameters)
		} else if old := f.Meta[w.ID]; old != nil {
			updated := copyWorkflowMeta(old)
			updated.Name = name
			updated.Parameters = cloneWorkflowParameters(w.Parameters)
			f.Meta[w.ID] = updated
		}
		if err := s.saveLocked(f); err != nil {
			return Workflow{}, err
		}
		return *w, nil
	}
	w, ok := f.Workflows[id]
	if !ok {
		return Workflow{}, ErrWorkflowNotFound
	}
	if w.Revision != baseRevision {
		return *w, ErrWorkflowRevisionConflict
	}
	seq := f.NextSeq[id] + 1
	w.Name = name
	w.Revision = fmt.Sprintf("r%d", seq)
	w.Graph = cloneGraph(graph)
	if params != nil {
		w.Parameters = normalizedParams
	}
	w.Author = author
	w.UpdatedAt = now
	f.NextSeq[id] = seq
	if meta != nil {
		f.Meta[id] = normalizeWorkflowMeta(meta, id, name, w.Parameters)
	} else if old := f.Meta[id]; old != nil {
		updated := copyWorkflowMeta(old)
		updated.Name = name
		updated.Parameters = cloneWorkflowParameters(w.Parameters)
		f.Meta[id] = updated
	}
	if err := s.saveLocked(f); err != nil {
		return Workflow{}, err
	}
	return *w, nil
}

// syncCanonicalWorkflow 把一次遗留发布镜像到 canonical Workflow 存储（保留历史
// Draft/Version 合约，同时让 ListAvailable/GetWorkflow/新运行入口都能发现它）。
func syncCanonicalWorkflow(ctx context.Context, store *WorkflowStore, id, name, author string, graph WorkflowDefinition, params []WorkflowParameter, meta *WorkflowMeta) (Workflow, error) {
	if store == nil {
		return Workflow{}, errors.New("workflow control-plane store unavailable")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Workflow{}, errors.New("workflow id required")
	}
	if err := ValidateWorkflowDefinitionForAuthoring(graph); err != nil {
		return Workflow{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = id
	}
	params = filterWorkflowParametersReferencedByGraph(cloneWorkflowParameters(params), graph)
	if err := validateWorkflowParameterBindings(graph, params, "workflow sync"); err != nil {
		return Workflow{}, err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	f, err := store.loadLocked()
	if err != nil {
		return Workflow{}, err
	}
	now := store.nowT()
	w, ok := f.Workflows[id]
	seq := f.NextSeq[id]
	if !ok {
		w = &Workflow{ID: id}
		seq = 1
	} else {
		seq++
	}
	if seq < 1 {
		seq = 1
	}
	w.Name = name
	w.Revision = fmt.Sprintf("r%d", seq)
	w.Graph = cloneGraph(graph)
	w.Parameters = params
	w.Author = author
	w.UpdatedAt = now
	f.Workflows[id] = w
	f.NextSeq[id] = seq
	if meta != nil {
		f.Meta[id] = normalizeWorkflowMeta(meta, id, name, w.Parameters)
	} else if old := f.Meta[id]; old != nil {
		updated := copyWorkflowMeta(old)
		updated.Name = name
		updated.Parameters = cloneWorkflowParameters(w.Parameters)
		f.Meta[id] = updated
	}
	if err := store.saveLocked(f); err != nil {
		return Workflow{}, err
	}
	return *w, nil
}

// workflowReuseTemplate 把一次运行图抽象成可复用模板：已知任务路径/worktree/
// 分支/输入/文件/环境值替换为参数，运行期绑定与会话信息从节点参数剔除，
// 图脱离来源 root 范围以便在全新任务中复用。
func workflowReuseTemplate(ctx context.Context, activity *ActivityService, task Task, run *WorkflowRun) (WorkflowDefinition, []WorkflowParameter, workflowParameterSources) {
	sources := workflowParameterSources{Environment: map[string]string{}}
	if activity != nil && activity.tasks != nil {
		sources = activity.workflowParameterSourcesForSave(ctx, task, run, run.Graph)
	}
	graph, params := ExtractWorkflowParameters(run.Graph, sources)
	graph.RootID = ""
	graph = stripTaskBoundRuntimeParams(graph)
	params = filterWorkflowParametersReferencedByGraph(params, graph)
	return cloneGraph(graph), params, sources
}

// workflowTemplateSourceNodes 记录已成功验证的节点执行档，作为复用来源证据。
func workflowTemplateSourceNodes(graph WorkflowDefinition, run *WorkflowRun) []WorkflowPublishSourceNode {
	nodesByID := make(map[string]WorkflowNode, len(graph.Nodes))
	for _, node := range graph.Nodes {
		nodesByID[node.ID] = node
	}
	out := make([]WorkflowPublishSourceNode, 0)
	for id, state := range run.NodeStates {
		if state != NodeRunSuccess {
			continue
		}
		node, ok := nodesByID[id]
		if !ok {
			continue
		}
		profile := WorkflowNodeAgentProfileOf(node)
		out = append(out, WorkflowPublishSourceNode{NodeID: id, Attempt: 1, Agent: profile.Agent, Model: profile.Model})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}

func stripTaskBoundRuntimeParams(graph WorkflowDefinition) WorkflowDefinition {
	graph.RootID = ""
	for i := range graph.Nodes {
		params := graph.Nodes[i].Params
		if params == nil {
			continue
		}
		if graph.Nodes[i].Kind == NodeKindLoop {
			if inner, err := workflowLoopGraph(graph.Nodes[i]); err == nil {
				params["graph"] = stripTaskBoundRuntimeParams(inner)
			} else {
				delete(params, "graph")
			}
		}
		delete(params, "session_binding")
		delete(params, "session_id")
		delete(params, "session_key")
		delete(params, "worktree_id")
		delete(params, "worktree_path")
		delete(params, "worktree_branch")
		delete(params, "integration_branch")
		if len(params) == 0 {
			graph.Nodes[i].Params = nil
		}
	}
	return graph
}

// WorkflowUsageSummary 是 Workflow 的复用/完成情况摘要，来自本 root 历史运行。
type WorkflowUsageSummary struct {
	TotalRuns       int    `json:"total_runs"`
	CompletedRuns   int    `json:"completed_runs"`
	FailedRuns      int    `json:"failed_runs"`
	ActiveRuns      int    `json:"active_runs"`
	WaitingUserRuns int    `json:"waiting_user_runs"`
	CancelledRuns   int    `json:"cancelled_runs"`
	LastRunID       string `json:"last_run_id,omitempty"`
	LastTaskID      string `json:"last_task_id,omitempty"`
	LastStatus      string `json:"last_status,omitempty"`
	LastUpdatedAt   string `json:"last_updated_at,omitempty"`
}

func workflowUsageSummary(ctx context.Context, store *TaskStore, rootID, workflowID string) WorkflowUsageSummary {
	var summary WorkflowUsageSummary
	if store == nil || strings.TrimSpace(workflowID) == "" {
		return summary
	}
	rows, err := store.db.QueryContext(ctx,
		`SELECT r.id,r.task_id,r.graph_json,r.node_states_json,r.node_outputs_json,r.selected_routes_json,r.loop_state_json,r.loop_exit_expr_json,r.updated_at,r.version,r.workflow_id
		   FROM workflow_runs r JOIN tasks t ON t.id=r.task_id
		  WHERE t.root_id=? AND (r.workflow_id=? OR r.version LIKE ? OR r.version LIKE ?)
		  ORDER BY r.updated_at DESC, r.rowid DESC`, rootID, workflowID, workflowID+":%", workflowID+"/%")
	if err != nil {
		return summary
	}
	defer rows.Close()
	for rows.Next() {
		var id, taskID, graphJSON, statesJSON, outputsJSON, routesJSON, loopsJSON, exitsJSON, updated, version, wfID string
		if err := rows.Scan(&id, &taskID, &graphJSON, &statesJSON, &outputsJSON, &routesJSON, &loopsJSON, &exitsJSON, &updated, &version, &wfID); err != nil {
			continue
		}
		run := &WorkflowRun{ID: id, TaskID: taskID, Version: version, WorkflowID: wfID, NodeStates: map[string]string{}, NodeOutputs: map[string]map[string]any{}, SelectedRoutes: map[string]string{}, LoopState: map[string]*LoopState{}, LoopExitExpr: map[string]string{}}
		_ = decodeJSONMap(graphJSON, &run.Graph)
		_ = decodeJSONMap(statesJSON, &run.NodeStates)
		_ = decodeJSONMap(outputsJSON, &run.NodeOutputs)
		_ = decodeJSONMap(routesJSON, &run.SelectedRoutes)
		_ = decodeJSONMap(loopsJSON, &run.LoopState)
		_ = decodeJSONMap(exitsJSON, &run.LoopExitExpr)
		status := ProjectStatusFromRun(run)
		summary.TotalRuns++
		switch status {
		case StatusSuccess:
			summary.CompletedRuns++
		case StatusFail:
			summary.FailedRuns++
		case StatusWaitingUser:
			summary.WaitingUserRuns++
		case StatusCancelled:
			summary.CancelledRuns++
		default:
			summary.ActiveRuns++
		}
		if summary.LastRunID == "" {
			summary.LastRunID = id
			summary.LastTaskID = taskID
			summary.LastStatus = status
			summary.LastUpdatedAt = updated
		}
	}
	return summary
}

func decodeJSONMap(raw string, out any) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return json.Unmarshal([]byte(raw), out)
}

// workflowTemplateSummary 组装 router_inspect_workflow 的详细视图。
type workflowTemplateSummary struct {
	ID          string                   `json:"id"`
	Name        string                   `json:"name"`
	Revision    string                   `json:"revision"`
	Description string                   `json:"description,omitempty"`
	UseCases    []string                 `json:"use_cases,omitempty"`
	Tags        []string                 `json:"tags,omitempty"`
	Parameters  []WorkflowParameter      `json:"parameters,omitempty"`
	Author      string                   `json:"author"`
	UpdatedAt   time.Time                `json:"updated_at"`
	Graph       WorkflowDefinition       `json:"graph"`
	Structure   WorkflowStructureSummary `json:"structure"`
	Usage       WorkflowUsageSummary     `json:"usage"`
	SourceRunID string                   `json:"source_run_id,omitempty"`
}

// WorkflowStructureSummary 是给 Router 看的图结构速览。
type WorkflowStructureSummary struct {
	NodeCount    int                   `json:"node_count"`
	EdgeCount    int                   `json:"edge_count"`
	Nodes        []WorkflowNodeSummary `json:"nodes"`
	Edges        []WorkflowEdge        `json:"edges"`
	EntryNodes   []string              `json:"entry_nodes,omitempty"`
	Dependencies map[string][]string   `json:"dependencies,omitempty"`
}

type WorkflowNodeSummary struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
}

func summarizeWorkflowStructure(graph WorkflowDefinition) WorkflowStructureSummary {
	s := WorkflowStructureSummary{NodeCount: len(graph.Nodes), EdgeCount: len(graph.Edges), Edges: append([]WorkflowEdge(nil), graph.Edges...)}
	s.Dependencies = map[string][]string{}
	for _, node := range graph.Nodes {
		profile := WorkflowNodeAgentProfileOf(node)
		s.Nodes = append(s.Nodes, WorkflowNodeSummary{ID: node.ID, Name: node.Name, Kind: node.Kind, Agent: profile.Agent, Model: profile.Model})
	}
	for _, edge := range graph.Edges {
		s.Dependencies[edge.To] = append(s.Dependencies[edge.To], edge.From)
	}
	for _, node := range graph.Nodes {
		if len(s.Dependencies[node.ID]) == 0 {
			s.EntryNodes = append(s.EntryNodes, node.ID)
		}
	}
	sort.Strings(s.EntryNodes)
	return s
}

func workflowTemplateForRouter(ctx context.Context, workflows *WorkflowStore, tasks *TaskStore, rootID, id string) (workflowTemplateSummary, error) {
	wf, err := workflows.GetWorkflow(ctx, id)
	if err != nil {
		return workflowTemplateSummary{}, err
	}
	meta := defaultWorkflowMeta(id)
	if stored, merr := workflows.GetMeta(ctx, id); merr == nil && stored != nil {
		meta = stored
	}
	summary := workflowTemplateSummary{
		ID: wf.ID, Name: wf.Name, Revision: wf.Revision, Author: wf.Author, UpdatedAt: wf.UpdatedAt,
		Graph: wf.Graph, Structure: summarizeWorkflowStructure(wf.Graph), Parameters: cloneWorkflowParameters(wf.Parameters),
	}
	if meta != nil {
		if strings.TrimSpace(meta.Name) != "" {
			summary.Name = meta.Name
		}
		summary.Description = meta.Description
		summary.UseCases = meta.UseCases
		summary.Tags = meta.Tags
		if len(meta.Parameters) > 0 {
			summary.Parameters = cloneWorkflowParameters(meta.Parameters)
		}
		summary.SourceRunID = meta.SourceRunID
	}
	summary.Usage = workflowUsageSummary(ctx, tasks, rootID, id)
	return summary, nil
}
