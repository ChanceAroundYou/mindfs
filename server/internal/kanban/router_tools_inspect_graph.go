package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	routerInspectGraphMaxNodes  = 64
	routerInspectGraphPromptCap = 400
)

// router_inspect_run_graph 让 Router 在构造 patch 前看到未触发部分的图与
// revision，只读、不落任何状态。
func (e *routerToolEnv) inspectRunGraphTool() RouterToolSpec {
	return RouterToolSpec{
		Name: "router_inspect_run_graph",
		Description: "只读：查看当前 Run 的 revision、顶层与 loop 内部节点、边以及冻结状态。" +
			"node_id 可取单节点（含 loop 内部）；include_prompt 为 true 时带 prompt。",
		Class: RouterToolRead,
		InputSchema: objectSchema(map[string]any{
			"node_id":        map[string]any{"type": "string", "description": "可选；只看这个节点（顶层或 loop 内部）"},
			"parent_id":      map[string]any{"type": "string", "description": "可选；只看这个 loop 的内部图"},
			"include_prompt": map[string]any{"type": "boolean", "description": "是否返回 prompt 摘要（节点详情时取全文）"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				NodeID        string `json:"node_id"`
				ParentID      string `json:"parent_id"`
				IncludePrompt bool   `json:"include_prompt"`
			}
			_ = json.Unmarshal(raw, &args)
			return e.inspectRunGraph(ctx, strings.TrimSpace(args.NodeID), strings.TrimSpace(args.ParentID), args.IncludePrompt)
		},
	}
}

func (e *routerToolEnv) inspectRunGraph(ctx context.Context, nodeID, parentID string, includePrompt bool) (string, error) {
	if e.store == nil || e.brief == nil {
		return "", errors.New("no task store for this turn")
	}
	runID := ""
	if e.brief.LatestRun != nil {
		runID = strings.TrimSpace(e.brief.LatestRun.ID)
	}
	if runID == "" && e.brief.Event != nil {
		runID = strings.TrimSpace(e.brief.Event.RunID)
	}
	if runID == "" {
		return "", errors.New("no workflow run for this task")
	}
	run, err := e.store.WorkflowRunByID(ctx, runID)
	if err != nil {
		return "", fmt.Errorf("load run %s: %w", runID, err)
	}
	frozen := workflowRunFrozenNodeIDs(ctx, e.store, run)
	payload := map[string]any{
		"run_id":   run.ID,
		"revision": run.Revision,
		"status":   ProjectStatusFromRun(run),
		"nodes":    []map[string]any{},
		"edges":    []map[string]any{},
	}
	nodes := make([]map[string]any, 0, len(run.Graph.Nodes))
	edges := make([]map[string]any, 0, len(run.Graph.Edges))
	match := func(id, parent string) bool {
		if parentID != "" && parent != parentID {
			return false
		}
		if nodeID != "" && id != nodeID {
			return false
		}
		return true
	}
	truncated := 0
	appendNodes := func(graph WorkflowDefinition, parent string, hide bool) {
		for _, node := range graph.Nodes {
			if hide {
				truncated++
				continue
			}
			if !match(node.ID, parent) {
				continue
			}
			nodes = append(nodes, inspectGraphNode(node, parent, frozen[node.ID], includePrompt, nodeID != ""))
		}
	}
	appendNodes(run.Graph, "", false)
	for _, node := range run.Graph.Nodes {
		if node.Kind != NodeKindLoop {
			continue
		}
		inner, err := workflowLoopGraph(node)
		if err != nil {
			continue
		}
		hide := false
		if len(nodes) >= routerInspectGraphMaxNodes {
			hide = true
		}
		appendNodes(inner, node.ID, hide)
	}
	if len(nodes) > routerInspectGraphMaxNodes {
		truncated += len(nodes) - routerInspectGraphMaxNodes
		nodes = nodes[:routerInspectGraphMaxNodes]
	}
	for _, edge := range run.Graph.Edges {
		if parentID == "" && (nodeID == "" || edge.From == nodeID || edge.To == nodeID) {
			edges = append(edges, inspectGraphEdge(edge, "", frozen))
		}
	}
	for _, node := range run.Graph.Nodes {
		if node.Kind != NodeKindLoop || (parentID != "" && parentID != node.ID) {
			continue
		}
		inner, err := workflowLoopGraph(node)
		if err != nil {
			continue
		}
		for _, edge := range inner.Edges {
			if nodeID == "" || edge.From == nodeID || edge.To == nodeID {
				edges = append(edges, inspectGraphEdge(edge, node.ID, frozen))
			}
		}
	}
	payload["nodes"] = nodes
	payload["edges"] = edges
	if truncated > 0 {
		payload["nodes_truncated"] = truncated
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func inspectGraphNode(node WorkflowNode, parent string, frozen, includePrompt, fullPrompt bool) map[string]any {
	profile := WorkflowNodeAgentProfileOf(node)
	out := map[string]any{
		"node_id":   node.ID,
		"parent_id": parent,
		"name":      node.Name,
		"kind":      node.Kind,
		"frozen":    frozen,
	}
	if strings.TrimSpace(profile.Agent) != "" {
		out["agent"] = profile.Agent
	}
	if strings.TrimSpace(profile.Harness) != "" {
		out["harness"] = profile.Harness
	}
	if strings.TrimSpace(profile.Model) != "" {
		out["model"] = profile.Model
	}
	if strings.TrimSpace(profile.Mode) != "" {
		out["mode"] = profile.Mode
	}
	if prompts, ok := node.Params["prompt"].(string); ok && includePrompt {
		if fullPrompt {
			out["prompt"] = prompts
		} else {
			out["prompt"] = truncateRouterText(prompts, routerInspectGraphPromptCap)
		}
	}
	if message, ok := node.Params["message"].(string); ok && includePrompt && strings.TrimSpace(message) != "" {
		out["message"] = truncateRouterText(message, routerInspectGraphPromptCap)
	}
	return out
}

func inspectGraphEdge(edge WorkflowEdge, parent string, frozen map[string]bool) map[string]any {
	out := map[string]any{
		"from":      edge.From,
		"to":        edge.To,
		"parent_id": parent,
		"frozen":    frozen[edge.From] || frozen[edge.To],
	}
	if strings.TrimSpace(edge.Route) != "" {
		out["route"] = edge.Route
	}
	return out
}

// workflowRunFrozenNodeIDs mirrors the store's frozen rule and adds the loop
// container owning any inner attempt, so the Router sees the same lock the patch
// engine will enforce.
func workflowRunFrozenNodeIDs(ctx context.Context, store *TaskStore, run *WorkflowRun) map[string]bool {
	frozen := run.FrozenNodeIDs()
	rows, err := store.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return frozen
	}
	for _, row := range rows {
		frozen[row.NodeID] = true
		if row.LoopPath != "" {
			frozen[row.LoopPath] = true
		}
	}
	return frozen
}
