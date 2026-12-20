package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// routerRunPatchFields is the closed set of node fields the Router may change
// through the update_fields convenience form. Snapshot structure (graph, routes)
// stays structural: it must use the explicit patch operations so the server can
// validate it.
var routerRunPatchFields = map[string]bool{
	"name":          true,
	"prompt":        true,
	"agent":         true,
	"model":         true,
	"mode":          true,
	"effort":        true,
	"message":       true,
	"session":       true,
	"session_mode":  true,
	"system_prompt": true,
}

type routerPatchRunOperation struct {
	Op       string         `json:"op"`
	ParentID string         `json:"parent_id"`
	NodeID   string         `json:"node_id"`
	Node     *WorkflowNode  `json:"node"`
	Fields   map[string]any `json:"fields"`
	Edge     *WorkflowEdge  `json:"edge"`
}

// routerPatchRunTool records a typed patch against the current run snapshot. The
// tool applies nothing itself: it expands update_fields into whole-node
// operations, validates against the same server rules used by the run patch API,
// and records a self-contained action for the apply phase.
func (e *routerToolEnv) routerPatchRunTool() RouterToolSpec {
	return RouterToolSpec{
		Name:   "router_edit_runflow",
		Object: RouterToolRunflow,
		Action: "patch_run",
		Description: "直接编辑当前运行中 workflow 的图（节点/边/prompt/agent/model）。" +
			"未触发、失败、取消、未知、等待用户、跳过的节点与条件节点可改；运行中的 Agent 节点仅允许改 agent/model 配置，结构或边修改须先停止。" +
			"已成功节点保持冻结；loop 内部节点用 parent_id 指向 loop 节点，且该 loop 还没开始迭代。" +
			"结构修改用 add_node / update_future_node / remove_future_node / add_edge / remove_future_edge；" +
			"只改字段可用 update_fields（node_id + fields）。修改直接生效，无需用户确认。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"reason": map[string]any{"type": "string", "description": "为什么改这些节点（写进诊断记录）"},
			"operations": map[string]any{
				"type":        "array",
				"description": "有序 patch 操作；更新整节点时给完整 node",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"op":        map[string]any{"type": "string"},
						"parent_id": map[string]any{"type": "string", "description": "loop 容器节点 ID；空 = 顶层图"},
						"node_id":   map[string]any{"type": "string"},
						"node":      map[string]any{"type": "object"},
						"fields":    map[string]any{"type": "object", "description": "update_fields 专用：只覆盖给定字段"},
						"edge":      map[string]any{"type": "object"},
					},
					"required": []string{"op"},
				},
			},
		}, []string{"operations"}),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Reason     string                    `json:"reason"`
				Operations []routerPatchRunOperation `json:"operations"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			if len(args.Operations) == 0 {
				return "", errors.New("operations required")
			}
			if e.store == nil || e.brief == nil || strings.TrimSpace(e.brief.Task.ID) == "" {
				return "", errors.New("router_edit_runflow: task store not available")
			}
			run, err := e.store.WorkflowRunForTask(ctx, e.brief.Task.ID)
			if err != nil {
				return "", fmt.Errorf("读取当前 Run 失败: %w", err)
			}
			if actionTarget := routerBriefActionRun(e.brief); actionTarget != nil && actionTarget.ID != run.ID {
				run, err = e.store.WorkflowRunByID(ctx, actionTarget.ID)
				if err != nil {
					return "", fmt.Errorf("读取事件 Run 失败: %w", err)
				}
			}
			expanded := make([]WorkflowPatchOperation, 0, len(args.Operations))
			for i, op := range args.Operations {
				next, err := expandRouterPatchOperation(run.Graph, op, i+1)
				if err != nil {
					return "", err
				}
				expanded = append(expanded, next)
			}
			patch := WorkflowPatch{
				BaseRevision: strconv.Itoa(run.Revision),
				Author:       "router",
				Operations:   expanded,
			}
			if err := validateRouterPatchNodeProfiles(run.Graph, patch); err != nil {
				return "", err
			}
			if err := e.checkPatchNodeParamEnums(expanded); err != nil {
				return "", err
			}
			if _, issues, err := e.store.ValidateWorkflowRunPatch(ctx, e.brief.Task.ID, run.ID, run.Revision, patch); err != nil {
				if len(issues) > 0 {
					return "", fmt.Errorf("patch 被拒绝: %s", routerPatchIssuesMessage(issues))
				}
				return "", fmt.Errorf("patch 校验失败: %w", err)
			}
			return e.record(RouterAction{
				Kind:   RouterActionPatchRun,
				RunID:  run.ID,
				Patch:  &patch,
				Reason: strings.TrimSpace(args.Reason),
			})
		},
	}
}

func expandRouterPatchOperation(graph WorkflowDefinition, in routerPatchRunOperation, index int) (WorkflowPatchOperation, error) {
	opID := fmt.Sprintf("op-%d", index)
	parentID := strings.TrimSpace(in.ParentID)
	switch in.Op {
	case "add_node", "update_future_node", "remove_future_node", "add_edge", "remove_future_edge":
		return WorkflowPatchOperation{
			ID:       opID,
			Op:       in.Op,
			Node:     in.Node,
			NodeID:   strings.TrimSpace(in.NodeID),
			Edge:     in.Edge,
			ParentID: parentID,
		}, nil
	case "update_fields":
		nodeID := strings.TrimSpace(in.NodeID)
		if nodeID == "" {
			return WorkflowPatchOperation{}, fmt.Errorf("第 %d 个操作缺少 node_id", index)
		}
		if len(in.Fields) == 0 {
			return WorkflowPatchOperation{}, fmt.Errorf("第 %d 个操作缺少 fields", index)
		}
		scope, _, issue := patchOperationScope(&graph, parentID, nil, opID)
		if issue != nil {
			return WorkflowPatchOperation{}, errors.New(issue.Message)
		}
		existing, ok := scope.node(nodeID)
		if !ok {
			return WorkflowPatchOperation{}, fmt.Errorf("node %q 不存在（parent_id=%q）", nodeID, parentID)
		}
		node := cloneWorkflowNode(existing)
		params := make(map[string]any, len(node.Params)+len(in.Fields))
		for k, v := range node.Params {
			params[k] = v
		}
		for key, value := range in.Fields {
			if !routerRunPatchFields[key] {
				return WorkflowPatchOperation{}, fmt.Errorf("字段 %q 不能通过 update_fields 修改", key)
			}
			if key == "name" {
				name, _ := value.(string)
				node.Name = strings.TrimSpace(name)
				continue
			}
			params[key] = value
		}
		node.Params = params
		return WorkflowPatchOperation{ID: opID, Op: "update_future_node", Node: &node, ParentID: parentID}, nil
	default:
		return WorkflowPatchOperation{}, fmt.Errorf("未知 patch 操作 %q", in.Op)
	}
}

// validateRouterPatchNodeProfiles fails a patch while the Router can still change
// its mind, instead of saving a future graph that cannot execute.
func validateRouterPatchNodeProfiles(graph WorkflowDefinition, patch WorkflowPatch) error {
	for _, op := range patch.Operations {
		if op.Node == nil || op.Node.Kind != NodeKindAgent {
			continue
		}
		profile := graph.AgentProfileFor(*op.Node)
		resolved, _, err := ResolveWorkflowNodeConnector(profile, *op.Node)
		if err != nil {
			return fmt.Errorf("node %q connector 不可用: %w", op.Node.ID, err)
		}
		if err := validateWorkflowNodeModel(resolved, "", op.Node.ID); err != nil {
			return err
		}
	}
	return nil
}

func routerPatchIssuesMessage(issues []WorkflowPatchIssue) string {
	parts := make([]string, 0, len(issues))
	for _, issue := range issues {
		label := issue.Field
		if issue.OperationID != "" {
			label = issue.OperationID + "." + issue.Field
		}
		if label == "" {
			label = "patch"
		}
		parts = append(parts, label+": "+issue.Message)
	}
	return strings.Join(parts, "; ")
}
